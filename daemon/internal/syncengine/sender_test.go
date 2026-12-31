package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"daemon/internal/chunks"
)

// startGroup syncs folders with server until stop.
func startGroup(t *testing.T, db *sql.DB, server Server, folders ...*Folder) (g *Group, stop func()) {
	t.Helper()
	keys := func(context.Context, string) (chunks.Keys, error) { return testKeys(t), nil }
	g = NewGroup(db, server, keys, Limits{AtOnce: 4})
	g.times = fast
	var list []Folder
	for _, folder := range folders {
		folder.Library = testLibrary
		list = append(list, *folder)
	}
	ctx, cancel := context.WithCancel(t.Context())
	chosen, done := make(chan []Folder, 1), make(chan struct{})
	chosen <- list
	go func() {
		defer close(done)
		g.Run(ctx, chosen)
	}()
	stop = sync.OnceFunc(func() { cancel(); close(chosen); <-done })
	t.Cleanup(stop)
	return g, stop
}

// arrives waits until the server has what's in folders, and they know it.
func arrives(t *testing.T, server *memoryServer, db *sql.DB, folders ...Folder) {
	t.Helper()
	eventually(t, "everything arrives", func() bool {
		time.Sleep(20 * time.Millisecond) // it uses the same database
		for _, folder := range folders {
			if n, err := (index{db, folder.ID}).count(t.Context()); err != nil || n > 0 {
				return false
			}
		}
		want := map[string]string{}
		for _, folder := range folders {
			files, err := readDisk(folder.Path)
			if err != nil {
				return false
			}
			maps.Copy(want, files)
		}
		return maps.Equal(server.contents(), want)
	})
	server.expectValid(t)
}

func state(g *Group, folder Folder) State {
	states, _ := g.current()
	for _, s := range states {
		if s.Folder.ID == folder.ID {
			s.revision, s.syncedAt = 0, 0 // others test these
			return s
		}
	}
	return State{}
}

func rowAt(t *testing.T, x index, path string) row {
	t.Helper()
	dir, name := split(path)
	rows, err := x.rows(t.Context(), `dir = ? AND name = ?`, dir, name)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%s: got %v, %v", path, rows, err)
	}
	return rows[0]
}

func rewind(t *testing.T, x index) {
	t.Helper()
	if _, err := x.db.Exec(`UPDATE files SET retry_at = ? WHERE retry_at > 0`, time.Now().Unix()-1); err != nil {
		t.Fatal(err)
	}
}

// lookOnly notices what changed, and uploads nothing.
func lookOnly(t *testing.T, db *sql.DB, folder Folder) {
	t.Helper()
	times := fast
	times.quiet = 0
	if _, err := newEngine(db, folder, times, func(State) {}).look(t.Context(), nil, true); err != nil {
		t.Fatal(err)
	}
}

func TestOrder(t *testing.T) {
	for what, test := range map[string]struct {
		change func(t *testing.T, root string, look func())
		want   map[string][]string // the history of each file
		calls  []string
	}{
		"a new file at an old name": {func(t *testing.T, root string, look func()) {
			rename(t, root, "a", "c")
			look() // or it would be an edit, as when an editor saves
			writeBytes(t, Folder{Path: root}, "a", []byte("new"))
		}, map[string][]string{"a": {"new"}, "b": {"b"}, "c": {"a"}}, []string{"changes", "start", "finish"}},
		"swapped": {func(t *testing.T, root string, look func()) {
			rename(t, root, "a", "x")
			look()
			rename(t, root, "b", "a")
			look()
			rename(t, root, "x", "b")
			look()
		}, map[string][]string{"a": {"b"}, "b": {"a"}}, []string{"changes"}},
		"other capitals": {func(t *testing.T, root string, look func()) {
			remove(t, root, "a")
			writeBytes(t, Folder{Path: root}, "A", []byte("capital"))
		}, map[string][]string{"A": {"capital"}, "b": {"b"}}, []string{"changes", "start", "finish"}},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			db, server := newDatabase(t), newMemoryServer(t)
			folder := newFolder(t, db)
			writeBytes(t, folder, "a", []byte("a"))
			writeBytes(t, folder, "b", []byte("b"))
			_, stop := startGroup(t, db, server, &folder)
			arrives(t, server, db, folder)
			stop() // so that the changes are all found together
			server.answered()
			test.change(t, folder.Path, func() { lookOnly(t, db, folder) })
			startGroup(t, db, server, &folder)
			arrives(t, server, db, folder)
			if calls, refused := server.answered(); refused > 0 || !slices.Equal(calls, test.calls) {
				t.Errorf("%d were refused, and it called %q, want %q", refused, calls, test.calls)
			}
			for path, want := range test.want {
				if got := server.history(path); !slices.Equal(got, want) {
					t.Errorf("%s was %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestMovedAndEdited(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	writeBytes(t, folder, "a", []byte("old"))
	_, stop := startGroup(t, db, server, &folder)
	arrives(t, server, db, folder)
	stop()
	server.answered()
	rename(t, folder.Path, "a", "b")
	lookOnly(t, db, folder)
	writeBytes(t, folder, "b", []byte("newer"))
	lookOnly(t, db, folder)
	expectChanges(t, index{db, folder.ID}, "edited b from a")
	startGroup(t, db, server, &folder)
	arrives(t, server, db, folder)
	if calls, _ := server.answered(); !slices.Equal(calls, []string{"changes", "start", "finish"}) {
		t.Errorf("it called %q", calls)
	}
	if got := server.history("b"); !slices.Equal(got, []string{"old", "newer"}) {
		t.Errorf("the history is %q", got)
	}
}

func TestLargeDoesntHoldUp(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	a, b := newFolder(t, db), newFolder(t, db)
	free, stuck := make(chan struct{}), make(chan struct{}, 100)
	server.sending = func(ctx context.Context, sealed []byte) error {
		if len(sealed) < 100_000 {
			return nil
		}
		stuck <- struct{}{}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-free:
			return nil
		}
	}
	writeBytes(t, a, "large", randomBytes(1, 20<<20))
	startGroup(t, db, server, &a, &b)
	<-stuck
	writeBytes(t, a, "small", []byte("in the same folder"))
	writeBytes(t, b, "other", []byte("in another"))
	eventually(t, "the small ones arrive", func() bool { return len(server.contents()) == 2 })
	close(free)
	arrives(t, server, db, a, b)
}

func TestAtOnce(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	var now, most atomic.Int32
	server.sending = func(context.Context, []byte) error {
		n := now.Add(1)
		defer now.Add(-1)
		for old := most.Load(); n > old && !most.CompareAndSwap(old, n); old = most.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		return nil
	}
	folders := []Folder{newFolder(t, db), newFolder(t, db), newFolder(t, db)}
	for i, folder := range folders {
		writeBytes(t, folder, fmt.Sprint("large", i), randomBytes(uint64(i), 20<<20))
		for j := range 200 {
			writeBytes(t, folder, fmt.Sprint(i, "-", j), fmt.Append(nil, i, j))
		}
	}
	startGroup(t, db, server, &folders[0], &folders[1], &folders[2])
	arrives(t, server, db, folders...)
	if n := most.Load(); n != 4 {
		t.Errorf("%d were sent at once, want 4", n)
	}
}

func TestBadNetwork(t *testing.T) {
	for seed := range uint64(5) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			db, server := newDatabase(t), newMemoryServer(t)
			var mu sync.Mutex
			r := rand.New(rand.NewPCG(seed, 1))
			trouble := func(call string) error {
				mu.Lock()
				n := r.IntN(20)
				mu.Unlock()
				switch {
				case n < 4:
					return errors.New("no answer")
				case n < 8:
					time.Sleep(time.Duration(n) * time.Millisecond)
				}
				return nil
			}
			server.before, server.after = trouble, trouble
			folder := newFolder(t, db)
			writeBytes(t, folder, "large", randomBytes(seed, 12<<20))
			for i := range 150 {
				writeBytes(t, folder, fmt.Sprint(i), fmt.Append(nil, "file ", i))
			}
			startGroup(t, db, server, &folder)
			arrives(t, server, db, folder)
			rename(t, folder.Path, "0", "zero")
			remove(t, folder.Path, "1")
			writeBytes(t, folder, "2", []byte("edited"))
			arrives(t, server, db, folder)
			if n := server.versionCount(); n != 152 {
				t.Errorf("there are %d versions, want 152", n)
			}
			if _, refused := server.answered(); refused > 0 {
				t.Errorf("%d were refused", refused)
			}
		})
	}
}

func TestRefusedChunk(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	var bad atomic.Bool
	bad.Store(true)
	var mu sync.Mutex
	tries := map[int]int{} // by size
	server.sending = func(_ context.Context, sealed []byte) error {
		if len(sealed) < 100_000 || !bad.Load() {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		tries[len(sealed)]++
		return ErrRefused
	}
	writeBytes(t, folder, "large", randomBytes(1, 9<<20))
	writeBytes(t, folder, "small", []byte("small"))
	g, stop := startGroup(t, db, server, &folder)
	eventually(t, "it's given up", func() bool { return state(g, folder).Failing == 1 })
	eventually(t, "the other one arrives", func() bool { return server.contents()["small"] == "small" })
	mu.Lock()
	for size, n := range tries {
		if n != maxTries {
			t.Errorf("the chunk of %d bytes was tried %d times", size, n)
		}
	}
	mu.Unlock()
	large := rowAt(t, index{db, folder.ID}, "large")
	if left := time.Until(time.Unix(large.RetryAt, 0)); large.Waiting != Failing || left < 59*time.Minute || left > time.Hour {
		t.Errorf("got %+v", large)
	}
	stop()
	bad.Store(false)
	rewind(t, index{db, folder.ID})
	startGroup(t, db, server, &folder)
	arrives(t, server, db, folder)
}

// Nothing wakes the engine up when a wait is over but its own clock.
func TestTriesAgainByItself(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	server.files["other"] = &memoryFile{path: "File", history: []memoryVersion{{id: "v", content: []byte("other")}}}
	writeBytes(t, folder, "file", []byte("contents"))
	g, _ := startGroup(t, db, server, &folder)
	eventually(t, "there's no room", func() bool { return state(g, folder).NameTaken == 1 })
	server.mu.Lock()
	server.files["other"].path = "elsewhere"
	server.mu.Unlock()
	if _, err := db.Exec(`UPDATE files SET retry_at = ?`, time.Now().Unix()+2); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, folder, "second", []byte("so that it notices the new time"))
	eventually(t, "it's there", func() bool { return server.contents()["file"] == "contents" })
}

func TestWaits(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	x := index{db, folder.ID}
	writeBytes(t, folder, "shared", []byte("shared"))
	g, _ := startGroup(t, db, server, &folder)
	arrives(t, server, db, folder)

	server.mu.Lock()
	_, shared := server.at("shared")
	server.advance(shared, memoryVersion{id: "elsewhere", content: []byte("from another computer")})
	server.files["other"] = &memoryFile{path: "Taken", history: []memoryVersion{{id: "v", content: []byte("other")}}}
	server.mu.Unlock()
	writeBytes(t, folder, "shared", []byte("edited here"))
	writeBytes(t, folder, "taken", []byte("mine"))
	writeBytes(t, folder, "closed", []byte("closed"))
	closed := filepath.Join(folder.Path, "closed")
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	unreadables := 1
	if _, err := os.ReadFile(closed); err == nil {
		unreadables = 0 // this user can read everything
	}
	writeBytes(t, folder, "fine", []byte("fine"))
	counted := func(want State) {
		t.Helper()
		var got State
		for range 1000 {
			if got = state(g, folder); got.Changes == want.Changes && got.Outdated == want.Outdated &&
				got.NameTaken == want.NameTaken && got.Failing == want.Failing {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("got %+v, want %+v", got, want)
	}
	counted(State{Changes: 2 + unreadables, Outdated: 1, NameTaken: 1, Failing: unreadables})
	if got := server.contents(); got["fine"] != "fine" || got["shared"] != "from another computer" || got["Taken"] != "other" {
		t.Errorf("the server has %q", got)
	}
	for name, want := range map[string]string{"shared": "edited here", "taken": "mine"} {
		if got, err := os.ReadFile(filepath.Join(folder.Path, name)); err != nil || string(got) != want {
			t.Errorf("%s is %q now, %v", name, got, err)
		}
	}
	if in := time.Until(time.Unix(rowAt(t, x, "taken").RetryAt, 0)); in < tryAgain-time.Minute || in > tryAgain {
		t.Errorf("a name that's taken is tried again in %v", in)
	}

	// An edit is another try, and another name is free.
	server.answered()
	writeBytes(t, folder, "taken", []byte("mine again"))
	eventually(t, "it's tried again", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return server.refused == 1
	})
	rename(t, folder.Path, "taken", "free")
	eventually(t, "it arrives", func() bool { return server.contents()["free"] == "mine again" })
	if err := os.Chmod(closed, 0o600); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, folder, "closed", []byte("open"))
	counted(State{Changes: 1, Outdated: 1}) // that's for somebody to settle
}

// A name that was taken is tried again once something here made room.
func TestRoomAgain(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	writeBytes(t, folder, "Photo", []byte("one"))
	server.files["other"] = &memoryFile{path: "Taken", history: []memoryVersion{{id: "v", content: []byte("other")}}}
	g, _ := startGroup(t, db, server, &folder)
	eventually(t, "it arrives", func() bool { return server.contents()["Photo"] == "one" })
	writeBytes(t, folder, "taken", []byte("mine"))
	eventually(t, "there's no room", func() bool { return state(g, folder).NameTaken == 1 })
	server.mu.Lock()
	delete(server.files, "other")
	server.mu.Unlock()
	remove(t, folder.Path, "Photo")
	arrives(t, server, db, folder)
}

func TestUnpluggedWhileSending(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	away := folder.Path + " unplugged"
	writeBytes(t, folder, "small", []byte("small"))
	_, stop := startGroup(t, db, server, &folder)
	arrives(t, server, db, folder)
	stop()
	writeBytes(t, folder, "large", randomBytes(1, 20<<20))
	var sent atomic.Int32
	server.sending = func(context.Context, []byte) error {
		if sent.Add(1) == 5 {
			return os.Rename(folder.Path, away)
		}
		return nil
	}
	server.answered()
	g, _ := startGroup(t, db, server, &folder)
	eventually(t, "it's away", func() bool { return state(g, folder).Phase == Away })
	time.Sleep(3 * fast.quiet)
	if calls, _ := server.answered(); slices.Contains(calls, "changes") || len(server.contents()) != 1 {
		t.Errorf("it called %q", calls)
	}
	if err := os.Rename(away, folder.Path); err != nil {
		t.Fatal(err)
	}
	arrives(t, server, db, folder)
	if _, most := server.sends(); most != 1 {
		t.Errorf("a chunk was sent %d times", most)
	}
}

func TestLostDatabase(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	writeBytes(t, folder, "large", randomBytes(1, 9<<20))
	writeBytes(t, folder, "small", []byte("small"))
	_, stop := startGroup(t, db, server, &folder)
	arrives(t, server, db, folder)
	stop()
	server.sending = func(context.Context, []byte) error {
		t.Error("a chunk was sent again")
		return nil
	}
	db = newDatabase(t)
	folder.ID = newIndex(t, db, folder.Path).folder
	startGroup(t, db, server, &folder)
	arrives(t, server, db, folder)
	if n := server.versionCount(); n != 2 {
		t.Errorf("there are %d versions, want 2", n)
	}
}

// Without a library or a server, everything stays here.
func TestNowhereToSend(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	server.before = func(call string) error {
		t.Errorf("it called %s", call)
		return nil
	}
	folder := newFolder(t, db)
	writeBytes(t, folder, "file", nil)
	e := newEngine(db, folder, fast, func(State) {})
	e.uploads = newUploads(server, nil, Limits{})
	ctx, stop := context.WithTimeout(t.Context(), 3*fast.quiet)
	defer stop()
	e.run(ctx)
	expectChanges(t, e.index, "added file")
}

// The server moves or deletes a file, but its answer gets lost. Whatever happens to the file
// then, both have the same in the end.
func TestLostAnswer(t *testing.T) {
	for what, test := range map[string]struct {
		first, then func(t *testing.T, root string)
	}{
		"moved, and back": {
			func(t *testing.T, root string) { rename(t, root, "file", "b") },
			func(t *testing.T, root string) { rename(t, root, "b", "file") },
		},
		"moved, and on": {
			func(t *testing.T, root string) { rename(t, root, "file", "b") },
			func(t *testing.T, root string) { rename(t, root, "b", "c") },
		},
		"moved, and deleted": {
			func(t *testing.T, root string) { rename(t, root, "file", "b") },
			func(t *testing.T, root string) { remove(t, root, "b") },
		},
		"moved, where there's no room, and back": {
			func(t *testing.T, root string) { rename(t, root, "file", "b") },
			func(t *testing.T, root string) { rename(t, root, "b", "taken") },
		},
		"deleted, and back": {
			func(t *testing.T, root string) { rename(t, root, "file", "../file") },
			func(t *testing.T, root string) { rename(t, root, "../file", "file") },
		},
		"deleted, and back elsewhere": {
			func(t *testing.T, root string) { rename(t, root, "file", "../file") },
			func(t *testing.T, root string) { rename(t, root, "../file", "file") }, // and from there to c
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			db, server := newDatabase(t), newMemoryServer(t)
			folder := newFolder(t, db)
			s := newSender(t, db, folder, server)
			writeBytes(t, folder, "file", []byte("contents"))
			s.pass(t)
			expectSame(t, server, folder)
			if strings.Contains(what, "no room") {
				server.files["other"] = &memoryFile{path: "taken", history: []memoryVersion{{id: "v", content: []byte("other")}}}
			}

			test.first(t, folder.Path)
			lost := errors.New("the answer is lost")
			server.after = func(call string) error {
				if call == "changes" {
					return lost
				}
				return nil
			}
			lookOnly(t, db, folder)
			if err := s.everything(t.Context()); !errors.Is(err, lost) {
				t.Fatalf("got %v", err)
			}
			server.after = func(string) error { return nil }

			s = newSender(t, db, folder, server) // it was restarted
			test.then(t, folder.Path)
			if strings.HasSuffix(what, "elsewhere") {
				lookOnly(t, db, folder)
				rename(t, folder.Path, "file", "c")
			}
			s.pass(t)
			if strings.Contains(what, "no room") {
				rename(t, folder.Path, "taken", "file")
				s.pass(t)
				delete(server.files, "other")
			}
			expectSame(t, server, folder)
			if left := changes(t, s.index); len(left) > 0 {
				t.Errorf("there's still %v", left)
			}
		})
	}
}

// newSender returns the sender for small files. It only does something when a test says so.
func newSender(t *testing.T, db *sql.DB, folder Folder, server Server) *sender {
	folder.Library = testLibrary
	times := fast
	times.quiet = 0
	lanes := newUploads(server, nil, Limits{AtOnce: 4}).lanes
	return &sender{uploader: newUploader(newEngine(db, folder, times, func(State) {}), server, uuid.MustParse(testLibrary), testKeys(t), lanes[0]),
		wake: make(chan struct{}, 1)}
}

// pass looks at everything, and uploads what changed.
func (s *sender) pass(t *testing.T) {
	t.Helper()
	if _, err := s.look(t.Context(), nil, true); err != nil {
		t.Fatal(err)
	}
	if err := s.everything(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A file that nobody may read anymore waits, and doesn't hold up those it was sent with.
func TestClosedWhileSending(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	for i := range 20 {
		writeBytes(t, folder, fmt.Sprint(i), fmt.Append(nil, "file ", i))
	}
	file := filepath.Join(folder.Path, "7")
	s := newSender(t, db, folder, server)
	s.step = func(name string) {
		if name == "saved" {
			if err := os.Chmod(file, 0); err != nil {
				t.Error(err)
			}
		}
	}
	lookOnly(t, db, folder)
	if err := s.everything(t.Context()); err != nil {
		t.Errorf("got %v", err)
	}
	if _, err := os.ReadFile(file); err == nil {
		t.Skip("this user can read everything")
	}
	if got := server.contents(); len(got) != 19 || got["7"] != "" {
		t.Errorf("the server has %d files", len(got))
	}
	if got := rowAt(t, s.index, "7"); got.Waiting != Unreadable || got.Sending || got.RetryAt == 0 {
		t.Errorf("got %+v", got)
	}
	s.step = func(string) {}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	rewind(t, s.index)
	s.pass(t)
	expectSame(t, server, folder)
}

// The same for a file whose whole folder was closed. It isn't looked at again and again.
func TestClosedFolder(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	dir := filepath.Join(folder.Path, "dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, folder, "dir/file", []byte("contents"))
	lookOnly(t, db, folder)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("this user can read everything")
	}
	s := newSender(t, db, folder, server)
	s.pass(t)
	if got := rowAt(t, s.index, "dir/file"); got.Waiting != Unreadable {
		t.Errorf("got %+v", got)
	}
	if len(s.changing) > 0 {
		t.Error("it asked for another look")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rewind(t, s.index)
	s.pass(t)
	expectSame(t, server, folder)
}

// When a drive is unplugged, an empty folder may be left where it was. The upload carries
// on once the drive is back.
func TestEmptyWhileSending(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	away := folder.Path + " unplugged"
	writeBytes(t, folder, "file", []byte("contents"))
	s := newSender(t, db, folder, server)
	s.step = func(name string) {
		if name == "saved" {
			if err := errors.Join(os.Rename(folder.Path, away), os.Mkdir(folder.Path, 0o700)); err != nil {
				t.Error(err)
			}
		}
	}
	lookOnly(t, db, folder)
	if err := s.everything(t.Context()); !errors.Is(err, errAway) {
		t.Errorf("got %v", err)
	}
	if open, err := s.index.openUploads(t.Context(), false); err != nil || len(open) != 1 {
		t.Errorf("%v are open, %v", open, err)
	}
	if err := errors.Join(os.Remove(folder.Path), os.Rename(away, folder.Path)); err != nil {
		t.Fatal(err)
	}
	s.step = func(string) {}
	s.pass(t)
	expectSame(t, server, folder)
}

// A large file is moved while it's split, and back before the server has answered to that.
func TestMovedBackWhileSplitting(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	folder.Library = testLibrary
	small := newSender(t, db, folder, server)
	lanes := newUploads(server, nil, Limits{AtOnce: 4}).lanes
	large := &sender{uploader: newUploader(small.engine, server, small.library, small.keys, lanes[1]), wake: make(chan struct{}, 1)}
	look := func() {
		if _, err := small.look(t.Context(), nil, true); err != nil {
			t.Error(err)
		}
	}
	both := func() {
		for range 5 {
			look()
			if err := errors.Join(small.everything(t.Context()), large.everything(t.Context())); err != nil {
				t.Error(err)
			}
		}
	}
	writeBytes(t, folder, "file", randomBytes(1, 9<<20))
	both()
	expectSame(t, server, folder)

	writeBytes(t, folder, "file", randomBytes(2, 9<<20))
	look()
	asked, saved, answered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(saved) })
	server.after = func(call string) error {
		if call == "changes" {
			server.after = func(string) error { return nil }
			rename(t, folder.Path, "b", "file")
			look()
			close(asked)
			<-saved
		}
		return nil
	}
	small.step = func(name string) {
		switch name {
		case "split":
			small.step = func(name string) {
				if name == "saved" {
					goOn()
					<-answered
				}
			}
			rename(t, folder.Path, "file", "b")
			look()
			go func() {
				defer close(answered)
				if err := small.everything(t.Context()); err != nil {
					t.Error(err)
				}
			}()
			<-asked
		}
	}
	if _, err := large.round(t.Context()); err != nil {
		t.Error(err)
	}
	goOn()
	<-answered
	small.step = func(string) {}
	both()
	expectSame(t, server, folder)
	if left := changes(t, small.index); len(left) > 0 {
		t.Errorf("there's still %v", left)
	}
}

// On Linux, two names in one folder can differ only in how an accent is written. The server
// takes them for one file, which it is on two computers, but not here.
func TestAccentsTwice(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	server.accents = true
	folder := newFolder(t, db)
	s := newSender(t, db, folder, server)
	writeBytes(t, folder, "e", []byte("contents"))
	s.pass(t)
	writeBytes(t, folder, "e'", []byte("contents"))
	s.pass(t)
	if got := rowAt(t, s.index, "e'"); got.Waiting != NameTaken || got.ServerFile != "" {
		t.Errorf("got %+v", got)
	}

	remove(t, folder.Path, "e'")
	s.pass(t)
	if got := server.contents(); len(got) != 1 || got["e"] != "contents" {
		t.Errorf("one was deleted, and the server has %q", got)
	}

	writeBytes(t, folder, "e'", []byte("contents"))
	s.pass(t)
	remove(t, folder.Path, "e")
	s.pass(t)
	expectSame(t, server, folder)
}

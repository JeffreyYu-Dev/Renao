package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"daemon/internal/chunks"
)

var errOffline = errors.New("no network")

// computer is one of several that sync a folder with the same server.
type computer struct {
	t      *testing.T
	db     *sql.DB
	folder Folder
	server *memoryServer
	group  *Group
	stop   func()
}

func newComputer(t *testing.T, server *memoryServer) *computer {
	t.Helper()
	db := newDatabase(t)
	return &computer{t: t, db: db, folder: newFolder(t, db), server: server}
}

func (c *computer) start() *computer {
	c.t.Helper()
	c.group, c.stop = startGroup(c.t, c.db, c.server, &c.folder)
	return c
}

func (c *computer) write(name, content string) {
	c.t.Helper()
	c.makeRoom(name)
	writeBytes(c.t, c.folder, name, []byte(content))
}

func (c *computer) rename(from, to string) {
	c.t.Helper()
	c.makeRoom(to)
	rename(c.t, c.folder.Path, from, to)
}

// makeRoom makes the folders that a file goes in.
func (c *computer) makeRoom(name string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(c.folder.Path, name)), 0o755); err != nil {
		c.t.Fatal(err)
	}
}

func (c *computer) remove(name string)      { remove(c.t, c.folder.Path, name) }
func (c *computer) disk() map[string]string { return disk(c.t, c.folder.Path) }
func (c *computer) state() State            { return state(c.group, c.folder) }
func (c *computer) index() index            { return index{c.db, c.folder.ID} }

// twoComputers returns two that are running and have these files.
func twoComputers(t *testing.T, files map[string]string) (server *memoryServer, a, b *computer) {
	t.Helper()
	server = newMemoryServer(t)
	a, b = newComputer(t, server), newComputer(t, server)
	for name, content := range files {
		a.write(name, content)
	}
	a.start()
	b.start()
	expectAgreed(t, server, files, a, b)
	return server, a, b
}

// expectAgreed waits until the server and all computers have these files, and know it.
func expectAgreed(t *testing.T, server *memoryServer, want map[string]string, computers ...*computer) {
	t.Helper()
	var wrong string
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if wrong = disagreement(t, server, want, computers); wrong == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("they never agree: ", wrong)
		}
	}
	server.expectValid(t)
}

func disagreement(t *testing.T, server *memoryServer, want map[string]string, computers []*computer) string {
	t.Helper()
	if got := server.contents(); !maps.Equal(got, want) {
		return "the server has " + short(got) + ", and not " + short(want)
	}
	for i, c := range computers {
		if got, err := readDisk(c.folder.Path); err != nil || !maps.Equal(got, want) {
			return fmt.Sprint("computer ", i, " has ", short(got), ", and not ", short(want), " ", err)
		}
		if n, err := c.index().count(t.Context()); err != nil || n > 0 {
			return fmt.Sprint("computer ", i, " has changes: ", changes(t, c.index()), err)
		}
		if news := arrivals(t, c.index()); len(news) > 0 {
			return fmt.Sprintf("computer %d has news: %+v", i, news)
		}
	}
	return ""
}

func short(files map[string]string) string {
	text := fmt.Sprintf("%.60q", files)
	return text[:min(len(text), 1500)]
}

// expectQuiet checks that nobody asks the server for anything.
func expectQuiet(t *testing.T, server *memoryServer) {
	t.Helper()
	before := 0
	eventually(t, "it's quiet", func() bool { // hearing of one's own changes comes last
		last := before
		before = server.asked()
		time.Sleep(3 * fast.quiet / 2)
		return before == last
	})
	time.Sleep(time.Second)
	if now := server.asked(); now != before {
		t.Errorf("there were %d more calls", now-before)
	}
}

func TestTwoComputers(t *testing.T) {
	files := map[string]string{"a": "one", "b": "two", "photo.jpg": "photo", "empty": "", "deep/down/file": "deep"}
	for i := range 100 {
		files[fmt.Sprintf("folder/%d", i)] = fmt.Sprint("number ", i)
	}
	for what, test := range map[string]struct {
		change  func(c *computer)
		fetches int // chunks
	}{
		"add":             {func(c *computer) { c.write("new/file", "new") }, 1},
		"edit":            {func(c *computer) { c.write("a", "edited") }, 1},
		"move":            {func(c *computer) { c.rename("a", "other/name") }, 0},
		"delete":          {func(c *computer) { c.remove("a"); c.remove("deep/down/file") }, 0},
		"swap":            {func(c *computer) { c.rename("a", "x"); c.rename("b", "a"); c.rename("x", "b") }, -1},
		"other capitals":  {func(c *computer) { c.rename("photo.jpg", "Photo.jpg") }, 0},
		"rename a folder": {func(c *computer) { c.rename("folder", "another") }, 0},
		"several at once": {func(c *computer) {
			c.rename("a", "c")
			c.write("b", "edited")
			c.remove("photo.jpg")
			c.write("photo.jpg/inside", "it's a folder now")
		}, 2},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			server, a, b := twoComputers(t, files)
			before, _ := server.fetches()
			test.change(a)
			want := a.disk()
			expectAgreed(t, server, want, a, b)
			if now, _ := server.fetches(); test.fetches >= 0 && now-before != test.fetches {
				t.Errorf("%d chunks were fetched, want %d", now-before, test.fetches)
			}
			for _, folder := range []string{"deep", "folder", "another"} {
				here, err := os.Stat(filepath.Join(a.folder.Path, folder))
				there, more := os.Stat(filepath.Join(b.folder.Path, folder))
				if what != "delete" && ((err == nil) != (more == nil) || err == nil && here.IsDir() != there.IsDir()) {
					t.Errorf("%s: %v and %v", folder, err, more) // a delete leaves the empty folder where it happened
				}
			}
			expectQuiet(t, server)
			for _, c := range []*computer{a, b} {
				if s := c.state(); s != (State{Folder: c.folder, Phase: Watching}) {
					t.Errorf("the state is %+v", s)
				}
			}
			// And back again.
			b.write("a", "from the other one")
			want = b.disk()
			expectAgreed(t, server, want, a, b)
		})
	}
}

func TestFileBecomesFolder(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"a": "file"})
	a.remove("a")
	a.write("a/b", "in a folder")
	expectAgreed(t, server, map[string]string{"a/b": "in a folder"}, a, b)
	if err := os.RemoveAll(filepath.Join(b.folder.Path, "a")); err != nil {
		t.Fatal(err)
	}
	b.write("a", "a file again")
	expectAgreed(t, server, map[string]string{"a": "a file again"}, a, b)
	a.rename("a", "x")
	a.rename("x", "a/a")
	expectAgreed(t, server, map[string]string{"a/a": "a file again"}, a, b)
}

// folded returns files with their paths in lower case.
func folded(files map[string]string) map[string]string {
	all := map[string]string{}
	for name, content := range files {
		all[strings.ToLower(name)] = content
	}
	return all
}

func TestFolderCapitals(t *testing.T) {
	t.Parallel()
	server := newMemoryServer(t)
	a, b := newComputer(t, server), newComputer(t, server)
	b.write("photos/2026/theirs", "from b")
	if _, err := os.Stat(filepath.Join(b.folder.Path, "PHOTOS")); err != nil {
		t.Skip("this disk sees a difference")
	}
	a.write("Photos/2026/ours", "from a")
	a.write("Photos/New/deep", "from a")
	a.start()
	arrives(t, server, a.db, a.folder)
	b.start()
	both := func(want map[string]string) {
		t.Helper()
		for i, c := range []*computer{a, b} {
			eventually(t, fmt.Sprint("computer ", i, " has all"), func() bool {
				files, err := readDisk(c.folder.Path)
				n, more := c.index().count(t.Context())
				return errors.Join(err, more) == nil && n == 0 && maps.Equal(folded(files), want) && len(arrivals(t, c.index())) == 0
			})
		}
	}
	want := map[string]string{"photos/2026/theirs": "from b", "photos/2026/ours": "from a", "photos/new/deep": "from a"}
	both(want)
	a.write("Photos/2026/ours", "edited")
	b.write("photos/2026/theirs", "edited too")
	b.rename("photos/new/deep", "photos/new/moved")
	want = map[string]string{"photos/2026/theirs": "edited too", "photos/2026/ours": "edited", "photos/new/moved": "from a"}
	both(want)
	expectQuiet(t, server)
	server.expectValid(t)
	for name := range b.disk() {
		if !strings.HasPrefix(name, "photos/") {
			t.Errorf("b has %s", name)
		}
	}
}

func TestBothChanged(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"file": "both", "other": "same"})
	stopBoth := func() { a.stop(); b.stop() }

	stopBoth()
	a.write("file", "edited on a")
	b.write("file", "and on b as well")
	a.start()
	arrives(t, server, a.db, a.folder)
	b.start()
	waits := func() {
		t.Helper()
		eventually(t, "it waits", func() bool { s := b.state(); return s.Phase == Watching && s.Outdated == 1 && s.ToDownload == 0 })
	}
	waits()
	time.Sleep(2 * fast.quiet)
	waits()
	if got, want := b.disk()["file"], "and on b as well"; got != want {
		t.Errorf("b has %q, want %q", got, want)
	}
	if got := server.contents()["file"]; got != "edited on a" {
		t.Errorf("the server has %q", got)
	}
	if s := b.state(); s.NotDownloaded != 0 || s.Changes != 1 {
		t.Errorf("the state is %+v", s) // it's counted once
	}

	b.rename("file", "mine")
	b.write("mine 2", "copy")
	b.remove("mine")
	expectAgreed(t, server, map[string]string{"file": "edited on a", "other": "same", "mine 2": "copy"}, a, b)

	stopBoth()
	versions := server.versionCount()
	a.write("file", "the same edit")
	b.write("file", "the same edit")
	a.start()
	b.start()
	expectAgreed(t, server, map[string]string{"file": "the same edit", "other": "same", "mine 2": "copy"}, a, b)
	if n := server.versionCount() - versions; n != 1 {
		t.Errorf("there are %d new versions, want 1", n)
	}
}

func TestConnectFull(t *testing.T) {
	for what, rename := range map[string]func(a, b *computer) map[string]string{
		"renamed here": func(a, b *computer) map[string]string {
			b.rename("different", "renamed")
			return map[string]string{"different": "a", "renamed": "b"}
		},
		"renamed there": func(a, b *computer) map[string]string {
			a.rename("different", "renamed")
			return map[string]string{"different": "b", "renamed": "a"}
		},
		"deleted there": func(a, b *computer) map[string]string {
			a.remove("different")
			return map[string]string{"different": "b"}
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			server := newMemoryServer(t)
			a, b := newComputer(t, server), newComputer(t, server)
			a.write("same", "the same")
			b.write("same", "the same")
			a.write("different", "a")
			b.write("different", "b")
			a.write("only on a", "1")
			b.write("only on b", "2")
			a.start()
			arrives(t, server, a.db, a.folder)
			b.start()
			eventually(t, "the others arrive", func() bool {
				_, onA := a.disk()["only on b"]
				_, onB := b.disk()["only on a"]
				s := b.state()
				return onA && onB && s.NameTaken == 1 && s.NotDownloaded == 1 && s.ToDownload == 0 && s.Changes == 1
			})
			if a.disk()["different"] != "a" || b.disk()["different"] != "b" {
				t.Error("one that differs was replaced")
			}
			if all, _ := server.fetches(); all != 2 {
				t.Errorf("%d chunks were fetched, want 2", all)
			}
			want := rename(a, b)
			maps.Copy(want, map[string]string{"same": "the same", "only on a": "1", "only on b": "2"})
			expectAgreed(t, server, want, a, b)
		})
	}
}

func TestEditBeatsDelete(t *testing.T) {
	for _, editFirst := range []bool{true, false} {
		t.Run(fmt.Sprint("edit first: ", editFirst), func(t *testing.T) {
			t.Parallel()
			server, a, b := twoComputers(t, map[string]string{"file": "old", "other": "same"})
			a.stop()
			b.stop()
			a.write("file", "edited")
			b.remove("file")
			first, second := a, b
			if !editFirst {
				first, second = b, a
			}
			first.start()
			arrives(t, server, first.db, first.folder)
			second.start()
			expectAgreed(t, server, map[string]string{"file": "edited", "other": "same"}, a, b)
		})
	}
}

func TestMovedAndDeleted(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"file": "content", "other": "same"})
	a.stop()
	b.stop()
	a.rename("file", "moved")
	b.remove("file")
	b.start()
	arrives(t, server, b.db, b.folder)
	a.start()
	expectAgreed(t, server, map[string]string{"moved": "content", "other": "same"}, a, b)
}

func TestMissedNews(t *testing.T) {
	t.Parallel()
	server := newMemoryServer(t)
	var broken atomic.Bool
	server.before = func(call string) error {
		if (call == "listen" || call == "news") && broken.Load() {
			return errOffline
		}
		return nil
	}
	a, b := newComputer(t, server).start(), newComputer(t, server).start()
	a.write("file", "one")
	want := a.disk()
	expectAgreed(t, server, want, a, b)

	broken.Store(true)
	a.write("file", "changed meanwhile")
	arrives(t, server, a.db, a.folder)
	time.Sleep(2 * fast.quiet)
	if b.disk()["file"] != "one" {
		t.Error("it came without news")
	}
	broken.Store(false)
	want = a.disk()
	expectAgreed(t, server, want, a, b)

	// It's never told anything, but asks when it starts.
	b.stop()
	broken.Store(true)
	a.write("file", "changed while it was off")
	arrives(t, server, a.db, a.folder)
	b.start()
	want = a.disk()
	expectAgreed(t, server, want, a, b)
}

func TestLongAway(t *testing.T) {
	t.Parallel()
	server := newMemoryServer(t)
	b := newComputer(t, server).start()
	b.write("here", "from here")
	arrives(t, server, b.db, b.folder)
	b.stop()
	want := map[string]string{"here": "from here"}
	const files, edits = 1200, 3
	for i := range files { // more than fit in one answer
		name, last := fmt.Sprintf("folder %d/%d", i%7, i), fmt.Sprint("the last one of ", i)
		server.create(t, name, fmt.Sprint("the first one of ", i))
		for nth := range edits - 1 {
			server.edit(t, name, fmt.Sprint(nth, " of ", i))
		}
		server.edit(t, name, last)
		want[name] = last
	}
	b.start()
	expectAgreed(t, server, want, b)
	if all, most := server.fetches(); all != files || most != 1 {
		t.Errorf("%d chunks were fetched, want %d, and one of them %d times", all, files, most)
	}
}

func TestLargeDownloadDoesntHoldUp(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"file": "small"})
	free, stuck := make(chan struct{}), make(chan struct{}, 100)
	server.onFetch(func(ctx context.Context, most int) error {
		if most < 100_000 {
			return nil
		}
		stuck <- struct{}{}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-free:
			return nil
		}
	})
	a.write("large", string(randomBytes(1, 20<<20)))
	<-stuck
	eventually(t, "it's counted", func() bool { s := b.state(); return s.ToDownload == 1 && s.ToDownloadBytes == 20<<20 })
	a.write("small", "in the same folder")
	a.rename("file", "moved")
	eventually(t, "the small ones arrive", func() bool {
		files, err := readDisk(b.folder.Path)
		return err == nil && maps.Equal(files, map[string]string{"small": "in the same folder", "moved": "small"})
	})
	want := a.disk()
	close(free)
	expectAgreed(t, server, want, a, b)
	eventually(t, "nothing is left", func() bool { s := b.state(); return s.ToDownload == 0 && s.ToDownloadBytes == 0 })
}

// What's arrived of a large file counts before all of it is there.
func TestCountsDown(t *testing.T) {
	t.Parallel()
	server := newMemoryServer(t)
	a, b := newComputer(t, server).start(), newComputer(t, server)
	a.write("large", string(randomBytes(1, 40<<20)))
	arrives(t, server, a.db, a.folder)
	server.onFetch(func(ctx context.Context, most int) error { time.Sleep(300 * time.Millisecond); return nil })
	b.start()
	eventually(t, "some of it has arrived", func() bool {
		s := b.state()
		return s.ToDownload == 1 && s.ToDownloadBytes > 0 && s.ToDownloadBytes < 40<<20
	})
	b.stop()
	server.onFetch(func(context.Context, int) error { return nil })
	want := a.disk()
	b.start()
	expectAgreed(t, server, want, a, b)
	if _, most := server.fetches(); most > 1 {
		t.Errorf("a chunk was fetched %d times", most)
	}
}

// What has arrived still counts while the bucket or the server is away.
func TestStillCountsWhenAway(t *testing.T) {
	t.Parallel()
	server := newMemoryServer(t)
	a, b := newComputer(t, server).start(), newComputer(t, server)
	a.write("large", string(randomBytes(1, 40<<20)))
	arrives(t, server, a.db, a.folder)
	var calls atomic.Int64
	server.onFetch(func(context.Context, int) error {
		if calls.Add(1) > 10 {
			return errOffline
		}
		return nil
	})
	b.start()
	eventually(t, "the bucket is away", func() bool { return calls.Load() > 20 })
	stays := func(what string) {
		t.Helper()
		for range 100 {
			if s := b.state(); s.ToDownload != 1 || s.ToDownloadBytes >= 40<<20 || s.ToDownloadBytes < 1 {
				t.Fatalf("%s: the state is %+v", what, s)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	stays("without a bucket")
	server.mu.Lock()
	server.after = func(string) error { return errOffline }
	server.mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	stays("without a server")
	server.mu.Lock()
	server.after = func(string) error { return nil }
	server.mu.Unlock()
	server.onFetch(func(context.Context, int) error { return nil })
	expectAgreed(t, server, a.disk(), a, b)
	eventually(t, "nothing is left", func() bool { s := b.state(); return s.ToDownload == 0 && s.ToDownloadBytes == 0 })
}

// A computer without a network carries on once it's back.
func TestOfflineDownload(t *testing.T) {
	t.Parallel()
	server := newMemoryServer(t)
	a, b := newComputer(t, server).start(), newComputer(t, server)
	for i := range 20 {
		a.write(fmt.Sprint(i), fmt.Sprint("content ", i))
	}
	arrives(t, server, a.db, a.folder)
	var calls atomic.Int64
	server.onFetch(func(context.Context, int) error {
		if calls.Add(1)%3 != 0 {
			return errOffline
		}
		return nil
	})
	want := a.disk()
	b.start()
	expectAgreed(t, server, want, a, b)
	if s := b.state(); s.NotDownloaded != 0 {
		t.Errorf("the state is %+v", s)
	}
}

// Files that take each other's places have to be moved together, even if they're more than are
// dealt with at once.
func TestLongCircle(t *testing.T) {
	t.Parallel()
	server := newMemoryServer(t)
	b := newComputer(t, server)
	const files = newsAtOnce + 100
	name := func(i int) string { return fmt.Sprintf("file %d", i%files) }
	for i := range files {
		b.write(name(i), fmt.Sprint("content ", i))
	}
	b.start()
	arrives(t, server, b.db, b.folder)
	b.stop()
	var moves []FileChange
	want := map[string]string{}
	for i := range files {
		id, f := server.mustHave(t, name(i))
		moves = append(moves, FileChange{FileID: id, BasedOn: f.newest().id, Path: name(i + 1)})
		want[name(i+1)] = fmt.Sprint("content ", i)
	}
	if _, err := server.SendChanges(t.Context(), testLibrary, moves); err != nil {
		t.Fatal(err)
	}
	b.start()
	expectAgreed(t, server, want, b)
	if all, _ := server.fetches(); all > 0 {
		t.Errorf("%d chunks were fetched", all)
	}
}

func TestBadPathFromServer(t *testing.T) {
	t.Parallel()
	server := newMemoryServer(t)
	b := newComputer(t, server)
	bad := []string{"../outside", ".renao/id", "sub/.Renao/x", "/absolute", "a/../../b"}
	for _, name := range bad {
		server.create(t, name, "bad")
	}
	server.create(t, "good", "good")
	b.start()
	eventually(t, "the good one arrives", func() bool {
		s := b.state()
		return s.NotDownloaded == len(bad) && s.ToDownload == 0 && b.disk()["good"] == "good"
	})
	if all, _ := server.fetches(); all != 1 {
		t.Errorf("%d chunks were fetched, want 1", all)
	}
	if got := everything(t, filepath.Dir(b.folder.Path)); len(got) != 5 { // the folder, .renao, id, incoming, good
		t.Errorf("there's %q", got)
	}
}

// receiving is a computer that downloads small files when a test wants it to.
type receiving struct {
	*receiver
	t      *testing.T
	server *memoryServer
}

func newReceiving(t *testing.T) *receiving {
	t.Helper()
	db, server := newDatabase(t), newMemoryServer(t)
	times := fast
	times.quiet = 0
	folder := newFolder(t, db)
	folder.Library = testLibrary
	e := newEngine(db, folder, times, func(State) {})
	down := newDownloader(e, server, uuid.MustParse(testLibrary), testKeys(t), newDownloads(server, nil, Limits{AtOnce: 4}).lanes[0])
	return &receiving{t: t, server: server, receiver: &receiver{downloader: down, wake: e.workers.add(), news: make(chan struct{}, 1)}}
}

// pass is what happens after news.
func (r *receiving) pass() {
	r.t.Helper()
	r.hearNow()
	r.progress = false
	if err := r.everything(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *receiving) hearNow() {
	r.t.Helper()
	r.server.mu.Lock()
	r.latest.Store(r.server.change)
	r.server.mu.Unlock()
	if err := r.ask(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

// sender uploads from the same folder.
func (r *receiving) sender() *sender {
	return &sender{uploader: newUploader(r.engine, r.server, r.library, r.keys, newLane(make(chan struct{}, 4))), wake: r.workers.add()}
}

// agree goes on until there's nothing left to do, and checks that both sides have the same.
func (r *receiving) agree(up *sender, want map[string]string) {
	r.t.Helper()
	for range 4 {
		r.see()
		if err := up.everything(r.t.Context()); err != nil {
			r.t.Fatal(err)
		}
		if _, err := r.index.db.Exec(`UPDATE incoming SET retry_at = 1 WHERE retry_at > 0`); err != nil {
			r.t.Fatal(err)
		}
		r.pass()
	}
	r.expect(want)
	if got := r.server.contents(); !maps.Equal(got, want) {
		r.t.Errorf("the server has %q, want %q", got, want)
	}
	expectChanges(r.t, r.index)
	if news := arrivals(r.t, r.index); len(news) > 0 {
		r.t.Errorf("there's still news: %+v", news)
	}
}

func (r *receiving) see() {
	r.t.Helper()
	if _, err := r.look(r.t.Context(), nil, true); err != nil {
		r.t.Fatal(err)
	}
}

func (r *receiving) expect(want map[string]string) {
	r.t.Helper()
	if got := disk(r.t, r.folder.Path); !maps.Equal(got, want) {
		r.t.Errorf("there's %q, want %q", got, want)
	}
	left, err := os.ReadDir(filepath.Join(r.folder.Path, hidden, unfinished))
	if err != nil || len(left) > 0 || len(r.underWay) > 0 {
		r.t.Errorf("left over: %v, %v, %v", left, r.underWay, err)
	}
}

// Between downloading a file and putting it in place, everything can happen.
func TestChangedWhileDownloading(t *testing.T) {
	for what, test := range map[string]struct {
		meanwhile func(t *testing.T, r *receiving)
		want      map[string]string
		waits     Reason
	}{
		"edited here": {func(t *testing.T, r *receiving) {
			writeBytes(t, r.folder, "file", []byte("my own edit"))
			r.see()
		}, map[string]string{"file": "my own edit"}, Queued},
		"edited there": {func(t *testing.T, r *receiving) {
			r.server.edit(t, "file", "third")
			r.hearNow()
		}, map[string]string{"file": "third"}, ""},
		"deleted there": {func(t *testing.T, r *receiving) {
			r.server.delete(t, "file")
			r.hearNow()
		}, map[string]string{}, ""},
		"deleted here": {func(t *testing.T, r *receiving) { // an edit is worth more than a delete
			remove(t, r.folder.Path, "file")
			r.see()
		}, map[string]string{"file": "second"}, ""},
		"moved here": {func(t *testing.T, r *receiving) {
			rename(t, r.folder.Path, "file", "moved")
			r.see()
		}, map[string]string{"moved": "second"}, ""},
		"being sent": {func(t *testing.T, r *receiving) {
			if _, err := r.index.db.Exec(`UPDATE files SET sending = 1`); err != nil {
				t.Fatal(err)
			}
		}, map[string]string{"file": "first"}, Queued},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			r := newReceiving(t)
			r.server.create(t, "file", "first")
			r.see()
			r.pass()
			r.see()
			r.server.edit(t, "file", "second")
			r.step = func(step string) {
				if step == "complete" {
					r.step = func(step string) {
						if step == "saved" && what != "edited there" && test.want["file"] != "second" && disk(t, r.folder.Path)["file"] == "second" {
							t.Error("the older version was put")
						}
					}
					test.meanwhile(t, r)
				}
			}
			r.pass()
			r.step = func(string) {}
			if news := arrivals(t, r.index); test.waits != "" {
				if len(news) != 1 || news[0].Waiting != test.waits {
					t.Errorf("got %+v, want it to wait: %s", news, test.waits)
				}
				if got := disk(t, r.folder.Path); !maps.Equal(got, test.want) {
					t.Errorf("there's %q, want %q", got, test.want)
				}
				return
			}
			r.expect(test.want)
		})
	}
}

// A file that's edited there again and again still arrives here: what was finished is put in
// place, although there's something newer by then.
func TestOftenEdited(t *testing.T) {
	t.Parallel()
	r := newReceiving(t)
	r.server.create(t, "file", "0")
	r.pass()
	r.see()
	r.server.edit(t, "file", "1")
	edits := 1
	var put []string
	r.step = func(at string) {
		switch {
		case at == "complete" && edits < 5:
			edits++
			r.server.edit(t, "file", fmt.Sprint(edits))
			r.hearNow()
		case at == "saved":
			put = append(put, disk(t, r.folder.Path)["file"])
		}
	}
	r.pass()
	if want := []string{"1", "2", "3", "4", "5"}; !slices.Equal(put, want) {
		t.Errorf("it put %q in place, want %q", put, want)
	}
	r.step = func(string) {}
	r.see()
	r.expect(map[string]string{"file": "5"})
	expectChanges(t, r.index)
}

// An unfinished download that nobody needs anymore doesn't stay, whoever finds that out.
func TestNothingIsLeftOver(t *testing.T) {
	t.Parallel()
	r := newReceiving(t)
	r.server.create(t, "file", "content")
	r.hearNow()
	if _, err := r.get(t.Context(), []wanted{{in: arrivals(t, r.index)[0]}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.index.db.Exec(`DELETE FROM incoming`); err != nil { // as the answer to an upload does
		t.Fatal(err)
	}
	r.pass()
	r.expect(map[string]string{})
}

func TestDownloadTriesAgain(t *testing.T) {
	t.Parallel()
	r := newReceiving(t)
	r.server.create(t, "file", "content")
	name := testKeys(t).Name([]byte("content"))
	r.server.damaged[name] = true
	r.pass()
	if news := arrivals(t, r.index); len(news) != 1 || news[0].Waiting != Failing || r.state.NotDownloaded != 1 {
		t.Fatalf("got %+v, and the state is %+v", news, r.state)
	}
	delete(r.server.damaged, name)
	r.pass()
	if len(disk(t, r.folder.Path)) > 0 {
		t.Error("it didn't wait")
	}
	if at, err := r.index.newsRetryAt(t.Context()); err != nil || at < time.Now().Add(50*time.Minute).Unix() {
		t.Errorf("the next try is at %d, %v", at, err)
	}
	if _, err := r.index.db.Exec(`UPDATE incoming SET retry_at = 1`); err != nil {
		t.Fatal(err)
	}
	r.pass()
	r.expect(map[string]string{"file": "content"})
	if r.state.NotDownloaded != 0 {
		t.Errorf("the state is %+v", r.state)
	}
}

// A file that waits for the place of another gets it once that one is gone on both sides.
func TestPlaceIsFreeAgain(t *testing.T) {
	t.Parallel()
	r := newReceiving(t)
	r.server.create(t, "place", "old")
	r.see()
	r.pass()
	r.see()
	change := func(path string, to FileChange) {
		t.Helper()
		id, f := r.server.mustHave(t, path)
		to.FileID, to.BasedOn = id, f.newest().id
		if _, err := r.server.SendChanges(t.Context(), testLibrary, []FileChange{to}); err != nil {
			t.Fatal(err)
		}
	}
	remove(t, r.folder.Path, "place")
	r.see()
	change("place", FileChange{Path: "elsewhere"})
	r.server.create(t, "place", "new")
	r.pass()
	if news := arrivals(t, r.index); len(news) != 2 || news[0].Waiting != Queued || news[1].Waiting != Queued {
		t.Fatalf("got %+v", news)
	}
	change("elsewhere", FileChange{Deleted: true})
	r.pass()
	r.expect(map[string]string{"place": "new"})
}

// Nobody listens for a folder that doesn't sync anymore.
func TestStopsListening(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	folder.Library = testLibrary
	g := NewGroup(db, server, func(context.Context, string) (chunks.Keys, error) { return testKeys(t), nil }, Limits{})
	g.times = fast
	chosen, done := make(chan []Folder), make(chan struct{})
	go func() {
		defer close(done)
		g.Run(t.Context(), chosen)
	}()
	listening := func() int {
		server.mu.Lock()
		defer server.mu.Unlock()
		return len(server.news)
	}
	chosen <- []Folder{folder}
	eventually(t, "it listens", func() bool { return listening() == 1 })
	chosen <- nil
	eventually(t, "it stops", func() bool { return listening() == 0 })
	close(chosen)
	<-done
}

// The answer to a delete is lost, and a second one is refused, because of an edit elsewhere.
// Then the news says all there is to know.
func TestDeleteAnswerLost(t *testing.T) {
	for what, test := range map[string]struct {
		then func(t *testing.T, r *receiving)
		want map[string]string
	}{
		"edited":             {func(t *testing.T, r *receiving) {}, map[string]string{"file": "second"}},
		"edited and deleted": {func(t *testing.T, r *receiving) { r.server.delete(t, "file") }, map[string]string{}},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			r := newReceiving(t)
			up := r.sender()
			r.server.create(t, "file", "first")
			r.see()
			r.pass()
			remove(t, r.folder.Path, "file")
			r.see()
			r.server.edit(t, "file", "second")
			r.server.after = func(string) error { return errOffline }
			if err := up.everything(t.Context()); err == nil {
				t.Fatal("the answer wasn't lost")
			}
			r.server.after = func(string) error { return nil }
			test.then(t, r)
			if err := up.everything(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.pass()
			r.expect(test.want)
			r.see()
			if err := up.everything(t.Context()); err != nil {
				t.Fatal(err)
			}
			if rows, err := r.index.rows(t.Context(), `true`); err != nil || len(rows) != len(test.want) || len(rows) == 1 && rows[0].Asked != "" {
				t.Errorf("got %+v, %v", rows, err)
			}
			if got := r.server.contents(); !maps.Equal(got, test.want) {
				t.Errorf("the server has %q", got)
			}
		})
	}
}

// News of what this computer sent comes before the answer to it is saved. Somebody else may
// have changed the same file right after.
func TestNewsBeforeAnswer(t *testing.T) {
	for what, test := range map[string]struct {
		change func(t *testing.T, root string)
		call   string
		path   string // where the file is then
		want   map[string]string
	}{
		"edit": {func(t *testing.T, root string) { writeBytes(t, Folder{Path: root}, "file", []byte("mine")) }, "finish", "file",
			map[string]string{"file": "mine"}},
		"move":   {func(t *testing.T, root string) { rename(t, root, "file", "moved") }, "changes", "moved", map[string]string{"moved": "first"}},
		"delete": {func(t *testing.T, root string) { remove(t, root, "file") }, "changes", "", map[string]string{}},
	} {
		for _, others := range []bool{false, true} {
			t.Run(fmt.Sprint(what, ", changed by others: ", others), func(t *testing.T) {
				t.Parallel()
				r := newReceiving(t)
				up := r.sender()
				r.server.create(t, "file", "first")
				r.see()
				r.pass()
				test.change(t, r.folder.Path)
				r.see()
				want, heard := maps.Clone(test.want), false
				r.server.after = func(call string) error {
					if call == test.call {
						r.server.after = func(string) error { return nil }
						if heard = true; others && test.path != "" {
							r.server.edit(t, test.path, "theirs")
							want[test.path] = "theirs"
						} else if others {
							r.server.create(t, "file", "theirs")
							want["file"] = "theirs"
						}
						r.pass()
					}
					return nil
				}
				if err := up.everything(t.Context()); err != nil || !heard {
					t.Fatal(heard, err)
				}
				r.agree(up, want)
			})
		}
	}
}

// The answer to a new file's upload is lost, and somebody else changes that file. The news is about
// a file that this computer doesn't know as its own yet.
func TestNewsOfNewFile(t *testing.T) {
	for what, test := range map[string]struct {
		then func(t *testing.T, s *memoryServer)
		want map[string]string
	}{
		"nothing": {func(t *testing.T, s *memoryServer) {}, map[string]string{"file": "mine"}},
		"edited":  {func(t *testing.T, s *memoryServer) { s.edit(t, "file", "theirs") }, map[string]string{"file": "theirs"}},
		"deleted": {func(t *testing.T, s *memoryServer) { s.delete(t, "file") }, map[string]string{}},
		"moved": {func(t *testing.T, s *memoryServer) {
			id, f := s.mustHave(t, "file")
			if _, err := s.SendChanges(t.Context(), testLibrary, []FileChange{{FileID: id, BasedOn: f.newest().id, Path: "moved"}}); err != nil {
				t.Fatal(err)
			}
		}, map[string]string{"moved": "mine"}},
	} {
		for _, crash := range []bool{false, true} {
			t.Run(fmt.Sprint(what, ", after a crash: ", crash), func(t *testing.T) {
				t.Parallel()
				r := newReceiving(t)
				up := r.sender()
				writeBytes(t, r.folder, "file", []byte("mine"))
				r.see()
				r.server.after = func(call string) error {
					if call == "finish" {
						r.server.after = func(string) error { return nil }
						return errOffline
					}
					return nil
				}
				if err := up.everything(t.Context()); !errors.Is(err, errOffline) {
					t.Fatal("the answer wasn't lost", err)
				}
				test.then(t, r.server)
				if crash { // all that's left is in the table
					r.engine.unsettled, up = true, r.sender()
				}
				r.pass() // the news comes before the answer
				if err := up.everything(t.Context()); err != nil {
					t.Fatal(err)
				}
				r.agree(up, test.want)
			})
		}
	}
}

// New files of others wait only while an answer may be about them, and not during a whole upload.
func TestOthersNewFiles(t *testing.T) {
	for _, test := range []struct {
		call  string
		known bool // it's an edit of a file that the server has
		want  bool
	}{{"start", false, true}, {"stored", false, true}, {"finish", false, false}, {"finish", true, true}} {
		t.Run(fmt.Sprint(test.call, " ", test.known), func(t *testing.T) {
			t.Parallel()
			r := newReceiving(t)
			up := r.sender()
			if test.known {
				r.server.create(t, "mine", "before")
				r.pass()
				r.see()
			}
			writeBytes(t, r.folder, "mine", []byte("mine"))
			r.see()
			came := false
			r.server.after = func(call string) error {
				if call == test.call {
					r.server.after = func(string) error { return nil }
					came = true
					r.server.create(t, "theirs", "theirs")
					r.pass()
					if _, here := disk(t, r.folder.Path)["theirs"]; here != test.want {
						t.Errorf("it's here: %v, want %v", here, test.want)
					}
				}
				return nil
			}
			if err := up.everything(t.Context()); err != nil || !came {
				t.Fatal(came, err)
			}
			r.pass()
			r.see()
			r.expect(map[string]string{"mine": "mine", "theirs": "theirs"})
		})
	}
}

// Nobody knows whether an upload from before an update was finished, until the server says that
// it wasn't. From then on, others' files don't have to wait for the rest of it.
func TestUploadWasntFinished(t *testing.T) {
	t.Parallel()
	r := newReceiving(t)
	up := r.sender()
	writeBytes(t, r.folder, "mine", []byte("mine"))
	r.see()
	r.server.before = func(call string) error {
		if call == "links" {
			return errOffline
		}
		return nil
	}
	if err := up.everything(t.Context()); !errors.Is(err, errOffline) {
		t.Fatal(err)
	}
	if _, err := r.index.db.Exec(`UPDATE uploads SET asked = 1`); err != nil {
		t.Fatal(err)
	}
	r.server.create(t, "theirs", "theirs")
	r.pass()
	if news := arrivals(t, r.index); len(news) != 1 || news[0].Waiting != Queued {
		t.Fatalf("got %+v", news)
	}
	came := false
	r.server.before = func(call string) error {
		if call == "links" && !came {
			came = true
			r.pass()
			r.expect(map[string]string{"mine": "mine", "theirs": "theirs"})
		}
		return nil
	}
	if err := up.everything(t.Context()); err != nil || !came {
		t.Fatal(came, err)
	}
}

// Somebody deletes a file while its newer version is being put in place. Until it's there, the
// edit is worth more. After that, it's the new one that they deleted.
func TestDeletedWhilePutting(t *testing.T) {
	for step, want := range map[string]map[string]string{
		"compared": {"file": "second"}, "noted": {"file": "second"},
		"swapped": {}, "checked": {}, "saved": {}, "removed": {},
	} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			r := newReceiving(t)
			up := r.sender()
			r.server.create(t, "file", "first")
			r.see()
			r.pass()
			r.see()
			r.server.edit(t, "file", "second")
			deleted := false
			r.step = func(at string) {
				if at == step && !deleted {
					deleted = true
					remove(t, r.folder.Path, "file")
				}
			}
			r.pass()
			if !deleted {
				t.Fatal("it doesn't come to that step")
			}
			r.step = func(string) {}
			r.agree(up, want)
		})
	}
}

// News that waits for a file to be sent goes on if it turns out that there's nothing to send.
func TestOnlyTouchedReleases(t *testing.T) {
	t.Parallel()
	r := newReceiving(t)
	up := r.sender()
	r.server.create(t, "file", "first")
	r.see()
	r.pass()
	writeBytes(t, r.folder, "file", []byte("first")) // the same again
	r.see()
	r.server.edit(t, "file", "second")
	r.pass()
	if news := arrivals(t, r.index); len(news) != 1 || news[0].Waiting != Queued {
		t.Fatalf("got %+v", news)
	}
	if err := up.everything(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.pass()
	r.expect(map[string]string{"file": "second"})
}

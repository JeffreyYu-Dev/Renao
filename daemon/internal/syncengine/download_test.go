package syncengine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"golang.org/x/sys/unix"

	"daemon/internal/chunks"
)

// getting is a computer that downloads when a test wants it to, and another one that uploads to
// the same server.
type getting struct {
	*placing
	server *memoryServer
	down   *downloader
	other  *sending
}

func newGetting(t *testing.T, folder Folder, p *placing) *getting {
	t.Helper()
	server := newMemoryServer(t)
	db := newDatabase(t)
	other := newFolder(t, db)
	g := &getting{placing: p, server: server, other: newSending(t, db, other, server)}
	g.down = newDownloader(p.engine, server, uuid.MustParse(testLibrary), testKeys(t), newLane(make(chan struct{}, 4)))
	return g
}

func newGettingHere(t *testing.T) *getting {
	t.Helper()
	db := newDatabase(t)
	folder := newFolder(t, db)
	return newGetting(t, folder, newPlacing(t, db, folder))
}

// again is the daemon after it was stopped.
func (g *getting) again() {
	g.placing = g.placing.restart()
	g.down = newDownloader(g.placing.engine, g.server, uuid.MustParse(testLibrary), testKeys(g.t), newLane(make(chan struct{}, 4)))
}

// upload writes files on the other computer and uploads them.
func (g *getting) upload(files map[string][]byte) {
	g.t.Helper()
	for name, content := range files {
		writeBytes(g.t, g.other.folder, name, content)
	}
	g.other.finish(g.t)
}

// wanted hears what's new, and returns what has to be downloaded.
func (g *getting) wanted() (files []wanted) {
	g.t.Helper()
	if _, err := g.hear(g.t.Context(), g.server, testLibrary); err != nil {
		g.t.Fatal(err)
	}
	for _, in := range arrivals(g.t, g.index) {
		mine, err := g.index.first(g.t.Context(), g.db, isOnServer, in.FileID)
		if err != nil {
			g.t.Fatal(err)
		}
		if do, _, why := decide(in, mine, nil); do != toDownload {
			g.t.Fatalf("%s: it's %v, %s", in.Path, do, why)
		}
		if in.Waiting == "" {
			files = append(files, wanted{in, mine})
		}
	}
	return files
}

// all downloads everything and puts it in place.
func (g *getting) all() {
	g.t.Helper()
	files, err := g.down.get(g.t.Context(), g.wanted())
	if err != nil {
		g.t.Fatal(err)
	}
	if err := g.put(g.t.Context(), files); err != nil {
		g.t.Fatal(err)
	}
	g.see()
}

func (g *getting) expectSame() {
	g.t.Helper()
	got, want := disk(g.t, g.folder.Path), disk(g.t, g.other.folder.Path)
	if !maps.Equal(got, want) {
		g.t.Errorf("this one has %v, the other has %v", sizesOf(got), sizesOf(want))
	}
	expectChanges(g.t, g.index)
	g.expectClean()
}

func sizesOf(files map[string]string) map[string]int {
	sizes := map[string]int{}
	for name, content := range files {
		sizes[name] = len(content)
	}
	return sizes
}

// fetches returns how many chunks were fetched, and how often at most.
func (s *memoryServer) fetches() (total, most int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.fetched {
		total += n
		most = max(most, n)
	}
	return total, most
}

func TestGet(t *testing.T) {
	t.Parallel()
	g := newGettingHere(t)
	g.upload(map[string][]byte{"empty": nil, "small": []byte("small"), "twin": []byte("small"), "large": randomBytes(1, 20<<20),
		"repeats": bytes.Repeat(randomBytes(2, 1<<20), 10)})
	g.all()
	g.expectSame()
	for _, name := range []string{"small", "large"} {
		here, err := os.Stat(filepath.Join(g.folder.Path, name))
		there, more := os.Stat(filepath.Join(g.other.folder.Path, name))
		if err := errors.Join(err, more); err != nil {
			t.Fatal(err)
		}
		if !here.ModTime().Equal(there.ModTime()) {
			t.Errorf("%s was changed at %v, want %v", name, here.ModTime(), there.ModTime())
		}
		if here.Mode().Perm() != 0o644 {
			t.Errorf("%s is %v, want what new files are", name, here.Mode())
		}
	}
	total, most := g.server.fetches()
	if most != 1 {
		t.Errorf("a chunk was fetched %d times", most)
	}
	if left := g.server.bytesOut; left > 23<<20 {
		t.Errorf("%d bytes were fetched for %d chunks", left, total)
	}

	// Only whether it can be run. Its permissions stay as they are but for that.
	small := filepath.Join(g.folder.Path, "small")
	if err := errors.Join(os.Chmod(filepath.Join(g.other.folder.Path, "small"), 0o700), os.Chmod(small, 0o640),
		unix.Setxattr(small, "user.tag", []byte("red"), 0)); err != nil {
		t.Fatal(err)
	}
	g.other.finish(t)
	g.all()
	g.expectSame()
	if again, _ := g.server.fetches(); again != total {
		t.Errorf("%d chunks were fetched for that", again-total)
	}
	if info, err := os.Stat(small); err != nil || info.Mode().Perm() != 0o750 {
		t.Errorf("small is %v, %v", info.Mode(), err)
	}
	tag := make([]byte, 10)
	if n, err := unix.Getxattr(small, "user.tag", tag); err != nil || string(tag[:n]) != "red" {
		t.Errorf("its tag is %q, %v", tag[:max(n, 0)], err)
	}
}

// Wherever it stops, nothing that's here is fetched again.
func TestResume(t *testing.T) {
	const atOnce = 4
	large := randomBytes(3, 20<<20)
	for _, after := range []int{0, 1, 2, 5, 9, 12} {
		t.Run(fmt.Sprint(after), func(t *testing.T) {
			t.Parallel()
			g := newGettingHere(t)
			g.upload(map[string][]byte{"large": large})
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var mu sync.Mutex
			arrived := 0
			g.step = func(name string) {
				mu.Lock()
				defer mu.Unlock()
				if name == "arrived" {
					if arrived++; arrived > after {
						stop()
					}
				}
			}
			if files, err := g.down.get(ctx, g.wanted()); !errors.Is(err, context.Canceled) || len(files) > 0 {
				t.Fatalf("got %v, %v", files, err)
			}
			before, _ := g.server.fetches()
			if after == 5 { // a damaged disk, or a power failure
				damage(t, filepath.Join(g.folder.Path, hidden, unfinished, g.wanted()[0].in.VersionID))
			}
			g.again()
			if got := disk(t, g.folder.Path); len(got) > 0 {
				t.Errorf("half a file is there")
			}
			g.all()
			g.expectSame()
			total, _ := g.server.fetches()
			g.server.mu.Lock()
			chunks := len(g.server.fetched)
			g.server.mu.Unlock()
			if again := total - chunks; again > atOnce+1 {
				t.Errorf("%d of %d chunks were fetched again, after %d", again, chunks, before)
			}
			if after == 0 && total == before {
				t.Error("nothing was left to fetch")
			}
		})
	}
}

// damage changes a byte near the start of a file.
func damage(t *testing.T, name string) {
	t.Helper()
	file, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	b := make([]byte, 1)
	if _, err := file.ReadAt(b, 1000); err != nil {
		t.Fatal(err)
	}
	b[0]++
	if _, err := file.WriteAt(b, 1000); err != nil {
		t.Fatal(err)
	}
}

func TestCopies(t *testing.T) {
	t.Parallel()
	g := newGettingHere(t)
	content := randomBytes(4, 20<<20)
	g.upload(map[string][]byte{"large": content, "small": []byte("one")})
	g.all()
	before := g.server.bytesOut
	content = slices.Concat(content[:10<<20], []byte("a small change"), content[10<<20:])
	g.upload(map[string][]byte{"large": content})
	g.all()
	g.expectSame()
	if got := g.server.bytesOut - before; got == 0 || got > 5<<20 {
		t.Errorf("a small change fetched %d bytes", got)
	}

	// If the old file changes meanwhile, none of it ends up in the new one.
	content = slices.Concat(content[:5<<20], []byte("another change"), content[5<<20:])
	g.upload(map[string][]byte{"large": content})
	g.step = func(name string) {
		if name == "split" {
			g.step = func(string) {}
			writeBytes(t, g.folder, "large", bytes.Repeat([]byte("changed meanwhile"), 1<<20))
		}
	}
	files, err := g.down.get(t.Context(), g.wanted())
	if err != nil || len(files) != 1 {
		t.Fatalf("got %v, %v", files, err)
	}
	if got := g.read(hidden + "/" + unfinished + "/" + files[0].in.VersionID); got != string(content) {
		t.Error("the new file isn't what was uploaded")
	}
}

// Of a large file, only the changed part comes over the network.
func TestCopiesOfALargeFile(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("it takes too long")
	}
	g := newGettingHere(t)
	name := filepath.Join(g.folder.Path, "large")
	writeBytes(t, g.folder, "large", randomBytes(1, 256<<20))
	g.agree()
	mine := rowAt(t, g.index, "large")
	split := func(path string) chunks.Contents {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		splitter, err := chunks.NewSplitter()
		if err != nil {
			t.Fatal(err)
		}
		contents, err := splitter.Split(file, testKeys(t))
		if err != nil {
			t.Fatal(err)
		}
		return contents
	}
	old := map[chunks.Name]bool{}
	for _, chunk := range split(name).Chunks {
		old[chunk.Name] = true
	}
	next := filepath.Join(t.TempDir(), "next")
	in, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(next)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if _, err := out.WriteAt([]byte("x"), 128<<20); err != nil {
		t.Fatal(err)
	}
	in.Close()
	contents := split(next)
	// Asking for any other chunk fails, because the bucket only has what's new.
	sealer, err := chunks.NewSealer()
	if err != nil {
		t.Fatal(err)
	}
	var offset int64
	for _, chunk := range contents.Chunks {
		if !old[chunk.Name] {
			data := make([]byte, chunk.Size)
			if _, err := out.ReadAt(data, offset); err != nil {
				t.Fatal(err)
			}
			g.server.bucket[chunk.Name] = sealer.Seal(testKeys(t), uuid.MustParse(testLibrary), chunk.Name, data)
		}
		offset += int64(chunk.Size)
	}
	out.Close()
	remote := g.news(mine.ServerFile, "large", nil, func(r *Remote) { r.VersionID, r.Size, r.ContentID = "next", contents.Size, contents.ID })
	g.server.files[mine.ServerFile] = &memoryFile{path: "large", history: []memoryVersion{{id: "next", chunks: contents.Chunks}}}
	files, err := g.down.get(t.Context(), []wanted{{remote, &mine}})
	if err != nil || len(files) != 1 {
		t.Fatalf("got %v, %v", files, err)
	}
	if err := g.put(t.Context(), files); err != nil {
		t.Fatal(err)
	}
	if got := split(name); got.ID != contents.ID {
		t.Error("the file isn't what it should be")
	}
	if g.server.bytesOut == 0 || g.server.bytesOut > 5<<20 {
		t.Errorf("one byte fetched %d bytes", g.server.bytesOut)
	}
}

// One file that can't be had doesn't hold up the others.
func TestDamagedChunk(t *testing.T) {
	keys := testKeys(t)
	for what, spoil := range map[string]func(s *memoryServer, name chunks.Name){
		"damaged":     func(s *memoryServer, name chunks.Name) { s.damaged[name] = true },
		"gone":        func(s *memoryServer, name chunks.Name) { delete(s.bucket, name) },
		"far too big": func(s *memoryServer, name chunks.Name) { s.bucket[name] = make([]byte, 3<<20) },
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			g := newGettingHere(t)
			g.upload(map[string][]byte{"a": []byte("a1"), "b": []byte("b1"), "c": []byte("c1")})
			g.all()
			g.upload(map[string][]byte{"a": []byte("a2"), "b": []byte("b2"), "c": []byte("c2")})
			spoiled := keys.Name([]byte("b2"))
			spoil(g.server, spoiled)
			g.all()
			if got := disk(t, g.folder.Path); !maps.Equal(got, map[string]string{"a": "a2", "b": "b1", "c": "c2"}) {
				t.Errorf("the folder has %q", got)
			}
			left := arrivals(t, g.index)
			if len(left) != 1 || left[0].Path != "b" || left[0].Waiting != Failing || left[0].RetryAt < time.Now().Add(50*time.Minute).Unix() {
				t.Errorf("still to do: %+v", left)
			}
			if n := g.server.fetched[spoiled]; what == "damaged" && n != maxTries {
				t.Errorf("it was tried %d times, want %d", n, maxTries)
			}
			if n := g.server.fetched[keys.Name([]byte("a2"))]; n != 1 {
				t.Errorf("a good one was fetched %d times", n)
			}
		})
	}
}

// What the server says about a file has to fit together.
func TestVersionsDontFit(t *testing.T) {
	for what, change := range map[string]func(v *memoryVersion){
		"a chunk is missing":  func(v *memoryVersion) { v.chunks = v.chunks[1:] },
		"in another order":    func(v *memoryVersion) { v.chunks[0], v.chunks[1] = v.chunks[1], v.chunks[0] },
		"chunks of another":   func(v *memoryVersion) { v.chunks[0] = v.chunks[1] },
		"the size is another": func(v *memoryVersion) { v.chunks[0].Size++; v.chunks[1].Size-- },
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			g := newGettingHere(t)
			g.upload(map[string][]byte{"a": randomBytes(5, 5<<20), "b": []byte("fine")})
			_, file := g.server.mustHave(t, "a")
			newest := &file.history[len(file.history)-1]
			newest.chunks = slices.Clone(newest.chunks)
			change(newest)
			g.all()
			if got := disk(t, g.folder.Path); !maps.Equal(got, map[string]string{"b": "fine"}) {
				t.Errorf("the folder has %v", sizesOf(got))
			}
			if left := arrivals(t, g.index); len(left) != 1 || left[0].Waiting != Failing {
				t.Errorf("still to do: %+v", left)
			}
		})
	}
}

func TestNoRoom(t *testing.T) {
	g := newGettingHere(t)
	// One of the large ones would fit, but not both.
	g.upload(map[string][]byte{"a": randomBytes(6, 3<<19), "b": []byte("fits"), "c": randomBytes(7, 3<<19)})
	g.freeSpace = func(*os.File) (int64, error) { return keepFree + 2<<20, nil }
	g.all()
	if got := disk(t, g.folder.Path); len(got) != 2 || got["b"] != "fits" {
		t.Errorf("the folder has %v", sizesOf(got))
	}
	left := arrivals(t, g.index)
	if len(left) != 1 || left[0].Waiting != NoRoom || left[0].RetryAt < time.Now().Add(50*time.Minute).Unix() {
		t.Errorf("still to do: %+v", left)
	}
	if n := g.server.bytesOut; n > 2<<20 {
		t.Errorf("%d bytes were fetched", n)
	}
}

// What's copied from the old file needs room as well, so nothing is written before that's clear.
func TestNoRoomForCopies(t *testing.T) {
	t.Parallel()
	g := newGettingHere(t)
	content := randomBytes(4, 20<<20)
	g.upload(map[string][]byte{"large": content})
	g.all()
	g.upload(map[string][]byte{"large": content[1<<10:]})
	g.freeSpace = func(dir *os.File) (int64, error) {
		names, err := os.ReadDir(dir.Name())
		if err != nil {
			t.Error(err)
		}
		for _, name := range names {
			if info, err := name.Info(); err != nil || system(info).Blocks > 0 {
				t.Errorf("%s was written before it asked, %v", name.Name(), err)
			}
		}
		return keepFree + 10<<20, nil // enough for what's fetched
	}
	files, err := g.down.get(t.Context(), g.wanted())
	if err != nil || len(files) > 0 {
		t.Errorf("got %d files, %v", len(files), err)
	}
	if left := arrivals(t, g.index); len(left) != 1 || left[0].Waiting != NoRoom {
		t.Errorf("still to do: %+v", left)
	}
}

// What has arrived of an unfinished file has its room already.
func TestRoomForTheRest(t *testing.T) {
	t.Parallel()
	g := newGettingHere(t)
	g.upload(map[string][]byte{"large": randomBytes(4, 20<<20)})
	g.server.before = func(call string) error {
		if call == "downloads" && g.server.bytesOut > 0 {
			return errOffline
		}
		return nil
	}
	if _, err := g.down.get(t.Context(), g.wanted()); !errors.Is(err, errOffline) {
		t.Fatal(err)
	}
	g.server.before = func(string) error { return nil }
	g.freeSpace = func(*os.File) (int64, error) { return keepFree + 15<<20, nil }
	g.all()
	g.expectSame()
}

// Folders take turns, so one begins while another one's file still needs room.
func TestRoomForOthers(t *testing.T) {
	t.Parallel()
	a, b := newGettingHere(t), newGettingHere(t)
	lanes := newLanes(Limits{AtOnce: 4})
	a.down.lane, b.down.lane = lanes[1], lanes[0]
	free := func(*os.File) (int64, error) { return keepFree + 3<<20, nil }
	a.freeSpace, b.freeSpace = free, free
	a.upload(map[string][]byte{"a": randomBytes(1, 2<<20)})
	b.upload(map[string][]byte{"b": randomBytes(2, 2<<20)})
	begun := false
	a.step = func(at string) {
		switch at {
		case "begun":
			begun = true
			b.all()
			if left := arrivals(t, b.index); len(left) != 1 || left[0].Waiting != NoRoom {
				t.Fatalf("still to do: %+v", left)
			}
		case "complete": // it has all it needs, and free says what's left
			if _, err := b.db.Exec(`UPDATE incoming SET waiting = ''`); err != nil {
				t.Fatal(err)
			}
			b.all()
			b.expectSame()
		}
	}
	a.all()
	a.expectSame()
	if !begun {
		t.Fatal("it never began")
	}
}

// A file that can't be written to is finished, but the daemon stops before it's in its place.
func TestReadOnlyFile(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write everywhere")
	}
	g := newGettingHere(t)
	g.upload(map[string][]byte{"a": []byte("one")})
	g.all()
	if err := os.Chmod(filepath.Join(g.folder.Path, "a"), 0o444); err != nil {
		t.Fatal(err)
	}
	g.see()
	g.upload(map[string][]byte{"a": []byte("two")})
	if files, err := g.down.get(t.Context(), g.wanted()); err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	g.again()
	g.see()
	before := g.server.bytesOut
	g.all()
	g.expectSame()
	if got := g.server.bytesOut - before; got > 0 {
		t.Errorf("%d bytes were fetched again", got)
	}
	if info, err := os.Stat(filepath.Join(g.folder.Path, "a")); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("it's %v, %v", info.Mode(), err)
	}
}

func TestLinkEnds(t *testing.T) {
	g := newGettingHere(t)
	g.upload(map[string][]byte{"large": randomBytes(7, 5<<20), "small": []byte("small")})
	var mu sync.Mutex
	calls := map[string]int{}
	ended := false
	g.server.before = func(call string) error {
		mu.Lock()
		defer mu.Unlock()
		calls[call]++
		if call == "fetch" && !ended && calls[call] > 1 { // all but the first one
			return ErrLinkEnded
		}
		if call == "downloads" && calls[call] > 1 {
			ended = true
		}
		return nil
	}
	g.all()
	g.expectSame()
	if calls["downloads"] != 2 {
		t.Errorf("it asked for links %d times", calls["downloads"])
	}
}

func TestLinksAlwaysEnd(t *testing.T) {
	g := newGettingHere(t)
	g.upload(map[string][]byte{"a": []byte("a")})
	g.server.before = func(call string) error {
		if call == "fetch" {
			return ErrLinkEnded
		}
		return nil
	}
	g.all()
	if left := arrivals(t, g.index); len(left) != 1 || left[0].Waiting != Failing {
		t.Errorf("still to do: %+v", left)
	}
}

// Without the network nothing waits for an hour, and what's here stays.
func TestNetworkBreaks(t *testing.T) {
	for _, call := range []string{"versions", "downloads", "fetch"} {
		t.Run(call, func(t *testing.T) {
			g := newGettingHere(t)
			g.upload(map[string][]byte{"a": []byte("a"), "b": []byte("b")})
			broken := errors.New("no network")
			g.server.before = func(name string) error {
				if name == call {
					return broken
				}
				return nil
			}
			files, err := g.down.get(t.Context(), g.wanted())
			if !errors.Is(err, broken) || len(files) > 0 {
				t.Errorf("got %v, %v", files, err)
			}
			for _, in := range arrivals(t, g.index) {
				if in.Waiting != "" {
					t.Errorf("%s waits as %q", in.Path, in.Waiting)
				}
			}
			g.server.before = func(string) error { return nil }
			g.all()
			g.expectSame()
		})
	}
}

// A file that changes often still arrives: what was begun is finished, and the next one is
// made from it.
func TestNewerMeanwhile(t *testing.T) {
	t.Parallel()
	g := newGettingHere(t)
	one, two := randomBytes(8, 10<<20), []byte(nil)
	two = slices.Concat(one[:9<<20], []byte("newer"), one[9<<20:])
	g.upload(map[string][]byte{"a": one})
	first := g.wanted()
	arrived := false
	g.step = func(name string) {
		if name == "linked" && !arrived {
			arrived = true
			g.upload(map[string][]byte{"a": two})
			if _, err := g.hear(t.Context(), g.server, testLibrary); err != nil {
				t.Error(err)
			}
		}
	}
	files, err := g.down.get(t.Context(), first)
	if err != nil || len(files) != 1 {
		t.Fatalf("got %v, %v", files, err)
	}
	if err := g.put(t.Context(), files); err != nil {
		t.Fatal(err)
	}
	if got := g.read("a"); got != string(one) {
		t.Error("it isn't the first version")
	}
	before := g.server.bytesOut
	g.all()
	g.expectSame()
	if got := g.server.bytesOut - before; got > 5<<20 {
		t.Errorf("the next one fetched %d bytes", got)
	}
}

// If the news changed meanwhile, a file that failed doesn't let the newer one wait.
func TestNewerThanWhatFailed(t *testing.T) {
	g := newGettingHere(t)
	g.upload(map[string][]byte{"a": []byte("one")})
	first := g.wanted()
	g.server.damaged[testKeys(t).Name([]byte("one"))] = true
	g.upload(map[string][]byte{"a": []byte("two")})
	if _, err := g.hear(t.Context(), g.server, testLibrary); err != nil {
		t.Fatal(err)
	}
	if files, err := g.down.get(t.Context(), first); err != nil || len(files) > 0 {
		t.Fatalf("got %v, %v", files, err)
	}
	g.all()
	g.expectSame()
}

func TestGetWhileAway(t *testing.T) {
	g := newGettingHere(t)
	g.upload(map[string][]byte{"a": []byte("a")})
	files := g.wanted()
	if err := os.WriteFile(markerFile(g.folder.Path), []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := g.down.get(t.Context(), files); !errors.Is(err, errAway) || len(got) > 0 {
		t.Errorf("got %v, %v", got, err)
	}
	if left := arrivals(t, g.index); left[0].Waiting != "" {
		t.Errorf("it waits as %q", left[0].Waiting)
	}
	if got := everything(t, g.folder.Path); strings.Contains(fmt.Sprint(got), "a ") {
		t.Errorf("the folder has %q", got)
	}
}

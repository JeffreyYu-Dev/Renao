package syncengine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func (c *computer) full(name string) string { return filepath.Join(c.folder.Path, name) }

// listed returns what's in a folder, in order, such as "a/ 2 files" or "x synced".
func (c *computer) listed(dir string) (list []string, err error) {
	states := map[FileState]string{Synced: "synced", ToUpload: "to upload", ToDownload: "to download", Waits: "waits", TwoEdits: "two edits"}
	err = c.group.List(c.t.Context(), c.full(dir), func(entries []Entry) error {
		for _, e := range entries {
			text := e.Name + " " + states[e.State]
			if e.Dir {
				text = fmt.Sprintf("%s/ %d files, %d bytes, %d up, %d down, %d wait", e.Name, e.In.Files, e.In.Size, e.In.ToUpload, e.In.ToDownload, e.In.Waiting)
			} else if e.Waiting != "" {
				text += " " + string(e.Waiting)
			}
			if !e.Here {
				text += ", not here"
			}
			list = append(list, text)
		}
		return nil
	})
	slices.Sort(list)
	return list, err
}

func (c *computer) expectListed(dir string, want ...string) {
	c.t.Helper()
	var got []string
	var err error
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got, err = c.listed(dir); err == nil && slices.Equal(got, want) {
			return
		}
	}
	c.t.Fatalf("%q has %q, %v, and not %q", dir, got, err, want)
}

// did returns what became of each path, such as "x → d/x" or "x: 5".
func (c *computer) did(results []Result, err error) (list []string) {
	c.t.Helper()
	if err != nil {
		c.t.Fatal(err)
	}
	short := func(p string) string { return strings.TrimPrefix(p, c.folder.Path+"/") }
	for _, r := range results {
		switch {
		case r.Problem != NoProblem:
			list = append(list, fmt.Sprintf("%s: %d", short(r.Path), r.Problem))
		default:
			list = append(list, short(r.Path)+" → "+short(r.Now))
		}
	}
	return list
}

// holdDownloads lets no computer download anything until it's called again with false. They still hear of it.
func (s *memoryServer) holdDownloads(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = func(call string) error {
		if on && call == "downloads" {
			return errors.New("no network")
		}
		return nil
	}
}

func expectEqual(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestListFolder(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"x": "x", "é/deep/one": "1", "é/two": "22", "éa/three": "333"})
	a.expectListed("", "x synced", "é/ 2 files, 3 bytes, 0 up, 0 down, 0 wait", "éa/ 1 files, 3 bytes, 0 up, 0 down, 0 wait")
	a.expectListed("é", "deep/ 1 files, 1 bytes, 0 up, 0 down, 0 wait", "two synced")
	total, err := a.group.Totals(t.Context(), a.folder.Path)
	if err != nil || total.Files != 4 || total.Size != 7 || total.ModifiedNS == 0 || total.ToUpload+total.ToDownload+total.Waiting != 0 {
		t.Errorf("got %+v, %v", total, err)
	}

	// What's still to come is listed too, also in folders that aren't here.
	server.holdDownloads(true)
	b.write("x", "newer")
	b.write("coming/y", "y")
	a.expectListed("", "coming/ 0 files, 0 bytes, 0 up, 1 down, 0 wait, not here", "x to download",
		"é/ 2 files, 3 bytes, 0 up, 0 down, 0 wait", "éa/ 1 files, 3 bytes, 0 up, 0 down, 0 wait")
	a.expectListed("coming", "y to download, not here")

	// An empty folder is there, although it doesn't sync. So is what was written just now.
	a.pause(true)
	a.makeRoom("empty/x")
	a.write("é/new", "new")
	a.expectListed("empty")
	a.expectListed("é", "deep/ 1 files, 1 bytes, 0 up, 0 down, 0 wait", "new to upload", "two synced")
	a.expectListed("", "coming/ 0 files, 0 bytes, 0 up, 1 down, 0 wait, not here", "empty/ 0 files, 0 bytes, 0 up, 0 down, 0 wait",
		"x to download", "é/ 3 files, 6 bytes, 1 up, 0 down, 0 wait", "éa/ 1 files, 3 bytes, 0 up, 0 down, 0 wait")

	for _, dir := range []string{"nothing", "x", ".renao"} {
		if _, err := a.listed(dir); err != ErrNoDir {
			t.Errorf("%s: got %v", dir, err)
		}
	}
	if err := a.group.List(t.Context(), "/elsewhere", nil); err != ErrNoFolder {
		t.Errorf("got %v", err)
	}
	rename(t, filepath.Dir(a.folder.Path), "folder", "away")
	if _, err := a.listed(""); err != ErrAway {
		t.Errorf("got %v", err)
	}
	if _, err := a.group.MakeFolder(t.Context(), a.folder.Path, "x"); err != ErrAway {
		t.Errorf("got %v", err)
	}
}

// Both computers show that somebody has to choose.
func TestListTwoEdits(t *testing.T) {
	t.Parallel()
	_, a, b := twoComputers(t, map[string]string{"d/x": "x"})
	a.pause(true)
	a.write("d/x", "mine")
	b.write("d/x", "theirs")
	eventually(t, "the other edit is on the server", func() bool {
		got, _ := b.listed("d")
		return slices.Equal(got, []string{"x synced"}) && len(b.finished(time.Time{})) > 1
	})
	a.pause(false)
	a.expectListed("d", "x two edits")
	b.expectListed("d", "x two edits")
	a.expectListed("", "d/ 1 files, 4 bytes, 0 up, 0 down, 1 wait")
}

func TestMakeFolder(t *testing.T) {
	t.Parallel()
	_, a, _ := twoComputers(t, map[string]string{"d/x": "x"})
	for _, want := range []string{"d/Plans v1.2", "d/Plans v1.2 2", "d/Plans v1.2 3"} {
		if got, err := a.group.MakeFolder(t.Context(), a.full("d"), "Plans v1.2"); err != nil || got != a.full(want) {
			t.Errorf("got %q, %v", got, err)
		}
	}
	for _, name := range []string{"", ".", "..", "a/b", ".renao", ".RENAO", strings.Repeat("x", 256)} {
		if _, err := a.group.MakeFolder(t.Context(), a.full("d"), name); err != ErrBadName {
			t.Errorf("%.10q: got %v", name, err)
		}
	}
	for dir, want := range map[string]error{"nothing": ErrNoDir, "d/../../x": ErrNoFolder} {
		if _, err := a.group.MakeFolder(t.Context(), a.folder.Path+"/"+dir, "y"); err != want {
			t.Errorf("%s: got %v", dir, err)
		}
	}
	if _, err := a.group.MakeFolder(t.Context(), a.full("d/x"), "y"); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("in a file: got %v", err)
	}
}

func TestMoveInto(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"x.txt": "x", "d/X.txt": "other", "f/in/y": "y", "stay": "stay"})
	to := a.full("d")
	got := a.did(a.group.Move(t.Context(), []string{a.full("x.txt"), a.full("f"), a.full("nothing"), a.full("d"), "/elsewhere", a.folder.Path, a.full("d/X.txt")}, to))
	expectEqual(t, got, "x.txt → d/x 2.txt", "f → d/f", "nothing: 1", "d: 3", "/elsewhere: 1", a.folder.Path+": 2", "d/X.txt → d/X.txt")
	expectAgreed(t, server, map[string]string{"d/x 2.txt": "x", "d/X.txt": "other", "d/f/in/y": "y", "stay": "stay"}, a, b)
	// It's still the same file, with its history.
	if h, err := b.history("d/x 2.txt"); err != nil || len(h) != 1 {
		t.Errorf("history %q, %v", h, err)
	}

	// Back before anything was sent, so the server has its name for it still.
	a.pause(true)
	expectEqual(t, a.did(a.group.Move(t.Context(), []string{a.full("stay")}, to)), "stay → d/stay")
	expectEqual(t, a.did(a.group.Move(t.Context(), []string{a.full("d/stay")}, a.folder.Path)), "d/stay → stay")
	expectEqual(t, a.did(a.group.Move(t.Context(), []string{a.full("d/f")}, a.full("d/f/in"))), "d/f: 3")
	a.pause(false)
	expectAgreed(t, server, map[string]string{"d/x 2.txt": "x", "d/X.txt": "other", "d/f/in/y": "y", "stay": "stay"}, a, b)
	if _, err := a.group.Move(t.Context(), nil, a.full("nothing")); err != ErrNoDir {
		t.Errorf("got %v", err)
	}
}

// A name that's on its way from the server is taken too.
func TestMoveToNameThatComes(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"d/x": "x", "e/y": "y"})
	server.holdDownloads(true)
	b.write("d/y", "theirs")
	a.expectListed("d", "x synced", "y to download, not here")
	expectEqual(t, a.did(a.group.Move(t.Context(), []string{a.full("e/y")}, a.full("d"))), "e/y → d/y 2")
	server.holdDownloads(false)
	expectAgreed(t, server, map[string]string{"d/x": "x", "d/y": "theirs", "d/y 2": "y"}, a, b)
}

func TestCopy(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"Plan.txt": "plan", "d/in/y": "y"})
	a.write("d/.DS_Store", "finder")
	if err := os.Symlink("in", a.full("d/link")); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(a.full("Plan.txt"), old, old); err != nil {
		t.Fatal(err)
	}
	got := a.did(a.group.Copy(t.Context(), []string{a.full("Plan.txt"), a.full("d"), a.full("nothing")}, a.folder.Path))
	expectEqual(t, got, "Plan.txt → Plan 2.txt", "d → d 2", "nothing: 1")
	expectEqual(t, a.did(a.group.Copy(t.Context(), []string{a.full("d")}, a.full("d/in"))), "d: 3")
	if info, err := os.Stat(a.full("Plan 2.txt")); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("the copy is from %v, %v", info.ModTime(), err)
	}
	names, err := os.ReadDir(a.full("d 2"))
	if err != nil || len(names) != 1 || names[0].Name() != "in" {
		t.Errorf("the copy has %v, %v", names, err)
	}
	if left, err := os.ReadDir(a.full(".renao/incoming")); err != nil || len(left) > 0 {
		t.Errorf("left: %v, %v", left, err)
	}
	if err := errors.Join(os.Remove(a.full("d/link")), os.Remove(a.full("d/.DS_Store"))); err != nil {
		t.Fatal(err)
	}
	expectAgreed(t, server, map[string]string{"Plan.txt": "plan", "Plan 2.txt": "plan", "d/in/y": "y", "d 2/in/y": "y"}, a, b)
}

// Without clones the contents are copied, and something can come in between.
func TestCopyContents(t *testing.T) {
	t.Parallel()

	db := newDatabase(t)
	folder := newFolder(t, db)
	g, err := openGround(folder)
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()

	writeBytes(t, folder, "x", []byte("contents"))
	info, err := g.top.find("x")
	if err != nil {
		t.Fatal(err)
	}
	room := int64(1 << 40)
	c := copier{ctx: t.Context(), freeSpace: func(*os.File) (int64, error) { return room, nil }}
	if err := c.contents(g.top, "x", statOf(info), g.incoming, "y"); err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(filepath.Join(folder.Path, hidden, unfinished, "y"))
	made, _ := g.incoming.find("y")
	if err != nil || string(copied) != "contents" || !made.ModTime().Equal(info.ModTime()) || made.Mode() != info.Mode() {
		t.Errorf("got %q, %v, %v", copied, made, err)
	}
	room = keepFree
	if err := c.contents(g.top, "x", statOf(info), g.incoming, "z"); err != ErrNoSpace {
		t.Errorf("got %v", err)
	}
	room = 1 << 40
	writeBytes(t, folder, "x", []byte("something else"))
	if err := c.contents(g.top, "x", statOf(info), g.incoming, "z"); err != errChanged {
		t.Errorf("got %v", err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	c.ctx = ctx
	if err := c.copy(g.top, "x", g.incoming, "z"); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()
	files := map[string]string{"x": "x", "y": "y", "d/a": "a", "d/in/b": "b", "e/c": "c"}
	server, a, b := twoComputers(t, files)
	a.write("d/.DS_Store", "finder")
	a.pause(true)
	a.write("e/new", "nobody else has it")
	a.write("y", "edited")
	before := a.disk()
	got, err := a.group.Delete(t.Context(), []string{a.full("e"), a.full("y"), a.full("nothing"), a.folder.Path}, false)
	expectEqual(t, a.did(got, err), "e: 5", "y: 5", "nothing: 1", a.folder.Path+": 2")
	if got[0].NotSent != 1 || got[1].NotSent != 1 {
		t.Errorf("got %+v", got)
	}
	if now := a.disk(); !maps.Equal(now, before) {
		t.Errorf("something is gone: %v", now)
	}
	expectEqual(t, a.did(a.group.Delete(t.Context(), []string{a.full("x"), a.full("d")}, false)), "x → ", "d → ")
	expectEqual(t, a.did(a.group.Delete(t.Context(), []string{a.full("e")}, true)), "e → ")
	if _, err := os.Lstat(a.full("d")); err == nil {
		t.Error("the folder is still there")
	}
	a.pause(false)
	expectAgreed(t, server, map[string]string{"y": "edited"}, a, b)

	// What the server had can be brought back.
	a.mustRestore("d/in/b", 0, 1)
	expectAgreed(t, server, map[string]string{"y": "edited", "d/in/b": "b"}, a, b)
}

// A file that's in the middle of an upload isn't there yet, so it can't be brought back.
func TestDeleteLinks(t *testing.T) {
	t.Parallel()
	_, a, _ := twoComputers(t, map[string]string{"d/x": "x"})
	if err := os.Symlink("x", a.full("d/link")); err != nil {
		t.Fatal(err)
	}
	got, err := a.group.Delete(t.Context(), []string{a.full("d/link"), a.full("d")}, false)
	expectEqual(t, a.did(got, err), "d/link: 2", "d: 5")
	if got[1].NotSent != 1 {
		t.Errorf("got %+v", got)
	}
}

func TestCleanCopies(t *testing.T) {
	t.Parallel()
	c := newComputer(t, newMemoryServer(t))
	c.makeRoom(".renao/incoming/copy.old/in/x")
	c.write(".renao/incoming/copy.old/in/x", "x")
	c.write("x", "x")
	c.start()
	eventually(t, "what a crash left is gone", func() bool {
		_, err := os.Lstat(c.full(".renao/incoming/copy.old"))
		return errors.Is(err, os.ErrNotExist)
	})
}

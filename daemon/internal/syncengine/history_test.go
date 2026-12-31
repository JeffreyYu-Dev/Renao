package syncengine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/text/unicode/norm"
)

func (c *computer) restore(name string, number int) (int, error) {
	c.t.Helper()
	return c.group.Restore(c.t.Context(), filepath.Join(c.folder.Path, name), number)
}

func (c *computer) mustRestore(name string, number, want int) {
	c.t.Helper()
	if got, err := c.restore(name, number); err != nil || got != want {
		c.t.Fatalf("%s: got version %d, %v, want %d", name, got, err, want)
	}
}

// history returns the versions of a file, such as "2 A newest".
func (c *computer) history(name string) (list []string, err error) {
	c.t.Helper()
	err = c.group.History(c.t.Context(), filepath.Join(c.folder.Path, name), func(versions []FileVersion) error {
		for _, v := range versions {
			text := fmt.Sprint(v.Number, " ", v.Device)
			if v.Newest {
				text += " newest"
			}
			if v.Branch != "" {
				text += " beside"
			}
			list = append(list, text)
		}
		return nil
	})
	return list, err
}

// deletedFiles returns what can be brought back.
func (c *computer) deletedFiles() (paths []string) {
	c.t.Helper()
	if err := c.group.DeletedFiles(c.t.Context(), func(folder string, files []DeletedFile) error {
		if folder != c.folder.Path || len(files) == 0 {
			c.t.Errorf("got %d of %s", len(files), folder)
		}
		for _, f := range files {
			paths = append(paths, f.Path)
		}
		return nil
	}); err != nil {
		c.t.Fatal(err)
	}
	return paths
}

func TestRestore(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"d/report": "one", "other": "same"})
	a.write("d/report", "two")
	expectAgreed(t, server, map[string]string{"d/report": "two", "other": "same"}, a, b)
	sent, _ := server.sends()

	b.mustRestore("d/report", 1, 3)
	expectAgreed(t, server, map[string]string{"d/report": "one", "other": "same"}, a, b)
	a.mustRestore("d/report", 2, 4) // that undoes it
	expectAgreed(t, server, map[string]string{"d/report": "two", "other": "same"}, a, b)
	if got, err := b.history("d/report"); err != nil || !slices.Equal(got, []string{"4 A newest", "3 B", "2 A", "1 A"}) {
		t.Errorf("got %q, %v", got, err)
	}

	a.remove("d/report")
	expectAgreed(t, server, map[string]string{"other": "same"}, a, b)
	if got := b.deletedFiles(); !slices.Equal(got, []string{"d/report"}) {
		t.Errorf("deleted: got %q", got)
	}
	if got, err := b.history("d/report"); err != nil || len(got) != 4 {
		t.Errorf("deleted: got %q, %v", got, err)
	}
	b.mustRestore("d/report", 0, 4)
	expectAgreed(t, server, map[string]string{"d/report": "two", "other": "same"}, a, b)
	if got := b.deletedFiles(); len(got) > 0 {
		t.Errorf("it's back, but %q is still deleted", got)
	}
	a.remove("d/report")
	expectAgreed(t, server, map[string]string{"other": "same"}, a, b)
	a.mustRestore("d/report", 1, 5)
	expectAgreed(t, server, map[string]string{"d/report": "one", "other": "same"}, a, b)
	if now, _ := server.sends(); now != sent {
		t.Errorf("%d chunks were sent again", now-sent)
	}
	server.expectTreeAt(t, "d/report", "1one 2two<1 3one<2 4two<3 5one<4 | 5")
	expectQuiet(t, server)
}

// What can't be restored says why, and nothing happens to it.
func TestRestoreRefused(t *testing.T) {
	t.Parallel()
	server, all := twoEdits(t, 2)
	a := all[0]
	a.write("x", "x")
	a.write("taken", "old")
	eventually(t, "they're there", func() bool { return server.contents()["x"] == "x" && server.contents()["taken"] == "old" })
	a.remove("taken")
	eventually(t, "it's deleted", func() bool { return !slices.Contains(slices.Collect(maps.Keys(server.contents())), "taken") })
	server.create(t, "TAKEN", "new")
	server.mu.Lock()
	before := server.change
	server.mu.Unlock()
	expect := func(what string, want, err error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("%s: got %v, want %v", what, err, want)
		}
	}
	_, err := a.restore("nothing", 0)
	expect("no such file", ErrNoFile, err)
	_, err = a.restore("", 1)
	expect("the folder", ErrNoFile, err)
	_, err = a.group.Restore(t.Context(), t.TempDir(), 0)
	expect("somewhere else", ErrNoFolder, err)
	_, err = a.restore("x", 0)
	expect("it's still here", ErrStillHere, err)
	_, err = a.restore("x", 9)
	expect("no such version", ErrNoVersion, err)
	_, err = a.restore("report.txt", 1)
	expect("two edits", ErrTwoEdits, err)
	_, err = a.restore("taken", 0)
	if !errors.Is(err, ErrNameTaken) && !errors.Is(err, ErrStillHere) { // once the other one is here
		t.Errorf("the name is taken: got %v", err)
	}
	_, err = a.history("nothing")
	expect("no history", ErrNoFile, err)
	if got, err := a.history("report.txt"); err != nil || !slices.Equal(got, []string{"3 B beside", "2 A newest", "1 A"}) {
		t.Errorf("two edits: got %q, %v", got, err)
	}
	server.mu.Lock()
	defer server.mu.Unlock()
	if server.change != before {
		t.Errorf("%d changes were made", server.change-before)
	}
}

// historyServer has one deleted file for each path, the first one deleted last. Each has versions.
type historyServer struct {
	Server
	paths    []string
	versions int
	restored []string
	outcome  Outcome
	err      error
	pages    int
}

func (s *historyServer) History(_ context.Context, file string, before int) (list []FileVersion, err error) {
	s.pages++
	for n := min(cmp.Or(before, s.versions+1), s.versions+1) - 1; n > 0 && len(list) < maxListed; n-- {
		list = append(list, FileVersion{ID: fmt.Sprint(file, " ", n), Number: n})
	}
	return list, s.err
}

func (s *historyServer) DeletedFiles(_ context.Context, library string, before int64) (list []DeletedFile, err error) {
	s.pages++
	if library != testLibrary {
		return nil, ErrNotThere
	}
	for i, p := range s.paths {
		if change := int64(len(s.paths) - i); (before == 0 || change < before) && len(list) < maxListed {
			list = append(list, DeletedFile{ID: fmt.Sprint("deleted ", i), Path: p, Change: change})
		}
	}
	return list, s.err
}

func (s *historyServer) Restore(_ context.Context, file, version string) (Outcome, error) {
	s.restored = append(s.restored, file+": "+version)
	return s.outcome, s.err
}

// Which file is meant, whatever it's called and however it is here.
func TestRestoreFinds(t *testing.T) {
	tab := newTable(t)
	server := &historyServer{versions: 5, outcome: Outcome{Result: committed, Number: 6}}
	tab.group.server = server
	tab.add("here", nil)
	tab.add("d/moved", func(r *row) { r.Change, r.MovedFrom = Moved, "d/before" })
	tab.add("sending", func(r *row) { r.Sending = true })
	tab.add("edited", func(r *row) { r.Change = Edited })
	tab.add("asked", func(r *row) { r.Asked = Moved })
	tab.add("deleting", func(r *row) { r.Change = Deleted })
	tab.add("new", func(r *row) { r.Change, r.ServerFile, r.ServerVersion = Added, "", "" })
	tab.add("joining", func(r *row) { r.Change, r.ServerVersion = Added, "" })
	for i := range 2100 {
		server.paths = append(server.paths, fmt.Sprint("many/", i))
	}
	server.paths = append(server.paths, "Twice", "twice", "twice", norm.NFD.String("Café"))
	for name, test := range map[string]struct {
		number int
		want   string // what the server is asked, or the error
	}{
		"here":        {2, "f-here: f-here 2"},
		"d/moved":     {5, "f-d/moved: f-d/moved 5"},
		"d/before":    {0, ErrNoFile.Error()},
		"many/3":      {0, "deleted 3: "},
		"many/2050":   {2, "deleted 2050: deleted 2050 2"},
		"MANY/4":      {0, "deleted 4: "},
		"twice":       {0, "deleted 2101: "}, // the exact name comes first, and then the last deleted
		"TWICE":       {0, "deleted 2100: "},
		"many":        {0, ErrNoFile.Error()},
		"sending":     {1, ErrStillSyncing.Error()},
		"edited":      {1, ErrStillSyncing.Error()},
		"asked":       {1, ErrStillSyncing.Error()},
		"deleting":    {0, ErrStillSyncing.Error()},
		"new":         {1, ErrNotSent.Error()},
		"joining":     {1, ErrStillSyncing.Error()},
		"many/2051":   {9, ErrNoVersion.Error()},
		"many/2052":   {-1, ErrNoVersion.Error()},
		"many/2053":   {math.MaxInt, ErrNoVersion.Error()},
		"./d/../here": {1, "f-here: f-here 1"},
	} {
		server.restored = nil
		number, err := tab.group.Restore(t.Context(), tab.folder.Path+"/"+name, test.number)
		got := strings.Join(server.restored, ", ")
		if err != nil {
			got = got + err.Error()
		} else if number != 6 {
			t.Errorf("%s: got version %d", name, number)
		}
		if got != test.want {
			t.Errorf("%s: got %q, want %q", name, got, test.want)
		}
	}
	if spelling(norm.NFD.String("é")) == "é" { // on a Mac both are the same name
		if _, err := tab.group.Restore(t.Context(), tab.folder.Path+"/Café", 0); err != nil {
			t.Error(err)
		}
	}

	server.err = errOffline
	for what, err := range map[string]error{
		"restore": func() error { _, err := tab.group.Restore(t.Context(), tab.folder.Path+"/here", 1); return err }(),
		"history": tab.group.History(t.Context(), tab.folder.Path+"/here", func([]FileVersion) error { return nil }),
		"deleted": tab.group.DeletedFiles(t.Context(), func(string, []DeletedFile) error { return nil }),
	} {
		if !errors.Is(err, ErrNoAnswer) || !errors.Is(err, errOffline) {
			t.Errorf("%s without a network: got %v", what, err)
		}
	}
	server.err, server.outcome = nil, Outcome{Result: nameTaken}
	if _, err := tab.group.Restore(t.Context(), tab.folder.Path+"/many/1", 0); !errors.Is(err, ErrNameTaken) {
		t.Errorf("got %v", err)
	}
	server.outcome.Result = "something newer"
	if _, err := tab.group.Restore(t.Context(), tab.folder.Path+"/many/1", 0); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("got %v", err)
	}
	server.err = ErrNotThere
	if _, err := tab.group.Restore(t.Context(), tab.folder.Path+"/here", 1); !errors.Is(err, ErrNoFile) {
		t.Errorf("gone by now: got %v", err)
	}
}

func TestLongHistory(t *testing.T) {
	tab := newTable(t)
	server := &historyServer{versions: 2500}
	tab.group.server = server
	tab.add("here", nil)
	next, parts := 2500, 0
	if err := tab.group.History(t.Context(), tab.folder.Path+"/here", func(versions []FileVersion) error {
		for _, v := range versions {
			if v.Number != next {
				t.Fatalf("got %d, want %d", v.Number, next)
			}
			next--
		}
		parts++
		return nil
	}); err != nil || next != 0 || parts != 3 {
		t.Errorf("%d are missing after %d parts: %v", next, parts, err)
	}
	for i := range 2000 {
		server.paths = append(server.paths, fmt.Sprint(i))
	}
	server.paths[7] = "d/.DS_Store" // from before those were left out
	n := 0
	if err := tab.group.DeletedFiles(t.Context(), func(folder string, files []DeletedFile) error {
		if n += len(files); folder != tab.folder.Path || slices.ContainsFunc(files, func(f DeletedFile) bool { return isClutter(filepath.Base(f.Path)) }) {
			t.Errorf("got %s", folder)
		}
		return nil
	}); err != nil || n != 1999 {
		t.Errorf("got %d, %v", n, err)
	}
}

// A computer was off for so long that nothing is left of files that were deleted meanwhile. What nobody
// changed here goes, and what somebody did change comes back as a new file.
func TestOffForMonths(t *testing.T) {
	t.Parallel()
	files := map[string]string{"same": "1", "edited": "2", "moved": "3", "deleted": "4", "both": "5", "other": "6"}
	server, a, b := twoComputers(t, files)
	b.stop()
	for name := range files {
		if name != "other" {
			a.remove(name)
		}
	}
	expectAgreed(t, server, map[string]string{"other": "6"}, a)
	server.clean()
	b.write("edited", "2, and more")
	b.rename("moved", "moved here")
	b.remove("deleted")
	b.write("both", "5, and more")
	b.rename("both", "d/both")
	b.start()
	expectAgreed(t, server, map[string]string{"other": "6", "edited": "2, and more", "moved here": "3", "d/both": "5, and more"}, a, b)
	for name, tree := range map[string]string{"edited": "12, and more | 1", "moved here": "13 | 1", "d/both": "15, and more | 1"} {
		server.expectTreeAt(t, name, tree)
	}
	if got := b.deletedFiles(); len(got) > 0 {
		t.Errorf("deleted: got %q", got)
	}
	expectQuiet(t, server)
}

// The news of a delete can come after the edit was sent.
func TestGoneWhileOffline(t *testing.T) {
	for what, meanwhile := range map[string]func(c *computer){
		"edited":               func(*computer) {},
		"edited, then deleted": func(c *computer) { c.remove("a") },
		"edited, then moved":   func(c *computer) { c.rename("a", "b") },
		"edited again":         func(c *computer) { c.write("a", "more") },
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			server := newMemoryServer(t)
			c := newComputer(t, server)
			c.write("a", "one")
			c.folder.Library = testLibrary
			s := newSending(t, c.db, c.folder, server)
			s.finish(t)
			c.write("a", "two")
			server.delete(t, "a")
			server.clean()
			s.uploader.step = func(name string) {
				if name == "finished" {
					s.uploader.step = func(string) {}
					meanwhile(c)
					if _, err := s.look(t.Context(), nil, true); err != nil {
						t.Error(err)
					}
				}
			}
			s.finish(t)
			if got, want := server.contents(), disk(t, c.folder.Path); !maps.Equal(got, want) {
				t.Errorf("the server has %q, want %q", got, want)
			}
			server.expectValid(t)
		})
	}
}

func TestStorageFull(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"a": "one", "b": "two", "c": "three"})
	server.mu.Lock()
	server.full = true
	server.mu.Unlock()
	a.write("new", "four")
	a.write("a", "one, and more")
	eventually(t, "they wait", func() bool { return a.state().Failing == 2 })
	for _, name := range []string{"new", "a"} {
		if r := rowAt(t, a.index(), name); r.Waiting != StorageFull || r.RetryAt == 0 || r.Sending {
			t.Errorf("got %+v", r)
		}
	}
	// Nothing else is in the way.
	a.rename("b", "moved")
	a.remove("c")
	a.write("copy", "two") // the server has its chunk
	b.write("a", "from elsewhere")
	eventually(t, "the others go", func() bool {
		return maps.Equal(server.contents(), map[string]string{"a": "one", "moved": "two", "copy": "two"})
	})
	eventually(t, "B has them, and its own waits", func() bool {
		has, err := readDisk(b.folder.Path)
		return err == nil && maps.Equal(has, map[string]string{"a": "from elsewhere", "moved": "two", "copy": "two"}) && b.state().Failing == 1
	})
	expectQuiet(t, server) // it doesn't try all the time

	server.mu.Lock()
	server.full = false
	server.mu.Unlock()
	b.write("a", "from elsewhere, and more")
	eventually(t, "a change is another try", func() bool { return server.contents()["a"] == "from elsewhere, and more" })
	rewind(t, a.index())
	a.write("wake", "up")
	eventually(t, "it goes after an hour", func() bool { return server.contents()["new"] == "four" && a.state().Failing == 0 })
	server.expectEver(t, "one, and more", "from elsewhere, and more")
}

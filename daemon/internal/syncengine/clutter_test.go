package syncengine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestIsClutter(t *testing.T) {
	for _, name := range []string{".DS_Store", ".ds_store", "desktop.ini", "Desktop.ini", "Thumbs.db", "thumbs.db", "._a.txt", "._"} {
		if !isClutter(name) {
			t.Errorf("%s would sync", name)
		}
	}
	for _, name := range []string{".DS_Store.txt", "_a", ".gitignore", "a._b", "DS_Store", "~$report.docx", ".a"} {
		if isClutter(name) {
			t.Errorf("%s wouldn't sync", name)
		}
	}
}

// News about clutter comes from before it was left out.
func TestHearClutter(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/a")
	if err := x.hear(t.Context(), []Remote{remote(3, "f", "v1", "d/a")}, nil); err != nil {
		t.Fatal(err)
	}
	list := []Remote{remote(4, "g", "w1", "d/.DS_Store"), remote(5, "f", "v1", "d/._a"), remote(6, "h", "x1", "d/b")}
	if err := x.hear(t.Context(), list, nil); err != nil {
		t.Fatal(err)
	}
	if got := arrivals(t, x); len(got) != 1 || got[0].FileID != "h" || heard(t, x) != 6 {
		t.Errorf("got %+v, heard %d", got, heard(t, x))
	}
}

// Each computer keeps its own, also if the server still has one.
func TestClutterStays(t *testing.T) {
	server := newMemoryServer(t)
	a, b := newComputer(t, server), newComputer(t, server)
	server.create(t, "d/.DS_Store", "the server's")
	for _, c := range []*computer{a, b} {
		c.write("d/.DS_Store", "its own "+c.folder.Path)
		c.write("._a", "its own "+c.folder.Path)
	}
	a.write("d/a", "one")
	a.start()
	b.start()
	eventually(t, "the file is on both", func() bool { return b.disk()["d/a"] == "one" })
	a.write("d/.DS_Store", "changed "+a.folder.Path)
	a.remove("._a")
	time.Sleep(3 * fast.quiet)
	if got := server.contents(); len(got) != 2 || got["d/.DS_Store"] != "the server's" {
		t.Errorf("the server has %q", got)
	}
	if got := a.disk(); len(got) != 2 || got["d/.DS_Store"] != "changed "+a.folder.Path {
		t.Errorf("a has %q", got)
	}
	if got := b.disk(); len(got) != 3 || got["d/.DS_Store"] != "its own "+b.folder.Path {
		t.Errorf("b has %q", got)
	}
	for _, c := range []*computer{a, b} {
		if got := c.state(); got.Changes != 0 || got.Skipped != 0 || got.ToDownload != 0 || got.NotDownloaded != 0 {
			t.Errorf("its state is %+v", got)
		}
	}
}

// The Finder leaves a .DS_Store in most folders, so they'd never go.
func TestEmptiedFolder(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	files := []string{"gone/deep/a", "mine/a", "ini/a", "more/a", "folder/a"}
	write(t, p.folder.Path, append(files, "gone/.DS_Store", "gone/deep/.DS_Store", "mine/.DS_Store", "mine/._mine", "ini/desktop.ini",
		"more/.DS_Store", "more/b", "folder/.DS_Store/c")...)
	p.agree()
	var removes []removing
	for _, path := range files {
		mine := rowAt(t, p.index, path)
		removes = append(removes, removing{p.news(mine.ServerFile, path, nil, func(r *Remote) { r.Deleted = true }), mine})
	}
	if err := p.remove(t.Context(), removes); err != nil {
		t.Fatal(err)
	}
	want := []string{"folder", "folder/.DS_Store", "folder/.DS_Store/c", "ini", "ini/desktop.ini", "mine", "mine/.DS_Store", "mine/._mine",
		"more", "more/.DS_Store", "more/b"}
	got := slices.DeleteFunc(everything(t, p.folder.Path), func(name string) bool { return name == hidden || name == hidden+"/id" })
	if !slices.Equal(got, want) {
		t.Errorf("the folder has %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(p.folder.Path, "gone")); !os.IsNotExist(err) {
		t.Errorf("got %v", err)
	}
}

package folders

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// files returns how many files are known in a folder.
func files(t *testing.T, f *Folders, folder Folder) (n int) {
	t.Helper()
	if err := f.db.QueryRow(`SELECT count(*) FROM files WHERE folder_id = ?`, folder.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func connect(t *testing.T, f *Folders, library, name, path string) string {
	t.Helper()
	got, err := f.Connect(library, name, path)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestConnect(t *testing.T) {
	db := newDatabase(t)
	a, b, c := t.TempDir(), t.TempDir(), t.TempDir()
	f := open(t, db)

	// The first folder can be a connected one. That counts as choosing.
	if got := connect(t, f, "lib-a", "Documents", a+"/"); got != a {
		t.Errorf("connected %s", got)
	}
	expectNow(t, f, "ada", true, a)
	set(t, f, a, b, c)
	if _, err := db.Exec(`
		INSERT INTO files (folder_id, dir, name, size, modified_ns, inode, executable, change) VALUES (?, '', 'x', 1, 1, 1, 0, 'added')`,
		current(f).at(b).ID); err != nil {
		t.Fatal(err)
	}
	before := current(f)

	// One that's chosen leaves its library, and starts anew in the same place.
	connect(t, f, "lib-b", "Projects", b)
	for _, f := range []*Folders{f, openAsLast(t, db)} {
		expectNow(t, f, "ada", true, a, b, c)
		got := current(f)
		if got.at(a) != before.at(a) || got.at(c) != before.at(c) || !got.at(a).OnServer || got.at(a).Library != "lib-a" {
			t.Errorf("the others: got %+v, want %+v", got, before)
		}
		folder := got.at(b)
		if folder.Library != "lib-b" || !folder.OnServer || folder.Marker != markerIn(t, b) || folder.ID <= before.at(c).ID {
			t.Errorf("got %+v", folder)
		}
		if n := files(t, f, folder) + files(t, f, before.at(b)); n != 0 {
			t.Errorf("%d files are left", n)
		}
	}

	// Again changes nothing.
	before = current(f)
	connect(t, f, "lib-b", "Projects", b)
	if got := current(f); !reflect.DeepEqual(got, before) {
		t.Errorf("got %+v, want %+v", got, before)
	}
}

func TestConnectMakesAFolder(t *testing.T) {
	f := open(t, newDatabase(t))
	for name, want := range map[string]string{"Projects": "Projects", "a/b": "a-b", "../.ssh": "..-.ssh", "a\nb\x00": "a-b-", "...": "..."} {
		path := filepath.Join(f.base, want)
		if got := connect(t, f, "lib "+name, name, ""); got != path {
			t.Errorf("%q went to %s, want %s", name, got, path)
		}
		if folder := current(f).at(path); folder.Marker != markerIn(t, path) || folder.Library != "lib "+name {
			t.Errorf("got %+v", folder)
		}
	}
	made, err := os.ReadDir(f.base)
	if err != nil || len(made) != 5 {
		t.Errorf("got %v, %v", made, err)
	}
}

func TestConnectRefuses(t *testing.T) {
	a, outer := t.TempDir(), t.TempDir()
	inner, sibling := filepath.Join(outer, "inner"), filepath.Join(outer, "sibling")
	deeper := filepath.Join(inner, "deeper")
	if err := os.MkdirAll(deeper, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sibling, 0o700); err != nil {
		t.Fatal(err)
	}
	f := open(t, newDatabase(t))
	connect(t, f, "lib-a", "A", a)
	connect(t, f, "lib-inner", "Inner", inner)
	connect(t, f, "lib-docs", "Documents", "")
	before := current(f)

	var (
		cantOpen *CantOpenError
		overlap  *OverlapError
		already  *AlreadyHereError
	)
	refuse := func(library, name, path string, ok func(err error) bool) {
		t.Helper()
		if got, err := f.Connect(library, name, path); err == nil || !ok(err) {
			t.Errorf("%s to %q: got %q, %v", library, path, got, err)
		}
		if got := current(f); !reflect.DeepEqual(got, before) {
			t.Errorf("%s to %q changed the list to %+v", library, path, got)
		}
	}
	missing := filepath.Join(t.TempDir(), "missing")
	refuse("new", "New", missing, func(err error) bool { return errors.As(err, &cantOpen) && cantOpen.Path == missing })
	refuse("new", "New", "relative", func(err error) bool { return errors.As(err, &cantOpen) })
	for _, path := range []string{outer, deeper} {
		refuse("new", "New", path, func(err error) bool {
			return errors.As(err, &overlap) && overlap.Path == path && overlap.Other == inner
		})
		if _, err := os.Lstat(filepath.Join(path, ".renao")); err == nil {
			t.Errorf("%s has a marker", path)
		}
	}
	refuse("lib-a", "A", sibling, func(err error) bool { return errors.As(err, &already) && already.Folder == a })
	for _, name := range []string{"", ".", ".."} {
		refuse("new", name, "", func(err error) bool { return errors.Is(err, ErrNeedsFolder) })
	}
	// Another library is called the same, and has that folder.
	refuse("new", "Documents", "", func(err error) bool { return errors.Is(err, ErrNeedsFolder) })
	if made, err := os.ReadDir(f.base); err != nil || len(made) != 1 {
		t.Errorf("in the base: got %v, %v", made, err)
	}

	setUser(t, f, "")
	before = current(f)
	refuse("new", "New", "", func(err error) bool { return errors.Is(err, ErrNobody) })
	if _, err := os.Lstat(filepath.Join(f.base, "New")); err == nil {
		t.Error("a folder was made for nobody")
	}
}

// If everything collected in the base syncs as one folder, nothing in it can be a library.
func TestConnectInsideTheBase(t *testing.T) {
	f := open(t, newDatabase(t))
	if err := os.MkdirAll(f.base, 0o700); err != nil {
		t.Fatal(err)
	}
	set(t, f, f.base)
	var overlap *OverlapError
	if _, err := f.Connect("new", "New", ""); !errors.As(err, &overlap) || overlap.Other != f.base {
		t.Errorf("got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(f.base, "New")); err == nil {
		t.Error("the folder was made")
	}
}

// Two libraries in one folder would mix their files. A Mac opens Documents as
// documents too, and a link leads to the same folder everywhere.
func TestConnectSameFolderUnderAnotherName(t *testing.T) {
	f := open(t, newDatabase(t))
	first := connect(t, f, "lib-a", "Documents", "")
	before := current(f)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(first, link); err != nil {
		t.Fatal(err)
	}
	var overlap *OverlapError
	if _, err := f.Connect("lib-b", "documents", link); !errors.As(err, &overlap) || overlap.Other != first {
		t.Errorf("a link: got %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.base, "documents")); err == nil {
		if _, err := f.Connect("lib-b", "documents", ""); !errors.Is(err, ErrNeedsFolder) {
			t.Errorf("only capitals differ: got %v", err)
		}
	}
	if got := current(f); !reflect.DeepEqual(got, before) {
		t.Errorf("got %+v, want %+v", got, before)
	}
}

// Without a folder being named, a library never gets files that are there already.
// They could be another library's, or somebody else's.
func TestConnectLeavesFilesAlone(t *testing.T) {
	db := newDatabase(t)
	f := open(t, db)
	path := connect(t, f, "ada-docs", "Documents", "")
	if err := os.WriteFile(filepath.Join(path, "diary.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := func(what string) {
		t.Helper()
		before := current(f)
		if got, err := f.Connect("other-docs", "Documents", ""); !errors.Is(err, ErrNeedsFolder) {
			t.Errorf("%s: got %q, %v", what, got, err)
		}
		if got := current(f); !reflect.DeepEqual(got, before) {
			t.Errorf("%s: the list changed to %+v", what, got)
		}
	}
	setUser(t, f, "bo")
	refused("somebody else's")
	setUser(t, f, "ada")
	set(t, f)
	refused("one that stopped syncing")

	// Nor if there's nothing in it yet but what says that it syncs.
	if err := os.Remove(filepath.Join(path, "diary.txt")); err != nil {
		t.Fatal(err)
	}
	refused("an empty one that synced")

	// Naming it is a clear choice. An empty folder has nothing to mix.
	connect(t, f, "other-docs", "Documents", path)
	empty := filepath.Join(f.base, "Empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := connect(t, f, "lib-empty", "Empty", ""); got != empty {
		t.Errorf("got %s", got)
	}
}

// Links and, on a Mac, capitals can hide that one folder is inside another.
func TestConnectOverlapUnderAnotherName(t *testing.T) {
	top := t.TempDir()
	documents, links := filepath.Join(top, "Documents"), filepath.Join(top, "links")
	work := filepath.Join(documents, "Work")
	deeper := filepath.Join(work, "deeper")
	for _, path := range []string{deeper, links} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := func(name, to string) string {
		t.Helper()
		path := filepath.Join(links, name)
		if err := os.Symlink(to, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	toDocuments, toWork, toDeeper := link("documents", documents), link("work", work), link("deeper", deeper)
	lower := filepath.Join(top, "documents")
	_, err := os.Stat(lower)
	ignoresCapitals := err == nil

	for _, c := range []struct {
		chosen string
		paths  []string
		lower  []string // only where capitals don't matter
	}{
		{documents, []string{filepath.Join(toDocuments, "Work"), toWork, toDeeper}, []string{filepath.Join(lower, "work")}},
		{work, []string{toDocuments, toDeeper, filepath.Join(toDocuments, "Work", "deeper")}, []string{lower, filepath.Join(lower, "work", "deeper")}},
		{toWork, []string{documents, deeper}, []string{lower}},
	} {
		f := open(t, newDatabase(t))
		set(t, f, c.chosen)
		before := current(f)
		if ignoresCapitals {
			c.paths = append(c.paths, c.lower...)
		}
		for _, path := range c.paths {
			var overlap *OverlapError
			if got, err := f.Connect("new", "New", path); !errors.As(err, &overlap) || overlap.Other != c.chosen || overlap.Path != path {
				t.Errorf("%s with %s chosen: got %q, %v", path, c.chosen, got, err)
			}
			if got := current(f); !reflect.DeepEqual(got, before) {
				t.Errorf("%s changed the list to %+v", path, got)
				set(t, f, c.chosen)
				before = current(f)
			}
		}
	}

	// Folders beside each other are fine, also through a link.
	f := open(t, newDatabase(t))
	set(t, f, work)
	sibling := filepath.Join(documents, "Workshop")
	if err := os.Mkdir(sibling, 0o700); err != nil {
		t.Fatal(err)
	}
	connect(t, f, "new", "New", filepath.Join(toDocuments, "Workshop"))
}

// The base can be a link into a folder that syncs. Nothing is made in there.
func TestConnectBaseIsALink(t *testing.T) {
	f := open(t, newDatabase(t))
	documents := t.TempDir()
	inner := filepath.Join(documents, "Renao")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inner, f.base); err != nil {
		t.Fatal(err)
	}
	set(t, f, documents)
	var overlap *OverlapError
	if got, err := f.Connect("new", "New", ""); !errors.As(err, &overlap) || overlap.Other != documents {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(inner, "New")); err == nil {
		t.Error("the folder was made")
	}
}

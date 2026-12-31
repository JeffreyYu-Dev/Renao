package folders

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
	"uuid"

	"daemon/internal/database"
)

func newDatabase(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "renao.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// open is for Ada, unless somebody else was there last.
func open(t *testing.T, db *sql.DB, first ...string) *Folders {
	t.Helper()
	f := openAsLast(t, db, first...)
	if current, _ := f.current(); current.User == "" {
		setUser(t, f, "ada")
	}
	return f
}

func openAsLast(t *testing.T, db *sql.DB, first ...string) *Folders {
	t.Helper()
	f, err := Open(t.Context(), db, filepath.Join(t.TempDir(), "Renao"), first...)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func setUser(t *testing.T, f *Folders, id string) {
	t.Helper()
	if err := f.SetUser(id); err != nil {
		t.Fatal(err)
	}
}

func set(t *testing.T, f *Folders, paths ...string) {
	t.Helper()
	if err := f.Set(paths); err != nil {
		t.Fatal(err)
	}
}

func current(f *Folders) Status {
	status, _ := f.current()
	return status
}

func expectNow(t *testing.T, f *Folders, user string, chosen bool, paths ...string) {
	t.Helper()
	if got := current(f); got.User != user || got.Chosen != chosen || !slices.Equal(got.Paths(), paths) {
		t.Fatalf("got %+v, want %s %t %q", got, user, chosen, paths)
	}
}

// expect reads the next status and compares it.
func expect(t *testing.T, statuses <-chan Status, chosen bool, paths ...string) {
	t.Helper()
	select {
	case got := <-statuses:
		if got.Chosen != chosen || !slices.Equal(got.Paths(), paths) {
			t.Fatalf("got %+v, want %t %q", got, chosen, paths)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("nothing came, want %t %q", chosen, paths)
	}
}

func TestSetAndWatch(t *testing.T) {
	db := newDatabase(t)
	a, b := t.TempDir(), t.TempDir()
	f := open(t, db, "/first")
	statuses := f.Watch(t.Context())
	expect(t, statuses, false, "/first")

	for _, step := range []struct{ set, want []string }{
		{[]string{b, a + "/", b}, []string{b, a}},
		{[]string{a, b}, []string{a, b}},
		{[]string{b}, []string{b}},
		{nil, nil}, // skipping counts as choosing
	} {
		if err := f.Set(step.set); err != nil {
			t.Fatal(err)
		}
		expect(t, statuses, true, step.want...)
		expect(t, open(t, db, "/first").Watch(t.Context()), true, step.want...)
	}
}

func TestFolderKeepsItsID(t *testing.T) {
	db := newDatabase(t)
	a, b, c := t.TempDir(), t.TempDir(), t.TempDir()
	f := open(t, db)
	id := func() (id int) {
		if err := db.QueryRowContext(t.Context(), `SELECT id FROM folders WHERE path = ?`, b).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if err := f.Set([]string{a, b}); err != nil {
		t.Fatal(err)
	}
	before := id()
	if err := f.Set([]string{c, b}); err != nil {
		t.Fatal(err)
	}
	if after := id(); after != before {
		t.Errorf("the id went from %d to %d", before, after)
	}
}

// What can't be saved doesn't change.
func TestCantSave(t *testing.T) {
	db := newDatabase(t)
	f := open(t, db, "/first")
	db.Close()
	if err := f.Set([]string{t.TempDir()}); err == nil {
		t.Error("it was saved")
	}
	expect(t, f.Watch(t.Context()), false, "/first")
}

func TestCantOpen(t *testing.T) {
	dir := t.TempDir()
	file, locked := filepath.Join(dir, "file"), filepath.Join(dir, "locked")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(locked, 0); err != nil {
		t.Fatal(err)
	}
	f := open(t, newDatabase(t), dir)
	for _, bad := range []string{file, locked, filepath.Join(dir, "missing"), "relative", ""} {
		if bad == locked && os.Getuid() == 0 {
			continue // nothing is locked for root
		}
		var cantOpen *CantOpenError
		if err := f.Check(bad); !errors.As(err, &cantOpen) || cantOpen.Path != bad {
			t.Errorf("Check(%q) = %v", bad, err)
		}
		if err := f.Set([]string{dir, bad}); !errors.As(err, &cantOpen) {
			t.Errorf("Set(%q) = %v", bad, err)
		}
	}
	expect(t, f.Watch(t.Context()), false, dir)
	if err := f.Check(dir); err != nil {
		t.Error(err)
	}
}

// A drive may not be connected while somebody adds a folder.
func TestKeepsFoldersThatAreAway(t *testing.T) {
	drive, other := filepath.Join(t.TempDir(), "drive"), t.TempDir()
	if err := os.Mkdir(drive, 0o700); err != nil {
		t.Fatal(err)
	}
	f := open(t, newDatabase(t))
	if err := f.Set([]string{drive}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(drive); err != nil {
		t.Fatal(err)
	}
	if err := f.Set([]string{drive, other}); err != nil {
		t.Error(err)
	}
}

func TestRoots(t *testing.T) {
	var status Status
	for _, path := range []string{"/a/b", "/a", "/ab", "/c/..d", "/c/..d/e"} {
		status.Folders = append(status.Folders, Folder{Path: path})
	}
	want := []Folder{{Path: "/a"}, {Path: "/ab"}, {Path: "/c/..d"}}
	if got := status.Roots(); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// markerIn reads the marker in a folder.
func markerIn(t *testing.T, folder string) string {
	t.Helper()
	marker, err := os.ReadFile(filepath.Join(folder, ".renao", "id"))
	if err != nil {
		t.Fatal(err)
	}
	return string(marker)
}

func TestMarkers(t *testing.T) {
	db := newDatabase(t)
	first, a, b := t.TempDir(), t.TempDir(), t.TempDir()

	before := (<-open(t, db, first).Watch(t.Context())).Folders
	if len(before) != 1 || before[0].ID == 0 || before[0].Marker != markerIn(t, first) {
		t.Fatalf("the first folder: got %+v", before)
	}
	again := <-open(t, db, first).Watch(t.Context())
	if !slices.Equal(again.Folders, before) || again.Chosen {
		t.Errorf("after a restart: got %+v, want %+v", again, before)
	}

	f := open(t, db, first)
	for _, paths := range [][]string{{a}, {b, a}} {
		if err := f.Set(paths); err != nil {
			t.Fatal(err)
		}
		folders := (<-f.Watch(t.Context())).Folders
		for i, folder := range folders {
			if folder.ID == 0 || folder.Path != paths[i] || folder.Marker != markerIn(t, folder.Path) {
				t.Errorf("got %+v", folder)
			}
		}
		if got := (<-open(t, db).Watch(t.Context())).Folders; !slices.Equal(got, folders) {
			t.Errorf("after a restart: got %+v, want %+v", got, folders)
		}
	}
}

// Folders that were chosen before there were markers get one, if they're there.
func TestMissingMarkers(t *testing.T) {
	db := newDatabase(t)
	there, away := t.TempDir(), filepath.Join(t.TempDir(), "away")
	if _, err := db.Exec(`
		INSERT INTO folders (path, position) VALUES (?, 0), (?, 1);
		INSERT INTO settings (name, value) VALUES ('folders_chosen', 1)`, there, away); err != nil {
		t.Fatal(err)
	}
	folders := (<-open(t, db).Watch(t.Context())).Folders
	if len(folders) != 2 || folders[0].Marker != markerIn(t, there) || folders[1].Marker != "" {
		t.Errorf("got %+v", folders)
	}
}

func TestReadOnlyFolder(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write everywhere")
	}
	good, bad := t.TempDir(), t.TempDir()
	if err := os.Chmod(bad, 0o500); err != nil {
		t.Fatal(err)
	}
	f := open(t, newDatabase(t))
	if err := f.Set([]string{good}); err != nil {
		t.Fatal(err)
	}
	var cantOpen *CantOpenError
	if err := f.Set([]string{good, bad}); !errors.As(err, &cantOpen) || cantOpen.Path != bad {
		t.Errorf("got %v", err)
	}
	expect(t, f.Watch(t.Context()), true, good)
}

func TestTwoAccounts(t *testing.T) {
	db := newDatabase(t)
	a, b := t.TempDir(), t.TempDir()
	f := open(t, db)
	statuses := f.Watch(t.Context())
	expect(t, statuses, false)
	set(t, f, a)
	expect(t, statuses, true, a)
	before := current(f)

	setUser(t, f, "bo")
	expect(t, statuses, false)
	expectNow(t, f, "bo", false)
	set(t, f, b, a)
	expectNow(t, f, "bo", true, b, a)
	for _, folder := range current(f).Folders {
		if folder.ID == before.Folders[0].ID || folder.Library == before.Folders[0].Library {
			t.Errorf("Bo has %+v, and Ada %+v", folder, before.Folders[0])
		}
	}

	setUser(t, f, "ada")
	if got := current(f); got.User != "ada" || !got.Chosen || !slices.Equal(got.Folders, before.Folders) {
		t.Errorf("Ada has %+v, want %+v", got, before)
	}
	set(t, f)
	setUser(t, f, "bo")
	expectNow(t, f, "bo", true, b, a)
}

func oldFolders(t *testing.T, db *sql.DB, path string) {
	t.Helper()
	if _, err := db.Exec(`
		INSERT INTO folders (path, position, marker) VALUES (?, 0, 'm');
		INSERT INTO settings (name, value) VALUES ('folders_chosen', 1)`, path); err != nil {
		t.Fatal(err)
	}
}

func TestFirstAccountGetsOldFolders(t *testing.T) {
	db := newDatabase(t)
	oldFolders(t, db, "/old")
	f := openAsLast(t, db)
	expectNow(t, f, "", false)
	setUser(t, f, "ada")
	expectNow(t, f, "ada", true, "/old")
	if got := current(f).Folders[0]; got.ID != 1 || got.Marker != "m" || got.Library == "" {
		t.Errorf("got %+v", got)
	}
	setUser(t, f, "bo")
	expectNow(t, f, "bo", false)
}

func TestNobody(t *testing.T) {
	db := newDatabase(t)
	a := t.TempDir()
	f := open(t, db, "/first")
	set(t, f, a)
	setUser(t, f, "")
	for _, f := range []*Folders{f, openAsLast(t, db, "/first")} {
		expectNow(t, f, "", false)
		if err := f.Set([]string{a}); !errors.Is(err, ErrNobody) {
			t.Errorf("Set: got %v", err)
		}
		expectNow(t, f, "", false)
	}
	setUser(t, f, "ada")
	expectNow(t, f, "ada", true, a)
}

// Without the server there's no telling who is signed in, but it's still them.
func TestLastUserAfterRestart(t *testing.T) {
	db := newDatabase(t)
	a := t.TempDir()
	set(t, open(t, db), a)
	expectNow(t, openAsLast(t, db), "ada", true, a)
}

func TestCantSaveUser(t *testing.T) {
	db := newDatabase(t)
	f := open(t, db)
	set(t, f, t.TempDir())
	db.Close()
	if err := f.SetUser("bo"); err == nil {
		t.Error("it was saved")
	}
	expectNow(t, f, "", false)
}

func TestLibraryIDs(t *testing.T) {
	db := newDatabase(t)
	outer, other := t.TempDir(), t.TempDir()
	inner := filepath.Join(outer, "inner")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	f := open(t, db)
	library := func(path string) string { return current(f).at(path).Library }

	set(t, f, outer, inner)
	first := library(outer)
	if _, err := uuid.Parse(first); err != nil || library(inner) != "" {
		t.Fatalf("got %+v", current(f))
	}
	set(t, f, other, outer, inner)
	if library(outer) != first || library(other) == "" || library(other) == first {
		t.Errorf("after adding one: got %+v, want %s for %s", current(f), first, outer)
	}

	if err := f.MadeLibrary(first); err != nil {
		t.Fatal(err)
	}
	for _, f := range []*Folders{f, openAsLast(t, db)} {
		if got := current(f); !got.at(outer).OnServer || got.at(other).OnServer || got.at(outer).Library != first {
			t.Errorf("got %+v", got)
		}
	}

	set(t, f, inner)
	own := library(inner)
	if own == "" || own == first {
		t.Errorf("without the outer one: got %q", own)
	}
	set(t, f, inner, outer)
	if library(inner) != own || library(outer) == first || library(outer) == "" {
		t.Errorf("the outer one is back: got %+v", current(f))
	}
}

func TestNoLibraryWithoutMarker(t *testing.T) {
	f := open(t, newDatabase(t), "/missing")
	if got := current(f).Folders; len(got) != 1 || got[0].Marker != "" || got[0].Library != "" {
		t.Errorf("got %+v", got)
	}
}

func TestName(t *testing.T) {
	for path, want := range map[string]string{
		"/a/Documents": "Documents", "/a/b\nc": "b c", "/a/bad\xff": "bad\uFFFD", "/a/ b ": "b", "/a/\t": "Files", "/": "Files",
	} {
		if got := (Folder{Path: path}).Name(); got != want {
			t.Errorf("%q is called %q, want %q", path, got, want)
		}
	}
}

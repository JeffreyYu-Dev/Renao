package folders

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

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

func open(t *testing.T, db *sql.DB, first ...string) *Folders {
	t.Helper()
	f, err := Open(t.Context(), db, first...)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// expect reads the next status and compares it.
func expect(t *testing.T, statuses <-chan Status, chosen bool, paths ...string) {
	t.Helper()
	select {
	case got := <-statuses:
		if got.Chosen != chosen || !slices.Equal(got.Paths, paths) {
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
	if err := os.Remove(drive); err != nil {
		t.Fatal(err)
	}
	if err := f.Set([]string{drive, other}); err != nil {
		t.Error(err)
	}
}

func TestRoots(t *testing.T) {
	status := Status{Paths: []string{"/a/b", "/a", "/ab", "/c/..d", "/c/..d/e"}}
	if got, want := status.Roots(), []string{"/a", "/ab", "/c/..d"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

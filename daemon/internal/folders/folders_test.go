package folders

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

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
	file := filepath.Join(t.TempDir(), "Renao", "folders.json")
	a, b := t.TempDir(), t.TempDir()
	f := Open(file)
	statuses := f.Watch(t.Context())
	expect(t, statuses, false)

	if err := f.Set([]string{a, b + "/", a}); err != nil {
		t.Fatal(err)
	}
	expect(t, statuses, true, a, b)
	expect(t, Open(file, "/first").Watch(t.Context()), true, a, b)

	if err := f.Set(nil); err != nil {
		t.Fatal(err)
	}
	expect(t, statuses, true)
	expect(t, Open(file, "/first").Watch(t.Context()), true)
}

func TestFirstFolderUntilChosen(t *testing.T) {
	file := filepath.Join(t.TempDir(), "folders.json")
	expect(t, Open(file, "/first").Watch(t.Context()), false, "/first")
	if err := os.WriteFile(file, []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	expect(t, Open(file, "/first").Watch(t.Context()), false, "/first")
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
	f := Open(filepath.Join(dir, "folders.json"), dir)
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
	f := Open(filepath.Join(t.TempDir(), "folders.json"))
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

package syncengine

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/rjeczalik/notify"
)

func TestLost(t *testing.T) {
	for _, event := range lostEvents {
		if !lost(event) {
			t.Errorf("%v doesn't count as lost", event)
		}
	}
	for _, event := range []notify.Event{notify.Create, notify.Remove, notify.Write, notify.Rename} {
		if lost(event) {
			t.Errorf("%v counts as lost", event)
		}
	}
}

func TestWithin(t *testing.T) {
	for _, test := range []struct {
		root, path, want string
		inside           bool
	}{
		{"/a", "/a", "", true},
		{"/a", "/a/b/c", "b/c", true},
		{"/a", "/ab", "/ab", false},
		{"/", "/b", "b", true},
	} {
		if got, inside := within(test.root, test.path); inside != test.inside || inside && got != test.want {
			t.Errorf("%s in %s: got %q, %t", test.path, test.root, got, inside)
		}
	}
}

// A drive can be back before the next check that the folder is there, with other files.
func TestDriveEjected(t *testing.T) {
	hdiutil := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("hdiutil", args...).CombinedOutput(); err != nil {
			t.Fatalf("hdiutil %s: %v: %s", args[0], err, out)
		}
	}
	image, drive := filepath.Join(t.TempDir(), "image.dmg"), t.TempDir()
	hdiutil("create", "-size", "10m", "-fs", "HFS+", "-volname", "Renao test", image)
	hdiutil("attach", "-nobrowse", "-mountpoint", drive, image)
	t.Cleanup(func() { exec.Command("hdiutil", "detach", "-force", drive).Run() })

	db := newDatabase(t)
	folder := Folder{Path: filepath.Join(drive, "folder")}
	if err := os.Mkdir(folder.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	var err error
	if folder.Marker, err = MakeMarker(folder.Path); err != nil {
		t.Fatal(err)
	}
	folder.ID = newIndex(t, db, folder.Path).folder
	s := startSlowEngine(t, db, folder)
	hdiutil("detach", drive) // without force, so it fails if the engine holds on to it
	eventually(t, "away", func() bool { return s.phase() == Away })
}

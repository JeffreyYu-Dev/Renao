package syncengine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMarker(t *testing.T) {
	folder := t.TempDir()
	marker, err := MakeMarker(folder)
	if err != nil || marker == "" {
		t.Fatalf("got %q, %v", marker, err)
	}
	if again, err := MakeMarker(folder); err != nil || again != marker {
		t.Errorf("the second time: got %q, %v, want %q", again, err, marker)
	}
	for name, mode := range map[string]os.FileMode{".renao": 0o700, ".renao/id": 0o600} {
		if info, err := os.Stat(filepath.Join(folder, name)); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: got %v, %v", name, info.Mode(), err)
		}
	}
	for _, test := range []struct {
		folder, marker string
		want           bool
	}{
		{folder, marker, true},
		{folder, "another", false},
		{t.TempDir(), marker, false},
		{t.TempDir(), "", false},
		{filepath.Join(folder, "missing"), marker, false},
	} {
		if got := hasMarker(test.folder, test.marker); got != test.want {
			t.Errorf("hasMarker(%q, %q) = %t", test.folder, test.marker, got)
		}
	}
}

func TestDamagedMarker(t *testing.T) {
	for _, content := range []string{"", strings.Repeat("x", 101)} {
		folder := t.TempDir()
		write(t, folder, ".renao/id")
		if err := os.WriteFile(filepath.Join(folder, ".renao/id"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if hasMarker(folder, content) {
			t.Errorf("%d bytes count as a marker", len(content))
		}
		marker, err := MakeMarker(folder)
		if err != nil || !hasMarker(folder, marker) {
			t.Errorf("%d bytes: got %q, %v", len(content), marker, err)
		}
	}
}

// Otherwise the daemon would write in a place that nobody chose.
func TestMarkerIsNoLink(t *testing.T) {
	elsewhere := t.TempDir()
	marker, err := MakeMarker(elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	folderLink, fileLink := t.TempDir(), t.TempDir()
	write(t, fileLink, ".renao/x")
	for from, to := range map[string]string{
		filepath.Join(folderLink, ".renao"):  filepath.Join(elsewhere, ".renao"),
		filepath.Join(fileLink, ".renao/id"): filepath.Join(elsewhere, ".renao/id"),
	} {
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	for _, folder := range []string{folderLink, fileLink} {
		if got, err := MakeMarker(folder); err == nil {
			t.Errorf("got %q through a link", got)
		}
		if hasMarker(folder, marker) {
			t.Error("found through a link")
		}
	}
}

func TestMarkerInReadOnlyFolder(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write everywhere")
	}
	folder := t.TempDir()
	if err := os.Chmod(folder, 0o500); err != nil {
		t.Fatal(err)
	}
	if marker, err := MakeMarker(folder); err == nil {
		t.Errorf("got %q", marker)
	}
}

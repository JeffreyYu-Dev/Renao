package syncengine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRename(t *testing.T) {
	t.Parallel()
	server := newMemoryServer(t)
	server.create(t, "d/Photo.jpg", "theirs")
	server.create(t, "d/other", "other")
	c := newComputer(t, server)
	c.write("d/photo.JPG", "mine")
	c.write("d/here", "here")
	c.makeRoom("d/folder/x")
	c.start()
	eventually(t, "its name is taken", func() bool {
		return slices.Contains(stuckPaths(t, c.group), "d/photo.JPG: name_taken") && c.disk()["d/other"] != ""
	})
	full := func(p string) string { return filepath.Join(c.folder.Path, p) }
	for _, test := range []struct {
		file, name string
		want       error
	}{
		{"d/photo.JPG", "", ErrBadName},
		{"d/photo.JPG", ".", ErrBadName},
		{"d/photo.JPG", "..", ErrBadName},
		{"d/photo.JPG", "../photo 2.jpg", ErrBadName},
		{"d/photo.JPG", "a/b", ErrBadName},
		{"d/photo.JPG", "a\x00b", ErrBadName},
		{"d/photo.JPG", strings.Repeat("é", 128), ErrBadName},
		{"d/photo.JPG", ".DS_Store", ErrBadName},
		{"d/photo.JPG", ".Renao", ErrBadName},
		{"d/photo.JPG", "PHOTO.jpg", ErrNameTaken}, // on the server
		{"d/photo.JPG", "photo.JPG", ErrNameTaken},
		{"d/photo.JPG", "Here", ErrNameTaken},
		{"d/photo.JPG", "other", ErrNameTaken},
		{"d/photo.JPG", "folder", ErrNameTaken},
		{"d/nothing", "x", ErrNoFile},
		{"d/new", "x", ErrNoFile},
		{"", "x", ErrNoFile},
		{"d", "../x", ErrBadName},
		{"../elsewhere", "x", ErrNoFolder},
	} {
		if err := c.group.Rename(t.Context(), full(test.file), test.name); err != test.want {
			t.Errorf("%s to %.20q: got %v, want %v", test.file, test.name, err, test.want)
		}
	}
	if err := c.group.Rename(t.Context(), full("d/photo.JPG"), "photo 2.jpg"); err != nil {
		t.Fatal(err)
	}
	expectAgreed(t, server, map[string]string{"d/Photo.jpg": "theirs", "d/photo 2.jpg": "mine", "d/other": "other", "d/here": "here"}, c)

	// Only capitals change, and it's still the same file.
	if err := c.group.Rename(t.Context(), full("d/here"), "HERE"); err != nil {
		t.Fatal(err)
	}
	expectAgreed(t, server, map[string]string{"d/Photo.jpg": "theirs", "d/photo 2.jpg": "mine", "d/other": "other", "d/HERE": "here"}, c)
	c.write("d/new, and nobody looked", "x")
	if err := c.group.Rename(t.Context(), full("d/other"), "new, and nobody looked"); err != ErrNameTaken {
		t.Errorf("got %v", err)
	}
	if os.Getuid() != 0 {
		if err := os.Chmod(full("d"), 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(full("d"), 0o700)
		if err := c.group.Rename(t.Context(), full("d/other"), "y"); err == nil || !strings.Contains(err.Error(), ErrCantRename.Error()) {
			t.Errorf("got %v", err)
		}
	}
}

func TestRenameFolder(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"old/x": "x", "old/in/y": "y", "other/z": "z"})
	full := func(p string) string { return filepath.Join(a.folder.Path, p) }
	if err := a.group.Rename(t.Context(), full("old"), "other"); err != ErrNameTaken {
		t.Errorf("got %v", err)
	}
	if err := a.group.Rename(t.Context(), full("old"), "new"); err != nil {
		t.Fatal(err)
	}
	expectAgreed(t, server, map[string]string{"new/x": "x", "new/in/y": "y", "other/z": "z"}, a, b)
	if err := a.group.Rename(t.Context(), full("new"), "NEW"); err != nil {
		t.Fatal(err)
	}
	expectAgreed(t, server, map[string]string{"NEW/x": "x", "NEW/in/y": "y", "other/z": "z"}, a)
}

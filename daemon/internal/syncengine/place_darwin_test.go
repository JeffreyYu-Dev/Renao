package syncengine

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// These drives write names, times and permissions in their own ways.
func TestPutOnDrives(t *testing.T) {
	for _, system := range []string{"ExFAT", "HFS+", "MS-DOS"} {
		t.Run(system, func(t *testing.T) {
			t.Parallel()
			db := newDatabase(t)
			p := newPlacing(t, db, folderOn(t, db, newDrive(t, system), "folder"))
			accents := p.download(p.news("", "caf\u00e9/re\u0301sume\u0301", []byte("accents"), nil), []byte("accents"))
			old := filepath.Join(p.folder.Path, "a")
			if err := os.WriteFile(old, []byte("before"), 0o600); err != nil {
				t.Fatal(err)
			}
			p.agree()
			edit := p.download(p.news(rowAt(t, p.index, "a").ServerFile, "a", []byte("after"), nil), []byte("after"))
			if err := p.put(t.Context(), []finished{accents, edit}); err != nil {
				t.Fatal(err)
			}
			p.see()
			p.expectSends()
			if p.read("a") != "after" || p.read("cafe\u0301/r\u00e9sum\u00e9") != "accents" {
				t.Error("the files aren't right")
			}
			if left := arrivals(t, p.index); len(left) > 0 {
				t.Errorf("still to do: %+v", left)
			}
			p.expectClean()
		})
	}
}

func TestCrashOnExFAT(t *testing.T) {
	drive := newDrive(t, "ExFAT")
	testCrash(t, func(t *testing.T) *placing {
		db := newDatabase(t)
		return newPlacing(t, db, folderOn(t, db, drive, filepath.Base(filepath.Dir(t.TempDir()))))
	})
}

// A look never sees some folders. A file there would seem to be deleted right away.
func TestPutWhereNobodyLooks(t *testing.T) {
	refuses := func(t *testing.T, folder Folder, db *sql.DB, paths ...string) {
		t.Helper()
		p := newPlacing(t, db, folder)
		for _, path := range paths {
			in := p.news("", path, []byte("bad"), nil)
			if err := p.put(t.Context(), []finished{p.download(in, []byte("bad"))}); err != nil {
				t.Errorf("%s: %v", path, err)
			}
			if got := p.known(in.FileID); got.Waiting != Unwritable || got.RetryAt == 0 {
				t.Errorf("%s waits as %q", path, got.Waiting)
			}
		}
	}
	t.Run("a whole drive", func(t *testing.T) {
		t.Parallel()
		drive, db := newDrive(t, "APFS"), newDatabase(t)
		marker, err := MakeMarker(drive)
		if err != nil {
			t.Fatal(err)
		}
		refuses(t, Folder{ID: newIndex(t, db, drive).folder, Path: drive, Marker: marker}, db, ".Trashes/x", ".trashes/x", ".fseventsd/x")
	})
	t.Run("another drive in it", func(t *testing.T) {
		t.Parallel()
		db := newDatabase(t)
		folder := newFolder(t, db)
		image, inner := filepath.Join(t.TempDir(), "image.dmg"), filepath.Join(folder.Path, "inner")
		if err := os.Mkdir(inner, 0o700); err != nil {
			t.Fatal(err)
		}
		hdiutil(t, "create", "-size", "20m", "-fs", "APFS", "-volname", "RENAOTEST2", image)
		hdiutil(t, "attach", "-nobrowse", "-mountpoint", inner, image)
		t.Cleanup(func() { exec.Command("hdiutil", "detach", "-force", inner).Run() })
		refuses(t, folder, db, "inner/x", "inner/new/x")
		names, err := os.ReadDir(inner)
		if err != nil || slices.ContainsFunc(names, func(e os.DirEntry) bool { return e.Name() == "x" || e.Name() == "new" }) {
			t.Errorf("the other drive has %v, %v", names, err)
		}
	})
}

// The disk can fill up although there seemed to be room. Files that still fit go on.
func TestDiskFillsUp(t *testing.T) {
	db := newDatabase(t)
	folder := folderOn(t, db, newDrive(t, "APFS"), "folder")
	g := newGetting(t, folder, newPlacing(t, db, folder))
	g.upload(map[string][]byte{"a": randomBytes(9, 40<<20), "b": []byte("fits")})
	g.freeSpace = func(*os.File) (int64, error) { return 1 << 40, nil }
	g.all()
	if got := disk(t, g.folder.Path); len(got) != 1 || got["b"] != "fits" {
		t.Errorf("the folder has %v", sizesOf(got))
	}
	if left := arrivals(t, g.index); len(left) != 1 || left[0].Waiting != NoRoom {
		t.Errorf("still to do: %+v", left)
	}
	g.expectClean() // or the disk would stay full
}

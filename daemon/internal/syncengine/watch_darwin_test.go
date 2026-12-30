package syncengine

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"
)

func TestNote(t *testing.T) {
	for _, test := range []struct {
		name, path string
		flags      uint32
		want       []string // a file is seen by its folder here
	}{
		{"a file", "/r/d/a", itemIsFile | itemCreated, []string{"d/"}},
		{"a file is touched", "/r/d/a", itemIsFile | itemInodeMetaMod, []string{"d/"}},
		{"a folder", "/r/d", itemIsDir | itemRenamed, []string{"d"}},
		{"a folder took a file's place", "/r/d", itemIsDir | itemIsFile | itemCreated, []string{"d"}},
		{"nobody knows what it is", "/r/d", itemRemoved, []string{"d"}},
		{"only a file's tags", "/r/d/a", itemIsFile | itemXattrMod, nil},
		{"only a folder's times", "/r/d", itemIsDir | itemInodeMetaMod, nil},
		{"ours", "/r/d/" + hidden + "/x", itemIsFile | itemCreated, nil},
	} {
		q := newTestQueue()
		q.folders = true
		note(q, "/r", test.path, test.flags, at(0))
		if test.want == nil {
			if _, ok := q.next(); ok {
				t.Errorf("%s: it's looked at", test.name)
			}
			continue
		}
		t.Run(test.name, func(t *testing.T) { expectTake(t, q, at(2), test.want...) })
	}
	for name, flags := range map[string]uint32{"must scan": mustScanSubDirs, "user": userDropped, "kernel": kernelDropped, "outside": itemCreated} {
		q := newTestQueue()
		path := "/r/a"
		if name == "outside" {
			path = "/elsewhere"
		}
		note(q, "/r", path, flags, at(0))
		if _, all := q.take(at(2)); !all {
			t.Errorf("%s: events may be lost, and not everything is looked at", name)
		}
	}
}

// Whoever watches for months mustn't remember every file that ever came by.
func TestWatcherForgets(t *testing.T) {
	root := t.TempDir()
	q := newQueue(time.Millisecond, time.Minute)
	w, err := newWatcher(root, q)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	// come makes files and waits until the watcher has told about them.
	come := func(name string, files int) uint64 {
		for i := range files {
			write(t, root, fmt.Sprint(name, strings.Repeat("-", 200), i))
		}
		last := fmt.Sprint(name, " is the last")
		write(t, root, last)
		eventually(t, last, func() bool {
			paths, all := q.take(time.Now())
			q.finish(nil, time.Now())
			return all || slices.Contains(paths, last) || slices.Contains(paths, "/")
		})
		time.Sleep(200 * time.Millisecond)
		q.take(time.Now())
		q.finish(nil, time.Now())
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := come("first", 100)
	if after := come("many", 10_000); after > before+500_000 {
		t.Errorf("%d KB more after 10,000 files", (after-before)/1000)
	}
}

// Closing while events come mustn't crash.
func TestCloseWhileBusy(t *testing.T) {
	root := t.TempDir()
	for i := range 20 {
		w, err := newWatcher(root, newTestQueue())
		if err != nil {
			t.Fatal(err)
		}
		for j := range 50 {
			write(t, root, fmt.Sprint(i, "-", j))
		}
		time.Sleep(time.Duration(i) * time.Millisecond)
		w.close()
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

// newDrive makes a disk image and connects it.
func newDrive(t *testing.T, system string) (drive string) {
	t.Helper()
	image, drive := filepath.Join(t.TempDir(), "image.dmg"), t.TempDir()
	hdiutil(t, "create", "-size", "20m", "-fs", system, "-volname", "RENAOTEST", image)
	hdiutil(t, "attach", "-nobrowse", "-mountpoint", drive, image)
	t.Cleanup(func() { exec.Command("hdiutil", "detach", "-force", drive).Run() })
	return drive
}

func hdiutil(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("hdiutil", args...).CombinedOutput(); err != nil {
		t.Fatalf("hdiutil %s: %v: %s", args[0], err, out)
	}
}

// folderOn is newFolder on a drive.
func folderOn(t *testing.T, db *sql.DB, drive, name string) Folder {
	t.Helper()
	folder := Folder{Path: filepath.Join(drive, name)}
	if err := os.Mkdir(folder.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	var err error
	if folder.Marker, err = MakeMarker(folder.Path); err != nil {
		t.Fatal(err)
	}
	folder.ID = newIndex(t, db, folder.Path).folder
	return folder
}

// A drive can be back before the next check that the folder is there, with other files.
func TestDriveEjected(t *testing.T) {
	drive := newDrive(t, "HFS+")
	db := newDatabase(t)
	s := startSlowEngine(t, db, folderOn(t, db, drive, "folder"))
	hdiutil(t, "detach", drive) // without force, so it fails if the engine holds on to it
	eventually(t, "away", func() bool { return s.phase() == Away })
}

// A Mac can write an accent in two ways, and events may use another one than the folder.
func TestAccents(t *testing.T) {
	for _, system := range []string{"APFS", "HFS+", "ExFAT", "MS-DOS"} {
		t.Run(system, func(t *testing.T) {
			t.Parallel()
			drive := newDrive(t, system)
			db := newDatabase(t)
			folder := folderOn(t, db, drive, "Bu\u0308cher")
			x := index{db, folder.ID}
			write(t, folder.Path, "plain/b", "caf\u00e9/a", "re\u0301sume\u0301/deep/c")
			startEngine(t, db, folder)
			// there compares the table with the folder, however it writes accents.
			there := func(want ...string) {
				t.Helper()
				var got []string
				for range 1000 {
					files, err := x.all(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					got = nil
					for _, f := range files {
						if strings.HasPrefix(path.Base(f.Path), "._") {
							continue // macOS puts them beside files on drives that can't keep tags
						}
						got = append(got, string(f.Change)+" "+norm.NFC.String(f.Path))
					}
					if slices.Sort(got); slices.Equal(got, want) {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatalf("got %q, want %q", got, want)
			}
			there("added caf\u00e9/a", "added plain/b", "added r\u00e9sum\u00e9/deep/c")
			agree(t, db)

			rename(t, folder.Path, "plain", "nai\u0308ve")
			there("moved na\u00efve/b", "none caf\u00e9/a", "none r\u00e9sum\u00e9/deep/c")
			agree(t, db)
			if err := os.WriteFile(filepath.Join(folder.Path, "caf\u00e9/a"), []byte("something longer"), 0o600); err != nil {
				t.Fatal(err)
			}
			there("edited caf\u00e9/a", "none na\u00efve/b", "none r\u00e9sum\u00e9/deep/c")
			agree(t, db)

			write(t, drive, "u\u0308ber/deep/f")
			if err := os.Rename(filepath.Join(drive, "u\u0308ber"), filepath.Join(folder.Path, "\u00fcber")); err != nil {
				t.Fatal(err)
			}
			there("added \u00fcber/deep/f", "none caf\u00e9/a", "none na\u00efve/b", "none r\u00e9sum\u00e9/deep/c")
		})
	}
}

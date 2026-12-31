package syncengine

import (
	"cmp"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// write makes files in root, and the folders they're in.
func write(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, file := range files {
		p := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func rename(t *testing.T, root, from, to string) {
	t.Helper()
	if err := os.Rename(filepath.Join(root, from), filepath.Join(root, to)); err != nil {
		t.Fatal(err)
	}
}

// look is everything that was found.
type look struct {
	dirs       map[string]map[string]entry
	skipped    map[string]int
	unreadable []string
}

func (l *look) add(t *testing.T) func(listing) error {
	l.dirs, l.skipped = map[string]map[string]entry{}, map[string]int{}
	return func(found listing) error {
		if _, twice := l.dirs[found.dir]; twice {
			t.Errorf("%q was listed twice", found.dir)
		}
		if found.unreadable {
			l.unreadable = append(l.unreadable, found.dir)
			return nil
		}
		l.dirs[found.dir] = found.entries
		if found.skipped > 0 {
			l.skipped[found.dir] = found.skipped
		}
		return nil
	}
}

func lookAll(t *testing.T, lk looker) (l look, err error) {
	err = lk.all(t.Context(), l.add(t))
	return l, err
}

func lookAt(t *testing.T, lk looker, paths ...string) (l look, err error) {
	err = lk.at(t.Context(), paths, l.add(t))
	return l, err
}

// found lists what a look found: folders end in /, and those that were listed have
// a line of their own.
func found(l look) []string {
	var all []string
	for dir, entries := range l.dirs {
		all = append(all, dir+":")
		for name, e := range entries {
			line := dir + ":" + name
			if e.dir {
				line += "/"
			}
			all = append(all, line)
		}
	}
	slices.Sort(all)
	return all
}

func expectFound(t *testing.T, l look, err error, want ...string) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	if got := found(l); !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestLookAll(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "b.txt", ".DS_Store", "d/Thumbs.db", "d/._x", ".git/config", "d/e/b.txt", ".renao/x", "d/.renao/x", ".Trashes/x", "._folder/a.txt")
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "a.txt"), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := lookAll(t, looker{root: root})
	expectFound(t, l, err,
		":", ":a.txt", ":b.txt", ":.git/", ":d/", ":empty/", ":.Trashes/", "empty:",
		".git:", ".git:config", "d:", "d:e/", "d/e:", "d/e:b.txt", ".Trashes:", ".Trashes:x", ":._folder/", "._folder:", "._folder:a.txt")
	if len(l.skipped) > 0 || len(l.unreadable) > 0 {
		t.Errorf("skipped %v, unreadable %v", l.skipped, l.unreadable)
	}

	info, err := os.Lstat(filepath.Join(root, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	got := l.dirs[""]["a.txt"].stat
	if got.Size != 5 || got.ModifiedNS != info.ModTime().UnixNano() || got.Inode == 0 || !got.Executable {
		t.Errorf("got %+v", got)
	}
	if l.dirs[""]["b.txt"].stat.Executable {
		t.Error("an ordinary file is executable")
	}
}

func TestLookAllNeedsRoot(t *testing.T) {
	if _, err := lookAll(t, looker{root: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Error("a missing folder was looked at")
	}
}

func TestSkips(t *testing.T) {
	outside, root := t.TempDir(), t.TempDir()
	write(t, outside, "secret")
	write(t, root, "d/a")
	for link, to := range map[string]string{"file": filepath.Join(outside, "secret"), "d/folder": outside} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mkfifo(filepath.Join(root, "d", "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"": 1, "d": 2}
	if runtime.GOOS == "linux" { // a Mac refuses such names itself
		write(t, root, "bad\xff")
		want[""]++
	}
	l, err := lookAll(t, looker{root: root})
	expectFound(t, l, err, ":", ":d/", "d:", "d:a")
	if !maps.Equal(l.skipped, want) {
		t.Errorf("skipped %v, want %v", l.skipped, want)
	}
}

func TestUnreadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read everything")
	}
	root := t.TempDir()
	write(t, root, "closed/a", "listed/a")
	for dir, mode := range map[string]fs.FileMode{"closed": 0, "listed": 0o400} { // names only
		if err := os.Chmod(filepath.Join(root, dir), mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(filepath.Join(root, dir), 0o700) })
	}
	l, err := lookAll(t, looker{root: root})
	expectFound(t, l, err, ":", ":closed/", ":listed/")
	slices.Sort(l.unreadable)
	if !slices.Equal(l.unreadable, []string{"closed", "listed"}) {
		t.Errorf("unreadable: %q", l.unreadable)
	}
}

func TestBusy(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a")
	for quiet, busy := range map[time.Duration]bool{0: false, time.Hour: true} {
		l, err := lookAll(t, looker{root: root, quiet: quiet})
		if err != nil {
			t.Fatal(err)
		}
		if l.dirs[""]["a"].busy != busy {
			t.Errorf("quiet %v: busy is %t", quiet, !busy)
		}
	}
}

func TestCapitals(t *testing.T) {
	root := t.TempDir()
	write(t, root, "photo.jpg")
	rename(t, root, "photo.jpg", "Photo.jpg")
	l, err := lookAt(t, looker{root: root}, "photo.jpg")
	expectFound(t, l, err, ":", ":Photo.jpg")
}

func TestLookAt(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a", "d/b", "d/e/c", "other/x")
	for _, test := range []struct {
		paths, want []string
	}{
		{[]string{"a"}, []string{":", ":a", ":d/", ":other/"}},
		{[]string{""}, found(must(lookAll(t, looker{root: root})))},
		{[]string{"d/b"}, []string{"d:", "d:b", "d:e/"}},
		{[]string{"d/e", "d/b"}, []string{"d:", "d:b", "d:e/", "d/e:", "d/e:c"}},
		{[]string{"d"}, []string{":", ":a", ":d/", ":other/", "d:", "d:b", "d:e/", "d/e:", "d/e:c"}},
		// Only what's directly in a folder.
		{[]string{"/"}, []string{":", ":a", ":d/", ":other/"}},
		{[]string{"d/"}, []string{"d:", "d:b", "d:e/"}},
		{[]string{"d/", "d", "d/e/"}, []string{":", ":a", ":d/", ":other/", "d:", "d:b", "d:e/", "d/e:", "d/e:c"}},
		{[]string{"d/gone/f/"}, []string{"d:", "d:b", "d:e/"}},
		// The folder above says that they're gone.
		{[]string{"d/gone"}, []string{"d:", "d:b", "d:e/"}},
		{[]string{"d/gone/f/g"}, []string{"d:", "d:b", "d:e/"}},
		{[]string{"a/was/a/folder"}, []string{":", ":a", ":d/", ":other/"}},
	} {
		l, err := lookAt(t, looker{root: root}, test.paths...)
		expectFound(t, l, err, test.want...)
	}
}

func must(l look, err error) look {
	if err != nil {
		panic(err)
	}
	return l
}

func TestLookAtDoesntFollowLinks(t *testing.T) {
	outside, root := t.TempDir(), t.TempDir()
	write(t, outside, "d/secret")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	l, err := lookAt(t, looker{root: root}, "link/d/secret", "link")
	expectFound(t, l, err, ":")
}

func TestLookAtHidden(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".renao/incoming/x")
	l, err := lookAt(t, looker{root: root}, ".renao/incoming/x")
	expectFound(t, l, err, ":")
}

func TestOtherDevice(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a", "drive/x")
	var l look
	w, err := newWalk(t.Context(), looker{root: root}, l.add(t))
	if err != nil {
		t.Fatal(err)
	}
	w.elsewhere = func(info fs.FileInfo) bool { return info.Name() == "drive" }
	err = w.everything("")
	expectFound(t, l, err, ":", ":a", ":drive/")
	if l.skipped[""] != 1 {
		t.Errorf("skipped %v", l.skipped)
	}
	x := newIndex(t, newDatabase(t), root)
	files := []File{{1, "a", l.dirs[""]["a"].stat, None, "", false}, {2, "drive/x", stat(1), None, "", false}}
	apply(t, x, update{save: files})
	c := comparison{index: x, check: func() error { return nil }, batch: batchSize}
	if err := cmp.Or(c.add(t.Context(), listing{entries: l.dirs[""]}), c.finish(t.Context())); err != nil {
		t.Fatal(err)
	}
	got, err := x.all(t.Context())
	expectFiles(t, got, err, files...)
}

// Each folder is told about before the next one is listed, so that nobody has to
// remember them all.
func TestLooksOneFolderAtATime(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a/x", "b/x", "b/c/x")
	var order []string
	lk := looker{root: root, listing: func(dir string) { order = append(order, "list "+dir) }}
	err := lk.all(t.Context(), func(l listing) error {
		order = append(order, "tell "+l.dir)
		return nil
	})
	want := []string{"list ", "tell ", "list a", "tell a", "list b", "tell b", "list b/c", "tell b/c"}
	if err != nil || !slices.Equal(order, want) {
		t.Errorf("got %q, %v, want %q", order, err, want)
	}
	stop := errors.New("stop")
	if err := lk.all(t.Context(), func(listing) error { return stop }); err != stop {
		t.Errorf("got %v, want it to stop", err)
	}
}

// A folder that's renamed while it's listed still has its files.
func TestRenamedWhileListed(t *testing.T) {
	root := t.TempDir()
	write(t, root, "d/a/x", "d/b", "d/c")
	var l look
	w, err := newWalk(t.Context(), looker{root: root}, l.add(t))
	if err != nil {
		t.Fatal(err)
	}
	w.elsewhere = func(info fs.FileInfo) bool { // is asked about a, before b and c are looked at
		if info.Name() == "a" {
			rename(t, root, "d", "away")
		}
		return false
	}
	if _, err := w.list("d"); err != nil {
		t.Fatal(err)
	}
	expectFound(t, l, nil, "d:", "d:a/", "d:b", "d:c")
}

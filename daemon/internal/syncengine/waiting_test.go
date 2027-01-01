package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stuck returns what waits.
func stuck(t *testing.T, g *Group) (list []Unsent) {
	t.Helper()
	if err := g.Changes(t.Context(), true, func(_ string, files []Unsent) error {
		if len(files) == 0 || len(files) > changesAtOnce {
			t.Errorf("%d at once", len(files))
		}
		list = append(list, files...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return list
}

func stuckPaths(t *testing.T, g *Group) (list []string) {
	t.Helper()
	for _, f := range stuck(t, g) {
		list = append(list, fmt.Sprint(f.Path, ": ", f.Waiting))
	}
	return list
}

// waits makes a row wait.
func waits(change Change, why Reason) func(r *row) {
	return func(r *row) { r.Change, r.Waiting, r.RetryAt = change, why, 99 }
}

func TestStuck(t *testing.T) {
	tab := newTable(t)
	new := func(why Reason) func(r *row) {
		return func(r *row) { waits(Added, why)(r); r.ServerFile, r.ServerVersion = "", "" }
	}
	tab.add("a/changed", func(r *row) { r.Change = Edited })
	tab.add("a/closed", waits(Edited, Unreadable))
	tab.add("a/deleted", func(r *row) { r.Change = Deleted }, "iMac", "Mini")
	tab.add("a/full", func(r *row) { waits(Edited, StorageFull)(r); r.Stat.Size, r.Kept = 700, 300 })
	tab.add("a/large", waits(Edited, TooLarge))
	tab.add("a/photo.JPG", new(NameTaken))
	tab.add("a/Photo.jpg", nil)
	tab.add("b/moved here", func(r *row) { r.Change, r.MovedFrom = Moved, "b/was here" })
	tab.add("b/WAS HERE", new(NameTaken))
	tab.add("b/École", new(NameTaken))
	tab.add("b/unknown", new(NameTaken))
	tab.add("c/two", nil, "iMac", "Mini")
	tab.add("c/two, edited again", func(r *row) { onSide(r); r.Change = Edited }, "iMac", "Mini")
	tab.add("c/two, and it waits", func(r *row) { waits(Edited, Unreadable)(r); r.Kept = 5 }, "iMac", "Mini")
	photo := rowAt(t, tab.index, "a/Photo.jpg")
	if err := tab.atOnce(t.Context(), func(tx *sql.Tx) error {
		for i, one := range []struct {
			path   string
			why    Reason
			behind int64
		}{{"b/e\u0301cole", Queued, 0}, {"d/failing", Failing, 0}, {"d/later", Outdated, 0}, {"d/none", "", 0}, {"a/PHOTO.jpg", NameTaken, photo.ID}, {"d/folder", NameTaken, 0}} {
			r := Remote{Change: int64(i + 1), FileID: fmt.Sprint("new ", i), VersionID: "v", Path: one.path, Size: 40}
			if err := errors.Join(tab.keep(t.Context(), tx, r), tab.hold(t.Context(), tx, int64(i+1), one.why, one.behind, 77)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e := newEngine(tab.db, tab.folder, fast, func(State) {})
	e.leftOut.unreadable = map[string]bool{"z": true, "secret/one": true}
	if err := e.update(t.Context()); err != nil {
		t.Fatal(err)
	}
	tab.group.engines[tab.folder.ID] = e

	here := func(path string, why Reason) Unsent {
		return Unsent{File: File{Path: path, Change: Edited, Stat: Stat{Size: 1}}, Waiting: why, RetryAt: 99}
	}
	taken := func(path, other string) Unsent {
		one := here(path, NameTaken)
		one.Change, one.Other = Added, other
		return one
	}
	two := func(path string, computer string) Unsent {
		return Unsent{File: File{Path: path, Change: Edited, Stat: Stat{Size: 1}}, Waiting: Outdated, Computers: []string{computer}}
	}
	there := func(path string, why Reason, other string) Unsent {
		return Unsent{File: File{Path: path, Change: Download, Stat: Stat{Size: 40}}, Waiting: why, RetryAt: 77, Other: other}
	}
	closed := func(path string) Unsent { return Unsent{File: File{Path: path, Change: Closed}, Waiting: Unreadable} }
	full := here("a/full", StorageFull)
	full.Stat.Size, full.Kept = 700, 300
	want := []Unsent{here("a/closed", Unreadable), full, here("a/large", TooLarge), taken("a/photo.JPG", "a/PHOTO.jpg"),
		taken("b/WAS HERE", "b/was here"), taken("b/unknown", ""), taken("b/École", "b/e\u0301cole"),
		two("c/two", "Mini"), two("c/two, and it waits", "Mini"), two("c/two, edited again", "iMac"),
		there("d/failing", Failing, ""), there("a/PHOTO.jpg", NameTaken, "a/Photo.jpg"), there("d/folder", NameTaken, ""),
		closed("secret/one"), closed("z")}
	got := stuck(t, tab.group)
	for i := range got {
		got[i].ID, got[i].Stat.Inode = 0, 0
	}
	if !reflect.DeepEqual(got, want) {
		for i := range max(len(got), len(want)) {
			if i >= len(got) || i >= len(want) || !reflect.DeepEqual(got[i], want[i]) {
				t.Errorf("%d: got %+v\nwant %+v", i, got[min(i, len(got)-1)], want[min(i, len(want)-1)])
			}
		}
	}
}

// Finding out who has a name takes one pass over all files, and not one for each that waits.
func TestStuckMany(t *testing.T) {
	const many = 10_000
	tab := newTable(t)
	// In one go, because one by one takes longer than what's tested.
	if _, err := tab.db.ExecContext(t.Context(), `
		WITH RECURSIVE n (i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i + 1 < ?)
		INSERT INTO files (folder_id, dir, name, size, modified_ns, inode, executable, change, waiting, server_file, server_version)
			SELECT ?, 'd', printf('there %05d', i), 1, 1, 1, 0, 'none', '', 'f' || i, 'v' FROM n
			UNION ALL SELECT ?, 'd', printf('There %05d', i), 1, 1, 1, 0, 'added', 'name_taken', '', '' FROM n`,
		many, tab.folder.ID, tab.folder.ID); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	list := stuck(t, tab.group)
	if took := time.Since(began); took > time.Minute { // a pass for each takes many, and one for all less than a second
		t.Errorf("it took %v", took)
	}
	if len(list) != many {
		t.Fatalf("got %d", len(list))
	}
	for _, f := range list {
		if f.Other != strings.Replace(f.Path, "T", "t", 1) {
			t.Fatalf("%s: it's %q", f.Path, f.Other)
		}
	}
}

func TestNameKey(t *testing.T) {
	for _, pair := range [][2]string{{"a/B.jpg", "A/b.JPG"}, {"É", "e\u0301"}, {"straße", "STRASSE"}, {"", ""}} {
		if nameKey(pair[0]) != nameKey(pair[1]) {
			t.Errorf("%q and %q are other files", pair[0], pair[1])
		}
	}
	if nameKey("a b") == nameKey("ab") || nameKey("é") == nameKey("e") {
		t.Error("other names are the same")
	}
}

// What was sent of a file before it was given up is known, and stays known until the file changes.
func TestKept(t *testing.T) {
	t.Parallel()
	const size = 20 << 20
	server := newMemoryServer(t)
	c := newComputer(t, server)
	c.write("d/large", string(randomBytes(3, size)))
	var sent atomic.Int64
	server.sending = func(context.Context, []byte) error {
		if sent.Add(1) > 9 {
			return ErrRefused
		}
		return nil
	}
	c.start()
	var kept int64
	eventually(t, "it's given up", func() bool {
		list := stuck(t, c.group)
		if len(list) == 1 && list[0].Waiting == Failing {
			kept = list[0].Kept
		}
		return kept > 0
	})
	if kept < 1<<20 || kept >= size {
		t.Errorf("%d bytes are kept", kept)
	}
	c.stop()
	if r := rowAt(t, c.index(), "d/large"); r.Kept != kept {
		t.Errorf("then it's %d", r.Kept)
	}
	c.write("d/large", "something else")
	lookOnly(t, c.db, c.folder)
	if r := rowAt(t, c.index(), "d/large"); r.Kept != 0 {
		t.Errorf("%d bytes are kept of what's new", r.Kept)
	}
}

func TestTryNow(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"old": "old"})
	server.setFull(true)
	a.stop()
	a.write("d/one", "one")
	a.write("d/e/two", "two")
	a.write("de", "three")
	closed := filepath.Join(a.folder.Path, "closed")
	a.write("closed/four", "four")
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(closed, 0o700) })
	if os.Getuid() == 0 {
		t.Skip("root can read everything")
	}
	a.start()
	expectStuck := func(what string, want ...string) {
		t.Helper()
		var got []string
		eventually(t, fmt.Sprintf("%s: %q", what, want), func() bool { got = stuckPaths(t, a.group); return slices.Equal(got, want) })
	}
	expectStuck("all wait", "de: storage_full", "d/one: storage_full", "d/e/two: storage_full", "closed: unreadable")
	tryNow := func(path string) {
		t.Helper()
		if err := a.group.TryNow(t.Context(), path); err != nil {
			t.Fatal(err)
		}
	}
	expectQuiet(t, server)
	before := server.asked()
	tryNow(a.folder.Path)
	eventually(t, "it's tried", func() bool { return server.asked() > before })
	expectQuiet(t, server)
	expectStuck("it's still full", "de: storage_full", "d/one: storage_full", "d/e/two: storage_full", "closed: unreadable")

	server.setFull(false)
	expectQuiet(t, server) // by itself it waits for an hour
	tryNow(a.folder.Path + "/d/e/two")
	expectStuck("one file", "de: storage_full", "d/one: storage_full", "closed: unreadable")
	tryNow(a.folder.Path + "/d")
	expectStuck("a folder", "de: storage_full", "closed: unreadable")
	if err := os.Chmod(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	tryNow("")
	want := map[string]string{"old": "old", "d/one": "one", "d/e/two": "two", "de": "three", "closed/four": "four"}
	expectAgreed(t, server, want, a, b)

	for path, want := range map[string]error{t.TempDir(): ErrNoFolder, "d/one": ErrNoFolder, a.folder.Path + "/d/one": nil, a.folder.Path + "/nothing": nil} {
		if err := a.group.TryNow(t.Context(), path); err != want {
			t.Errorf("%s: got %v", path, err)
		}
	}
}

func TestTryDownloadNow(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"d/x": "old"})
	if os.Getuid() == 0 {
		t.Skip("root can write everywhere")
	}
	dir := filepath.Join(b.folder.Path, "d")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	a.write("d/new", "new")
	eventually(t, "it can't be saved", func() bool { return slices.Equal(stuckPaths(t, b.group), []string{"d/new: unwritable"}) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := b.group.TryNow(t.Context(), dir+"/new"); err != nil {
		t.Fatal(err)
	}
	expectAgreed(t, server, map[string]string{"d/x": "old", "d/new": "new"}, a, b)
}

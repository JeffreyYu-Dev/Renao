package syncengine

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

var fast = timing{
	quiet:      200 * time.Millisecond,
	longest:    time.Minute,
	marker:     20 * time.Millisecond,
	everything: time.Hour, // events have to be enough
	unwatched:  time.Hour,

	retry:        5 * time.Millisecond,
	longestRetry: 100 * time.Millisecond,
}

// newFolder makes a folder with a marker, and adds it to db.
func newFolder(t *testing.T, db *sql.DB) Folder {
	t.Helper()
	folder := Folder{Path: filepath.Join(t.TempDir(), "folder")}
	if err := os.Mkdir(folder.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	marker, err := MakeMarker(folder.Path)
	if err != nil {
		t.Fatal(err)
	}
	folder.Marker = marker
	folder.ID = newIndex(t, db, folder.Path).folder
	return folder
}

// states is what an engine reported.
type states struct {
	mu   sync.Mutex
	last State
}

func (s *states) report(state State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state.revision, state.syncedAt = 0, 0 // others test these
	s.last = state
}

func (s *states) phase() Phase {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last.Phase
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened: ", what)
		}
	}
}

// startEngine runs an engine until stop, and returns once it has looked at everything.
func startEngine(t *testing.T, db *sql.DB, folder Folder) (s *states, stop func()) {
	t.Helper()
	return startEngineWith(t, db, folder, fast)
}

func startEngineWith(t *testing.T, db *sql.DB, folder Folder, times timing) (s *states, stop func()) {
	t.Helper()
	s = &states{}
	e := newEngine(db, folder, times, s.report)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.run(ctx)
	}()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	eventually(t, "the first look", func() bool { return s.phase() == Watching })
	return s, stop
}

// changes lists what changed, such as "moved b from a".
func changes(t *testing.T, x index) map[string]bool {
	t.Helper()
	files, err := x.all(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]bool{}
	for _, f := range files {
		if f.Change == None {
			continue
		}
		line := string(f.Change) + " " + f.Path
		if f.MovedFrom != "" {
			line += " from " + f.MovedFrom
		}
		all[line] = true
	}
	return all
}

func expectChanges(t *testing.T, x index, want ...string) {
	t.Helper()
	wanted := map[string]bool{}
	for _, line := range want {
		wanted[line] = true
	}
	var got map[string]bool
	for range 1000 {
		if got = changes(t, x); maps.Equal(got, wanted) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("got %v, want %v", got, wanted)
}

// agree makes everything count as uploaded.
func agree(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`
		DELETE FROM files WHERE change = 'deleted';
		UPDATE files SET change = 'none', moved_from = ''`); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, root, name string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
}

// change does one of everything. It needs the files in changeNeeds.
func change(t *testing.T, root string) (want []string) {
	t.Helper()
	write(t, root, "add", "new/deep/add")
	if err := os.WriteFile(filepath.Join(root, "edit"), []byte("something longer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "script"), 0o700); err != nil {
		t.Fatal(err)
	}
	rename(t, root, "move", "moved")
	rename(t, root, "old", "renamed")
	remove(t, root, "delete")
	return []string{"added add", "added new/deep/add", "edited edit", "edited script", "moved moved from move",
		"moved renamed/deep/file from old/deep/file", "deleted delete"}
}

var changeNeeds = []string{"keep", "edit", "script", "move", "delete", "old/deep/file"}

func TestNoticesWhileRunning(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	x := index{db, folder.ID}
	startEngine(t, db, folder)
	write(t, folder.Path, changeNeeds...)
	expectChanges(t, x, "added keep", "added edit", "added script", "added move", "added delete", "added old/deep/file")
	agree(t, db)
	expectChanges(t, x, change(t, folder.Path)...)
}

func TestNoticesWhileStopped(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	x := index{db, folder.ID}
	write(t, folder.Path, changeNeeds...)
	_, stop := startEngine(t, db, folder)
	expectChanges(t, x, "added keep", "added edit", "added script", "added move", "added delete", "added old/deep/file")
	stop()
	agree(t, db)
	want := change(t, folder.Path)
	startEngine(t, db, folder)
	expectChanges(t, x, want...)
}

// Another folder takes the place of one, with other files deep inside.
func TestFolderSwapped(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	x := index{db, folder.ID}
	write(t, folder.Path, "app/lib/one", "next/lib/two")
	startEngine(t, db, folder)
	expectChanges(t, x, "added app/lib/one", "added next/lib/two")
	agree(t, db)
	rename(t, folder.Path, "app", "before")
	rename(t, folder.Path, "next", "app")
	expectChanges(t, x, "moved before/lib/one from app/lib/one", "moved app/lib/two from next/lib/two")
}

// The same, while so much else happens that files make way for their folders.
func TestFolderSwappedInACrowd(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	x := index{db, folder.ID}
	write(t, folder.Path, "app/lib/one", "next/lib/two", "crowd/x")
	startEngine(t, db, folder)
	expectChanges(t, x, "added app/lib/one", "added next/lib/two", "added crowd/x")
	agree(t, db)
	want := []string{"moved before/lib/one from app/lib/one", "moved app/lib/two from next/lib/two"}
	for i := range 2 * maxFiles {
		name := fmt.Sprint("crowd/", i)
		write(t, folder.Path, name)
		want = append(want, "added "+name)
		if i == maxFiles/2 {
			rename(t, folder.Path, "app", "before")
			rename(t, folder.Path, "next", "app")
		}
	}
	expectChanges(t, x, want...)
}

// Only the time says that a file changed, such as after unpacking an older one.
func TestTouched(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	x := index{db, folder.ID}
	write(t, folder.Path, "a")
	startEngine(t, db, folder)
	expectChanges(t, x, "added a")
	agree(t, db)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(folder.Path, "a"), old, old); err != nil {
		t.Fatal(err)
	}
	expectChanges(t, x, "edited a")
}

func TestCopyIsOneChange(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	x := index{db, folder.ID}
	startEngine(t, db, folder)
	f, err := os.Create(filepath.Join(folder.Path, "big"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	last := time.Now()
	for range 40 {
		if time.Since(last) >= fast.quiet {
			t.Skip("this computer is too busy to keep writing")
		}
		if got := changes(t, x); len(got) > 0 {
			t.Fatalf("too early: %v", got)
		}
		if _, err := f.Write(bytes.Repeat([]byte("x"), 1000)); err != nil {
			t.Fatal(err)
		}
		last = time.Now()
		time.Sleep(fast.quiet / 10)
	}
	expectChanges(t, x, "added big")
	files, err := x.all(t.Context())
	if err != nil || files[0].Stat.Size != 40_000 {
		t.Errorf("got %+v, %v", files, err)
	}
}

// A log that never rests is taken as it is after a while.
func TestAlwaysChanging(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	times := fast
	times.quiet, times.longest = 50*time.Millisecond, 300*time.Millisecond
	ctx, stop := context.WithCancel(t.Context())
	var running sync.WaitGroup
	defer running.Wait()
	defer stop()
	running.Go(func() {
		for i := 0; ctx.Err() == nil; i++ {
			os.WriteFile(filepath.Join(folder.Path, "log"), fmt.Append(nil, i), 0o600)
			time.Sleep(5 * time.Millisecond)
		}
	})
	running.Go(func() { newEngine(db, folder, times, func(State) {}).run(ctx) })
	expectChanges(t, index{db, folder.ID}, "added log")
}

func TestManyFiles(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	x := index{db, folder.ID}
	startEngine(t, db, folder)
	const files = 20_000
	var writing sync.WaitGroup
	for d := range 20 {
		writing.Go(func() {
			dir := filepath.Join(folder.Path, fmt.Sprint(d))
			os.Mkdir(dir, 0o700)
			for i := range files / 20 {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte("x"), 0o600); err != nil {
					t.Error(err)
				}
			}
		})
	}
	writing.Wait()
	eventually(t, "all files", func() bool {
		n, err := x.count(t.Context())
		return err == nil && n == files
	})
}

func TestAway(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	x := index{db, folder.ID}
	write(t, folder.Path, "a", "d/b")
	s, _ := startEngine(t, db, folder)
	expectChanges(t, x, "added a", "added d/b")
	agree(t, db)

	drive := folder.Path + " on a drive"
	if err := os.Rename(folder.Path, drive); err != nil {
		t.Fatal(err)
	}
	eventually(t, "away", func() bool { return s.phase() == Away })
	if err := os.Mkdir(folder.Path, 0o700); err != nil { // as Linux leaves one
		t.Fatal(err)
	}
	time.Sleep(5 * fast.marker)
	if s.phase() != Away || len(changes(t, x)) > 0 {
		t.Errorf("an empty folder took its place: phase %v, changes %v", s.phase(), changes(t, x))
	}
	remove(t, folder.Path, "")
	write(t, drive, "c")
	if err := os.Rename(drive, folder.Path); err != nil {
		t.Fatal(err)
	}
	eventually(t, "back", func() bool { return s.phase() == Watching })
	expectChanges(t, x, "added c")
	write(t, folder.Path, "later")
	expectChanges(t, x, "added c", "added later")
}

// startSlowEngine runs an engine that only hears from the system that its folder went away.
func startSlowEngine(t *testing.T, db *sql.DB, folder Folder) *states {
	t.Helper()
	times := fast
	times.marker = time.Hour
	s, _ := startEngineWith(t, db, folder, times)
	return s
}

func TestAwayAtOnce(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	s := startSlowEngine(t, db, folder)
	if err := os.Rename(folder.Path, folder.Path+" on a drive"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "away", func() bool { return s.phase() == Away })
}

// halfway makes a folder where a lot has changed since it was looked at, and an engine
// that calls cut after a number of steps, such as listing a folder or saving a file.
func halfway(t *testing.T, steps int, cut func(*engine)) (*engine, []string) {
	t.Helper()
	db := newDatabase(t)
	folder := newFolder(t, db)
	write(t, folder.Path, changeNeeds...)
	write(t, folder.Path, "one/a", "two/b")
	times := fast
	times.quiet = 0
	e := newEngine(db, folder, times, func(State) {})
	e.batch = 1
	if _, err := e.look(t.Context(), nil, true); err != nil {
		t.Fatal(err)
	}
	agree(t, db)
	want := change(t, folder.Path)
	rename(t, folder.Path, "one", "three") // so that one is two, and two is three
	rename(t, folder.Path, "two", "one")
	want = append(want, "moved three/a from one/a", "moved one/b from two/b")
	e.looked = func() {
		if steps--; steps == 0 {
			cut(e)
		}
	}
	return e, want
}

// everyStep runs test for each step that a look has, until cut wasn't called anymore.
func everyStep(t *testing.T, test func(t *testing.T, step int) (cut bool)) {
	step := 1
	for cut := true; cut; step++ {
		t.Run(fmt.Sprint("step ", step), func(t *testing.T) { cut = test(t, step) })
	}
	if step < 15 {
		t.Errorf("only %d steps, so files weren't saved one by one", step)
	}
}

// Whenever the folder goes away during a look, nothing changes in the table anymore.
func TestAwayDuringLook(t *testing.T) {
	everyStep(t, func(t *testing.T, step int) bool {
		var before map[string]bool
		e, _ := halfway(t, step, func(e *engine) {
			remove(t, e.folder.Path, hidden)
			before = changes(t, e.index)
		})
		_, err := e.look(t.Context(), nil, true)
		if before == nil {
			return false
		}
		if err != errAway {
			t.Errorf("got %v, want errAway", err)
		}
		if got := changes(t, e.index); !maps.Equal(got, before) {
			t.Errorf("got %v, and before %v", got, before)
		}
		return true
	})
}

// A drive that's gone leaves an empty folder, and the look finds out after listing it.
func TestEmptyDuringLook(t *testing.T) {
	e, _ := halfway(t, 0, nil)
	e.looker.listing = func(dir string) {
		if dir == "" {
			remove(t, e.folder.Path, "")
			if err := os.Mkdir(e.folder.Path, 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := e.look(t.Context(), nil, true); err != errAway {
		t.Errorf("got %v, want errAway", err)
	}
	expectChanges(t, e.index)
}

// Whenever a look stops, the next one still finds everything, moves too.
func TestStoppedDuringLook(t *testing.T) {
	everyStep(t, func(t *testing.T, step int) (cut bool) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		e, want := halfway(t, step, func(*engine) { stop(); cut = true })
		if _, err := e.look(ctx, nil, true); (err != nil) != cut {
			t.Errorf("stopped is %t, but got %v", cut, err)
		}
		if _, err := e.look(t.Context(), nil, true); err != nil {
			t.Fatal(err)
		}
		wanted := map[string]bool{}
		for _, line := range want {
			wanted[line] = true
		}
		if got := changes(t, e.index); !maps.Equal(got, wanted) {
			t.Errorf("got %v, want %v", got, wanted)
		}
		return cut
	})
}

// Once the system says that the folder went away, a look can't be trusted, even if the
// folder is back already.
func TestAwayAndBackDuringLook(t *testing.T) {
	e, _ := halfway(t, 3, func(e *engine) {
		gone := make(chan struct{})
		close(gone)
		e.gone = gone
	})
	if _, err := e.look(t.Context(), nil, true); err != errAway {
		t.Errorf("got %v, want errAway", err)
	}
}

func TestState(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	write(t, folder.Path, "a", "d/b", "closed/c")
	link := filepath.Join(folder.Path, "d", "link")
	if err := os.Symlink("b", link); err != nil {
		t.Fatal(err)
	}
	closed := filepath.Join(folder.Path, "closed")
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(closed, 0o700) })
	want := State{Folder: folder, Phase: Watching, Changes: 2, Skipped: 1, Unreadable: 1, ToUploadBytes: int64(len("a" + "d/b"))}
	if os.Getuid() == 0 {
		want.Changes, want.Unreadable, want.ToUploadBytes = 3, 0, want.ToUploadBytes+int64(len("closed/c"))
	}
	s, _ := startEngine(t, db, folder)
	is := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.last == want
	}
	eventually(t, fmt.Sprintf("%+v", want), is)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	want.Skipped = 0
	eventually(t, "the link is gone", is)

	if err := os.Symlink("b", link); err != nil {
		t.Fatal(err)
	}
	want.Skipped = 1
	eventually(t, "the link is back", is)
	remove(t, folder.Path, "d")
	want.Skipped, want.Changes, want.ToUploadBytes = 0, want.Changes-1, want.ToUploadBytes-int64(len("d/b"))
	eventually(t, "its folder is gone", is)
}

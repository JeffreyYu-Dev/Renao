package syncengine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"uuid"
)

// disk lists the files in root with their contents.
func disk(t *testing.T, root string) map[string]string {
	t.Helper()
	files, err := readDisk(root)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// readDisk fails if something changes at that moment.
func readDisk(root string) (map[string]string, error) {
	files := map[string]string{}
	err := fs.WalkDir(os.DirFS(root), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == hidden {
			return fs.SkipDir
		}
		if !d.IsDir() {
			content, err := os.ReadFile(filepath.Join(root, p))
			files[p] = string(content)
			return err
		}
		return nil
	})
	return files, err
}

// After any changes, looked at whenever, the table equals the folder. And what it says
// about the changes turns what the server knew into what's there now.
func TestRandom(t *testing.T) {
	for seed := range uint64(200) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			testRandom(t, rand.New(rand.NewPCG(seed, 0)))
		})
	}
}

// randomChange does something to the files in root, and returns the paths that have events.
func randomChange(r *rand.Rand, root string, i int) (touched []string) {
	somewhere := func() string { // few names, so that they often meet
		p := ""
		for range 1 + r.IntN(3) {
			p = path.Join(p, string(rune('a'+r.IntN(4))))
		}
		return p
	}
	from, to := somewhere(), somewhere()
	full := func(p string) string { return filepath.Join(root, p) }
	switch r.IntN(6) {
	case 0, 1: // add or edit
		if os.MkdirAll(filepath.Dir(full(to)), 0o700) == nil {
			os.WriteFile(full(to), fmt.Appendf(nil, "%*d", 1+r.IntN(20), i), 0o600)
		}
		for p := to; p != ""; p = parent(p) { // new folders have events too
			touched = append(touched, p)
		}
		return touched
	case 2: // rename or move, maybe over another
		os.Rename(full(from), full(to))
	case 3:
		os.RemoveAll(full(from))
	case 4: // swap
		os.Rename(full(from), full("swap"))
		os.Rename(full(to), full(from))
		os.Rename(full("swap"), full(to))
		touched = append(touched, "swap")
	case 5: // save as editors do
		if info, err := os.Lstat(full(to)); err == nil && info.Mode().IsRegular() {
			os.WriteFile(full("temporary"), fmt.Append(nil, "new", i), 0o600)
			os.Rename(full("temporary"), full(to))
			touched = append(touched, "temporary")
		}
	}
	return append(touched, from, to)
}

func testRandom(t *testing.T, r *rand.Rand) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	root, x := folder.Path, index{db, folder.ID}
	times := fast
	times.quiet = 0
	e := newEngine(db, folder, times, func(State) {})
	e.batch = 1 + r.IntN(5)
	look := func(paths []string, all bool) {
		t.Helper()
		if again, err := e.look(t.Context(), paths, all); err != nil || len(again) > 0 {
			t.Fatalf("again %q, %v", again, err)
		}
	}

	var touched []string
	step := func(i int) { touched = append(touched, randomChange(r, root, i)...) }

	for i := range 30 {
		step(i)
	}
	look(nil, true)
	agree(t, db)
	touched = nil
	before := disk(t, root)
	known := map[int64]string{} // what the server calls each file
	files, err := x.all(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		known[f.ID] = f.Path
	}

	for i := range 100 {
		step(i)
		switch r.IntN(20) {
		case 0, 1, 2:
			look(touched, false)
			touched = nil
		case 3: // it stops halfway, and starts again as the daemon does
			ctx, stop := context.WithCancel(t.Context())
			steps := r.IntN(15)
			e.looked = func() {
				if steps--; steps < 0 {
					stop()
				}
			}
			e.look(ctx, touched, r.IntN(2) == 0)
			stop()
			e.looked = func() {}
			look(nil, true)
			touched = nil
		}
	}
	look(touched, false)

	now := disk(t, root)
	server := maps.Clone(before)
	files, err = x.all(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var there []string
	for _, f := range files { // first take away, then put, as names may be swapped
		if f.Change != Deleted {
			there = append(there, f.Path)
		}
		old, had := known[f.ID]
		if had != (f.Change != Added) {
			t.Errorf("%+v, but the server knew it is %t", f, had)
		}
		if had && f.MovedFrom != "" && f.MovedFrom != old {
			t.Errorf("%+v was %s", f, old)
		}
		if had && f.MovedFrom == "" && f.Path != old {
			t.Errorf("%+v was %s, and doesn't say so", f, old)
		}
		if f.Change == Deleted || f.MovedFrom != "" {
			delete(server, old)
		}
	}
	for _, f := range files {
		switch f.Change {
		case Added, Edited:
			server[f.Path] = now[f.Path]
		case Moved:
			server[f.Path] = before[f.MovedFrom]
		}
	}
	slices.Sort(there)
	if want := slices.Sorted(maps.Keys(now)); !slices.Equal(there, want) {
		t.Errorf("the table has %q\nthe folder has %q", there, want)
	}
	if !maps.Equal(server, now) {
		t.Errorf("the server would have %q\nthe folder has %q", server, now)
	}

	look(nil, true) // and there's nothing left to find
	again, err := x.all(t.Context())
	slices.SortFunc(files, func(a, b File) int { return cmp.Compare(a.Path, b.Path) })
	expectFiles(t, again, err, files...)
}

// Whatever happens to the files, the daemon and the network, and whenever, in the end the
// server has exactly what's in the folder, and nothing that never was.
func TestRandomUploads(t *testing.T) {
	seeds := uint64(500)
	if raceEnabled {
		seeds = 30 // it makes the database very slow
	}
	for seed := range seeds {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			testRandomUploads(t, rand.New(rand.NewPCG(seed, 2)))
		})
	}
}

func testRandomUploads(t *testing.T, r *rand.Rand) {
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	folder.Library = testLibrary
	var (
		mu      sync.Mutex // chunks are sent at the same time
		s       *sender    // for small files
		large   *sender    // for files over 10 bytes, at the same time
		changed int
		ever    = map[string]bool{} // all contents that were on disk
		calm    bool
		kill    = func() {}
	)
	change := func() {
		randomChange(r, folder.Path, changed)
		changed++
		for _, content := range disk(t, folder.Path) {
			ever[content] = true
		}
	}
	look := func() {
		if again, err := s.look(t.Context(), nil, true); err != nil || len(again) > 0 {
			t.Errorf("again %q, %v", again, err)
		}
	}
	trouble := func(string) error {
		mu.Lock()
		defer mu.Unlock()
		switch n := r.IntN(30); {
		case calm:
		case n < 2:
			return errors.New("no answer")
		case n == 2: // it ran out
			server.mu.Lock()
			clear(server.uploads)
			server.mu.Unlock()
		case n < 5: // while the server is being asked
			change()
			look()
		}
		return nil
	}
	server.before, server.after = trouble, trouble
	start := func() { // as the daemon does
		times := fast
		times.quiet = 0
		e := newEngine(db, folder, times, func(State) {})
		e.batch = 1 + r.IntN(5)
		e.step = func(string) {
			mu.Lock()
			defer mu.Unlock()
			if calm {
				return
			}
			switch r.IntN(12) {
			case 0:
				kill()
			case 1, 2:
				change()
			case 3:
				change()
				look()
			}
		}
		lanes := newUploads(server, nil, Limits{AtOnce: 1 + r.IntN(4)}).lanes
		for i, to := range []**sender{&s, &large} {
			lanes[i].limit = 10
			*to = &sender{uploader: newUploader(e, server, uuid.MustParse(testLibrary), testKeys(t), lanes[i]), wake: make(chan struct{}, 1)}
		}
		look()
	}

	start()
	for range 40 {
		for range r.IntN(4) {
			change()
		}
		if r.IntN(3) > 0 {
			look()
		}
		ctx, stop := context.WithCancel(t.Context())
		kill = stop
		var both sync.WaitGroup
		both.Go(func() { large.everything(ctx) })
		s.everything(ctx)
		both.Wait()
		if ctx.Err() != nil {
			start()
		}
		stop()
		if r.IntN(5) == 0 {
			rewind(t, s.index) // an hour later
		}
	}

	calm = true
	for range 10 {
		look()
		rewind(t, s.index)
		if err := errors.Join(s.everything(t.Context()), large.everything(t.Context())); err != nil {
			t.Fatal(err)
		}
		if len(changes(t, s.index)) == 0 {
			break
		}
	}
	if left := changes(t, s.index); len(left) > 0 {
		rows, _ := s.index.rows(t.Context(), `change <> 'none'`)
		t.Errorf("not everything was sent: %+v", rows)
	}
	expectSame(t, server, folder)
	for _, file := range server.files {
		for _, version := range file.history {
			if !ever[string(version.content)] {
				t.Errorf("%s once had %q, which never was on disk", file.path, version.content)
			}
		}
	}
	files, err := s.index.rows(t.Context(), `true`)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if there := server.files[f.ServerFile]; there == nil || there.path != f.Path || there.newest().id != f.ServerVersion || f.Sending {
			t.Errorf("%+v isn't what the server has: %+v", f, there)
		}
	}
}

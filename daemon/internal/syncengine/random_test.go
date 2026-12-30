package syncengine

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"
)

// disk lists the files in root with their contents.
func disk(t *testing.T, root string) map[string]string {
	t.Helper()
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
	if err != nil {
		t.Fatal(err)
	}
	return files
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
	somewhere := func() string { // few names, so that they often meet
		p := ""
		for range 1 + r.IntN(3) {
			p = path.Join(p, string(rune('a'+r.IntN(4))))
		}
		return p
	}
	step := func(i int) {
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
			return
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
		touched = append(touched, from, to)
	}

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

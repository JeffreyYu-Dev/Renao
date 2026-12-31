package syncengine

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"testing"
)

// stat makes a Stat that differs from that of every other n.
func stat(n int64) Stat { return Stat{Size: n, ModifiedNS: n, Inode: n} }

func TestCompare(t *testing.T) {
	type (
		files  = []File
		folder = map[string]entry
		dirs   = map[string]map[string]entry
		update = struct {
			save   files // what's new in the table, without an id if the file is new
			remove []int64
			again  []string
		}
	)
	dir := entry{dir: true}
	file := func(n int64) entry { return entry{stat: stat(n)} }
	busy := func(n int64) entry { return entry{stat: stat(n), busy: true} }
	edited := func(inode int64) Stat { return Stat{Size: 99, ModifiedNS: 99, Inode: inode} }

	for _, test := range []struct {
		name  string
		files files
		dirs  dirs
		want  update
	}{
		{"nothing", nil, dirs{"": {}}, update{}},
		{"the same", files{{1, "a", stat(1), None, "", false}}, dirs{"": {"a": file(1)}}, update{}},
		{"still added", files{{1, "a", stat(1), Added, "", false}}, dirs{"": {"a": file(1)}}, update{}},
		{"new", nil, dirs{"": {"b": file(2), "a": file(1)}},
			update{save: files{{0, "a", stat(1), Added, "", false}, {0, "b", stat(2), Added, "", false}}}},
		{"new, in a folder", nil, dirs{"": {"d": dir}, "d": {"a": file(1)}},
			update{save: files{{0, "d/a", stat(1), Added, "", false}}}},

		{"edited", files{{1, "a", stat(1), None, "", false}}, dirs{"": {"a": {stat: edited(1)}}},
			update{save: files{{1, "a", edited(1), Edited, "", false}}}},
		{"added, then edited", files{{1, "a", stat(1), Added, "", false}}, dirs{"": {"a": {stat: edited(1)}}},
			update{save: files{{1, "a", edited(1), Added, "", false}}}},
		{"moved, then edited", files{{1, "b", stat(1), Moved, "a", false}}, dirs{"": {"b": {stat: edited(1)}}},
			update{save: files{{1, "b", edited(1), Edited, "a", false}}}},
		{"deleted, then back", files{{1, "a", stat(1), Deleted, "", false}}, dirs{"": {"a": file(1)}},
			update{save: files{{1, "a", stat(1), Edited, "", false}}}},

		{"deleted", files{{1, "a", stat(1), None, "", false}}, dirs{"": {}},
			update{save: files{{1, "a", stat(1), Deleted, "", false}}}},
		{"still deleted", files{{1, "a", stat(1), Deleted, "", false}}, dirs{"": {}}, update{}},
		{"added, then deleted", files{{1, "a", stat(1), Added, "", false}}, dirs{"": {}}, update{remove: []int64{1}}},
		{"moved, then deleted", files{{1, "b", stat(1), Moved, "a", false}}, dirs{"": {}},
			update{save: files{{1, "b", stat(1), Deleted, "a", false}}}},

		{"moved", files{{1, "a", stat(1), None, "", false}}, dirs{"": {"b": file(1)}},
			update{save: files{{1, "b", stat(1), Moved, "a", false}}}},
		{"added, then moved", files{{1, "a", stat(1), Added, "", false}}, dirs{"": {"b": file(1)}},
			update{save: files{{1, "b", stat(1), Added, "", false}}}},
		{"edited, then moved", files{{1, "a", stat(1), Edited, "", false}}, dirs{"": {"b": file(1)}},
			update{save: files{{1, "b", stat(1), Edited, "a", false}}}},
		{"moved again", files{{1, "b", stat(1), Moved, "a", false}}, dirs{"": {"c": file(1)}},
			update{save: files{{1, "c", stat(1), Moved, "a", false}}}},
		{"moved back", files{{1, "b", stat(1), Moved, "a", false}}, dirs{"": {"a": file(1)}},
			update{save: files{{1, "a", stat(1), None, "", false}}}},
		{"edited, then moved back", files{{1, "b", stat(1), Edited, "a", false}}, dirs{"": {"a": file(1)}},
			update{save: files{{1, "a", stat(1), Edited, "", false}}}},
		{"moved and edited at once", files{{1, "a", stat(1), None, "", false}}, dirs{"": {"b": {stat: edited(1)}}},
			update{save: files{{1, "a", stat(1), Deleted, "", false}, {0, "b", edited(1), Added, "", false}}}},
		{"a deleted file isn't moved", files{{1, "a", stat(1), Deleted, "", false}}, dirs{"": {"b": file(1)}},
			update{save: files{{0, "b", stat(1), Added, "", false}}}},
		{"only the capitals", files{{1, "photo.jpg", stat(1), None, "", false}}, dirs{"": {"Photo.jpg": file(1)}},
			update{save: files{{1, "Photo.jpg", stat(1), Moved, "photo.jpg", false}}}},
		{"a folder is renamed",
			files{{1, "a/x", stat(1), None, "", false}, {2, "a/y", stat(2), None, "", false}, {3, "a/s/z", stat(3), None, "", false}},
			dirs{"": {"b": dir}, "b": {"x": file(1), "y": file(2), "s": dir}, "b/s": {"z": file(3)}},
			update{save: files{{3, "b/s/z", stat(3), Moved, "a/s/z", false}, {1, "b/x", stat(1), Moved, "a/x", false}, {2, "b/y", stat(2), Moved, "a/y", false}}}},
		{"equal except for the inode",
			files{{1, "a", Stat{Size: 5, Inode: 1}, None, "", false}, {2, "b", Stat{Size: 5, Inode: 2}, None, "", false}},
			dirs{"": {"c": {stat: Stat{Size: 5, Inode: 2}}, "d": {stat: Stat{Size: 5, Inode: 1}}}},
			update{save: files{{2, "c", Stat{Size: 5, Inode: 2}, Moved, "b", false}, {1, "d", Stat{Size: 5, Inode: 1}, Moved, "a", false}}}},
		{"two files swap names", files{{1, "a", stat(1), None, "", false}, {2, "b", stat(2), None, "", false}},
			dirs{"": {"a": file(2), "b": file(1)}},
			update{save: files{{1, "a", stat(2), Edited, "", false}, {2, "b", stat(1), Edited, "", false}}}},
		{"one is renamed over another", files{{1, "a", stat(1), None, "", false}, {2, "b", stat(2), None, "", false}},
			dirs{"": {"b": file(1)}},
			update{save: files{{1, "a", stat(1), Deleted, "", false}, {2, "b", stat(1), Edited, "", false}}}},

		{"busy", files{{1, "a", stat(1), None, "", false}}, dirs{"": {"a": busy(2), "b": busy(3)}},
			update{again: []string{"a", "b"}}},
		{"moved, but still busy", files{{1, "a", stat(1), None, "", false}}, dirs{"": {"b": busy(1)}},
			update{again: []string{"a", "b"}}},

		{"a folder is now a file", files{{1, "a/x", stat(1), None, "", false}}, dirs{"": {"a": file(2)}},
			update{save: files{{0, "a", stat(2), Added, "", false}, {1, "a/x", stat(1), Deleted, "", false}}}},
		{"a file is now a folder", files{{1, "a", stat(1), None, "", false}}, dirs{"": {"a": dir}, "a": {"x": file(2)}},
			update{save: files{{1, "a", stat(1), Deleted, "", false}, {0, "a/x", stat(2), Added, "", false}}}},
		{"nothing was listed", files{{1, "a", stat(1), None, "", false}}, nil, update{}},
		{"its folder wasn't listed", files{{1, "a/x", stat(1), None, "", false}, {2, "a/b/y", stat(2), None, "", false}},
			dirs{"": {"a": dir}}, update{}},
		{"a folder far above is gone", files{{1, "a/b/c", stat(1), None, "", false}}, dirs{"": folder{}},
			update{save: files{{1, "a/b/c", stat(1), Deleted, "", false}}}},
		{"only the folder between is gone", files{{1, "a/b/c", stat(1), None, "", false}}, dirs{"a": folder{}},
			update{save: files{{1, "a/b/c", stat(1), Deleted, "", false}}}},
	} {
		// The folders can come in any order.
		sorted := slices.Sorted(maps.Keys(test.dirs))
		backwards := slices.Clone(sorted)
		slices.Reverse(backwards)
		for way, order := range map[string][]string{"": sorted, ", backwards": backwards} {
			t.Run(test.name+way, func(t *testing.T) {
				x := newIndex(t, newDatabase(t), "/x")
				apply(t, x, updateOf(test.files))
				c := comparison{index: x, check: func() error { return nil }, batch: batchSize}
				for _, dir := range order {
					if err := c.add(t.Context(), listing{dir: dir, entries: test.dirs[dir]}); err != nil {
						t.Fatal(err)
					}
				}
				if err := c.finish(t.Context()); err != nil {
					t.Fatal(err)
				}
				want := slices.DeleteFunc(slices.Clone(test.files), func(f File) bool {
					return slices.Contains(test.want.remove, f.ID) ||
						slices.ContainsFunc(test.want.save, func(s File) bool { return s.ID == f.ID })
				})
				want = append(want, test.want.save...)
				slices.SortFunc(want, func(a, b File) int { return cmp.Compare(a.Path, b.Path) })
				got, err := x.all(t.Context())
				expectFiles(t, got, err, want...)
				if slices.Sort(c.again); !slices.Equal(c.again, test.want.again) {
					t.Errorf("again: got %q, want %q", c.again, test.want.again)
				}
			})
		}
	}
}

func updateOf(files []File) update { return update{save: files} }

// Both halves of a move don't have to be in the same look.
func TestMoveInTwoLooks(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/x")
	apply(t, x, update{save: []File{{1, "a/f", stat(1), None, "", false}}})
	for _, l := range []listing{
		{dir: "b", entries: map[string]entry{"f": {stat: stat(1)}}},
		{dir: "a"},
	} {
		c := comparison{index: x, check: func() error { return nil }, batch: batchSize}
		if err := c.add(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		if err := c.finish(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	got, err := x.all(t.Context())
	expectFiles(t, got, err, File{1, "b/f", stat(1), Moved, "a/f", false})
}

// Two names of one file go away, and one comes: only one of them has moved.
func TestMoveOnce(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/x")
	apply(t, x, update{save: []File{{1, "a", stat(1), None, "", false}, {2, "b", stat(1), None, "", false}}})
	c := comparison{index: x, check: func() error { return nil }, batch: batchSize}
	if err := c.add(t.Context(), listing{entries: map[string]entry{"c": {stat: stat(1)}}}); err != nil {
		t.Fatal(err)
	}
	if err := c.finish(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := x.all(t.Context())
	expectFiles(t, got, err, File{2, "b", stat(1), Deleted, "", false}, File{1, "c", stat(1), Moved, "a", false})
}

// Files are saved in batches: neither one at a time nor all at once.
func TestSavesInBatches(t *testing.T) {
	const files = 3*batchSize + batchSize/2
	many := func(dir string, from, to int) listing {
		l := listing{dir: dir, entries: map[string]entry{}}
		for i := from; i < to; i++ {
			l.entries[fmt.Sprint(i)] = entry{stat: stat(int64(i + 1))}
		}
		return l
	}
	small := []listing{}
	for i := 0; i < files; i += 10 {
		small = append(small, many(fmt.Sprint("d", i), i, min(i+10, files)))
	}
	for name, listings := range map[string][]listing{"a big folder": {many("", 0, files)}, "small folders": small} {
		t.Run(name, func(t *testing.T) {
			x := newIndex(t, newDatabase(t), "/x")
			saves, saved := 0, 0
			c := comparison{index: x, batch: batchSize}
			c.check = func() error {
				all, err := x.all(t.Context())
				if n := len(all) - saved; n > batchSize {
					t.Errorf("%d files were saved at once", n)
				}
				saves, saved = saves+1, len(all)
				return err
			}
			for _, l := range listings {
				if err := c.add(t.Context(), l); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.finish(t.Context()); err != nil {
				t.Fatal(err)
			}
			all, err := x.all(t.Context())
			if err != nil || len(all) != files || saves != 4 {
				t.Errorf("%d of %d files in %d batches, %v, want 4", len(all), files, saves, err)
			}
		})
	}
}

// Missing files are saved in batches too, also when each has moved.
func TestMovesInBatches(t *testing.T) {
	const files = 2*batchSize + 2 // each has two names, so that those meet in one batch
	x := newIndex(t, newDatabase(t), "/x")
	var u update
	l := listing{dir: "new", entries: map[string]entry{}}
	for i := range files {
		u.save = append(u.save, File{0, fmt.Sprintf("old/%d", i), stat(int64(1 + i/2)), None, "", false})
		l.entries[fmt.Sprint(i)] = entry{stat: stat(int64(1 + i/2))}
	}
	apply(t, x, u)
	saves := 0
	c := comparison{index: x, check: func() error { saves++; return nil }, batch: batchSize}
	for _, l := range []listing{{dir: "old"}, l} {
		if err := c.add(t.Context(), l); err != nil {
			t.Fatal(err)
		}
	}
	before := saves
	if err := c.finish(t.Context()); err != nil {
		t.Fatal(err)
	}
	all, err := x.all(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	moved := 0
	for _, f := range all {
		if f.Change == Moved && f.ID <= files {
			moved++
		}
	}
	if len(all) != files || moved != files || saves-before > 6 {
		t.Errorf("%d files, %d of them moved, in %d batches", len(all), moved, saves-before)
	}
}

// Of many busy files in one folder, only the folder is remembered.
func TestManyBusy(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/x")
	l := listing{dir: "d", entries: map[string]entry{}}
	for i := range maxBusy + 1 {
		l.entries[fmt.Sprint(i)] = entry{busy: true, stat: stat(int64(i + 1))}
	}
	c := comparison{index: x, check: func() error { return nil }, batch: batchSize}
	if err := c.add(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	if want := []string{"d/"}; !slices.Equal(c.again, want) {
		t.Errorf("got %d paths, want %q", len(c.again), want)
	}
}

// A folder can be back when it's listed itself, although the one above said it's gone.
func TestBackInTheSameLook(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/x")
	apply(t, x, update{save: []File{{1, "d/a", stat(1), None, "", false}, {2, "d/b", stat(2), None, "", false}}})
	c := comparison{index: x, check: func() error { return nil }, batch: batchSize}
	for _, l := range []listing{{dir: ""}, {dir: "d", entries: map[string]entry{"a": {stat: stat(1)}}}} {
		if err := c.add(t.Context(), l); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.finish(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := x.all(t.Context())
	expectFiles(t, got, err, File{1, "d/a", stat(1), None, "", false}, File{2, "d/b", stat(2), Deleted, "", false})
}

package syncengine

import (
	"cmp"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"daemon/internal/database"
)

func newDatabase(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "renao.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// newIndex adds a folder to db.
func newIndex(t *testing.T, db *sql.DB, folder string) index {
	t.Helper()
	x := index{db: db}
	err := db.QueryRow(`INSERT INTO folders (path, position) VALUES (?, 0) RETURNING id`, folder).Scan(&x.folder)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func apply(t *testing.T, x index, u update) {
	t.Helper()
	if err := x.apply(t.Context(), u); err != nil {
		t.Fatal(err)
	}
}

// expectFiles compares files in path order. Ids are left out if want has none.
func expectFiles(t *testing.T, got []File, err error, want ...File) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	got = slices.SortedFunc(slices.Values(got), func(a, b File) int { return cmp.Compare(a.Path, b.Path) })
	for i := range got {
		if i < len(want) && want[i].ID == 0 {
			got[i].ID = 0
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func paths(files []File) []string {
	var all []string
	for _, f := range files {
		all = append(all, f.Path)
	}
	slices.Sort(all)
	return all
}

func TestIndex(t *testing.T) {
	db := newDatabase(t)
	x, other := newIndex(t, db, "/x"), newIndex(t, db, "/other")
	apply(t, other, update{save: []File{{0, "a", stat(9), Added, ""}}})

	executable := Stat{Size: 1, ModifiedNS: -2, Inode: -3, Executable: true}
	apply(t, x, update{save: []File{{0, "a", executable, Added, ""}, {0, "d/b", stat(2), None, ""}}})
	files, err := x.all(t.Context())
	expectFiles(t, files, err, File{0, "a", executable, Added, ""}, File{0, "d/b", stat(2), None, ""})
	if n, err := x.count(t.Context()); err != nil || n != 1 {
		t.Errorf("count: got %d, %v, want 1", n, err)
	}

	a, b := files[0], files[1]
	if a.Path != "a" {
		a, b = b, a
	}
	b.Path, b.Change, b.MovedFrom = "a", Moved, "d/b" // takes the place of the one that goes
	apply(t, x, update{save: []File{b}, remove: []int64{a.ID}})
	files, err = x.all(t.Context())
	expectFiles(t, files, err, b)

	files, err = other.all(t.Context())
	expectFiles(t, files, err, File{0, "a", stat(9), Added, ""})
}

func TestIn(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/x")
	all := []string{"a", "a.txt", "a/b/c", "a/x", "a0", "a0/x", "ab/c", "it's 100%_/x", "it's 100%_y/x"}
	var u update
	for i, p := range all {
		u.save = append(u.save, File{0, p, stat(int64(i)), None, ""})
	}
	apply(t, x, u)

	for _, test := range []struct{ dirs, deep, want []string }{
		{nil, nil, nil},
		{[]string{""}, nil, []string{"a", "a.txt", "a0"}},
		{[]string{"a"}, nil, []string{"a/x"}},
		{nil, []string{"a"}, []string{"a/b/c", "a/x"}},
		{nil, []string{"it's 100%_"}, []string{"it's 100%_/x"}},
		{nil, []string{""}, all},
		{[]string{"", "a", "a/b"}, []string{"a", "a/b"}, []string{"a", "a.txt", "a/b/c", "a/x", "a0"}},
	} {
		files, err := x.in(t.Context(), test.dirs, test.deep)
		if err != nil {
			t.Fatal(err)
		}
		if got := paths(files); !slices.Equal(got, test.want) {
			t.Errorf("in %q, below %q: got %q, want %q", test.dirs, test.deep, got, test.want)
		}
	}
}

func TestApplyIsWhole(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/x")
	apply(t, x, update{save: []File{{0, "a", stat(1), None, ""}}})
	err := x.apply(t.Context(), update{save: []File{{0, "b", stat(2), Added, ""}, {0, "c", stat(3), "nonsense", ""}}})
	if err == nil {
		t.Error("nonsense was saved")
	}
	files, err := x.all(t.Context())
	expectFiles(t, files, err, File{0, "a", stat(1), None, ""})
}

func TestChangedInParts(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/x")
	var u update
	for i := range 1203 {
		p := fmt.Sprintf("%d/%d", i%7, i)
		u.save = append(u.save, File{0, p, stat(int64(i)), Added, ""}, File{0, p + ".same", stat(int64(i)), None, ""})
	}
	apply(t, x, u)

	var got []string
	var after File
	for {
		part, err := x.changed(t.Context(), after, 500)
		if err != nil {
			t.Fatal(err)
		}
		if len(part) == 0 {
			break
		}
		for _, f := range part {
			got = append(got, f.Path)
		}
		after = part[len(part)-1]
	}
	if len(got) != 1203 || len(slices.Compact(slices.Sorted(slices.Values(got)))) != 1203 {
		t.Errorf("got %d, some of them more than once", len(got))
	}
}

func TestFolderGone(t *testing.T) {
	db := newDatabase(t)
	x := newIndex(t, db, "/x")
	apply(t, x, update{save: []File{{0, "a", stat(1), None, ""}}})
	if _, err := db.Exec(`DELETE FROM folders`); err != nil {
		t.Fatal(err)
	}
	files, err := x.all(t.Context())
	expectFiles(t, files, err)
}

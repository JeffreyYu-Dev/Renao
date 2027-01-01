package syncengine

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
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
	apply(t, other, update{save: []File{{0, "a", stat(9), Added, "", false}}})

	executable := Stat{Size: 1, ModifiedNS: -2, Inode: -3, Executable: true}
	apply(t, x, update{save: []File{{0, "a", executable, Added, "", false}, {0, "d/b", stat(2), None, "", false}}})
	files, err := x.all(t.Context())
	expectFiles(t, files, err, File{0, "a", executable, Added, "", false}, File{0, "d/b", stat(2), None, "", false})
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
	expectFiles(t, files, err, File{0, "a", stat(9), Added, "", false})
}

// all returns every file in the table.
func (x index) all(ctx context.Context) ([]File, error) {
	return x.query(ctx, selectFiles, x.folder)
}

func TestPartsOfTheTable(t *testing.T) {
	db := newDatabase(t)
	x, other := newIndex(t, db, "/x"), newIndex(t, db, "/other")
	var u update
	for i, p := range []string{"a", "a.txt", "a/b/c", "a/b/d/e", "a/x", "a-b/x", "a0", "a0/x", "ab/c", "é/f/g",
		"it's 100%_/x", "it's 100%_y/x"} {
		u.save = append(u.save, File{0, p, stat(int64(i)), None, "", false})
	}
	apply(t, x, u)
	apply(t, x, update{save: []File{{0, "a/was", stat(99), Deleted, "", false}}})
	apply(t, other, update{save: []File{{0, "a/other/x", stat(1), None, "", false}}})

	files, err := x.all(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	path := map[int64]string{}
	for _, f := range files {
		path[f.ID] = f.Path
	}
	for _, test := range []struct {
		dir                  string
		in, folders, present []string // present: anywhere in it, without what's deleted
	}{
		{"", []string{"a", "a.txt", "a0"}, []string{"a", "a-b", "a0", "ab", "it's 100%_", "it's 100%_y", "é"}, nil},
		{"a", []string{"a/was", "a/x"}, []string{"b"}, []string{"a/b/c", "a/b/d/e", "a/x"}},
		{"a/b", []string{"a/b/c"}, []string{"d"}, []string{"a/b/c", "a/b/d/e"}},
		{"it's 100%_", []string{"it's 100%_/x"}, nil, []string{"it's 100%_/x"}},
		{"é", nil, []string{"f"}, []string{"é/f/g"}},
		{"none", nil, nil, nil},
	} {
		files, err := x.in(t.Context(), test.dir)
		if got := paths(files); err != nil || !slices.Equal(got, test.in) {
			t.Errorf("in %q: got %q, %v, want %q", test.dir, got, err, test.in)
		}
		folders, err := x.folders(t.Context(), test.dir)
		slices.Sort(folders)
		if folders = slices.Compact(folders); err != nil || !slices.Equal(folders, test.folders) {
			t.Errorf("folders in %q: got %q, %v, want %q", test.dir, folders, err, test.folders)
		}
		if test.dir == "" {
			continue // only asked about folders that are gone
		}
		ids, err := x.present(t.Context(), test.dir)
		var got []string
		for _, id := range ids {
			got = append(got, path[id])
		}
		if slices.Sort(got); err != nil || !slices.Equal(got, test.present) {
			t.Errorf("anywhere in %q: got %q, %v, want %q", test.dir, got, err, test.present)
		}
	}
}

func TestApplyIsWhole(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/x")
	apply(t, x, update{save: []File{{0, "a", stat(1), None, "", false}}})
	err := x.apply(t.Context(), update{save: []File{{0, "b", stat(2), Added, "", false}, {0, "c", stat(3), "nonsense", "", false}}})
	if err == nil {
		t.Error("nonsense was saved")
	}
	files, err := x.all(t.Context())
	expectFiles(t, files, err, File{0, "a", stat(1), None, "", false})
}

func TestChangedInParts(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/x")
	var u update
	for i := range 1203 {
		p := fmt.Sprintf("%d/%d", i%7, i)
		u.save = append(u.save, File{0, p, stat(int64(i)), Added, "", false}, File{0, p + ".same", stat(int64(i)), None, "", false})
	}
	apply(t, x, u)

	var got []string
	var after File
	list := unsentList{index: x}
	for {
		part, err := list.here(t.Context(), after, 500)
		if err != nil {
			t.Fatal(err)
		}
		if len(part) == 0 {
			break
		}
		for _, f := range part {
			got = append(got, f.Path)
		}
		after = part[len(part)-1].File
	}
	if len(got) != 1203 || len(slices.Compact(slices.Sorted(slices.Values(got)))) != 1203 {
		t.Errorf("got %d, some of them more than once", len(got))
	}
}

func TestFolderGone(t *testing.T) {
	db := newDatabase(t)
	x := newIndex(t, db, "/x")
	apply(t, x, update{save: []File{{0, "a", stat(1), None, "", false}}})
	if _, err := db.Exec(`DELETE FROM folders`); err != nil {
		t.Fatal(err)
	}
	files, err := x.all(t.Context())
	expectFiles(t, files, err)
}

// plan returns how SQLite carries out a query.
func plan(t *testing.T, db *sql.DB, query string, args ...any) (steps []string) {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, parent, unused int
		var step string
		if err := rows.Scan(&id, &parent, &unused, &step); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, step)
	}
	return steps
}

// Looking files up by id mustn't read the whole table, because it happens for each batch.
// Nor can finding what to upload, because that happens for each upload.
func TestLookingUpIsQuick(t *testing.T) {
	db := newDatabase(t)
	lanes := newUploads(nil, nil, Limits{}).lanes
	for name, test := range map[string]struct {
		query string
		args  []any
		want  []string // how each table is searched
	}{
		"by id": {selectByID, []any{1, "[1]"}, []string{"SEARCH files USING INTEGER PRIMARY KEY (rowid=?)"}},
		"twins": {selectTwins, []any{"[1]", 1}, []string{"SEARCH f USING INTEGER PRIMARY KEY (rowid=?)",
			"SEARCH twin USING INDEX files_added (folder_id=? AND inode=?)"}},
		"to change":        {selectRows + selectToChange, []any{1, 0, 1}, []string{"SEARCH files USING INDEX files_to_change (folder_id=?)"}},
		"large ones":       {selectRows + lanes[1].toUpload(), []any{1, 0, "[]", 1}, []string{"SEARCH files USING INDEX files_large (folder_id=?)"}},
		"small ones":       {selectRows + lanes[0].toUpload(), []any{1, 0, "[]", 1}, []string{"SEARCH files USING INDEX files_changed (folder_id=?)"}},
		"known as":         {selectKnownAs, []any{1, "f", 2}, []string{"SEARCH files USING COVERING INDEX files_on_server (folder_id=? AND server_file=?)"}},
		"next try":         {selectRetryAt, []any{1}, []string{"SEARCH files USING INDEX files_waiting (folder_id=?)"}},
		"at a path":        {selectRows + isAt, []any{1, "d", "a"}, []string{"SEARCH files USING INDEX sqlite_autoindex_files_1 (folder_id=? AND dir=? AND name=?)"}},
		"on the server":    {selectRows + isOnServer, []any{1, "f"}, []string{"SEARCH files USING INDEX files_on_server (folder_id=? AND server_file=?)"}},
		"open side branch": {selectRows + isOnServer, []any{1, "f"}, []string{"SEARCH edits USING PRIMARY KEY (folder_id=? AND server_file=? AND branch=?)"}},
		"forget edits":     {deleteEdits, []any{1, "f"}, []string{"SEARCH edits USING PRIMARY KEY (folder_id=? AND server_file=?)"}},
		"news":             {selectIncoming + `server_file = ?`, []any{1, "f"}, []string{"SEARCH incoming USING INDEX sqlite_autoindex_incoming_1 (folder_id=? AND server_file=?)"}},
		"let go, by file":  {releaseFile, []any{1, "f"}, []string{"SEARCH incoming USING INDEX sqlite_autoindex_incoming_1 (folder_id=? AND server_file=?)"}},
		"let go, behind":   {releaseBehind, []any{1, 2}, []string{"SEARCH incoming USING INDEX incoming_behind (folder_id=? AND behind=?)"}},
		"let go, all":      {releaseEach, []any{1}, []string{"SEARCH incoming USING INDEX incoming_waiting (folder_id=? AND waiting=?)"}},
		"news that goes":   {releaseDue, []any{1, 2}, []string{"SEARCH incoming USING INDEX incoming_waiting (folder_id=?)"}},
		"deleted ones":     {selectIncoming + selectNewsDeleted, []any{1, 5}, []string{"SEARCH incoming USING INDEX incoming_ready (folder_id=? AND deleted=?)"}},
		"known ones": {selectIncoming + selectNewsKnown, []any{1, 0, 5}, []string{"SEARCH incoming USING INDEX incoming_ready (folder_id=? AND deleted=? AND id>?)",
			"SEARCH files EXISTS USING COVERING INDEX files_on_server (folder_id=? AND server_file=?)"}},
		"large news ones": {selectIncoming + lanes[1].toDownload(), []any{1, 0, 5}, []string{"SEARCH incoming USING INDEX incoming_large (folder_id=? AND id>?)"}},
		"small news ones": {selectIncoming + lanes[0].toDownload(), []any{1, 0, 5}, []string{"SEARCH incoming USING INDEX incoming_ready (folder_id=? AND deleted=? AND id>?)"}},
		"next try, news":  {selectNewsRetryAt, []any{1}, []string{"SEARCH incoming USING INDEX incoming_waiting (folder_id=?)"}},
		"ready":           {selectNewsReady, []any{1}, []string{"SEARCH incoming USING INDEX incoming_ready (folder_id=? AND deleted=?)"}},
		"stuck":           {selectNewsStuck, []any{1}, []string{"SEARCH incoming USING COVERING INDEX incoming_waiting (folder_id=? AND waiting=?)"}},
		"a free name": {freeName, []any{1, 1, "f", 9, false, "d", "a"}, []string{"SEARCH files USING INTEGER PRIMARY KEY (rowid=?)",
			"SEARCH incoming USING INDEX sqlite_autoindex_incoming_1 (folder_id=? AND server_file=?)"}},
		"what waits":      {selectRows + isWaiting, []any{1, "", "", 5}, []string{"SEARCH files USING INDEX files_waiting (folder_id=?)"}},
		"bytes to upload": {selectToUploadBytes, []any{1}, []string{"SEARCH files USING INDEX files_changed (folder_id=?)"}},
		"synced at":       {selectSynced, []any{1}, []string{"SEARCH finished USING COVERING INDEX finished_folder (folder_id=?)"}},
		"finished before": {deleteFinished, []any{1}, []string{"SEARCH finished USING INTEGER PRIMARY KEY (rowid<?)"}},
		"waiting ones":    {selectWaiting, []any{1}, []string{"SEARCH files USING COVERING INDEX files_waiting (folder_id=?)"}},
	} {
		steps := plan(t, db, test.query, test.args...)
		for _, want := range test.want {
			if !slices.Contains(steps, want) {
				t.Errorf("%s: got %q, want %q", name, steps, want)
			}
		}
		if strings.HasSuffix(name, " ones") && slices.Contains(steps, "USE TEMP B-TREE FOR ORDER BY") {
			t.Errorf("%s has to be sorted: %q", name, steps)
		}
	}
}

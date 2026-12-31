package database

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func mustOpen(t *testing.T, file string) *sql.DB {
	t.Helper()
	db, err := Open(t.Context(), file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func value[T any](t *testing.T, db *sql.DB, query string) T {
	t.Helper()
	var v T
	if err := db.QueryRowContext(t.Context(), query).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

func exec(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func TestKeepsWhatIsSaved(t *testing.T) {
	// A path may have anything that means something in a URL.
	file := filepath.Join(t.TempDir(), "Application Support", "50% off? #1", "renao.db")
	db := mustOpen(t, file)
	exec(t, db, `INSERT INTO settings VALUES ('a', 1)`)
	db.Close()

	db = mustOpen(t, file)
	if got := value[int](t, db, `SELECT value FROM settings WHERE name = 'a'`); got != 1 {
		t.Errorf("got %d, want 1", got)
	}
	for pragma, want := range map[string]string{"journal_mode": "wal", "foreign_keys": "1", "busy_timeout": "5000"} {
		if got := value[string](t, db, `PRAGMA `+pragma); got != want {
			t.Errorf("%s is %s, want %s", pragma, got, want)
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(file + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("renao.db%s is %v, want only this user", suffix, info.Mode())
		}
	}
}

func TestMigrate(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	files := fstest.MapFS{"migrations/0001_a.sql": {Data: []byte(`CREATE TABLE a (x); INSERT INTO a VALUES (1);`)}}
	run := func(ctx context.Context) error { return migrate(ctx, db, files) }
	for range 2 {
		if err := run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if got := value[int](t, db, `SELECT count(*) FROM a`); got != 1 {
		t.Errorf("the first migration ran %d times", got)
	}

	// One that fails leaves nothing behind, nor do those before it.
	files["migrations/0002_b.sql"] = &fstest.MapFile{Data: []byte(`CREATE TABLE b (x);`)}
	files["migrations/0003_c.sql"] = &fstest.MapFile{Data: []byte(`CREATE TABLE c (x); nonsense;`)}
	if err := run(t.Context()); err == nil {
		t.Fatal("a broken migration ran")
	}
	if got := value[int](t, db, `SELECT count(*) FROM sqlite_schema WHERE name IN ('b', 'c')`); got != 0 {
		t.Errorf("%d tables were left behind", got)
	}
	files["migrations/0003_c.sql"].Data = []byte(`CREATE TABLE c (x);`)
	if err := run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := value[int](t, db, `PRAGMA user_version`); got != 3 {
		t.Errorf("user_version is %d, want 3", got)
	}
}

func TestDamaged(t *testing.T) {
	file := filepath.Join(t.TempDir(), "renao.db")
	if err := os.WriteFile(file, []byte("this was never a database, or isn't one any more"), 0o600); err != nil {
		t.Fatal(err)
	}
	exec(t, mustOpen(t, file), `INSERT INTO settings VALUES ('a', 1)`)
	if kept, _ := filepath.Glob(file + ".damaged-*"); len(kept) != 1 {
		t.Errorf("kept %q, want the damaged one", kept)
	}
}

// Going back to an older version mustn't throw the database away.
func TestFromANewerVersion(t *testing.T) {
	file := filepath.Join(t.TempDir(), "renao.db")
	db := mustOpen(t, file)
	exec(t, db, `PRAGMA user_version = 9999`)
	db.Close()
	if db, err := Open(t.Context(), file); err == nil {
		db.Close()
		t.Error("it opened")
	}
	if left, _ := filepath.Glob(file + "*"); len(left) == 0 || left[0] != file {
		t.Errorf("only %q is left", left)
	}
}

// openBefore makes a database as it was when these were the only migrations.
func openBefore(t *testing.T, file string, names ...string) *sql.DB {
	t.Helper()
	before := fstest.MapFS{}
	for _, name := range names {
		data, err := fs.ReadFile(migrations, "migrations/"+name)
		if err != nil {
			t.Fatal(err)
		}
		before["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	db, err := sql.Open("sqlite", "file:"+file+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if err := migrate(t.Context(), db, before); err != nil {
		t.Fatal(err)
	}
	return db
}

// Building the table of folders anew mustn't take the files along.
func TestFoldersSurviveAccounts(t *testing.T) {
	file := filepath.Join(t.TempDir(), "renao.db")
	db := openBefore(t, file, "0001_folders.sql", "0002_files.sql", "0003_files_by_inode.sql")
	exec(t, db, `
		INSERT INTO folders (id, path, position, marker) VALUES (3, '/a', 1, 'ma'), (5, '/b', 0, 'mb'), (9, '/gone', 2, 'mg');
		DELETE FROM folders WHERE id = 9;
		INSERT INTO files (id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from) VALUES
			(1, 3, '', 'x', 10, 11, 12, 0, 'none', ''),
			(4, 3, 'd', 'y', 20, 21, 22, 1, 'moved', 'old/y'),
			(7, 5, '', 'z', 30, 31, 32, 0, 'deleted', '');
		INSERT INTO settings (name, value) VALUES ('folders_chosen', 1)`)
	const (
		allFolders = `SELECT group_concat(id || path || position || marker, ' ' ORDER BY id) FROM folders`
		allFiles   = `SELECT group_concat(concat_ws('|', id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from), ' ' ORDER BY id) FROM files`
	)
	folders, files := value[string](t, db, allFolders), value[string](t, db, allFiles)
	db.Close()

	db = mustOpen(t, file)
	if got := value[string](t, db, allFolders); got != folders {
		t.Errorf("folders: got %q, want %q", got, folders)
	}
	if got := value[string](t, db, allFiles); got != files {
		t.Errorf("files: got %q, want %q", got, files)
	}
	if got := value[int](t, db, `SELECT count(*) FROM folders WHERE user_id = '' AND library_id IS NULL AND on_server = 0`); got != 2 {
		t.Errorf("%d folders belong to nobody, want 2", got)
	}
	if got := value[int](t, db, `SELECT count(*) FROM settings WHERE name = 'folders_chosen'`); got != 1 {
		t.Error("nobody knows any more that folders were chosen")
	}
	for _, index := range []string{"files_changed", "files_added"} {
		if got := value[int](t, db, `SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND name = '`+index+`'`); got != 1 {
			t.Errorf("%s is gone", index)
		}
	}
	if got := value[int](t, db, `INSERT INTO folders (path, position) VALUES ('/new', 2) RETURNING id`); got != 10 {
		t.Errorf("a new folder got id %d, want 10", got)
	}
	exec(t, db, `DELETE FROM folders WHERE id = 3`)
	if got := value[string](t, db, `SELECT group_concat(id) FROM files`); got != "7" {
		t.Errorf("files %s are left without their folder, want 7", got)
	}
	if got := value[int](t, db, `SELECT count(*) FROM pragma_foreign_key_check`); got != 0 {
		t.Errorf("%d broken references", got)
	}
}

// Nothing that was found before uploads existed is lost, and all of it still has to be sent.
func TestUploadsMigration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "renao.db")
	db := openBefore(t, file, "0001_folders.sql", "0002_files.sql", "0003_files_by_inode.sql", "0004_accounts.sql")
	exec(t, db, `
		INSERT INTO folders (id, path, position, marker) VALUES (3, '/a', 0, 'ma');
		INSERT INTO files (id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from) VALUES
			(2, 3, '', 'x', 10, 11, 12, 0, 'added', ''),
			(6, 3, 'd', 'y', 20, 21, 22, 1, 'added', '')`)
	const all = `SELECT group_concat(concat_ws('|', id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from), ' ' ORDER BY id) FROM files`
	files := value[string](t, db, all)
	db.Close()

	db = mustOpen(t, file)
	if got := value[string](t, db, all); got != files {
		t.Errorf("got %q, want %q", got, files)
	}
	if got := value[int](t, db, `SELECT count(*) FROM files WHERE server_file = '' AND sending = 0 AND waiting = '' AND retry_at = 0`); got != 2 {
		t.Errorf("%d files are still to be sent, want 2", got)
	}
}

func TestDownloadsMigration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "renao.db")
	db := openBefore(t, file, "0001_folders.sql", "0002_files.sql", "0003_files_by_inode.sql", "0004_accounts.sql", "0005_uploads.sql")
	exec(t, db, `
		INSERT INTO folders (id, user_id, path, position, marker, library_id, on_server) VALUES (3, 'ada', '/a', 0, 'ma', 'l', 1);
		INSERT INTO files (id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from, server_file, server_version, content_id, sending)
			VALUES (2, 3, '', 'x', 10, 11, 12, 0, 'edited', '', 'f', 'v', x'01', 1);
		INSERT INTO uploads (id, folder_id, large) VALUES ('u', 3, 0);
		INSERT INTO upload_files (upload_id, position, file_id, path, size, modified_ns, inode, executable, server_file, based_on, content_id, chunks)
			VALUES ('u', 0, 2, 'x', 10, 11, 12, 0, 'f', 'v', x'02', x'')`)
	const (
		folders = `SELECT group_concat(concat_ws('|', id, user_id, path, position, marker, library_id, on_server)) FROM folders`
		files   = `SELECT group_concat(concat_ws('|', id, folder_id, name, size, modified_ns, inode, change, server_file, server_version, hex(content_id), sending)) FROM files`
		uploads = `SELECT group_concat(concat_ws('|', id, folder_id, file_id, path, based_on, hex(upload_files.content_id))) FROM uploads JOIN upload_files ON upload_id = id`
	)
	before := map[string]string{}
	for _, query := range []string{folders, files, uploads} {
		before[query] = value[string](t, db, query)
	}
	db.Close()

	db = mustOpen(t, file)
	for query, want := range before {
		if got := value[string](t, db, query); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	// So everything that the server has is asked for once.
	if got := value[int](t, db, `SELECT heard FROM folders`); got != 0 {
		t.Errorf("it heard of %d", got)
	}
	exec(t, db, `INSERT INTO incoming (folder_id, server_file, version, change, dir, name, size, modified_ns, executable, content_id, deleted)
		VALUES (3, 'g', 'w', 1, '', 'y', 1, 1, 0, x'03', 0)`)
	exec(t, db, `DELETE FROM folders WHERE id = 3`)
	if got := value[int](t, db, `SELECT count(*) FROM incoming`); got != 0 {
		t.Errorf("%d are left without their folder", got)
	}
}

func TestConflictsMigration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "renao.db")
	db := openBefore(t, file, "0001_folders.sql", "0002_files.sql", "0003_files_by_inode.sql", "0004_accounts.sql", "0005_uploads.sql", "0006_downloads.sql")
	exec(t, db, `
		INSERT INTO folders (id, user_id, path, position, marker, library_id, on_server, heard) VALUES (3, 'ada', '/a', 0, 'ma', 'l', 1, 57);
		INSERT INTO files (id, folder_id, dir, name, size, modified_ns, inode, executable, change, server_file, server_version)
			SELECT value ->> 0, 3, 'd', value ->> 1, 1, 1, 1, 0, 'none', 'f' || (value ->> 0), 'v' FROM json_each('[
				[1, "a.txt"], [2, ".DS_Store"], [3, "Desktop.ini"], [4, "thumbs.db"], [5, "._a.txt"], [6, "xya.txt"], [7, ".gitignore"], [8, ".DS_Store.txt"]]');
		INSERT INTO incoming (id, folder_id, server_file, version, change, dir, name, size, modified_ns, executable, content_id, deleted, doing)
			SELECT value ->> 0, 3, 'g' || (value ->> 0), 'w', value ->> 0, 'd', value ->> 1, 1, 1, 0, x'03', 0, value ->> 2 FROM json_each('[
				[1, "b.txt", ""], [2, ".DS_Store", ""], [3, "._b", ""], [4, "._c", "put"]]')`)
	db.Close()

	db = mustOpen(t, file)
	if got := value[string](t, db, `SELECT group_concat(name, ' ' ORDER BY id) FROM files`); got != "a.txt xya.txt .gitignore .DS_Store.txt" {
		t.Errorf("files: %s", got)
	}
	if got := value[string](t, db, `SELECT group_concat(name, ' ' ORDER BY id) FROM incoming`); got != "b.txt ._c" {
		t.Errorf("incoming: %s", got)
	}
}

// What waited for somebody to choose is looked at again, now that it can be sent.
func TestEditsMigration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "renao.db")
	db := openBefore(t, file, "0001_folders.sql", "0002_files.sql", "0003_files_by_inode.sql", "0004_accounts.sql", "0005_uploads.sql", "0006_downloads.sql")
	exec(t, db, `
		INSERT INTO folders (id, user_id, path, position, marker, library_id, on_server, heard) VALUES (3, 'ada', '/a', 0, 'ma', 'l', 1, 57);
		INSERT INTO files (id, folder_id, dir, name, size, modified_ns, inode, executable, change, server_file, server_version, waiting, retry_at, sending)
			SELECT value ->> 0, 3, '', value ->> 0, 1, 1, 1, 0, value ->> 1, value ->> 2, value ->> 3, value ->> 4, value ->> 5, value ->> 6 FROM json_each('[
				[1, "edited", "f", "v", "outdated", 0, 0], [2, "added", "", "", "name_taken", 99, 0], [3, "edited", "h", "v", "too_large", 0, 0],
				[4, "edited", "i", "v", "", 0, 1]]');
		INSERT INTO uploads (id, folder_id, large, asked) VALUES ('u', 3, 0, 1);
		INSERT INTO upload_files (upload_id, position, file_id, path, size, modified_ns, inode, executable, server_file, based_on, content_id, chunks)
			VALUES ('u', 0, 4, '4', 1, 1, 1, 0, 'i', 'v', x'02', x'');
		INSERT INTO incoming (id, folder_id, server_file, version, change, dir, name, size, modified_ns, executable, content_id, deleted, waiting, retry_at, behind, doing, put_version)
			SELECT value ->> 0, 3, 'g' || (value ->> 0), 'w', value ->> 0, '', value ->> 0, 1, 1, 0, x'03', 0, value ->> 1, value ->> 2, value ->> 3, value ->> 4, value ->> 5 FROM json_each('[
				[1, "outdated", 0, 1, "", ""], [2, "name_taken", 99, 2, "", ""], [3, "failing", 99, 0, "", ""], [4, "", 0, 0, "old", "x"]]')`)
	db.Close()

	db = mustOpen(t, file)
	for query, want := range map[string]string{
		`SELECT group_concat(concat_ws('|', id, change, server_file, server_version, waiting, retry_at, sending, branch), ' ' ORDER BY id) FROM files`: "1|edited|f|v||0|0| 2|added||||0|0| 3|edited|h|v|too_large|0|0| 4|edited|i|v||0|1|",
		`SELECT group_concat(concat_ws('|', id, waiting, retry_at, behind, doing, put_version), ' ' ORDER BY id) FROM incoming`:                        "1||0|0|| 2||0|0|| 3|failing|99|0|| 4||0|0|old|x",
		`SELECT concat_ws('|', id, asked, file_id, based_on) FROM uploads JOIN upload_files ON upload_id = id`:                                         "u|1|4|v",
		`SELECT heard FROM folders`: "0", // so that the server says which files have side branches
	} {
		if got := value[string](t, db, query); got != want {
			t.Errorf("%s:\ngot  %q\nwant %q", query, got, want)
		}
	}
}

// Building the table of files anew loses nothing, whatever a file was in the middle of.
func TestStorageFullMigration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "renao.db")
	db := openBefore(t, file, "0001_folders.sql", "0002_files.sql", "0003_files_by_inode.sql", "0004_accounts.sql", "0005_uploads.sql", "0006_downloads.sql", "0007_conflicts.sql")
	exec(t, db, `
		INSERT INTO folders (id, user_id, path, position, marker, library_id, on_server) VALUES (3, 'ada', '/a', 0, 'ma', 'l', 1);
		INSERT INTO files (id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from, server_file, server_version,
				server_executable, content_id, sending, asked, waiting, retry_at, branch) VALUES
			(2, 3, 'd', 'x', 10, 11, 12, 1, 'edited', 'old/x', 'f', 'v', 1, x'01', 1, 'moved', 'failing', 99, 'b'),
			(7, 3, '', 'y', 20, 21, 22, 0, 'added', '', '', '', 0, NULL, 0, '', '', 0, '')`)
	const (
		all = `SELECT group_concat(concat_ws('|', id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from, server_file,
			server_version, server_executable, coalesce(hex(content_id), 'none'), sending, asked, waiting, retry_at, branch), ' ' ORDER BY id) FROM files`
		columns = `SELECT group_concat(name || type || "notnull" || coalesce(dflt_value, '') || pk, ' ' ORDER BY name) FROM pragma_table_info('files')
			WHERE name <> 'kept'` // that came later
		indexes = `SELECT group_concat(name || coalesce(sql, ''), ' ' ORDER BY name) FROM sqlite_schema WHERE type = 'index' AND tbl_name = 'files' AND sql IS NOT NULL`
	)
	before := map[string]string{}
	for _, query := range []string{all, columns, indexes} {
		before[query] = value[string](t, db, query)
	}
	db.Close()

	db = mustOpen(t, file)
	for query, want := range before {
		if got := value[string](t, db, query); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	exec(t, db, `UPDATE files SET waiting = 'storage_full' WHERE id = 7`)
	if got := value[int](t, db, `SELECT count(*) FROM pragma_foreign_key_check`); got != 0 {
		t.Errorf("%d broken references", got)
	}
	exec(t, db, `DELETE FROM folders WHERE id = 3`)
	if got := value[int](t, db, `SELECT count(*) FROM files`); got != 0 {
		t.Errorf("%d are left without their folder", got)
	}
}

package database

import (
	"context"
	"database/sql"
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

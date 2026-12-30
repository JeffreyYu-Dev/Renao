package database_test

import (
	"testing"

	"server/internal/database"
	"server/internal/database/databasetest"
)

func TestMigrateTwice(t *testing.T) {
	pool := databasetest.New(t) // migrates once
	if err := database.Migrate(t.Context(), pool); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("recorded %d migrations, want 1", n)
	}
}

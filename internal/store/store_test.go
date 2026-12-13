package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestOpenAppliesPragmas(t *testing.T) {
	st := openTemp(t)
	db := st.DB()
	if db == nil {
		t.Fatal("DB() returned nil")
	}

	var journal string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil {
		t.Fatalf("pragma journal_mode: %v", err)
	}
	if journal != "wal" {
		t.Errorf("journal_mode = %q, want wal", journal)
	}

	var fk int
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatalf("pragma foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Errorf("foreign_keys = %d, want 1", fk)
	}
}

func TestOpenCreatesParentDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "deeper", "nexus.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st.Close()
}

func TestMigrationsApplied(t *testing.T) {
	st := openTemp(t)
	var count int
	err := st.DB().QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE version = 1`).Scan(&count)
	if err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	if count != 1 {
		t.Errorf("migration v1 applied %d times, want 1", count)
	}
}

func TestOpenIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nexus.db")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	first.Close()

	second, err := Open(path) // re-running migrations must be a no-op
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	second.Close()
}

// TestRemoveDatabaseIsIdempotent covers the -reset start-up flag: the file and
// its WAL sidecars disappear, and removing a database that is not there yet is
// not an error.
func TestRemoveDatabaseIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "reset.db")

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := st.DB().Exec(`CREATE TABLE IF NOT EXISTS probe (x INTEGER)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database file missing after Open: %v", err)
	}

	if err := RemoveDatabase(path); err != nil {
		t.Fatalf("RemoveDatabase: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database file still present (stat err = %v)", err)
	}
	// A second run must be silent.
	if err := RemoveDatabase(path); err != nil {
		t.Fatalf("second RemoveDatabase: %v", err)
	}
	// And an empty path is rejected rather than deleting the working directory.
	if err := RemoveDatabase("  "); err == nil {
		t.Fatalf("RemoveDatabase(\"\") should fail")
	}
}

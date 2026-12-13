// Package store wraps the SQLite database: connection setup with pragmas,
// versioned migrations and (later) typed repositories.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store owns the database handle. All data access goes through it.
type Store struct {
	db *sql.DB
}

// Open opens (creating if necessary) the SQLite database at path, applies
// connection pragmas (WAL journal, foreign keys, busy timeout) and runs any
// pending migrations. The parent directory is created if missing.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("store: database path must not be empty")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("store: create data directory: %w", err)
		}
	}

	// Pragmas are applied per-connection via DSN parameters so every pooled
	// connection gets the same behaviour.
	dsn := path + "?" + (url.Values{
		"_pragma": {"busy_timeout(5000)", "journal_mode(WAL)", "foreign_keys(1)"},
	}.Encode())

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open database: %w", err)
	}
	// Limit pool size: SQLite handles concurrency best with a small number
	// of writer connections.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: connect to database: %w", err)
	}

	st := &Store{db: db}
	if err := st.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return st, nil
}

// DB exposes the underlying *sql.DB for queries.
func (s *Store) DB() *sql.DB { return s.db }

// Ping verifies the database is reachable.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// isBusy reports whether err is a transient SQLite write-contention failure.
//
// The connection pragmas set busy_timeout, which covers lock *waits*. It does
// not cover the deferred-transaction upgrade case: a transaction that starts
// as a reader and then writes can be refused with SQLITE_BUSY straight away
// when another writer holds the write lock. Those failures are transient, so
// the caller retries the whole unit of work.
func isBusy(err error) bool {
	if err == nil {
		return false
	}
	type coded interface{ Code(int) int }
	var sqliteErr coded
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code(0) {
		case 5, 6: // SQLITE_BUSY, SQLITE_LOCKED
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked") ||
		strings.Contains(msg, "sqlite_busy")
}

// retryOnBusy runs fn, retrying while the failure is write contention. The
// backoff is short and jittered so two racing checkouts do not stay in lock
// step; the context deadline still bounds the whole operation.
func retryOnBusy(ctx context.Context, attempts int, fn func() error) error {
	delay := 2 * time.Millisecond
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if err = fn(); err == nil {
			return nil
		}
		if !isBusy(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		delay *= 2
		if delay > 50*time.Millisecond {
			delay = 50 * time.Millisecond
		}
		// Jitter: +/- 50% keeps concurrent writers from colliding again.
		jitter := time.Duration(rand.Int63n(int64(delay)) - int64(delay)/2)
		if wait := delay + jitter; wait > 0 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(wait):
			}
		}
	}
	return err
}

// RemoveDatabase deletes the database file together with its SQLite WAL and
// shared-memory sidecars. A missing file is not an error: reset is expected to
// be idempotent. It backs the `-reset` start-up flag.
func RemoveDatabase(path string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("store: database path must not be empty")
	}
	for _, candidate := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		if err := os.Remove(candidate); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("store: remove %s: %w", candidate, err)
		}
	}
	return nil
}

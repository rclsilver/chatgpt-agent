// Package store persists people, saved photos, phone shots and the cart in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

var (
	// ErrNotFound is returned when the requested row does not exist.
	ErrNotFound = errors.New("not found")
	// ErrCartFull is returned when adding to a cart that already holds max items.
	ErrCartFull = errors.New("cart full")
	// ErrInvalidKind is returned by AddToCart for a kind other than "immich" or "phone".
	ErrInvalidKind = errors.New("invalid cart kind")
)

// migrations are applied in order; PRAGMA user_version records how many ran.
// Never edit an existing entry: append a new one.
var migrations = []string{
	`CREATE TABLE people (
		immich_id  TEXT PRIMARY KEY,
		name       TEXT NOT NULL,
		created_at INTEGER NOT NULL
	);
	CREATE TABLE saved_photos (
		id        INTEGER PRIMARY KEY AUTOINCREMENT,
		person_id TEXT NOT NULL REFERENCES people(immich_id) ON DELETE CASCADE,
		asset_id  TEXT NOT NULL,
		saved_at  INTEGER NOT NULL,
		UNIQUE (person_id, asset_id)
	);
	CREATE TABLE phone_shots (
		seq        INTEGER PRIMARY KEY AUTOINCREMENT,
		id         TEXT NOT NULL UNIQUE,
		filename   TEXT NOT NULL,
		mime_type  TEXT NOT NULL,
		size       INTEGER NOT NULL,
		created_at INTEGER NOT NULL
	);
	CREATE TABLE cart (
		id       INTEGER PRIMARY KEY AUTOINCREMENT,
		kind     TEXT NOT NULL CHECK (kind IN ('immich', 'phone')),
		ref      TEXT NOT NULL,
		added_at INTEGER NOT NULL,
		UNIQUE (kind, ref)
	);`,
}

// Store is the SQLite-backed persistence layer.
type Store struct {
	db       *sql.DB
	phoneDir string
}

// Open opens (or creates) the database at <dataDir>/chatgpt-agent.db, creates
// <dataDir>/phone/, applies pending migrations and removes orphan phone
// files. It must not run while another process serves the same dataDir.
func Open(dataDir string) (*Store, error) {
	phoneDir := filepath.Join(dataDir, "phone")
	if err := os.MkdirAll(phoneDir, 0o750); err != nil {
		return nil, fmt.Errorf("create phone dir: %w", err)
	}

	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Set("_txlock", "immediate")
	dsn := (&url.URL{Scheme: "file", OmitHost: true, Path: filepath.Join(dataDir, "chatgpt-agent.db"), RawQuery: q.Encode()}).String()

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	s := &Store{db: db, phoneDir: phoneDir}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.removeOrphanPhoneFiles(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// migrate applies pending migrations one transaction at a time. user_version
// is read inside each (write-locked, _txlock=immediate) transaction, so two
// processes opening the same database at once never apply a migration twice.
func (s *Store) migrate(ctx context.Context) error {
	for {
		done := false
		err := s.tx(ctx, func(tx *sql.Tx) error {
			var version int
			if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
				return fmt.Errorf("read schema version: %w", err)
			}
			switch {
			case version > len(migrations):
				return fmt.Errorf("database schema version %d is newer than this binary (%d)", version, len(migrations))
			case version == len(migrations):
				done = true
				return nil
			}
			if _, err := tx.ExecContext(ctx, migrations[version]); err != nil {
				return fmt.Errorf("migration %d: %w", version+1, err)
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version+1)); err != nil {
				return fmt.Errorf("migration %d: %w", version+1, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

// tx runs fn in a transaction, committing when it returns nil.
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func now() int64 { return time.Now().UnixNano() }

func fromUnix(n int64) time.Time { return time.Unix(0, n).UTC() }

// affected returns ErrNotFound when res touched no row.
func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

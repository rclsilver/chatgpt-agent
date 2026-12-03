package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Person is an Immich person registered in the sidebar.
type Person struct {
	ImmichID, Name string
	CreatedAt      time.Time
}

// AddPerson registers p. Adding an existing ImmichID updates its name and
// keeps its creation time and saved photos.
func (s *Store) AddPerson(ctx context.Context, p Person) error {
	created := now()
	if !p.CreatedAt.IsZero() {
		created = p.CreatedAt.UnixNano()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO people (immich_id, name, created_at) VALUES (?, ?, ?)
		 ON CONFLICT (immich_id) DO UPDATE SET name = excluded.name`,
		p.ImmichID, p.Name, created)
	return err
}

// ListPeople returns all people ordered by name.
func (s *Store) ListPeople(ctx context.Context) ([]Person, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT immich_id, name, created_at FROM people ORDER BY name COLLATE NOCASE, immich_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	people := []Person{}
	for rows.Next() {
		var p Person
		var created int64
		if err := rows.Scan(&p.ImmichID, &p.Name, &created); err != nil {
			return nil, err
		}
		p.CreatedAt = fromUnix(created)
		people = append(people, p)
	}
	return people, rows.Err()
}

// DeletePerson removes a person and its saved photos.
func (s *Store) DeletePerson(ctx context.Context, immichID string) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM people WHERE immich_id = ?`, immichID))
}

// SavePhoto marks assetID as saved for personID. Saving twice is a no-op.
// It returns ErrNotFound when the person is not registered.
func (s *Store) SavePhoto(ctx context.Context, personID, assetID string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM people WHERE immich_id = ?`, personID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO saved_photos (person_id, asset_id, saved_at) VALUES (?, ?, ?)
			 ON CONFLICT (person_id, asset_id) DO NOTHING`,
			personID, assetID, now())
		return err
	})
}

// UnsavePhoto removes a saved photo; ErrNotFound if it was not saved.
func (s *Store) UnsavePhoto(ctx context.Context, personID, assetID string) error {
	return affected(s.db.ExecContext(ctx,
		`DELETE FROM saved_photos WHERE person_id = ? AND asset_id = ?`, personID, assetID))
}

// ListSaved returns the asset IDs saved for personID, newest saved first.
func (s *Store) ListSaved(ctx context.Context, personID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT asset_id FROM saved_photos WHERE person_id = ? ORDER BY id DESC`, personID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

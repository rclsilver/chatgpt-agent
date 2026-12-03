package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

// PhoneShot is a photo received from the phone; its bytes live in <dataDir>/phone/<ID>.
type PhoneShot struct {
	ID, Filename, MimeType string
	Size                   int64
	CreatedAt              time.Time
}

func (s *Store) phonePath(id string) string { return filepath.Join(s.phoneDir, id) }

// thumbSuffix ends the name of a shot's cached thumbnail, <ID>.thumb.jpg;
// thumbTempSuffix marks a thumbnail being written (<ID>.thumb.jpg.tmp*).
const (
	thumbSuffix     = ".thumb.jpg"
	thumbTempSuffix = thumbSuffix + ".tmp"
)

func (s *Store) thumbPath(id string) string { return filepath.Join(s.phoneDir, id+thumbSuffix) }

// ErrNoThumbnail is returned by OpenPhoneThumbnail when the shot exists but
// its thumbnail was not made yet.
var ErrNoThumbnail = errors.New("no thumbnail")

// OpenPhoneThumbnail returns the cached thumbnail of shot id; the caller
// closes the file. It fails with ErrNotFound when there is no such shot and
// ErrNoThumbnail when the thumbnail must be made (see SavePhoneThumbnail).
func (s *Store) OpenPhoneThumbnail(ctx context.Context, id string) (*os.File, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM phone_shots WHERE id = ?`, id).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	f, err := os.Open(s.thumbPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoThumbnail
	}
	return f, err
}

// SavePhoneThumbnail caches data as the thumbnail of shot id (written to a
// temporary file, then renamed). When the shot was deleted meanwhile the
// thumbnail is removed again and ErrNotFound returned.
func (s *Store) SavePhoneThumbnail(ctx context.Context, id string, data []byte) error {
	f, err := os.CreateTemp(s.phoneDir, id+thumbTempSuffix+"*")
	if err != nil {
		return fmt.Errorf("create thumbnail: %w", err)
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), 0o640)
	}
	if err == nil {
		err = os.Rename(f.Name(), s.thumbPath(id))
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("write thumbnail: %w", err)
	}
	// DeletePhoneShot removes the row, then the thumbnail: checking the row
	// after the rename means one of the two always removes it.
	var n int
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM phone_shots WHERE id = ?`, id).Scan(&n)
	if err == nil && n == 0 {
		err = ErrNotFound
	}
	if err != nil {
		os.Remove(s.thumbPath(id))
		return err
	}
	return nil
}

// AddPhoneShot writes r to disk under a new random ID and records its metadata.
// The caller is responsible for limiting the size and checking the type of r.
func (s *Store) AddPhoneShot(ctx context.Context, filename, mime string, r io.Reader) (PhoneShot, error) {
	shot := PhoneShot{ID: uuid.NewString(), Filename: filename, MimeType: mime}
	path := s.phonePath(shot.ID)

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return PhoneShot{}, fmt.Errorf("create phone file: %w", err)
	}
	shot.Size, err = io.Copy(f, r)
	if err == nil {
		// Flush to disk before the row exists: after a crash a row must never
		// point at bytes that were still in the page cache.
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return PhoneShot{}, fmt.Errorf("write phone file: %w", err)
	}

	created := now()
	shot.CreatedAt = fromUnix(created)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO phone_shots (id, filename, mime_type, size, created_at) VALUES (?, ?, ?, ?, ?)`,
		shot.ID, shot.Filename, shot.MimeType, shot.Size, created); err != nil {
		os.Remove(path)
		return PhoneShot{}, err
	}
	return shot, nil
}

// ListPhoneShots returns all phone shots, newest first.
func (s *Store) ListPhoneShots(ctx context.Context) ([]PhoneShot, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, filename, mime_type, size, created_at FROM phone_shots ORDER BY seq DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	shots := []PhoneShot{}
	for rows.Next() {
		var p PhoneShot
		var created int64
		if err := rows.Scan(&p.ID, &p.Filename, &p.MimeType, &p.Size, &created); err != nil {
			return nil, err
		}
		p.CreatedAt = fromUnix(created)
		shots = append(shots, p)
	}
	return shots, rows.Err()
}

// OpenPhoneShot returns the metadata and an open file for id; the caller closes the file.
func (s *Store) OpenPhoneShot(ctx context.Context, id string) (PhoneShot, *os.File, error) {
	p := PhoneShot{ID: id}
	var created int64
	err := s.db.QueryRowContext(ctx,
		`SELECT filename, mime_type, size, created_at FROM phone_shots WHERE id = ?`, id).
		Scan(&p.Filename, &p.MimeType, &p.Size, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return PhoneShot{}, nil, ErrNotFound
	}
	if err != nil {
		return PhoneShot{}, nil, err
	}
	p.CreatedAt = fromUnix(created)
	f, err := os.Open(s.phonePath(id))
	if errors.Is(err, os.ErrNotExist) {
		return PhoneShot{}, nil, ErrNotFound
	}
	if err != nil {
		return PhoneShot{}, nil, err
	}
	return p, f, nil
}

// DeletePhoneShot removes the shot, any cart entry pointing at it, its file
// and its thumbnail.
func (s *Store) DeletePhoneShot(ctx context.Context, id string) error {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM cart WHERE kind = 'phone' AND ref = ?`, id); err != nil {
			return err
		}
		return affected(tx.ExecContext(ctx, `DELETE FROM phone_shots WHERE id = ?`, id))
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range []string{s.phonePath(id), s.thumbPath(id)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove phone file: %w", err))
		}
	}
	return errors.Join(errs...)
}

// isPhotoID reports whether name is a canonical UUID, the form of photo IDs.
func isPhotoID(name string) bool {
	u, err := uuid.Parse(name)
	return err == nil && u.String() == name
}

// removeOrphanPhoneFiles deletes, in phone/, the files named like a photo ID
// (canonical UUID) or its thumbnail (<ID>.thumb.jpg) that have no row:
// AddPhoneShot writes the file before the row, so a crash in between leaves
// one behind. Unfinished thumbnails (<ID>.thumb.jpg.tmp*) are always
// deleted. Anything else is logged and left alone. It runs from Open, before
// the store serves requests.
func (s *Store) removeOrphanPhoneFiles(ctx context.Context) error {
	entries, err := os.ReadDir(s.phoneDir)
	if err != nil {
		return fmt.Errorf("read phone dir: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		id, temp := name, false
		if i := strings.Index(name, thumbSuffix); i >= 0 {
			id = name[:i]
			switch rest := name[i:]; {
			case rest == thumbSuffix:
			case strings.HasPrefix(rest, thumbTempSuffix):
				temp = true
			default:
				id = "" // not a photo file
			}
		}
		if !isPhotoID(id) || !e.Type().IsRegular() {
			slog.Warn("store: unexpected entry in phone dir left untouched", "name", name)
			continue
		}
		if !temp {
			var n int
			if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM phone_shots WHERE id = ?`, id).Scan(&n); err != nil {
				return fmt.Errorf("check phone file %s: %w", name, err)
			}
			if n > 0 {
				continue
			}
		}
		if err := os.Remove(filepath.Join(s.phoneDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove orphan phone file: %w", err)
		}
		slog.Info("store: removed orphan phone file", "name", name)
	}
	return nil
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, dir
}

func TestPeopleRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	for i := 0; i < 2; i++ {
		if err := s.AddPerson(ctx, Person{ImmichID: "p1", Name: "Marie"}); err != nil {
			t.Fatalf("AddPerson #%d: %v", i, err)
		}
	}
	if err := s.AddPerson(ctx, Person{ImmichID: "p2", Name: "Alice"}); err != nil {
		t.Fatalf("AddPerson: %v", err)
	}
	people, err := s.ListPeople(ctx)
	if err != nil {
		t.Fatalf("ListPeople: %v", err)
	}
	if len(people) != 2 || people[0].Name != "Alice" || people[1].ImmichID != "p1" {
		t.Fatalf("ListPeople = %+v, want Alice then Marie", people)
	}
	if people[0].CreatedAt.IsZero() {
		t.Errorf("CreatedAt not set")
	}

	if err := s.SavePhoto(ctx, "p1", "a1"); err != nil {
		t.Fatalf("SavePhoto: %v", err)
	}
	if err := s.DeletePerson(ctx, "p1"); err != nil {
		t.Fatalf("DeletePerson: %v", err)
	}
	if err := s.DeletePerson(ctx, "p1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeletePerson missing = %v, want ErrNotFound", err)
	}
	// Re-adding the person must not resurrect its saved photos.
	if err := s.AddPerson(ctx, Person{ImmichID: "p1", Name: "Marie"}); err != nil {
		t.Fatalf("AddPerson: %v", err)
	}
	saved, err := s.ListSaved(ctx, "p1")
	if err != nil {
		t.Fatalf("ListSaved: %v", err)
	}
	if len(saved) != 0 {
		t.Errorf("saved photos survived DeletePerson: %v", saved)
	}
}

func TestSavedOrder(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.AddPerson(ctx, Person{ImmichID: "p1", Name: "Marie"}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"a", "b", "b"} {
		if err := s.SavePhoto(ctx, "p1", a); err != nil {
			t.Fatalf("SavePhoto(%s): %v", a, err)
		}
	}
	got, err := s.ListSaved(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"b", "a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ListSaved = %v, want %v", got, want)
	}
	if err := s.UnsavePhoto(ctx, "p1", "a"); err != nil {
		t.Fatalf("UnsavePhoto: %v", err)
	}
	got, _ = s.ListSaved(ctx, "p1")
	if want := []string{"b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ListSaved = %v, want %v", got, want)
	}
	if err := s.UnsavePhoto(ctx, "p1", "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("UnsavePhoto missing = %v, want ErrNotFound", err)
	}
	if err := s.SavePhoto(ctx, "nobody", "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SavePhoto unknown person = %v, want ErrNotFound", err)
	}
}

func TestCartLimit(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	first, err := s.AddToCart(ctx, "immich", "a1", 2)
	if err != nil {
		t.Fatalf("AddToCart a1: %v", err)
	}
	if _, err := s.AddToCart(ctx, "immich", "a2", 2); err != nil {
		t.Fatalf("AddToCart a2: %v", err)
	}
	if _, err := s.AddToCart(ctx, "immich", "a3", 2); !errors.Is(err, ErrCartFull) {
		t.Fatalf("AddToCart a3 = %v, want ErrCartFull", err)
	}
	again, err := s.AddToCart(ctx, "immich", "a1", 2)
	if err != nil {
		t.Fatalf("re-adding a1: %v", err)
	}
	if again.ID != first.ID {
		t.Errorf("re-adding a1 gave ID %d, want %d", again.ID, first.ID)
	}

	items, err := s.ListCart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Ref != "a1" || items[1].Ref != "a2" || items[0].Kind != "immich" {
		t.Fatalf("ListCart = %+v, want a1, a2", items)
	}

	if err := s.RemoveFromCart(ctx, first.ID); err != nil {
		t.Fatalf("RemoveFromCart: %v", err)
	}
	if err := s.RemoveFromCart(ctx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("RemoveFromCart missing = %v, want ErrNotFound", err)
	}
	if _, err := s.AddToCart(ctx, "video", "x", 2); !errors.Is(err, ErrInvalidKind) {
		t.Errorf("AddToCart with unknown kind = %v, want ErrInvalidKind", err)
	}
	if _, err := s.AddToCart(ctx, "phone", "no-such-shot", 2); !errors.Is(err, ErrNotFound) {
		t.Errorf("AddToCart unknown phone shot = %v, want ErrNotFound", err)
	}
	if err := s.ClearCart(ctx); err != nil {
		t.Fatalf("ClearCart: %v", err)
	}
	if items, _ := s.ListCart(ctx); len(items) != 0 {
		t.Errorf("cart not empty after ClearCart: %+v", items)
	}
}

func TestPhoneShotDeleteRemovesFromCart(t *testing.T) {
	ctx := context.Background()
	s, dir := openTemp(t)

	shot, err := s.AddPhoneShot(ctx, "IMG_1.jpg", "image/jpeg", strings.NewReader("jpegdata"))
	if err != nil {
		t.Fatalf("AddPhoneShot: %v", err)
	}
	if shot.ID == "" || shot.Size != 8 || shot.Filename != "IMG_1.jpg" || shot.MimeType != "image/jpeg" {
		t.Fatalf("AddPhoneShot = %+v", shot)
	}
	path := filepath.Join(dir, "phone", shot.ID)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("phone file missing: %v", err)
	}

	got, f, err := s.OpenPhoneShot(ctx, shot.ID)
	if err != nil {
		t.Fatalf("OpenPhoneShot: %v", err)
	}
	data, _ := io.ReadAll(f)
	f.Close()
	if string(data) != "jpegdata" || got.ID != shot.ID {
		t.Fatalf("OpenPhoneShot = %+v %q", got, data)
	}

	if _, err := s.AddToCart(ctx, "phone", shot.ID, 10); err != nil {
		t.Fatalf("AddToCart: %v", err)
	}
	if err := s.DeletePhoneShot(ctx, shot.ID); err != nil {
		t.Fatalf("DeletePhoneShot: %v", err)
	}
	if items, _ := s.ListCart(ctx); len(items) != 0 {
		t.Errorf("cart still holds deleted shot: %+v", items)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("phone file still present: %v", err)
	}
	if _, _, err := s.OpenPhoneShot(ctx, shot.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("OpenPhoneShot deleted = %v, want ErrNotFound", err)
	}
	if err := s.DeletePhoneShot(ctx, shot.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeletePhoneShot missing = %v, want ErrNotFound", err)
	}
}

func TestPhoneShotsNewestFirst(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	var ids []string
	for _, name := range []string{"1.jpg", "2.jpg", "3.jpg"} {
		shot, err := s.AddPhoneShot(ctx, name, "image/jpeg", strings.NewReader(name))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, shot.ID)
	}
	shots, err := s.ListPhoneShots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(shots) != 3 || shots[0].ID != ids[2] || shots[2].ID != ids[0] {
		t.Fatalf("ListPhoneShots order = %+v, want newest first", shots)
	}
}

func TestReopenKeepsData(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddPerson(ctx, Person{ImmichID: "p1", Name: "Marie"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddToCart(ctx, "immich", "a1", 10); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	people, _ := s.ListPeople(ctx)
	items, _ := s.ListCart(ctx)
	if len(people) != 1 || len(items) != 1 || items[0].Ref != "a1" {
		t.Fatalf("after reopen: people=%+v cart=%+v", people, items)
	}
}

func TestOpenLayoutAndPragmas(t *testing.T) {
	s, dir := openTemp(t)
	if _, err := os.Stat(filepath.Join(dir, "chatgpt-agent.db")); err != nil {
		t.Fatalf("database file: %v", err)
	}
	var mode string
	var fk int
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q (%v), want wal", mode, err)
	}
	if err := s.db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys = %d (%v), want 1", fk, err)
	}
}

func TestCartLimitConcurrent(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	const max = 3
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		go func(i int) {
			_, err := s.AddToCart(ctx, "immich", string(rune('a'+i)), max)
			errs <- err
		}(i)
	}
	for i := 0; i < 20; i++ {
		if err := <-errs; err != nil && !errors.Is(err, ErrCartFull) {
			t.Errorf("AddToCart: %v", err)
		}
	}
	items, _ := s.ListCart(ctx)
	if len(items) != max {
		t.Fatalf("cart holds %d items, want %d", len(items), max)
	}
}

// Several processes opening an unmigrated database at once must not both run
// the same migration ("table people already exists"). The empty database is
// created in WAL mode beforehand: this test is about the migration race, not
// about SQLite's rollback→WAL conversion of a brand-new file.
func TestOpenConcurrentMigrations(t *testing.T) {
	for round := 0; round < 20; round++ {
		dir := t.TempDir()
		db, err := sql.Open("sqlite", filepath.Join(dir, "chatgpt-agent.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("PRAGMA journal_mode = WAL"); err != nil {
			t.Fatal(err)
		}
		db.Close()
		const n = 4
		type result struct {
			s   *Store
			err error
		}
		results := make(chan result, n)
		for i := 0; i < n; i++ {
			go func() {
				s, err := Open(dir)
				results <- result{s, err}
			}()
		}
		for i := 0; i < n; i++ {
			r := <-results
			if r.err != nil {
				t.Errorf("round %d: concurrent Open: %v", round, r.err)
				continue
			}
			var v int
			if err := r.s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != len(migrations) {
				t.Errorf("user_version = %d (%v), want %d", v, err, len(migrations))
			}
			r.s.Close()
		}
		if t.Failed() {
			return
		}
	}
}

// Files left in phone/ by a crash (written, no row) are removed on Open;
// anything that is not a phone photo file is left alone.
func TestOpenRemovesOrphanPhoneFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := s.AddPhoneShot(ctx, "a.jpg", "image/jpeg", strings.NewReader("kept"))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	phone := filepath.Join(dir, "phone")
	orphan := "0b7f3c1e-2d4a-4e5f-9a8b-7c6d5e4f3a2b"
	others := []string{"notes.txt", "0B7F3C1E-2D4A-4E5F-9A8B-7C6D5E4F3A2C", "{0b7f3c1e-2d4a-4e5f-9a8b-7c6d5e4f3a2d}"}
	for _, name := range append([]string{orphan}, others...) {
		if err := os.WriteFile(filepath.Join(phone, name), []byte("x"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	subdir := "1b7f3c1e-2d4a-4e5f-9a8b-7c6d5e4f3a2b"
	if err := os.Mkdir(filepath.Join(phone, subdir), 0o750); err != nil {
		t.Fatal(err)
	}

	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := os.Stat(filepath.Join(phone, orphan)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("orphan still there (%v)", err)
	}
	for _, name := range append(others, kept.ID, subdir) {
		if _, err := os.Stat(filepath.Join(phone, name)); err != nil {
			t.Errorf("%s removed: %v", name, err)
		}
	}
	_, f, err := s.OpenPhoneShot(ctx, kept.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// CartItem is one photo waiting to be dropped into ChatGPT.
type CartItem struct {
	ID      int64
	Kind    string // "immich" | "phone"
	Ref     string // Immich asset ID or phone shot ID
	AddedAt time.Time
}

// AddToCart adds (kind, ref) to the cart. If it is already there, the existing
// item is returned. ErrCartFull is returned when the cart holds max items;
// ErrNotFound when kind is "phone" and the shot does not exist; ErrInvalidKind
// when kind is neither "immich" nor "phone".
func (s *Store) AddToCart(ctx context.Context, kind, ref string, max int) (CartItem, error) {
	if kind != "immich" && kind != "phone" {
		return CartItem{}, fmt.Errorf("%w %q", ErrInvalidKind, kind)
	}
	var item CartItem
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var added int64
		err := tx.QueryRowContext(ctx,
			`SELECT id, added_at FROM cart WHERE kind = ? AND ref = ?`, kind, ref).Scan(&item.ID, &added)
		if err == nil {
			item.Kind, item.Ref, item.AddedAt = kind, ref, fromUnix(added)
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		if kind == "phone" {
			var one int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM phone_shots WHERE id = ?`, ref).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
		}

		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM cart`).Scan(&count); err != nil {
			return err
		}
		if count >= max {
			return ErrCartFull
		}

		added = now()
		res, err := tx.ExecContext(ctx,
			`INSERT INTO cart (kind, ref, added_at) VALUES (?, ?, ?)`, kind, ref, added)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		item = CartItem{ID: id, Kind: kind, Ref: ref, AddedAt: fromUnix(added)}
		return nil
	})
	if err != nil {
		return CartItem{}, err
	}
	return item, nil
}

// ListCart returns the cart in insertion order.
func (s *Store) ListCart(ctx context.Context) ([]CartItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, ref, added_at FROM cart ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []CartItem{}
	for rows.Next() {
		var it CartItem
		var added int64
		if err := rows.Scan(&it.ID, &it.Kind, &it.Ref, &added); err != nil {
			return nil, err
		}
		it.AddedAt = fromUnix(added)
		items = append(items, it)
	}
	return items, rows.Err()
}

// RemoveFromCart removes one item; ErrNotFound if it is not in the cart.
func (s *Store) RemoveFromCart(ctx context.Context, id int64) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM cart WHERE id = ?`, id))
}

// ClearCart empties the cart.
func (s *Store) ClearCart(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM cart`)
	return err
}

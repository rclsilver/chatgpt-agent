package events

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/rclsilver/chatgpt-agent/internal/store"
)

// The views below are both the payloads of the "cart" and "phone" events and
// the bodies of GET /api/cart and GET /api/phone, so that the extension handles
// one shape. They live here so that every publisher (API, phone upload) sends
// exactly the same JSON.

// CartItem is one cart entry; URLs are API paths.
type CartItem struct {
	ID       int64  `json:"id"`
	Kind     string `json:"kind"`
	Ref      string `json:"ref"`
	ThumbURL string `json:"thumbUrl"`
	FileURL  string `json:"fileUrl"`
}

// Cart is the full cart view.
type Cart struct {
	Items []CartItem `json:"items"`
	Max   int        `json:"max"`
}

// PhoneShot is one phone photo in the phone list.
type PhoneShot struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	ThumbURL  string    `json:"thumbUrl"`
	FileURL   string    `json:"fileUrl"`
}

// PhoneFileURL is the API path serving a phone photo.
func PhoneFileURL(id string) string { return "/api/phone/" + id + "/file" }

// PhoneThumbURL is the API path serving a phone photo's JPEG thumbnail.
func PhoneThumbURL(id string) string { return "/api/phone/" + id + "/thumbnail" }

// CartView reads the cart from st; max is the configured cart size.
func CartView(ctx context.Context, st *store.Store, max int) (Cart, error) {
	items, err := st.ListCart(ctx)
	if err != nil {
		return Cart{}, err
	}
	c := Cart{Items: make([]CartItem, len(items)), Max: max}
	for i, it := range items {
		v := CartItem{ID: it.ID, Kind: it.Kind, Ref: it.Ref}
		switch it.Kind {
		case "phone":
			v.ThumbURL, v.FileURL = PhoneThumbURL(it.Ref), PhoneFileURL(it.Ref)
		default:
			v.ThumbURL = "/api/assets/" + it.Ref + "/thumbnail"
			v.FileURL = "/api/assets/" + it.Ref + "/file"
		}
		c.Items[i] = v
	}
	return c, nil
}

// PhoneView reads the phone photos from st, newest first.
func PhoneView(ctx context.Context, st *store.Store) ([]PhoneShot, error) {
	shots, err := st.ListPhoneShots(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PhoneShot, len(shots))
	for i, s := range shots {
		out[i] = PhoneShot{ID: s.ID, CreatedAt: s.CreatedAt, ThumbURL: PhoneThumbURL(s.ID), FileURL: PhoneFileURL(s.ID)}
	}
	return out, nil
}

// cartEvent encodes the current cart as a "cart" event.
func (h *Hub) cartEvent(ctx context.Context) ([]byte, error) {
	c, err := CartView(ctx, h.st, h.cartMax)
	if err != nil {
		return nil, fmt.Errorf("read cart: %w", err)
	}
	return encode(KindCart, c)
}

// phoneEvent encodes the current phone photo list as a "phone" event.
func (h *Hub) phoneEvent(ctx context.Context) ([]byte, error) {
	p, err := PhoneView(ctx, h.st)
	if err != nil {
		return nil, fmt.Errorf("read phone photos: %w", err)
	}
	return encode(KindPhone, p)
}

// PublishCart publishes the current cart. Errors are logged: the change itself
// already succeeded, and clients resync when they reconnect. It does nothing
// when the hub has no store.
func (h *Hub) PublishCart(ctx context.Context) {
	h.publishView(ctx, h.cartEvent)
}

// PublishPhone publishes the current phone photo list.
func (h *Hub) PublishPhone(ctx context.Context) {
	h.publishView(ctx, h.phoneEvent)
}

// publishView reads a view and broadcasts it under viewMu, so that the last
// event of a kind always reflects the latest change and a new subscriber's
// snapshot (also taken under viewMu) is never followed by an older view.
func (h *Hub) publishView(ctx context.Context, build func(context.Context) ([]byte, error)) {
	if h.st == nil {
		return
	}
	h.viewMu.Lock()
	defer h.viewMu.Unlock()
	msg, err := build(context.WithoutCancel(ctx))
	if err != nil {
		slog.Error("events: publish view", "err", err)
		return
	}
	h.broadcast(msg)
}

// snapshot returns the "cart" then "phone" events describing the current
// state; the caller holds viewMu.
func (h *Hub) snapshot(ctx context.Context) ([][]byte, error) {
	if h.st == nil {
		return nil, nil
	}
	c, err := h.cartEvent(ctx)
	if err != nil {
		return nil, err
	}
	p, err := h.phoneEvent(ctx)
	if err != nil {
		return nil, err
	}
	return [][]byte{c, p}, nil
}

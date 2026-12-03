package events

import (
	"context"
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
	FileURL   string    `json:"fileUrl"`
}

// PhoneFileURL is the API path serving a phone photo.
func PhoneFileURL(id string) string { return "/api/phone/" + id + "/file" }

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
			v.ThumbURL, v.FileURL = PhoneFileURL(it.Ref), PhoneFileURL(it.Ref)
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
		out[i] = PhoneShot{ID: s.ID, CreatedAt: s.CreatedAt, FileURL: PhoneFileURL(s.ID)}
	}
	return out, nil
}

// PublishCart publishes the current cart. Errors are logged: the change itself
// already succeeded, and clients resync when they reconnect.
func (h *Hub) PublishCart(ctx context.Context, st *store.Store, max int) {
	h.viewMu.Lock()
	defer h.viewMu.Unlock()
	c, err := CartView(context.WithoutCancel(ctx), st, max)
	if err != nil {
		slog.Error("events: read cart", "err", err)
		return
	}
	h.Publish(KindCart, c)
}

// PublishPhone publishes the current phone photo list.
func (h *Hub) PublishPhone(ctx context.Context, st *store.Store) {
	h.viewMu.Lock()
	defer h.viewMu.Unlock()
	p, err := PhoneView(context.WithoutCancel(ctx), st)
	if err != nil {
		slog.Error("events: read phone photos", "err", err)
		return
	}
	h.Publish(KindPhone, p)
}

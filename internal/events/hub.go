// Package events fans live updates (cart, phone photos) out to the extension
// over Server-Sent Events.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/rclsilver/chatgpt-agent/internal/store"
)

// Event kinds.
const (
	KindCart  = "cart"  // payload: Cart
	KindPhone = "phone" // payload: []PhoneShot
)

const (
	pingInterval = 25 * time.Second
	// bufferSize is how many events a subscriber may lag behind before it is
	// dropped: Publish never waits for a slow client.
	bufferSize = 16
	// writeTimeout bounds each write to a client that stopped reading.
	writeTimeout = 30 * time.Second
)

// Hub broadcasts events to every connected /api/events stream.
type Hub struct {
	// st and cartMax build the views: published by PublishCart/PublishPhone
	// and sent first to every new stream. st may be nil (no views).
	st      *store.Store
	cartMax int

	mu     sync.Mutex
	subs   map[chan []byte]struct{}
	closed bool
	ping   time.Duration

	// viewMu serializes "read state, publish it" (and "read state, subscribe")
	// so that the last event of a kind always reflects the latest change, and
	// a subscriber never receives a view older than its initial snapshot.
	viewMu sync.Mutex
}

// NewHub returns an empty Hub reading its views from st (nil: Publish only);
// cartMax is the configured cart size reported in the cart view.
func NewHub(st *store.Store, cartMax int) *Hub {
	return &Hub{st: st, cartMax: cartMax, subs: make(map[chan []byte]struct{}), ping: pingInterval}
}

// encode formats one SSE event.
func encode(kind string, payload any) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return []byte("event: " + kind + "\ndata: " + string(data) + "\n\n"), nil
}

// Publish sends one event to every subscriber without blocking: a subscriber
// whose buffer is full is dropped and its stream closed (EventSource then
// reconnects and the extension reloads the state).
func (h *Hub) Publish(kind string, payload any) {
	msg, err := encode(kind, payload)
	if err != nil {
		slog.Error("events: encode payload", "kind", kind, "err", err)
		return
	}
	h.broadcast(msg)
}

func (h *Hub) broadcast(msg []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- msg:
		default:
			delete(h.subs, ch)
			close(ch)
			slog.Warn("events: slow subscriber dropped")
		}
	}
}

// Close ends every stream and refuses new ones (server shutdown).
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for ch := range h.subs {
		delete(h.subs, ch)
		close(ch)
	}
}

var errClosed = errors.New("events: hub closed")

// subscribe registers a new subscriber whose buffer already holds the current
// views. The snapshot is read and queued under viewMu, so any view published
// afterwards is queued after it.
func (h *Hub) subscribe(ctx context.Context) (chan []byte, error) {
	h.viewMu.Lock()
	defer h.viewMu.Unlock()
	initial, err := h.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, errClosed
	}
	ch := make(chan []byte, bufferSize)
	for _, msg := range initial {
		ch <- msg // fits: len(initial) < bufferSize
	}
	h.subs[ch] = struct{}{}
	return ch, nil
}

// unsubscribe removes ch unless Publish or Close already did (and closed it).
func (h *Hub) unsubscribe(ch chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
}

func (h *Hub) subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// ServeHTTP streams the current "cart" and "phone" views, then every later
// event, until the client goes away, the subscriber is dropped or the hub is
// closed.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ch, err := h.subscribe(r.Context())
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		if errors.Is(err, errClosed) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"shutting_down"}` + "\n"))
			return
		}
		slog.Error("events: initial views", "err", err)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"internal"}` + "\n"))
		return
	}
	defer h.unsubscribe(ch)

	rc := http.NewResponseController(w)
	hd := w.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("Cache-Control", "no-cache")
	hd.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// The server-wide WriteTimeout (if any) would cut the stream: each write
	// gets its own deadline instead.
	write := func(b []byte) bool {
		if err := rc.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !write(nil) {
		return
	}

	ping := time.NewTicker(h.ping)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg, ok := <-ch:
			if !ok || !write(msg) {
				return
			}
		case <-ping.C:
			if !write([]byte(": ping\n\n")) {
				return
			}
		}
	}
}

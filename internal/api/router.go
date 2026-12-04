// Package api is the JSON API used by the Firefox extension. Every route is
// behind the bearer authentication middleware.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/rclsilver/chatgpt-agent/internal/config"
	"github.com/rclsilver/chatgpt-agent/internal/events"
	"github.com/rclsilver/chatgpt-agent/internal/immich"
	"github.com/rclsilver/chatgpt-agent/internal/store"
	"github.com/rclsilver/chatgpt-agent/internal/thumb"
	"github.com/rclsilver/chatgpt-agent/internal/upload"
)

const (
	// MaxSendBytes is ChatGPT's per-image limit: larger originals are sent as
	// Immich's fullsize rendition instead.
	MaxSendBytes = 20 << 20

	maxBodyBytes = 64 << 10
	// immichJSONTimeout bounds JSON calls to Immich. Binary streams are only
	// bounded by the transport's response header timeout (see main.go), so
	// large files are never cut.
	immichJSONTimeout = 30 * time.Second
)

// Deps are the API's collaborators.
type Deps struct {
	Store  *store.Store
	Immich *immich.Client
	// Auth wraps every route; it must reject unauthenticated requests.
	Auth func(http.Handler) http.Handler
	// Events receives the "cart" and "phone" views after every change and
	// serves /api/events.
	Events *events.Hub
	// Tokens issues the phone upload tokens (POST /api/upload-tokens); the
	// route is absent when nil.
	Tokens *upload.Tokens
	Cfg    config.Config
}

type server struct {
	Deps
	// thumbSlots bounds the phone thumbnails made at once: decoding a large
	// photo may take up to thumb.MaxDecodeBytes.
	thumbSlots chan struct{}
}

// maxThumbJobs is the number of phone thumbnails made concurrently.
const maxThumbJobs = 1

// New returns the /api/ handler. It panics if deps.Auth is nil, so that the
// API can never be served without authentication by mistake.
func New(deps Deps) http.Handler {
	if deps.Auth == nil {
		panic("api: Deps.Auth is required")
	}
	if deps.Events == nil {
		panic("api: Deps.Events is required")
	}
	s := &server{Deps: deps, thumbSlots: make(chan struct{}, maxThumbJobs)}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/immich/people", s.immichPeople)
	mux.HandleFunc("GET /api/immich/people/search", s.searchImmichPeople)
	mux.HandleFunc("GET /api/immich/people/{id}/thumbnail", s.personThumbnail)
	mux.HandleFunc("GET /api/assets/{id}/thumbnail", s.assetThumbnail)
	mux.HandleFunc("GET /api/assets/{id}/file", s.assetFile)

	mux.HandleFunc("GET /api/people", s.listPeople)
	mux.HandleFunc("POST /api/people", s.addPerson)
	mux.HandleFunc("DELETE /api/people/{id}", s.deletePerson)
	mux.HandleFunc("GET /api/people/{id}/assets", s.personAssets)
	mux.HandleFunc("GET /api/people/{id}/saved", s.listSaved)
	mux.HandleFunc("PUT /api/people/{id}/saved/{assetId}", s.save)
	mux.HandleFunc("DELETE /api/people/{id}/saved/{assetId}", s.unsave)

	mux.HandleFunc("GET /api/cart", s.getCart)
	mux.HandleFunc("POST /api/cart", s.addToCart)
	mux.HandleFunc("DELETE /api/cart", s.clearCart)
	mux.HandleFunc("DELETE /api/cart/{id}", s.removeFromCart)
	mux.HandleFunc("GET /api/phone", s.listPhone)
	mux.HandleFunc("GET /api/phone/{id}/file", s.phoneFile)
	mux.HandleFunc("GET /api/phone/{id}/thumbnail", s.phoneThumbnail)
	mux.HandleFunc("DELETE /api/phone/{id}", s.deletePhone)
	mux.Handle("GET /api/events", deps.Events)
	if deps.Tokens != nil {
		mux.HandleFunc("POST /api/upload-tokens", s.issueUploadToken)
	}

	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not_found", nil)
	})

	return deps.Auth(mux)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeJSONError writes {"error": code, ...extra}.
func writeJSONError(w http.ResponseWriter, status int, code string, extra map[string]string) {
	body := map[string]string{"error": code}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, status, body)
}

// writeError maps err to a status and a stable error code. Unknown errors are
// logged (method, path and error only — never request headers) and answered
// 500 "internal" without detail.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		status int
		code   string
	)
	switch {
	case errors.Is(err, immich.ErrUpstream):
		status, code = http.StatusBadGateway, "immich_unavailable"
	case errors.Is(err, immich.ErrNotFound), errors.Is(err, store.ErrNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, immich.ErrInvalidID):
		status, code = http.StatusBadRequest, "invalid_id"
	case errors.Is(err, store.ErrCartFull):
		status, code = http.StatusConflict, "cart_full"
	case errors.Is(err, thumb.ErrInvalidImage):
		status, code = http.StatusUnprocessableEntity, "invalid_image"
	case errors.Is(err, store.ErrInvalidKind):
		status, code = http.StatusBadRequest, "invalid_kind"
	default:
		status, code = http.StatusInternalServerError, "internal"
	}
	if status >= 500 {
		slog.Error("api error", "method", r.Method, "path", r.URL.Path, "status", status, "err", err)
	}
	writeJSONError(w, status, code, nil)
}

// pageParam reads the 1-based "page" query parameter: missing → 1; present
// but not an integer ≥ 1 → ok=false (the caller answers 400 invalid_page).
func pageParam(r *http.Request) (page int, ok bool) {
	q := r.URL.Query()
	if !q.Has("page") {
		return 1, true
	}
	n, err := strconv.Atoi(q.Get("page"))
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

// readJSON decodes a small JSON body into v.
func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(v)
}

func jsonCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), immichJSONTimeout)
}

// stream copies an Immich binary answer to w. Only Content-Type and
// Content-Length are forwarded; extra headers must be set by the caller
// beforehand. Copying stops as soon as the client goes away: the write fails
// and the request context (which the upstream request uses) is cancelled.
func stream(w http.ResponseWriter, r *http.Request, resp *http.Response) {
	defer resp.Body.Close()
	h := w.Header()
	for _, k := range []string{"Content-Type", "Content-Length"} {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, resp.Body); err != nil && r.Context().Err() == nil {
		slog.Warn("stream interrupted", "path", r.URL.Path, "err", err)
	}
}

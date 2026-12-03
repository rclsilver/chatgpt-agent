package api

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/rclsilver/chatgpt-agent/internal/events"
	"github.com/rclsilver/chatgpt-agent/internal/immich"
	"github.com/rclsilver/chatgpt-agent/internal/store"
)

func (s *server) getCart(w http.ResponseWriter, r *http.Request) {
	view, err := events.CartView(r.Context(), s.Store, s.Cfg.CartMax)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// addToCart answers 201 with the new cart view (also when the photo was
// already in the cart), 409 cart_full, 400 invalid_kind / invalid_id, or 404
// for an unknown phone photo.
func (s *server) addToCart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind string `json:"kind"`
		Ref  string `json:"ref"`
	}
	if err := readJSON(w, r, &in); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", nil)
		return
	}
	if in.Kind != "immich" && in.Kind != "phone" {
		writeJSONError(w, http.StatusBadRequest, "invalid_kind", nil)
		return
	}
	// Immich asset ids and phone photo ids are both UUIDs.
	if err := immich.CheckID(in.Ref); err != nil {
		writeError(w, r, err)
		return
	}
	if _, err := s.Store.AddToCart(r.Context(), in.Kind, in.Ref, s.Cfg.CartMax); err != nil {
		writeError(w, r, err)
		return
	}
	s.Events.PublishCart(r.Context())
	view, err := events.CartView(r.Context(), s.Store, s.Cfg.CartMax)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (s *server) removeFromCart(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeJSONError(w, http.StatusBadRequest, "invalid_id", nil)
		return
	}
	err = s.Store.RemoveFromCart(r.Context(), id)
	if err == nil {
		s.Events.PublishCart(r.Context())
	}
	noContentUnlessFailed(w, r, err)
}

func (s *server) clearCart(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.ClearCart(r.Context()); err != nil {
		writeError(w, r, err)
		return
	}
	s.Events.PublishCart(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listPhone(w http.ResponseWriter, r *http.Request) {
	list, err := events.PhoneView(r.Context(), s.Store)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// servedPhoneTypes are the stored types echoed verbatim as Content-Type; any
// other value (even with parameters) is served as application/octet-stream.
var servedPhoneTypes = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true}

// phoneFile serves a phone photo with its stored type (validated) and a
// sanitized attachment name; nosniff keeps browsers from guessing another type.
func (s *server) phoneFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := immich.CheckID(id); err != nil {
		writeError(w, r, err)
		return
	}
	shot, f, err := s.Store.OpenPhoneShot(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	defer f.Close()

	ct := "application/octet-stream"
	if servedPhoneTypes[shot.MimeType] {
		ct = shot.MimeType
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Content-Disposition", contentDisposition(shot.Filename, false))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=86400")
	if fi, err := f.Stat(); err == nil {
		h.Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	}
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, f); err != nil && r.Context().Err() == nil {
		slog.Warn("phone file interrupted", "path", r.URL.Path, "err", err)
	}
}

// deletePhone removes the photo and any cart entry pointing at it.
func (s *server) deletePhone(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := immich.CheckID(id); err != nil {
		writeError(w, r, err)
		return
	}
	err := s.Store.DeletePhoneShot(r.Context(), id)
	// A failure to remove the file comes after the rows are gone: publish
	// unless nothing was there.
	if !errors.Is(err, store.ErrNotFound) {
		s.Events.PublishPhone(r.Context())
		s.Events.PublishCart(r.Context())
	}
	noContentUnlessFailed(w, r, err)
}

// qrSize is the side of the QR code PNG, in pixels.
const qrSize = 256

// issueUploadToken answers 201 {"url","expiresAt","qrPng"}: the public phone
// upload URL, its expiry (RFC 3339) and a base64 PNG QR code encoding the URL.
// Tokens live in memory: a restart invalidates the QR codes shown.
func (s *server) issueUploadToken(w http.ResponseWriter, r *http.Request) {
	token, expires := s.Tokens.Issue()
	url := s.Cfg.PublicURL + "/u/" + token
	png, err := qrcode.Encode(url, qrcode.Medium, qrSize)
	if err != nil {
		writeError(w, r, fmt.Errorf("encode QR code: %w", err))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{
		"url":       url,
		"expiresAt": expires.UTC().Format(time.RFC3339),
		"qrPng":     base64.StdEncoding.EncodeToString(png),
	})
}

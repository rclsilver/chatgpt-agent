// Package upload serves the public phone upload page reached through the QR
// code shown in the extension. Access is granted by a short-lived token in the
// URL (see Tokens); uploads are rate limited per client IP.
package upload

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rclsilver/chatgpt-agent/internal/events"
	"github.com/rclsilver/chatgpt-agent/internal/store"
)

const (
	// MaxFileBytes is the largest photo accepted (ChatGPT's per-image limit).
	MaxFileBytes = 20 << 20
	// maxRequestBytes bounds a whole POST: ten full-size photos plus the
	// multipart overhead.
	maxRequestBytes = 10*MaxFileBytes + 1<<20
	// readTimeout bounds the time to receive one POST body, so that a client
	// trickling bytes cannot hold a connection forever. It is shortened to
	// the token's remaining lifetime plus readGrace: parts arriving after
	// expiry are rejected anyway.
	readTimeout = 10 * time.Minute
	readGrace   = time.Minute
	// maxNameRunes bounds the stored file name.
	maxNameRunes = 200
	sniffLen     = 512
)

// allowedTypes maps the accepted sniffed types to the extension used when the
// client sends no usable file name.
var allowedTypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/webp": ".webp",
}

const csp = "default-src 'none'; img-src 'self' blob:; style-src 'unsafe-inline'; script-src 'self'; connect-src 'self'; form-action 'self'"

var (
	//go:embed page.html
	pageHTML []byte
	//go:embed expired.html
	expiredHTML []byte
	//go:embed upload.js
	uploadJS []byte
)

// Error codes of the POST answer, global or per rejected file.
const (
	errUnsupportedType = "unsupported_type"
	errTooLarge        = "too_large"
	errRateLimited     = "rate_limited"
	errExpired         = "expired"
	errTokenQuota      = "token_quota"
	errInvalidBody     = "invalid_body"
	errNoFiles         = "no_files"
	errInternal        = "internal"
)

var errFileTooLarge = errors.New("upload: file too large")

// Handler serves GET /u/{token}, POST /u/{token} and GET /u/static/upload.js.
type Handler struct {
	tokens  *Tokens
	st      *store.Store
	hub     *events.Hub
	cartMax int
	limiter *Limiter
	mux     *http.ServeMux
	// maxBody bounds a whole POST (maxRequestBytes; lowered in tests).
	maxBody int64
}

// NewHandler returns the public /u/ handler.
func NewHandler(tokens *Tokens, st *store.Store, hub *events.Hub, cartMax int, limiter *Limiter) *Handler {
	h := &Handler{tokens: tokens, st: st, hub: hub, cartMax: cartMax, limiter: limiter, mux: http.NewServeMux(), maxBody: maxRequestBytes}
	h.mux.HandleFunc("GET /u/static/upload.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(uploadJS)
	})
	h.mux.HandleFunc("GET /u/{token}", h.page)
	h.mux.HandleFunc("POST /u/{token}", h.upload)
	h.mux.HandleFunc("/u/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	})
	return h
}

// ServeHTTP sets the security headers shared by every answer, then routes.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", csp)
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cache-Control", "no-store")
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) page(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if !h.tokens.Valid(r.PathValue("token")) {
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write(expiredHTML)
		return
	}
	_, _ = w.Write(pageHTML)
}

type rejection struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

type result struct {
	Error       string      `json:"error,omitempty"`
	Stored      int         `json:"stored"`
	AddedToCart int         `json:"addedToCart"`
	CartFull    bool        `json:"cartFull"`
	Rejected    []rejection `json:"rejected"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// upload stores every "photos" part of a multipart body, streaming each one
// to disk. A part is accepted when the token is still valid and within its
// quota when the part starts (TokenMaxFiles / TokenMaxBytes over the token's
// lifetime), its first 512 bytes sniff as JPEG, PNG or WebP (the client's
// Content-Type is ignored) and it holds at most MaxFileBytes; each stored
// photo is then added to the cart unless the cart is full. Every file part
// within the token's validity and quota counts toward the per-client rate
// limit (per IPv4 address or IPv6 /64).
//
// The answer is 200 when at least one photo was stored; otherwise the status
// of the first problem (415 unsupported_type, 413 too_large, 429
// rate_limited / token_quota, 410 expired, 400 invalid_body / no_files).
func (h *Handler) upload(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	remaining, ok := h.tokens.Remaining(token)
	if !ok {
		writeJSON(w, http.StatusGone, result{Error: errExpired, Rejected: []rejection{}})
		return
	}
	key := rateKey(clientIP(r))
	if ok, wait := h.limiter.Check(key); !ok {
		h.rateLimited(w, wait)
		return
	}

	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(min(readTimeout, remaining+readGrace))); err != nil && !errors.Is(err, http.ErrNotSupported) {
		slog.Warn("upload: set read deadline", "err", err)
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBody)
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, result{Error: errInvalidBody, Rejected: []rejection{}})
		return
	}

	res := result{Rejected: []rejection{}}
	var (
		fatal    string // ends the request: the body cannot be read further
		firstErr string
		rateWait time.Duration
	)
	reject := func(name, code string) {
		res.Rejected = append(res.Rejected, rejection{Name: name, Error: code})
		if firstErr == "" {
			firstErr = code
		}
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			fatal = bodyError(err)
			break
		}
		if part.FormName() != "photos" || (part.FileName() == "" && part.Header.Get("Content-Type") == "") {
			part.Close()
			continue
		}
		name := part.FileName()
		// The token may have expired, or its quota been used (possibly by a
		// concurrent request), since the request started.
		resv, err := h.tokens.Reserve(token, MaxFileBytes)
		if err != nil {
			code := errExpired
			if errors.Is(err, ErrTokenQuota) {
				code = errTokenQuota
			}
			reject(name, code)
			part.Close()
			continue
		}
		if ok, wait := h.limiter.Allow(key); !ok {
			resv.Cancel()
			rateWait = wait
			reject(name, errRateLimited)
			part.Close()
			continue
		}
		code, err := h.storePart(r, part, name, resv, &res)
		part.Close()
		if err != nil {
			fatal = bodyError(err)
			if fatal == errTooLarge {
				reject(name, errTooLarge)
			}
			break
		}
		if code != "" {
			reject(name, code)
		}
	}

	if res.Stored > 0 {
		h.hub.PublishPhone(r.Context())
		h.hub.PublishCart(r.Context())
	}

	switch {
	case res.Stored > 0:
		writeJSON(w, http.StatusOK, res)
	case fatal == errTooLarge || (fatal == "" && firstErr == errTooLarge):
		res.Error = errTooLarge
		writeJSON(w, http.StatusRequestEntityTooLarge, res)
	case fatal == errInternal:
		res.Error = errInternal
		writeJSON(w, http.StatusInternalServerError, res)
	case fatal != "":
		res.Error = fatal
		writeJSON(w, http.StatusBadRequest, res)
	case firstErr == errUnsupportedType:
		res.Error = errUnsupportedType
		writeJSON(w, http.StatusUnsupportedMediaType, res)
	case firstErr == errExpired:
		res.Error = errExpired
		writeJSON(w, http.StatusGone, res)
	case firstErr == errTokenQuota:
		res.Error = errTokenQuota
		writeJSON(w, http.StatusTooManyRequests, res)
	case firstErr == errRateLimited:
		h.rateLimited(w, rateWait)
	default:
		res.Error = errNoFiles
		writeJSON(w, http.StatusBadRequest, res)
	}
}

func (h *Handler) rateLimited(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": errRateLimited})
}

// bodyError classifies an error that makes the rest of the body unreadable.
func bodyError(err error) string {
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		return errTooLarge
	case errors.Is(err, errStore):
		return errInternal
	default:
		return errInvalidBody
	}
}

var errStore = errors.New("upload: store")

// storePart sniffs and stores one file part, within resv (committed when the
// photo is stored, cancelled otherwise). It returns a rejection code for
// this file only (the next parts can still be read), or an error when the
// request must stop: a broken or oversized body, or a storage failure
// (wrapped in errStore). A rejected file leaves nothing on disk.
func (h *Handler) storePart(r *http.Request, part *multipart.Part, name string, resv *Reservation, res *result) (string, error) {
	stored := false
	defer func() {
		if !stored {
			resv.Cancel()
		}
	}()

	head := make([]byte, sniffLen)
	n, err := io.ReadFull(part, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	head = head[:n]
	mimeType := http.DetectContentType(head)
	ext, ok := allowedTypes[mimeType]
	if n == 0 || !ok {
		return errUnsupportedType, nil
	}

	src := &capReader{r: io.MultiReader(bytes.NewReader(head), part), left: resv.Bytes}
	shot, err := h.st.AddPhoneShot(r.Context(), storedName(name, ext), mimeType, src)
	if err != nil {
		switch {
		case errors.Is(err, errFileTooLarge):
			// The rest of this part is skipped by NextPart.
			if resv.Bytes < MaxFileBytes {
				return errTokenQuota, nil
			}
			return errTooLarge, nil
		case src.readErr != nil:
			return "", src.readErr
		default:
			slog.Error("upload: store photo", "err", err)
			return "", errors.Join(errStore, err)
		}
	}
	stored = true
	resv.Commit(shot.Size)
	res.Stored++

	_, err = h.st.AddToCart(r.Context(), "phone", shot.ID, h.cartMax)
	switch {
	case err == nil:
		res.AddedToCart++
	case errors.Is(err, store.ErrCartFull):
		res.CartFull = true
	default:
		// The photo is kept in "Téléphone"; the user can add it by hand.
		slog.Error("upload: add to cart", "err", err)
	}
	return "", nil
}

// capReader fails with errFileTooLarge once more than left bytes were read,
// and remembers errors coming from the request body.
type capReader struct {
	r       io.Reader
	left    int64
	readErr error
}

func (c *capReader) Read(p []byte) (int, error) {
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return 0, errFileTooLarge
	}
	if err != nil && !errors.Is(err, io.EOF) {
		c.readErr = err
	}
	return n, err
}

// storedName is the base name of the client's file name without control
// characters, at most maxNameRunes runes; "photo" + ext when nothing is left.
func storedName(client, ext string) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, strings.ReplaceAll(client, `\`, "/"))
	name = strings.TrimSpace(path.Base(name))
	if name == "." || name == ".." || name == "/" {
		name = ""
	}
	if utf8.RuneCountInString(name) > maxNameRunes {
		name = string([]rune(name)[:maxNameRunes])
	}
	if name == "" {
		return "photo" + ext
	}
	return name
}

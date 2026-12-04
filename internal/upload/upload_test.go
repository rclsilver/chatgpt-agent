package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rclsilver/chatgpt-agent/internal/events"
	"github.com/rclsilver/chatgpt-agent/internal/store"
)

const mib = 1 << 20

var (
	jpegData = append([]byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00"), bytes.Repeat([]byte{0xab}, 600)...)
	pngData  = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 100)...)
	webpData = append([]byte("RIFF\x10\x00\x00\x00WEBPVP8 "), bytes.Repeat([]byte{2}, 100)...)
)

// clock is a settable time source shared by Tokens and Limiter.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type env struct {
	h       *Handler
	st      *store.Store
	dataDir string
	tokens  *Tokens
	clock   *clock
	token   string
}

func newEnv(t *testing.T, cartMax int) *env {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := &clock{t: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	tokens := NewTokens(10*time.Minute, c.now)
	h := NewHandler(tokens, st, events.NewHub(st, cartMax), cartMax, NewLimiter(30, 10*time.Minute, c.now))
	tok, _ := tokens.Issue()
	return &env{h: h, st: st, dataDir: dir, tokens: tokens, clock: c, token: tok}
}

type file struct {
	name, contentType string
	data              []byte
}

func multipartBody(t *testing.T, files ...file) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range files {
		hdr := textproto.MIMEHeader{}
		hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="photos"; filename=%q`, f.name))
		ct := f.contentType
		if ct == "" {
			ct = "image/jpeg"
		}
		hdr.Set("Content-Type", ct)
		pw, err := mw.CreatePart(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pw.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

func (e *env) post(t *testing.T, token, remoteAddr string, files ...file) *httptest.ResponseRecorder {
	t.Helper()
	body, ct := multipartBody(t, files...)
	req := httptest.NewRequest("POST", "/u/"+token, body)
	req.Header.Set("Content-Type", ct)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	return w
}

func (e *env) get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

type apiResult struct {
	Error       string `json:"error"`
	Stored      int    `json:"stored"`
	AddedToCart int    `json:"addedToCart"`
	CartFull    bool   `json:"cartFull"`
	Rejected    []struct {
		Name  string `json:"name"`
		Error string `json:"error"`
	} `json:"rejected"`
}

func decode(t *testing.T, w *httptest.ResponseRecorder, status int) apiResult {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status = %d, want %d (body %s)", w.Code, status, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}
	var r apiResult
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatalf("body %q: %v", w.Body, err)
	}
	return r
}

// wantNothingStored checks that no phone photo row nor file exists.
func (e *env) wantNothingStored(t *testing.T) {
	t.Helper()
	shots, err := e.st.ListPhoneShots(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(shots) != 0 {
		t.Errorf("%d phone shots stored", len(shots))
	}
	entries, err := os.ReadDir(filepath.Join(e.dataDir, "phone"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%d files left in phone dir", len(entries))
	}
}

func TestUploadStoresAndAddsToCart(t *testing.T) {
	e := newEnv(t, 10)
	w := e.post(t, e.token, "",
		file{name: "../../etc/IMG_1.jpg", contentType: "text/html", data: jpegData},
		file{name: "", data: pngData},
	)
	r := decode(t, w, http.StatusOK)
	if r.Stored != 2 || r.AddedToCart != 2 || r.CartFull || len(r.Rejected) != 0 {
		t.Fatalf("apiResult = %+v", r)
	}
	cart, err := e.st.ListCart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(cart) != 2 || cart[0].Kind != "phone" || cart[1].Kind != "phone" {
		t.Fatalf("cart = %+v", cart)
	}
	shots, _ := e.st.ListPhoneShots(context.Background())
	got := map[string]string{}
	for _, s := range shots {
		got[s.Filename] = s.MimeType
	}
	want := map[string]string{"IMG_1.jpg": "image/jpeg", "photo.png": "image/png"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("stored = %v, want %v", got, want)
	}
	_, f, err := e.st.OpenPhoneShot(context.Background(), cart[0].Ref)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if b, _ := io.ReadAll(f); !bytes.Equal(b, jpegData) {
		t.Errorf("stored bytes differ (%d bytes)", len(b))
	}
}

func TestUploadWebP(t *testing.T) {
	e := newEnv(t, 10)
	r := decode(t, e.post(t, e.token, "", file{name: "a", data: webpData}), http.StatusOK)
	if r.Stored != 1 {
		t.Fatalf("apiResult = %+v", r)
	}
	shots, _ := e.st.ListPhoneShots(context.Background())
	if shots[0].MimeType != "image/webp" || shots[0].Filename != "a" {
		t.Errorf("shot = %+v", shots[0])
	}
}

func TestUploadCartFull(t *testing.T) {
	e := newEnv(t, 1)
	if _, err := e.st.AddToCart(context.Background(), "immich", "1c5d7b4f-3a6e-4d2b-8f9c-8e7a6b5c4d3e", 1); err != nil {
		t.Fatal(err)
	}
	r := decode(t, e.post(t, e.token, "", file{name: "a.jpg", data: jpegData}), http.StatusOK)
	if r.Stored != 1 || r.AddedToCart != 0 || !r.CartFull {
		t.Fatalf("apiResult = %+v", r)
	}
	shots, _ := e.st.ListPhoneShots(context.Background())
	if len(shots) != 1 {
		t.Fatalf("phone shots = %d, want 1", len(shots))
	}
	cart, _ := e.st.ListCart(context.Background())
	if len(cart) != 1 || cart[0].Kind != "immich" {
		t.Errorf("cart = %+v", cart)
	}
}

func TestUploadExpiredToken(t *testing.T) {
	e := newEnv(t, 10)
	e.clock.add(11 * time.Minute)
	for _, tok := range []string{e.token, "unknown-token"} {
		w := e.get("/u/" + tok)
		if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "Lien expiré, rescanne le QR code") {
			t.Errorf("GET %s: %d %s", tok, w.Code, w.Body)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("GET Content-Type = %q", ct)
		}
		if r := decode(t, e.post(t, tok, "", file{name: "a.jpg", data: jpegData}), http.StatusGone); r.Error != "expired" {
			t.Errorf("POST error = %q", r.Error)
		}
	}
	if e.tokens.Valid(e.token) {
		t.Error("expired token still valid")
	}
	e.wantNothingStored(t)
}

func TestUploadRejectsNonImage(t *testing.T) {
	e := newEnv(t, 10)
	r := decode(t, e.post(t, e.token, "", file{name: "x.jpg", contentType: "image/jpeg", data: []byte("hello, I am text")}), http.StatusUnsupportedMediaType)
	if r.Error != "unsupported_type" || r.Stored != 0 || len(r.Rejected) != 1 ||
		r.Rejected[0].Name != "x.jpg" || r.Rejected[0].Error != "unsupported_type" {
		t.Fatalf("apiResult = %+v", r)
	}
	// GIF and SVG are not accepted either.
	decode(t, e.post(t, e.token, "", file{name: "a.gif", data: []byte("GIF89a......")}), http.StatusUnsupportedMediaType)
	decode(t, e.post(t, e.token, "", file{name: "a.svg", data: []byte("<svg xmlns='http://www.w3.org/2000/svg'/>")}), http.StatusUnsupportedMediaType)
	decode(t, e.post(t, e.token, "", file{name: "empty.jpg", data: nil}), http.StatusUnsupportedMediaType)
	e.wantNothingStored(t)
}

func TestUploadTooLarge(t *testing.T) {
	e := newEnv(t, 10)
	big := append(append([]byte{}, jpegData...), make([]byte, 21*mib)...)
	r := decode(t, e.post(t, e.token, "", file{name: "big.jpg", data: big}), http.StatusRequestEntityTooLarge)
	if r.Error != "too_large" || len(r.Rejected) != 1 || r.Rejected[0].Error != "too_large" {
		t.Fatalf("apiResult = %+v", r)
	}
	e.wantNothingStored(t)

	// Exactly 20 MiB is accepted.
	exact := append(append([]byte{}, jpegData...), make([]byte, 20*mib-len(jpegData))...)
	decode(t, e.post(t, e.token, "", file{name: "ok.jpg", data: exact}), http.StatusOK)
}

func TestUploadRequestTooLarge(t *testing.T) {
	e := newEnv(t, 10)
	e.h.maxBody = 2000
	big := append(append([]byte{}, jpegData...), make([]byte, 1500)...)

	// The second photo crosses the request limit: the first one is kept.
	r := decode(t, e.post(t, e.token, "", file{name: "a.jpg", data: jpegData}, file{name: "b.jpg", data: big}), http.StatusOK)
	if r.Stored != 1 || len(r.Rejected) != 1 || r.Rejected[0].Name != "b.jpg" || r.Rejected[0].Error != "too_large" {
		t.Fatalf("result = %+v", r)
	}
	entries, _ := os.ReadDir(filepath.Join(e.dataDir, "phone"))
	if len(entries) != 1 {
		t.Errorf("%d files on disk, want 1", len(entries))
	}

	e2 := newEnv(t, 10)
	e2.h.maxBody = 2000
	r = decode(t, e2.post(t, e2.token, "", file{name: "b.jpg", data: big}), http.StatusRequestEntityTooLarge)
	if r.Error != "too_large" {
		t.Fatalf("result = %+v", r)
	}
	e2.wantNothingStored(t)
}

func TestUploadMixed(t *testing.T) {
	e := newEnv(t, 10)
	r := decode(t, e.post(t, e.token, "",
		file{name: "a.jpg", data: jpegData},
		file{name: "notes.txt", data: []byte("plain text")},
	), http.StatusOK)
	if r.Stored != 1 || r.AddedToCart != 1 || r.Error != "" || len(r.Rejected) != 1 || r.Rejected[0].Name != "notes.txt" {
		t.Fatalf("apiResult = %+v", r)
	}
	shots, _ := e.st.ListPhoneShots(context.Background())
	entries, _ := os.ReadDir(filepath.Join(e.dataDir, "phone"))
	if len(shots) != 1 || len(entries) != 1 {
		t.Errorf("rows %d files %d, want 1 and 1", len(shots), len(entries))
	}
}

func TestUploadNoFiles(t *testing.T) {
	e := newEnv(t, 10)
	if r := decode(t, e.post(t, e.token, ""), http.StatusBadRequest); r.Error != "no_files" {
		t.Errorf("error = %q", r.Error)
	}
	req := httptest.NewRequest("POST", "/u/"+e.token, strings.NewReader("x"))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	if r := decode(t, w, http.StatusBadRequest); r.Error != "invalid_body" {
		t.Errorf("error = %q", r.Error)
	}
}

func TestUploadRateLimit(t *testing.T) {
	e := newEnv(t, 100)
	e.tokens.maxFiles = 100 // the rate limit, not the token quota, is under test
	ten := make([]file, 10)
	for i := range ten {
		ten[i] = file{name: fmt.Sprintf("%d.jpg", i), data: jpegData}
	}
	const ip = "192.0.2.7:1234"
	for i := 0; i < 3; i++ {
		if r := decode(t, e.post(t, e.token, ip, ten...), http.StatusOK); r.Stored != 10 {
			t.Fatalf("batch %d: %+v", i, r)
		}
		e.clock.add(time.Minute)
	}
	w := e.post(t, e.token, ip, file{name: "31.jpg", data: jpegData})
	if r := decode(t, w, http.StatusTooManyRequests); r.Error != "rate_limited" {
		t.Fatalf("error = %q", r.Error)
	}
	// The oldest uploads leave the window 10 min after they happened: 7 min from now.
	if ra := w.Header().Get("Retry-After"); ra != "420" {
		t.Errorf("Retry-After = %q, want 420", ra)
	}
	// Another client is not limited.
	decode(t, e.post(t, e.token, "192.0.2.8:1", file{name: "a.jpg", data: jpegData}), http.StatusOK)

	e.clock.add(7 * time.Minute)
	e.token, _ = e.tokens.Issue() // the first one expired meanwhile
	decode(t, e.post(t, e.token, ip, file{name: "a.jpg", data: jpegData}), http.StatusOK)
	shots, _ := e.st.ListPhoneShots(context.Background())
	if len(shots) != 32 {
		t.Errorf("stored %d, want 32", len(shots))
	}
}

func TestUploadRateLimitWithinRequest(t *testing.T) {
	e := newEnv(t, 100)
	e.tokens.maxFiles = 100 // the rate limit, not the token quota, is under test
	files := make([]file, 32)
	for i := range files {
		files[i] = file{name: fmt.Sprintf("%d.jpg", i), data: jpegData}
	}
	r := decode(t, e.post(t, e.token, "", files...), http.StatusOK)
	if r.Stored != 30 || len(r.Rejected) != 2 || r.Rejected[0].Error != "rate_limited" {
		t.Fatalf("apiResult = %+v", r)
	}
}

func TestTokenReusableWithinTTL(t *testing.T) {
	e := newEnv(t, 10)
	e.clock.add(time.Minute)
	decode(t, e.post(t, e.token, "", file{name: "a.jpg", data: jpegData}), http.StatusOK)
	e.clock.add(8 * time.Minute)
	decode(t, e.post(t, e.token, "", file{name: "b.jpg", data: jpegData}), http.StatusOK)
	if w := e.get("/u/" + e.token); w.Code != http.StatusOK {
		t.Errorf("GET page: %d", w.Code)
	}
}

func TestPageAndScript(t *testing.T) {
	e := newEnv(t, 10)
	for _, tc := range []struct{ path, ctype, contains string }{
		{"/u/" + e.token, "text/html", `accept="image/*" multiple`},
		{"/u/static/upload.js", "text/javascript", "Panier plein : photo gardée dans Téléphone"},
		{"/u/static/upload.js", "text/javascript", "Format non pris en charge : envoie une photo JPEG, PNG ou WebP"},
	} {
		w := e.get(tc.path)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", tc.path, w.Code)
		}
		h := w.Header()
		if !strings.HasPrefix(h.Get("Content-Type"), tc.ctype) {
			t.Errorf("%s Content-Type = %q", tc.path, h.Get("Content-Type"))
		}
		if !strings.Contains(w.Body.String(), tc.contains) {
			t.Errorf("%s does not contain %q", tc.path, tc.contains)
		}
		wantSecurityHeaders(t, h)
	}
	page := e.get("/u/" + e.token).Body.String()
	if !strings.Contains(page, `<script src="/u/static/upload.js"></script>`) || strings.Count(page, "<script") != 1 {
		t.Error("page must load its script from /u/static/upload.js and have no inline script")
	}
	if !strings.Contains(page, `lang="fr"`) {
		t.Error("page is not in French")
	}
	wantSecurityHeaders(t, e.get("/u/nope").Header())
	wantSecurityHeaders(t, e.post(t, e.token, "", file{name: "a.jpg", data: jpegData}).Header())
}

func wantSecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	want := map[string]string{
		"Content-Security-Policy": "default-src 'none'; img-src 'self' blob:; style-src 'unsafe-inline'; script-src 'self'; connect-src 'self'; form-action 'self'",
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           "no-store",
	}
	for k, v := range want {
		if h.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, h.Get(k), v)
		}
	}
}

func TestClientIP(t *testing.T) {
	cases := []struct{ remote, xff, want string }{
		{"192.0.2.1:5000", "", "192.0.2.1"},
		{"192.0.2.1:5000", "203.0.113.9", "192.0.2.1"},                  // untrusted peer: header ignored
		{"10.244.3.4:5000", "203.0.113.9", "203.0.113.9"},               // Traefik
		{"10.244.3.4:5000", "198.51.100.1, 203.0.113.9", "203.0.113.9"}, // spoofed left entry ignored
		{"10.244.3.4:5000", "", "10.244.3.4"},
		{"10.244.3.4:5000", "garbage", "10.244.3.4"},
		{"[2001:db8::1]:5000", "", "2001:db8::1"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := clientIP(r); got != c.want {
			t.Errorf("clientIP(%q, %q) = %q, want %q", c.remote, c.xff, got, c.want)
		}
	}
}

func TestTokens(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	tk := NewTokens(10*time.Minute, c.now)
	a, exp := tk.Issue()
	b, _ := tk.Issue()
	if a == b || len(a) != 43 || strings.ContainsAny(a, "+/=") {
		t.Fatalf("tokens %q %q", a, b)
	}
	if !exp.Equal(c.now().Add(10 * time.Minute)) {
		t.Errorf("expires = %v", exp)
	}
	if !tk.Valid(a) || tk.Valid("") || tk.Valid("x") {
		t.Error("validity")
	}
	c.add(10 * time.Minute)
	if tk.Valid(a) {
		t.Error("token valid at expiry")
	}
	tk.Issue()
	tk.mu.Lock()
	n := len(tk.m)
	tk.mu.Unlock()
	if n != 1 {
		t.Errorf("%d tokens kept, expired ones must be purged", n)
	}
}

func manyFiles(n int, prefix string) []file {
	files := make([]file, n)
	for i := range files {
		files[i] = file{name: fmt.Sprintf("%s%d.jpg", prefix, i), data: jpegData}
	}
	return files
}

func TestUploadTokenQuotaFiles(t *testing.T) {
	e := newEnv(t, 100)
	e.h.limiter = NewLimiter(1000, 10*time.Minute, e.clock.now)

	decode(t, e.post(t, e.token, "", manyFiles(25, "a")...), http.StatusOK)
	r := decode(t, e.post(t, e.token, "", manyFiles(10, "b")...), http.StatusOK)
	if r.Stored != 5 || len(r.Rejected) != 5 {
		t.Fatalf("apiResult = %+v", r)
	}
	for _, rj := range r.Rejected {
		if rj.Error != "token_quota" {
			t.Errorf("rejected = %+v", rj)
		}
	}
	r = decode(t, e.post(t, e.token, "", file{name: "c.jpg", data: jpegData}), http.StatusTooManyRequests)
	if r.Error != "token_quota" || r.Stored != 0 || len(r.Rejected) != 1 || r.Rejected[0].Error != "token_quota" {
		t.Fatalf("apiResult = %+v", r)
	}
	shots, _ := e.st.ListPhoneShots(context.Background())
	if len(shots) != 30 {
		t.Errorf("stored %d, want 30", len(shots))
	}
	// Another token has its own quota.
	tok, _ := e.tokens.Issue()
	decode(t, e.post(t, tok, "", file{name: "d.jpg", data: jpegData}), http.StatusOK)
}

func TestUploadTokenQuotaBytes(t *testing.T) {
	e := newEnv(t, 100)
	e.tokens.maxBytes = int64(3*len(jpegData) + 100)

	r := decode(t, e.post(t, e.token, "", manyFiles(4, "a")...), http.StatusOK)
	if r.Stored != 3 || len(r.Rejected) != 1 || r.Rejected[0].Name != "a3.jpg" || r.Rejected[0].Error != "token_quota" {
		t.Fatalf("apiResult = %+v", r)
	}
	r = decode(t, e.post(t, e.token, "", file{name: "b.jpg", data: jpegData}), http.StatusTooManyRequests)
	if r.Error != "token_quota" {
		t.Fatalf("apiResult = %+v", r)
	}
	// A file that does not fit is not left on disk.
	entries, _ := os.ReadDir(filepath.Join(e.dataDir, "phone"))
	if len(entries) != 3 {
		t.Errorf("%d files on disk, want 3", len(entries))
	}
}

func TestTokenQuotaDefaults(t *testing.T) {
	tk := NewTokens(time.Minute, time.Now)
	if tk.maxFiles != 30 || tk.maxBytes != 300*mib {
		t.Fatalf("quota = %d files, %d bytes", tk.maxFiles, tk.maxBytes)
	}
}

// clockHook advances the clock when the body reader reaches it.
type clockHook struct {
	c *clock
	d time.Duration
}

func (h clockHook) Read([]byte) (int, error) {
	h.c.add(h.d)
	return 0, io.EOF
}

// The token expires while a request is being read: the parts that follow are
// rejected.
func TestUploadExpiresMidRequest(t *testing.T) {
	e := newEnv(t, 10)
	body, ct := multipartBody(t, file{name: "a.jpg", data: jpegData}, file{name: "b.jpg", data: jpegData}, file{name: "c.jpg", data: jpegData})
	raw, _ := io.ReadAll(body)
	boundary := "--" + strings.TrimPrefix(ct, "multipart/form-data; boundary=")
	second := bytes.Index(raw[len(boundary):], []byte(boundary)) + len(boundary)
	// Clock moves past expiry once the first part's content was read.
	r := io.MultiReader(bytes.NewReader(raw[:second]), clockHook{e.clock, 11 * time.Minute}, bytes.NewReader(raw[second:]))
	req := httptest.NewRequest("POST", "/u/"+e.token, r)
	req.Header.Set("Content-Type", ct)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	res := decode(t, w, http.StatusOK)
	if res.Stored != 1 || len(res.Rejected) != 2 || res.Rejected[0].Name != "b.jpg" ||
		res.Rejected[0].Error != "expired" || res.Rejected[1].Error != "expired" {
		t.Fatalf("apiResult = %+v", res)
	}

	// Nothing stored at all: 410.
	e2 := newEnv(t, 10)
	body, ct = multipartBody(t, file{name: "a.jpg", data: jpegData})
	req = httptest.NewRequest("POST", "/u/"+e2.token, io.MultiReader(clockHook{e2.clock, 11 * time.Minute}, body))
	req.Header.Set("Content-Type", ct)
	w = httptest.NewRecorder()
	e2.h.ServeHTTP(w, req)
	if res := decode(t, w, http.StatusGone); res.Error != "expired" || len(res.Rejected) != 1 {
		t.Fatalf("apiResult = %+v", res)
	}
	e2.wantNothingStored(t)
}

// deadlineRecorder records the read deadline set through ResponseController.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (d *deadlineRecorder) SetReadDeadline(t time.Time) error {
	d.deadline = t
	return nil
}

func TestUploadReadDeadline(t *testing.T) {
	for _, tc := range []struct {
		elapsed, want time.Duration
	}{
		{0, 10 * time.Minute},              // 10 min left + 1 min > 10 min
		{7 * time.Minute, 4 * time.Minute}, // 3 min left + 1 min
		{9*time.Minute + 30*time.Second, 90 * time.Second},
	} {
		e := newEnv(t, 10)
		e.clock.add(tc.elapsed)
		body, ct := multipartBody(t, file{name: "a.jpg", data: jpegData})
		req := httptest.NewRequest("POST", "/u/"+e.token, body)
		req.Header.Set("Content-Type", ct)
		w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		before := time.Now()
		e.h.ServeHTTP(w, req)
		decode(t, w.ResponseRecorder, http.StatusOK)
		got := w.deadline.Sub(before)
		if got < tc.want || got > tc.want+5*time.Second {
			t.Errorf("elapsed %v: read deadline in %v, want %v", tc.elapsed, got, tc.want)
		}
	}
}

func TestRateKey(t *testing.T) {
	cases := []struct{ ip, want string }{
		{"192.0.2.1", "192.0.2.1"},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64"},
		{"2001:db8:1:2::ffff", "2001:db8:1:2::/64"},
		{"::ffff:192.0.2.1", "192.0.2.1"},
		{"not-an-ip", "not-an-ip"},
	}
	for _, c := range cases {
		if got := rateKey(c.ip); got != c.want {
			t.Errorf("rateKey(%q) = %q, want %q", c.ip, got, c.want)
		}
	}
}

func TestUploadRateLimitIPv6Prefix(t *testing.T) {
	e := newEnv(t, 100)
	e.h.limiter = NewLimiter(1, 10*time.Minute, e.clock.now)
	one := file{name: "a.jpg", data: jpegData}
	decode(t, e.post(t, e.token, "[2001:db8:0:1::1]:1000", one), http.StatusOK)
	decode(t, e.post(t, e.token, "[2001:db8:0:1:ffff::9]:1000", one), http.StatusTooManyRequests) // same /64
	decode(t, e.post(t, e.token, "[2001:db8:0:2::1]:1000", one), http.StatusOK)                   // other /64
	decode(t, e.post(t, e.token, "192.0.2.1:1000", one), http.StatusOK)
	decode(t, e.post(t, e.token, "192.0.2.2:1000", one), http.StatusOK) // IPv4: full address
	decode(t, e.post(t, e.token, "192.0.2.1:2000", one), http.StatusTooManyRequests)
}

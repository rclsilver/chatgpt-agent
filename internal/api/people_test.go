package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rclsilver/chatgpt-agent/internal/config"
	"github.com/rclsilver/chatgpt-agent/internal/events"
	"github.com/rclsilver/chatgpt-agent/internal/immich"
	"github.com/rclsilver/chatgpt-agent/internal/store"
)

const (
	testToken = "Bearer test"
	personA   = "0b4c6a3e-2f5d-4c1a-9e8b-7d6f5a4b3c2d"
	assetA    = "1c5d7b4f-3a6e-4d2b-8f9c-8e7a6b5c4d3e"
	assetB    = "2d6e8c5a-4b7f-4e3c-9a0d-9f8b7c6d5e4f"
	mib       = 1 << 20
)

// stubAuth stands in for auth.Verifier.Middleware: it only lets requests
// carrying testToken through.
func stubAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != testToken {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"unauthorized"}`)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// fakeImmich records every request it receives ("GET /path?query").
type fakeImmich struct {
	t   *testing.T
	srv *httptest.Server
	h   http.HandlerFunc

	mu   sync.Mutex
	reqs []string
}

func (f *fakeImmich) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func (f *fakeImmich) requested(substr string) bool {
	for _, r := range f.requests() {
		if strings.Contains(r, substr) {
			return true
		}
	}
	return false
}

type env struct {
	h      http.Handler
	st     *store.Store
	immich *fakeImmich
	hub    *events.Hub
	// phoneDir is the store's phone photo directory.
	phoneDir string
}

func newEnv(t *testing.T, h http.HandlerFunc) *env {
	t.Helper()
	return newEnvCfg(t, h, config.Config{CartMax: 10})
}

func newEnvCfg(t *testing.T, h http.HandlerFunc, cfg config.Config) *env {
	t.Helper()
	f := &fakeImmich{t: t, h: h}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		if strings.Contains(r.URL.RawQuery, "size=preview") {
			t.Errorf("preview rendition requested: %s", r.URL)
		}
		if f.h == nil {
			http.NotFound(w, r)
			return
		}
		f.h(w, r)
	}))
	t.Cleanup(f.srv.Close)

	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	hub := events.NewHub(st, cfg.CartMax)
	handler := New(Deps{
		Store:  st,
		Immich: immich.New(f.srv.URL, "key", f.srv.Client()),
		Auth:   stubAuth,
		Events: hub,
		Cfg:    cfg,
	})
	return &env{h: handler, st: st, immich: f, hub: hub, phoneDir: filepath.Join(dataDir, "phone")}
}

func (e *env) do(method, path, body string) *httptest.ResponseRecorder {
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Authorization", testToken)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	return w
}

func wantError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) map[string]string {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status = %d, want %d (body %s)", w.Code, status, w.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", w.Body, err)
	}
	if body["error"] != code {
		t.Fatalf("error = %q, want %q (body %s)", body["error"], code, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	return body
}

// fakeAsset serves one asset's metadata, original and fullsize rendition.
type fakeAsset struct {
	id, mime, name string
	size           int64 // 0 = no exifInfo
	hasFullsize    bool
	fullsize404    bool // Immich answers 404 instead of redirecting
}

func (a fakeAsset) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		base := "/api/assets/" + a.id
		switch {
		case r.URL.Path == base:
			exif := "null"
			if a.size > 0 {
				exif = fmt.Sprintf(`{"fileSizeInByte":%d}`, a.size)
			}
			fmt.Fprintf(w, `{"id":%q,"originalMimeType":%q,"originalFileName":%q,"localDateTime":"2024-05-01T10:00:00.000Z","exifInfo":%s}`,
				a.id, a.mime, a.name, exif)
		case r.URL.Path == base+"/original":
			w.Header().Set("Content-Type", a.mime)
			w.Header().Set("Content-Length", "8")
			w.Header().Set("Set-Cookie", "immich=secret")
			w.Header().Set("X-Immich-Internal", "1")
			_, _ = io.WriteString(w, "ORIGINAL")
		case r.URL.Path == base+"/thumbnail" && r.URL.Query().Get("size") == "fullsize":
			if a.fullsize404 {
				http.NotFound(w, r)
				return
			}
			if !a.hasFullsize {
				// Immich v3.4.2: no fullsize file → redirect to another rendition.
				http.Redirect(w, r, base+"/thumbnail?size=preview", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = io.WriteString(w, "FULLSIZE")
		default:
			t.Errorf("unexpected Immich request %s", r.URL)
			http.NotFound(w, r)
		}
	}
}

func TestAssetFileOriginal(t *testing.T) {
	a := fakeAsset{id: assetA, mime: "image/jpeg", name: "IMG_1.jpg", size: 5 * mib}
	e := newEnv(t, a.handler(t))
	w := e.do("GET", "/api/assets/"+assetA+"/file", "")
	if w.Code != 200 || w.Body.String() != "ORIGINAL" {
		t.Fatalf("status %d body %q", w.Code, w.Body)
	}
	h := w.Header()
	if h.Get("X-Chatgpt-Agent-Source") != "original" {
		t.Errorf("source = %q", h.Get("X-Chatgpt-Agent-Source"))
	}
	if h.Get("Content-Type") != "image/jpeg" || h.Get("Content-Length") != "8" {
		t.Errorf("Content-Type %q Content-Length %q", h.Get("Content-Type"), h.Get("Content-Length"))
	}
	if got := h.Get("Content-Disposition"); got != "attachment; filename=IMG_1.jpg" {
		t.Errorf("Content-Disposition = %q", got)
	}
	if h.Get("Set-Cookie") != "" || h.Get("X-Immich-Internal") != "" {
		t.Errorf("upstream headers leaked: %v", h)
	}
	if e.immich.requested("size=fullsize") {
		t.Errorf("fullsize requested for a small JPEG: %v", e.immich.requests())
	}
}

func TestAssetFileUnknownSizeSendsOriginal(t *testing.T) {
	a := fakeAsset{id: assetA, mime: "image/png", name: "x.png"}
	e := newEnv(t, a.handler(t))
	w := e.do("GET", "/api/assets/"+assetA+"/file", "")
	if w.Code != 200 || w.Header().Get("X-Chatgpt-Agent-Source") != "original" {
		t.Fatalf("status %d source %q", w.Code, w.Header().Get("X-Chatgpt-Agent-Source"))
	}
}

// Unknown EXIF size, but Immich announces an original over MaxSendBytes: the
// original is not streamed, the fullsize logic applies instead.
func TestAssetFileUnknownSizeTooBigOriginal(t *testing.T) {
	for _, hasFullsize := range []bool{true, false} {
		a := fakeAsset{id: assetA, mime: "image/jpeg", name: "big.jpg", hasFullsize: hasFullsize}
		meta := a.handler(t)
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/assets/"+assetA+"/original" {
				w.Header().Set("Content-Type", "image/jpeg")
				w.Header().Set("Content-Length", fmt.Sprint(MaxSendBytes+1))
				w.WriteHeader(http.StatusOK)
				return // body never read by the API
			}
			meta(w, r)
		})
		w := e.do("GET", "/api/assets/"+assetA+"/file", "")
		if hasFullsize {
			if w.Code != 200 || w.Body.String() != "FULLSIZE" || w.Header().Get("X-Chatgpt-Agent-Source") != "fullsize" {
				t.Fatalf("status %d body %q source %q", w.Code, w.Body, w.Header().Get("X-Chatgpt-Agent-Source"))
			}
			if got := w.Header().Get("Content-Disposition"); got != "attachment; filename=big.jpg" {
				t.Errorf("Content-Disposition = %q", got)
			}
			continue
		}
		body := wantError(t, w, http.StatusUnprocessableEntity, "no_fullsize")
		if body["reason"] != "too_large" {
			t.Errorf("reason = %q, want too_large", body["reason"])
		}
	}
}

func TestAssetFileHeic(t *testing.T) {
	a := fakeAsset{id: assetA, mime: "image/heic", name: "IMG_2.HEIC", size: 3 * mib, hasFullsize: true}
	e := newEnv(t, a.handler(t))
	w := e.do("GET", "/api/assets/"+assetA+"/file", "")
	if w.Code != 200 || w.Body.String() != "FULLSIZE" {
		t.Fatalf("status %d body %q", w.Code, w.Body)
	}
	h := w.Header()
	if h.Get("X-Chatgpt-Agent-Source") != "fullsize" || h.Get("Content-Type") != "image/jpeg" {
		t.Errorf("source %q type %q", h.Get("X-Chatgpt-Agent-Source"), h.Get("Content-Type"))
	}
	if got := h.Get("Content-Disposition"); got != "attachment; filename=IMG_2.jpg" {
		t.Errorf("Content-Disposition = %q", got)
	}
	if e.immich.requested("/original") {
		t.Errorf("original requested for HEIC: %v", e.immich.requests())
	}
}

func TestAssetFileTooBig(t *testing.T) {
	// Immich has no fullsize rendition for web formats: it redirects.
	a := fakeAsset{id: assetA, mime: "image/jpeg", name: "big.jpg", size: 25 * mib}
	e := newEnv(t, a.handler(t))
	w := e.do("GET", "/api/assets/"+assetA+"/file", "")
	body := wantError(t, w, http.StatusUnprocessableEntity, "no_fullsize")
	if body["reason"] != "too_large" {
		t.Errorf("reason = %q, want too_large", body["reason"])
	}
	if !e.immich.requested("size=fullsize") || e.immich.requested("/original") {
		t.Errorf("requests = %v, want fullsize only", e.immich.requests())
	}
}

func TestAssetFileNoFullsize(t *testing.T) {
	a := fakeAsset{id: assetA, mime: "image/heic", name: "IMG_3.HEIC", size: 2 * mib}
	e := newEnv(t, a.handler(t))
	w := e.do("GET", "/api/assets/"+assetA+"/file", "")
	body := wantError(t, w, http.StatusUnprocessableEntity, "no_fullsize")
	if body["reason"] != "unsupported_format" {
		t.Errorf("reason = %q, want unsupported_format", body["reason"])
	}
	if e.immich.requested("size=preview") || e.immich.requested("/original") {
		t.Errorf("requests = %v, never preview nor original", e.immich.requests())
	}
}

func TestAssetFileFullsize404(t *testing.T) {
	a := fakeAsset{id: assetA, mime: "image/heic", name: "IMG_3.HEIC", size: 2 * mib, fullsize404: true}
	e := newEnv(t, a.handler(t))
	body := wantError(t, e.do("GET", "/api/assets/"+assetA+"/file", ""), http.StatusUnprocessableEntity, "no_fullsize")
	if body["reason"] != "unsupported_format" {
		t.Errorf("reason = %q, want unsupported_format", body["reason"])
	}

	big := fakeAsset{id: assetA, mime: "image/jpeg", name: "IMG_4.jpg", size: 25 * mib, fullsize404: true}
	e = newEnv(t, big.handler(t))
	body = wantError(t, e.do("GET", "/api/assets/"+assetA+"/file", ""), http.StatusUnprocessableEntity, "no_fullsize")
	if body["reason"] != "too_large" {
		t.Errorf("reason = %q, want too_large", body["reason"])
	}
}

func TestAssetFileInvalidID(t *testing.T) {
	e := newEnv(t, nil)
	wantError(t, e.do("GET", "/api/assets/not-a-uuid/file", ""), http.StatusBadRequest, "invalid_id")
	if n := len(e.immich.requests()); n != 0 {
		t.Errorf("Immich received %d requests", n)
	}
}

func TestAssetFileUnknownAsset(t *testing.T) {
	e := newEnv(t, nil)
	wantError(t, e.do("GET", "/api/assets/"+assetA+"/file", ""), http.StatusNotFound, "not_found")
}

func TestContentDisposition(t *testing.T) {
	cases := []struct {
		name     string
		fullsize bool
		want     string
	}{
		{"IMG_1.jpg", false, "attachment; filename=IMG_1.jpg"},
		{"IMG_1.HEIC", true, "attachment; filename=IMG_1.jpg"},
		{"../../etc/passwd", false, "attachment; filename=passwd"},
		{`C:\Users\x\pic.png`, false, "attachment; filename=pic.png"},
		{"bad\r\nname\x00.jpg", false, "attachment; filename=badname.jpg"},
		{"", false, "attachment; filename=photo"},
		{"..", false, "attachment; filename=photo"},
		{"/", true, "attachment; filename=photo.jpg"},
		{".heic", true, "attachment; filename=photo.jpg"},
		{`a "b".jpg`, false, `attachment; filename="a \"b\".jpg"`},
		{"été.jpg", false, "attachment; filename*=utf-8''%C3%A9t%C3%A9.jpg"},
	}
	for _, c := range cases {
		if got := contentDisposition(c.name, c.fullsize); got != c.want {
			t.Errorf("contentDisposition(%q, %v) = %q, want %q", c.name, c.fullsize, got, c.want)
		}
	}
}

func TestPersonAssetsMarksSaved(t *testing.T) {
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/search/metadata" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		var body struct {
			Page int `json:"page"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Page != 2 {
			t.Errorf("page = %d, want 2", body.Page)
		}
		fmt.Fprintf(w, `{"assets":{"items":[
			{"id":%q,"originalMimeType":"image/jpeg","localDateTime":"2024-05-01T10:00:00.000Z"},
			{"id":%q,"originalMimeType":"image/jpeg","localDateTime":"2024-04-01T10:00:00.000Z"}],
			"nextPage":"3"}}`, assetA, assetB)
	})
	ctx := context.Background()
	if err := e.st.AddPerson(ctx, store.Person{ImmichID: personA, Name: "Marie"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SavePhoto(ctx, personA, assetB); err != nil {
		t.Fatal(err)
	}

	w := e.do("GET", "/api/people/"+personA+"/assets?page=2", "")
	if w.Code != 200 {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	var got struct {
		Assets []struct {
			ID      string    `json:"id"`
			TakenAt time.Time `json:"takenAt"`
			Saved   bool      `json:"saved"`
		} `json:"assets"`
		NextPage int `json:"nextPage"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Assets) != 2 || got.NextPage != 3 {
		t.Fatalf("got %+v", got)
	}
	if got.Assets[0].ID != assetA || got.Assets[0].Saved || !got.Assets[1].Saved {
		t.Errorf("saved flags wrong: %+v", got.Assets)
	}
	if want := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC); !got.Assets[0].TakenAt.Equal(want) {
		t.Errorf("takenAt = %v, want %v", got.Assets[0].TakenAt, want)
	}
}

func TestImmichDown502(t *testing.T) {
	e := newEnv(t, nil)
	e.immich.srv.Close()
	wantError(t, e.do("GET", "/api/immich/people", ""), http.StatusBadGateway, "immich_unavailable")
	wantError(t, e.do("GET", "/api/assets/"+assetA+"/file", ""), http.StatusBadGateway, "immich_unavailable")
	wantError(t, e.do("GET", "/api/assets/"+assetA+"/thumbnail", ""), http.StatusBadGateway, "immich_unavailable")
}

func TestImmichPeople(t *testing.T) {
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"hasNextPage":true,"people":[{"id":%q,"name":"Marie"},{"id":%q,"name":""}]}`, personA, assetA)
	})
	w := e.do("GET", "/api/immich/people", "")
	if w.Code != 200 {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	want := fmt.Sprintf(`{"people":[{"id":%q,"name":"Marie"}],"hasNext":true}`, personA)
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	if !e.immich.requested("page=1&") {
		t.Errorf("missing page should default to 1: %v", e.immich.requests())
	}
}

func TestPageParam(t *testing.T) {
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"hasNextPage":false,"people":[]}`)
	})
	for _, p := range []string{"abc", "0", "-1", "1.5", ""} {
		path := "/api/immich/people?page=" + p
		wantError(t, e.do("GET", path, ""), http.StatusBadRequest, "invalid_page")
		wantError(t, e.do("GET", "/api/people/"+personA+"/assets?page="+p, ""), http.StatusBadRequest, "invalid_page")
	}
	if n := len(e.immich.requests()); n != 0 {
		t.Errorf("Immich received %d requests for invalid pages", n)
	}
	if w := e.do("GET", "/api/immich/people?page=3", ""); w.Code != 200 || !e.immich.requested("page=3&") {
		t.Errorf("page=3: status %d, requests %v", w.Code, e.immich.requests())
	}
}

func TestThumbnails(t *testing.T) {
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/assets/"+assetA+"/thumbnail" && r.URL.Query().Get("size") == "thumbnail":
			w.Header().Set("Content-Type", "image/webp")
			w.Header().Set("Cache-Control", "public, max-age=999")
			_, _ = io.WriteString(w, "THUMB")
		case r.URL.Path == "/api/people/"+personA+"/thumbnail":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = io.WriteString(w, "FACE")
		default:
			http.NotFound(w, r)
		}
	})
	for path, want := range map[string]string{
		"/api/assets/" + assetA + "/thumbnail":         "THUMB",
		"/api/immich/people/" + personA + "/thumbnail": "FACE",
	} {
		w := e.do("GET", path, "")
		if w.Code != 200 || w.Body.String() != want {
			t.Errorf("%s: status %d body %q", path, w.Code, w.Body)
		}
		if cc := w.Header().Get("Cache-Control"); cc != "private, max-age=86400" {
			t.Errorf("%s: Cache-Control = %q", path, cc)
		}
	}
	wantError(t, e.do("GET", "/api/assets/"+assetB+"/thumbnail", ""), http.StatusNotFound, "not_found")
	wantError(t, e.do("GET", "/api/immich/people/nope/thumbnail", ""), http.StatusBadRequest, "invalid_id")
}

func TestPeopleCRUD(t *testing.T) {
	e := newEnv(t, nil)
	if w := e.do("GET", "/api/people", ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("empty list: %d %s", w.Code, w.Body)
	}
	w := e.do("POST", "/api/people", fmt.Sprintf(`{"immichId":%q,"name":" Marie "}`, personA))
	if w.Code != http.StatusCreated {
		t.Fatalf("POST: %d %s", w.Code, w.Body)
	}
	want := fmt.Sprintf(`[{"immichId":%q,"name":"Marie"}]`, personA)
	if w := e.do("GET", "/api/people", ""); strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("list = %s, want %s", w.Body, want)
	}

	wantError(t, e.do("POST", "/api/people", `{"immichId":"../x","name":"A"}`), http.StatusBadRequest, "invalid_id")
	wantError(t, e.do("POST", "/api/people", fmt.Sprintf(`{"immichId":%q,"name":"  "}`, assetA)), http.StatusBadRequest, "invalid_body")
	wantError(t, e.do("POST", "/api/people", `{`), http.StatusBadRequest, "invalid_body")
	long := strings.Repeat("é", 201)
	wantError(t, e.do("POST", "/api/people", fmt.Sprintf(`{"immichId":%q,"name":%q}`, assetA, long)), http.StatusBadRequest, "invalid_body")
	if w := e.do("POST", "/api/people", fmt.Sprintf(`{"immichId":%q,"name":%q}`, assetB, long[:400])); w.Code != http.StatusCreated {
		t.Fatalf("200-rune name: %d %s", w.Code, w.Body)
	}
	if w := e.do("DELETE", "/api/people/"+assetB, ""); w.Code != http.StatusNoContent {
		t.Fatalf("DELETE: %d", w.Code)
	}

	for i := 0; i < 2; i++ { // idempotent
		if w := e.do("DELETE", "/api/people/"+personA, ""); w.Code != http.StatusNoContent {
			t.Fatalf("DELETE #%d: %d %s", i, w.Code, w.Body)
		}
	}
	if w := e.do("GET", "/api/people", ""); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("after delete: %s", w.Body)
	}
}

func TestSavedCRUD(t *testing.T) {
	e := newEnv(t, nil)
	saved := "/api/people/" + personA + "/saved/" + assetA
	wantError(t, e.do("PUT", saved, ""), http.StatusNotFound, "not_found")

	if err := e.st.AddPerson(context.Background(), store.Person{ImmichID: personA, Name: "Marie"}); err != nil {
		t.Fatal(err)
	}
	if w := e.do("PUT", saved, ""); w.Code != http.StatusNoContent {
		t.Fatalf("PUT: %d %s", w.Code, w.Body)
	}
	want := fmt.Sprintf(`[%q]`, assetA)
	if w := e.do("GET", "/api/people/"+personA+"/saved", ""); strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("saved = %s, want %s", w.Body, want)
	}
	for i := 0; i < 2; i++ { // idempotent
		if w := e.do("DELETE", saved, ""); w.Code != http.StatusNoContent {
			t.Fatalf("DELETE #%d: %d %s", i, w.Code, w.Body)
		}
	}
	if w := e.do("GET", "/api/people/"+personA+"/saved", ""); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("saved after delete = %s", w.Body)
	}
	wantError(t, e.do("PUT", "/api/people/"+personA+"/saved/x", ""), http.StatusBadRequest, "invalid_id")
}

func TestRoutesRequireAuth(t *testing.T) {
	e := newEnv(t, nil)
	routes := []string{
		"GET /api/immich/people",
		"GET /api/immich/people/search?q=a",
		"GET /api/immich/people/" + personA + "/thumbnail",
		"GET /api/assets/" + assetA + "/thumbnail",
		"GET /api/assets/" + assetA + "/file",
		"GET /api/people",
		"POST /api/people",
		"DELETE /api/people/" + personA,
		"GET /api/people/" + personA + "/assets",
		"GET /api/people/" + personA + "/saved",
		"PUT /api/people/" + personA + "/saved/" + assetA,
		"DELETE /api/people/" + personA + "/saved/" + assetA,
		"GET /api/cart",
		"POST /api/cart",
		"DELETE /api/cart",
		"DELETE /api/cart/1",
		"GET /api/phone",
		"GET /api/phone/" + assetA + "/file",
		"GET /api/phone/" + assetA + "/thumbnail",
		"DELETE /api/phone/" + assetA,
		"GET /api/events",
		"GET /api/unknown",
	}
	for _, rt := range routes {
		method, path, _ := strings.Cut(rt, " ")
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s without token: %d, want 401", rt, w.Code)
		}
	}
	if n := len(e.immich.requests()); n != 0 {
		t.Errorf("Immich received %d requests", n)
	}
}

func TestWriteError(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{fmt.Errorf("x: %w", immich.ErrUpstream), 502, "immich_unavailable"},
		{fmt.Errorf("x: %w", immich.ErrNotFound), 404, "not_found"},
		{immich.ErrNoRendition, 404, "not_found"},
		{store.ErrNotFound, 404, "not_found"},
		{fmt.Errorf("x: %w", immich.ErrInvalidID), 400, "invalid_id"},
		{store.ErrCartFull, 409, "cart_full"},
		{fmt.Errorf("x: %w", store.ErrInvalidKind), 400, "invalid_kind"},
		{errors.New("disk on fire"), 500, "internal"},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		writeError(w, httptest.NewRequest("GET", "/api/x", nil), c.err)
		wantError(t, w, c.status, c.code)
	}
}

// When the browser goes away mid-download, the upstream request is cancelled.
func TestStreamStopsOnClientDisconnect(t *testing.T) {
	upstreamDone := make(chan struct{})
	a := fakeAsset{id: assetA, mime: "image/jpeg", name: "x.jpg", size: 1}
	meta := a.handler(t)
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/assets/"+assetA+"/original" {
			meta(w, r)
			return
		}
		defer close(upstreamDone)
		w.Header().Set("Content-Type", "image/jpeg")
		chunk := make([]byte, 32<<10)
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Millisecond):
			}
		}
	})
	srv := httptest.NewServer(e.h)
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/assets/"+assetA+"/file", nil)
	req.Header.Set("Authorization", testToken)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 64<<10)); err != nil {
		t.Fatalf("read: %v", err)
	}
	cancel()
	resp.Body.Close()

	select {
	case <-upstreamDone:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream still streaming 5 s after the client went away")
	}
}

func TestImmichPeopleSearch(t *testing.T) {
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/search/person" {
			t.Errorf("unexpected Immich request %s", r.URL)
		}
		fmt.Fprintf(w, `[{"id":%q,"name":"Hélène"},{"id":%q,"name":""}]`, personA, assetA)
	})
	w := e.do("GET", "/api/immich/people/search?q=%20h%C3%A9l%20", "")
	if w.Code != 200 {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	want := fmt.Sprintf(`{"people":[{"id":%q,"name":"Hélène"}]}`, personA)
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	if !e.immich.requested("name=h%C3%A9l&") || !e.immich.requested("withHidden=false") {
		t.Errorf("query not trimmed/forwarded: %v", e.immich.requests())
	}
}

func TestImmichPeopleSearchEmpty(t *testing.T) {
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[]`)
	})
	w := e.do("GET", "/api/immich/people/search?q=zzz", "")
	if got := strings.TrimSpace(w.Body.String()); w.Code != 200 || got != `{"people":[]}` {
		t.Errorf("status %d body %s, want {\"people\":[]}", w.Code, got)
	}
}

func TestImmichPeopleSearchInvalidQuery(t *testing.T) {
	e := newEnv(t, nil)
	for _, q := range []string{"", "q=", "q=%20%20", "q=" + strings.Repeat("%C3%A9", 101)} {
		wantError(t, e.do("GET", "/api/immich/people/search?"+q, ""), http.StatusBadRequest, "invalid_query")
	}
	if n := len(e.immich.requests()); n != 0 {
		t.Errorf("Immich received %d requests for invalid queries", n)
	}
	e2 := newEnv(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `[]`) })
	if w := e2.do("GET", "/api/immich/people/search?q="+strings.Repeat("%C3%A9", 100), ""); w.Code != 200 {
		t.Errorf("100 runes: status %d body %s", w.Code, w.Body)
	}
}

func TestImmichPeopleSearchDown502(t *testing.T) {
	e := newEnv(t, nil)
	e.immich.srv.Close()
	wantError(t, e.do("GET", "/api/immich/people/search?q=a", ""), http.StatusBadGateway, "immich_unavailable")
}

package api

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rclsilver/chatgpt-agent/internal/config"
	"github.com/rclsilver/chatgpt-agent/internal/events"
	"github.com/rclsilver/chatgpt-agent/internal/store"
	"github.com/rclsilver/chatgpt-agent/internal/upload"
)

// TestUploadEndToEnd runs the API and the public upload page on one real HTTP
// server: the extension asks for a token, the phone opens the page and posts
// a photo, the extension sees it in the cart through /api/events and
// downloads it.
func TestUploadEndToEnd(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hub := events.NewHub(st, 10)
	tokens := upload.NewTokens(10*time.Minute, time.Now)

	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	t.Cleanup(hub.Close)
	cfg := config.Config{CartMax: 10, PublicURL: srv.URL}
	mux := http.NewServeMux()
	mux.Handle("/api/", New(Deps{Store: st, Auth: stubAuth, Events: hub, Tokens: tokens, Cfg: cfg}))
	mux.Handle("/u/", upload.NewHandler(tokens, st, hub, cfg.CartMax, upload.NewLimiter(30, 10*time.Minute, time.Now)))
	handler = mux

	client := srv.Client()
	do := func(method, url string, body io.Reader, header map[string]string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, url, body)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range header {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	authed := map[string]string{"Authorization": testToken}

	// Live events, as the sidebar listens to them.
	evResp := do("GET", srv.URL+"/api/events", nil, authed)
	defer evResp.Body.Close()
	evc := make(chan [2]string, 16)
	go func() {
		sc := bufio.NewScanner(evResp.Body)
		var kind string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				kind = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				evc <- [2]string{kind, strings.TrimPrefix(line, "data: ")}
			}
		}
		close(evc)
	}()
	// The stream starts with the current (empty) views.
	for _, want := range []string{events.KindCart, events.KindPhone} {
		select {
		case ev := <-evc:
			if ev[0] != want || (want == events.KindCart && !strings.Contains(ev[1], `"items":[]`)) || (want == events.KindPhone && ev[1] != "[]") {
				t.Fatalf("initial event %v, want empty %s", ev, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no initial %s event", want)
		}
	}

	// 1. The extension asks for a QR code.
	if resp := do("POST", srv.URL+"/api/upload-tokens", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without auth: %d", resp.StatusCode)
	}
	resp := do("POST", srv.URL+"/api/upload-tokens", nil, authed)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload-tokens: %d", resp.StatusCode)
	}
	var tok struct {
		URL       string    `json:"url"`
		ExpiresAt time.Time `json:"expiresAt"`
		QRPng     string    `json:"qrPng"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.HasPrefix(tok.URL, srv.URL+"/u/") || len(tok.URL) != len(srv.URL+"/u/")+43 {
		t.Fatalf("url = %q", tok.URL)
	}
	if d := time.Until(tok.ExpiresAt); d < 9*time.Minute || d > 10*time.Minute {
		t.Errorf("expiresAt = %v", tok.ExpiresAt)
	}
	pngBytes, err := base64.StdEncoding.DecodeString(tok.QRPng)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 256 || b.Dy() != 256 {
		t.Errorf("QR code is %dx%d, want 256x256", b.Dx(), b.Dy())
	}

	// 2. The phone opens the page and its script.
	for _, u := range []string{tok.URL, srv.URL + "/u/static/upload.js"} {
		resp := do("GET", u, nil, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d", u, resp.StatusCode)
		}
	}

	// 3. The phone sends a photo.
	photo := append([]byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00"), bytes.Repeat([]byte{7}, 4000)...)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("photos", "IMG_0001.JPG")
	if err != nil {
		t.Fatal(err)
	}
	fw.Write(photo)
	mw.Close()
	resp = do("POST", tok.URL, &body, map[string]string{"Content-Type": mw.FormDataContentType()})
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"stored":1,"addedToCart":1,"cartFull":false`) {
		t.Fatalf("upload: %d %s", resp.StatusCode, raw)
	}

	// 4. The extension sees it live, then downloads it.
	var cart events.Cart
	seen := map[string]bool{}
	timeout := time.After(5 * time.Second)
	for !seen[events.KindCart] || !seen[events.KindPhone] {
		select {
		case ev, ok := <-evc:
			if !ok {
				t.Fatal("event stream closed")
			}
			seen[ev[0]] = true
			if ev[0] == events.KindCart {
				if err := json.Unmarshal([]byte(ev[1]), &cart); err != nil {
					t.Fatal(err)
				}
			}
		case <-timeout:
			t.Fatalf("events seen: %v", seen)
		}
	}
	if len(cart.Items) != 1 || cart.Items[0].Kind != "phone" {
		t.Fatalf("cart event = %+v", cart)
	}
	resp = do("GET", srv.URL+cart.Items[0].FileURL, nil, authed)
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, photo) {
		t.Fatalf("file: %d, %d bytes", resp.StatusCode, len(got))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "IMG_0001.JPG") {
		t.Errorf("Content-Disposition = %q", cd)
	}
}

package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rclsilver/chatgpt-agent/internal/config"
)

// events opens /api/events on a real server running e.h and returns a
// function that reads the next event (kind, data).
func (e *env) events(t *testing.T) func() (string, string) {
	t.Helper()
	srv := httptest.NewServer(e.h)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
	req.Header.Set("Authorization", testToken)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		resp.Body.Close()
		srv.Close()
	})
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events: status %d type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	next := func() (string, string) {
		t.Helper()
		var kind, data string
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					t.Fatal("event stream closed")
				}
				switch {
				case strings.HasPrefix(l, "event: "):
					kind = strings.TrimPrefix(l, "event: ")
				case strings.HasPrefix(l, "data: "):
					data = strings.TrimPrefix(l, "data: ")
				case l == "" && kind != "":
					return kind, data
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no event within 5 s")
			}
		}
	}
	// Every stream starts with the current views.
	for _, want := range []string{"cart", "phone"} {
		if kind, _ := next(); kind != want {
			t.Fatalf("initial event %q, want %q", kind, want)
		}
	}
	return next
}

type cartViewJSON struct {
	Items []struct {
		ID       int64  `json:"id"`
		Kind     string `json:"kind"`
		Ref      string `json:"ref"`
		ThumbURL string `json:"thumbUrl"`
		FileURL  string `json:"fileUrl"`
	} `json:"items"`
	Max int `json:"max"`
}

func decode[T any](t *testing.T, s string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return v
}

func (e *env) addPhone(t *testing.T, name, mime, body string) string {
	t.Helper()
	shot, err := e.st.AddPhoneShot(context.Background(), name, mime, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return shot.ID
}

func TestCartAddPublishes(t *testing.T) {
	e := newEnv(t, nil)
	next := e.events(t)

	w := e.do("POST", "/api/cart", `{"kind":"immich","ref":"`+assetA+`"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	view := decode[cartViewJSON](t, w.Body.String())
	if len(view.Items) != 1 || view.Max != 10 {
		t.Fatalf("view = %+v", view)
	}

	kind, data := next()
	if kind != "cart" {
		t.Fatalf("event kind = %q", kind)
	}
	ev := decode[cartViewJSON](t, data)
	if len(ev.Items) != 1 || ev.Items[0].Ref != assetA || ev.Max != 10 {
		t.Fatalf("event = %s", data)
	}
}

func TestCartViewJSON(t *testing.T) {
	e := newEnv(t, nil)
	phoneID := e.addPhone(t, "p.jpg", "image/jpeg", "JPEG")
	if w := e.do("POST", "/api/cart", `{"kind":"immich","ref":"`+assetA+`"}`); w.Code != 201 {
		t.Fatalf("add immich: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/cart", `{"kind":"phone","ref":"`+phoneID+`"}`); w.Code != 201 {
		t.Fatalf("add phone: %d %s", w.Code, w.Body)
	}
	w := e.do("GET", "/api/cart", "")
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	items := raw["items"].([]any)
	first, second := items[0].(map[string]any), items[1].(map[string]any)
	want := []map[string]any{
		{"id": first["id"], "kind": "immich", "ref": assetA,
			"thumbUrl": "/api/assets/" + assetA + "/thumbnail", "fileUrl": "/api/assets/" + assetA + "/file"},
		{"id": second["id"], "kind": "phone", "ref": phoneID,
			"thumbUrl": "/api/phone/" + phoneID + "/thumbnail", "fileUrl": "/api/phone/" + phoneID + "/file"},
	}
	for i, it := range []map[string]any{first, second} {
		if len(it) != len(want[i]) {
			t.Errorf("item %d keys = %v", i, it)
		}
		for k, v := range want[i] {
			if it[k] != v {
				t.Errorf("item %d %s = %v, want %v", i, k, it[k], v)
			}
		}
	}
	if raw["max"] != float64(10) || len(raw) != 2 {
		t.Errorf("view = %s", w.Body)
	}

	// Adding twice keeps a single item.
	if w := e.do("POST", "/api/cart", `{"kind":"immich","ref":"`+assetA+`"}`); w.Code != 201 ||
		len(decode[cartViewJSON](t, w.Body.String()).Items) != 2 {
		t.Fatalf("re-add: %d %s", w.Code, w.Body)
	}
}

func TestCartEmptyView(t *testing.T) {
	e := newEnv(t, nil)
	w := e.do("GET", "/api/cart", "")
	if got := strings.TrimSpace(w.Body.String()); w.Code != 200 || got != `{"items":[],"max":10}` {
		t.Fatalf("status %d body %s", w.Code, got)
	}
}

func TestCartFull409(t *testing.T) {
	e := newEnvCfg(t, nil, config.Config{CartMax: 1})
	if w := e.do("POST", "/api/cart", `{"kind":"immich","ref":"`+assetA+`"}`); w.Code != 201 {
		t.Fatalf("first add: %d", w.Code)
	}
	wantError(t, e.do("POST", "/api/cart", `{"kind":"immich","ref":"`+assetB+`"}`), http.StatusConflict, "cart_full")
}

func TestCartRejectsUnknownKind(t *testing.T) {
	e := newEnv(t, nil)
	wantError(t, e.do("POST", "/api/cart", `{"kind":"video","ref":"`+assetA+`"}`), http.StatusBadRequest, "invalid_kind")
	wantError(t, e.do("POST", "/api/cart", `{"ref":"`+assetA+`"}`), http.StatusBadRequest, "invalid_kind")
	wantError(t, e.do("POST", "/api/cart", `{"kind":"immich","ref":"../x"}`), http.StatusBadRequest, "invalid_id")
	wantError(t, e.do("POST", "/api/cart", `not json`), http.StatusBadRequest, "invalid_body")
	wantError(t, e.do("POST", "/api/cart", `{"kind":"phone","ref":"`+assetA+`"}`), http.StatusNotFound, "not_found")
	if w := e.do("GET", "/api/cart", ""); len(decode[cartViewJSON](t, w.Body.String()).Items) != 0 {
		t.Fatalf("cart not empty: %s", w.Body)
	}
}

func TestCartDelete(t *testing.T) {
	e := newEnv(t, nil)
	e.do("POST", "/api/cart", `{"kind":"immich","ref":"`+assetA+`"}`)
	w := e.do("POST", "/api/cart", `{"kind":"immich","ref":"`+assetB+`"}`)
	view := decode[cartViewJSON](t, w.Body.String())
	next := e.events(t)

	id := view.Items[0].ID
	path := "/api/cart/" + jsonInt(id)
	if w := e.do("DELETE", path, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", w.Code)
	}
	if kind, data := next(); kind != "cart" || len(decode[cartViewJSON](t, data).Items) != 1 {
		t.Fatalf("event %s %s", kind, data)
	}
	if w := e.do("DELETE", path, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete again: %d", w.Code)
	}
	wantError(t, e.do("DELETE", "/api/cart/abc", ""), http.StatusBadRequest, "invalid_id")

	if w := e.do("DELETE", "/api/cart", ""); w.Code != http.StatusNoContent {
		t.Fatalf("clear: %d", w.Code)
	}
	for {
		kind, data := next()
		if kind == "cart" && len(decode[cartViewJSON](t, data).Items) == 0 {
			break
		}
	}
	if w := e.do("GET", "/api/cart", ""); len(decode[cartViewJSON](t, w.Body.String()).Items) != 0 {
		t.Fatalf("cart not empty: %s", w.Body)
	}
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestPhoneList(t *testing.T) {
	e := newEnv(t, nil)
	if w := e.do("GET", "/api/phone", ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("empty list: %d %s", w.Code, w.Body)
	}
	first := e.addPhone(t, "a.jpg", "image/jpeg", "A")
	second := e.addPhone(t, "b.png", "image/png", "B")

	w := e.do("GET", "/api/phone", "")
	var list []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0]["id"] != second || list[1]["id"] != first {
		t.Fatalf("list = %s (newest first)", w.Body)
	}
	for _, it := range list {
		if len(it) != 4 || it["fileUrl"] != "/api/phone/"+it["id"].(string)+"/file" || it["thumbUrl"] != "/api/phone/"+it["id"].(string)+"/thumbnail" {
			t.Errorf("item = %v", it)
		}
		if _, err := time.Parse(time.RFC3339Nano, it["createdAt"].(string)); err != nil {
			t.Errorf("createdAt: %v", err)
		}
	}
}

func TestPhoneFile(t *testing.T) {
	e := newEnv(t, nil)
	id := e.addPhone(t, "../x/IMG\r\n 1.png", "image/png", "PNGDATA")
	w := e.do("GET", "/api/phone/"+id+"/file", "")
	if w.Code != 200 || w.Body.String() != "PNGDATA" {
		t.Fatalf("status %d body %q", w.Code, w.Body)
	}
	h := w.Header()
	if h.Get("Content-Type") != "image/png" {
		t.Errorf("Content-Type = %q", h.Get("Content-Type"))
	}
	if got := h.Get("Content-Disposition"); got != `attachment; filename="IMG 1.png"` {
		t.Errorf("Content-Disposition = %q", got)
	}
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", h.Get("X-Content-Type-Options"))
	}
	if h.Get("Content-Length") != "7" {
		t.Errorf("Content-Length = %q", h.Get("Content-Length"))
	}

	// Only the three accepted image types are echoed, without parameters.
	for _, tc := range []struct{ stored, want string }{
		{"image/jpeg", "image/jpeg"},
		{"image/webp", "image/webp"},
		{"text/html\r\nX: y", "application/octet-stream"},
		{"text/html", "application/octet-stream"},
		{"image/svg+xml", "application/octet-stream"},
		{"image/png; charset=utf-8", "application/octet-stream"},
		{"IMAGE/PNG", "application/octet-stream"},
		{"image/gif", "application/octet-stream"},
	} {
		id := e.addPhone(t, "x", tc.stored, "B")
		if got := e.do("GET", "/api/phone/"+id+"/file", "").Header().Get("Content-Type"); got != tc.want {
			t.Errorf("stored %q: Content-Type = %q, want %q", tc.stored, got, tc.want)
		}
	}

	wantError(t, e.do("GET", "/api/phone/"+assetA+"/file", ""), http.StatusNotFound, "not_found")
	wantError(t, e.do("GET", "/api/phone/nope/file", ""), http.StatusBadRequest, "invalid_id")
}

func TestPhoneDelete(t *testing.T) {
	e := newEnv(t, nil)
	id := e.addPhone(t, "a.jpg", "image/jpeg", "A")
	if w := e.do("POST", "/api/cart", `{"kind":"phone","ref":"`+id+`"}`); w.Code != 201 {
		t.Fatalf("add: %d", w.Code)
	}
	next := e.events(t)

	if w := e.do("DELETE", "/api/phone/"+id, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	got := map[string]string{}
	for len(got) < 2 {
		kind, data := next()
		got[kind] = data
	}
	if strings.TrimSpace(got["phone"]) != "[]" {
		t.Errorf("phone event = %s", got["phone"])
	}
	if len(decode[cartViewJSON](t, got["cart"]).Items) != 0 {
		t.Errorf("cart event = %s", got["cart"])
	}
	if w := e.do("DELETE", "/api/phone/"+id, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete again: %d", w.Code)
	}
	wantError(t, e.do("DELETE", "/api/phone/nope", ""), http.StatusBadRequest, "invalid_id")
	wantError(t, e.do("GET", "/api/phone/"+id+"/file", ""), http.StatusNotFound, "not_found")
}

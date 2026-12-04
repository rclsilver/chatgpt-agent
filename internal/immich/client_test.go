package immich

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testKey    = "secret-key"
	personID   = "0b4c6a3e-2f5d-4c1a-9e8b-7d6f5a4b3c2d"
	assetID    = "1c5d7b4f-3a6e-4d2b-8f9c-8e7a6b5c4d3e"
	otherAsset = "2d6e8c5a-4b7f-4e3c-9a0d-9f8b7c6d5e4f"
)

func newFake(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(srv.URL, testKey, srv.Client()), srv
}

func TestListPeopleSkipsUnnamed(t *testing.T) {
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/people" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("x-api-key"); got != testKey {
			t.Errorf("x-api-key = %q, want %q", got, testKey)
		}
		q := r.URL.Query()
		if q.Get("withHidden") != "false" || q.Get("page") != "2" || q.Get("size") != "100" {
			t.Errorf("query = %v", q)
		}
		_, _ = io.WriteString(w, `{"total":3,"hidden":0,"hasNextPage":true,"people":[
			{"id":"`+personID+`","name":"Alice","isHidden":false},
			{"id":"`+assetID+`","name":"","isHidden":false},
			{"id":"`+otherAsset+`","name":"Bob","isHidden":false}]}`)
	})

	people, hasNext, err := c.ListPeople(context.Background(), 2)
	if err != nil {
		t.Fatalf("ListPeople: %v", err)
	}
	want := []Person{{ID: personID, Name: "Alice"}, {ID: otherAsset, Name: "Bob"}}
	if len(people) != len(want) || people[0] != want[0] || people[1] != want[1] {
		t.Fatalf("people = %+v, want %+v", people, want)
	}
	if !hasNext {
		t.Fatal("hasNext = false, want true")
	}
}

func TestPersonAssetsRequestBody(t *testing.T) {
	var nextPage atomic.Value
	nextPage.Store(`"2"`)
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/search/metadata" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("x-api-key") != testKey {
			t.Errorf("missing x-api-key")
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q", ct)
		}
		var got, want map[string]any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_ = json.Unmarshal([]byte(`{"personIds":["`+personID+`"],"type":"IMAGE","page":1,"size":60,"order":"desc","withExif":true}`), &want)
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		if string(gb) != string(wb) {
			t.Errorf("body = %s, want %s", gb, wb)
		}
		_, _ = io.WriteString(w, `{"albums":{"total":0,"count":0,"items":[],"facets":[]},
			"assets":{"total":0,"count":1,"facets":[],"nextCursor":null,"nextPage":`+nextPage.Load().(string)+`,"items":[
			{"id":"`+assetID+`","type":"IMAGE","originalMimeType":"image/heic","originalFileName":"IMG_1.HEIC",
			 "localDateTime":"2024-05-01T14:30:00.000Z","fileCreatedAt":"2024-05-01T12:30:00.000Z",
			 "exifInfo":{"fileSizeInByte":3145728}}]}}`)
	})

	assets, next, err := c.PersonAssets(context.Background(), personID, 1)
	if err != nil {
		t.Fatalf("PersonAssets: %v", err)
	}
	if next != 2 {
		t.Fatalf("nextPage = %d, want 2", next)
	}
	want := Asset{
		ID: assetID, OriginalMimeType: "image/heic", OriginalFileName: "IMG_1.HEIC",
		FileSize: 3145728, TakenAt: time.Date(2024, 5, 1, 14, 30, 0, 0, time.UTC),
	}
	if len(assets) != 1 || assets[0] != want {
		t.Fatalf("assets = %+v, want [%+v]", assets, want)
	}

	nextPage.Store(`null`)
	if _, next, err = c.PersonAssets(context.Background(), personID, 1); err != nil || next != 0 {
		t.Fatalf("PersonAssets (last page) = %d, %v; want 0, nil", next, err)
	}
}

func TestGetAsset(t *testing.T) {
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/assets/" + assetID:
			_, _ = io.WriteString(w, `{"id":"`+assetID+`","originalMimeType":"image/jpeg","originalFileName":"a.jpg",
				"localDateTime":"2023-01-02T03:04:05.000Z","exifInfo":{"fileSizeInByte":42}}`)
		default:
			http.NotFound(w, r)
		}
	})
	a, err := c.GetAsset(context.Background(), assetID)
	if err != nil {
		t.Fatalf("GetAsset: %v", err)
	}
	if a.ID != assetID || a.OriginalMimeType != "image/jpeg" || a.FileSize != 42 || a.TakenAt.Year() != 2023 {
		t.Fatalf("asset = %+v", a)
	}
	if _, err := c.GetAsset(context.Background(), otherAsset); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetAsset unknown = %v, want ErrNotFound", err)
	}
}

func TestInvalidID(t *testing.T) {
	var hits atomic.Int32
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })
	ctx := context.Background()
	bad := "../admin"

	if _, err := c.GetAsset(ctx, bad); !errors.Is(err, ErrInvalidID) {
		t.Errorf("GetAsset = %v, want ErrInvalidID", err)
	}
	if _, _, err := c.PersonAssets(ctx, bad, 1); !errors.Is(err, ErrInvalidID) {
		t.Errorf("PersonAssets = %v, want ErrInvalidID", err)
	}
	for name, fn := range map[string]func(string) (string, error){
		"PersonThumbnailPath": PersonThumbnailPath,
		"AssetThumbnailPath":  AssetThumbnailPath,
		"AssetOriginalPath":   AssetOriginalPath,
		"AssetFullsizePath":   AssetFullsizePath,
	} {
		if _, err := fn(bad); !errors.Is(err, ErrInvalidID) {
			t.Errorf("%s = %v, want ErrInvalidID", name, err)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("fake received %d requests, want 0", n)
	}
}

func TestPaths(t *testing.T) {
	cases := map[string]struct {
		fn   func(string) (string, error)
		want string
	}{
		"person":   {PersonThumbnailPath, "/api/people/" + personID + "/thumbnail"},
		"thumb":    {AssetThumbnailPath, "/api/assets/" + assetID + "/thumbnail?size=thumbnail"},
		"original": {AssetOriginalPath, "/api/assets/" + assetID + "/original"},
		"fullsize": {AssetFullsizePath, "/api/assets/" + assetID + "/thumbnail?size=fullsize"},
	}
	for name, tc := range cases {
		id := assetID
		if name == "person" {
			id = personID
		}
		got, err := tc.fn(id)
		if err != nil || got != tc.want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, tc.want)
		}
	}
}

func TestStream(t *testing.T) {
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/assets/"+assetID+"/original":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = io.WriteString(w, "JPEGDATA")
		case r.URL.Path == "/api/assets/"+otherAsset+"/thumbnail" && r.URL.Query().Get("size") == "fullsize":
			// Immich answers this when no fullsize rendition exists.
			http.Redirect(w, r, "thumbnail?size=preview", http.StatusFound)
		case r.URL.Path == "/api/assets/"+otherAsset+"/thumbnail":
			t.Errorf("redirect was followed to %s", r.URL)
			_, _ = io.WriteString(w, "PREVIEW")
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	p, _ := AssetOriginalPath(assetID)
	resp, err := c.Stream(ctx, p)
	if err != nil {
		t.Fatalf("Stream original: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "JPEGDATA" || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("Stream original = %q (%s)", body, resp.Header.Get("Content-Type"))
	}

	p, _ = AssetFullsizePath(otherAsset)
	_, err = c.Stream(ctx, p)
	if !errors.Is(err, ErrNoRendition) || !errors.Is(err, ErrNotFound) {
		t.Fatalf("Stream fullsize redirect = %v, want ErrNoRendition wrapping ErrNotFound", err)
	}

	p, _ = AssetOriginalPath(otherAsset)
	_, err = c.Stream(ctx, p)
	if !errors.Is(err, ErrNotFound) || errors.Is(err, ErrNoRendition) {
		t.Fatalf("Stream 404 = %v, want ErrNotFound only", err)
	}
}

func TestClientUpstreamError(t *testing.T) {
	var status atomic.Int32
	c, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(status.Load()))
	})
	ctx := context.Background()
	p, _ := AssetOriginalPath(assetID)

	check := func(label string) {
		t.Helper()
		if _, _, err := c.ListPeople(ctx, 1); !errors.Is(err, ErrUpstream) {
			t.Errorf("%s ListPeople = %v, want ErrUpstream", label, err)
		}
		if _, _, err := c.PersonAssets(ctx, personID, 1); !errors.Is(err, ErrUpstream) {
			t.Errorf("%s PersonAssets = %v, want ErrUpstream", label, err)
		}
		if _, err := c.GetAsset(ctx, assetID); !errors.Is(err, ErrUpstream) {
			t.Errorf("%s GetAsset = %v, want ErrUpstream", label, err)
		}
		if _, err := c.Stream(ctx, p); !errors.Is(err, ErrUpstream) {
			t.Errorf("%s Stream = %v, want ErrUpstream", label, err)
		}
	}

	status.Store(http.StatusInternalServerError)
	check("500")
	status.Store(http.StatusUnauthorized)
	check("401")
	status.Store(http.StatusForbidden)
	check("403")
	srv.Close()
	check("closed")
}

func TestUpstreamBadJSON(t *testing.T) {
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html>proxy error</html>`)
	})
	if _, _, err := c.ListPeople(context.Background(), 1); !errors.Is(err, ErrUpstream) {
		t.Fatalf("ListPeople = %v, want ErrUpstream", err)
	}
}

func TestStreamRejectsForeignPaths(t *testing.T) {
	var hits atomic.Int32
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "x")
	})
	for _, p := range []string{
		"",
		"api/assets/" + assetID + "/original",
		"/healthz",
		"//evil.example/api/x",
		"@evil.example/api/x",
		"/api/../admin",
		"/api/assets/../../x",
	} {
		if _, err := c.Stream(context.Background(), p); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Stream(%q) = %v, want ErrInvalidPath", p, err)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("fake received %d requests, want 0", n)
	}
}

func TestSearchPeople(t *testing.T) {
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/search/person" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("x-api-key"); got != testKey {
			t.Errorf("x-api-key = %q, want %q", got, testKey)
		}
		q := r.URL.Query()
		if q.Get("name") != "Ma rie&x" || q.Get("withHidden") != "false" || len(q) != 2 {
			t.Errorf("query = %v", q)
		}
		// Immich v3.4.2 answers a bare array of PersonResponseDto.
		_, _ = io.WriteString(w, `[
			{"id":"`+personID+`","name":"Marie","isHidden":false,"birthDate":null,"thumbnailPath":"/x"},
			{"id":"`+assetID+`","name":"","isHidden":false},
			{"id":"`+otherAsset+`","name":"Marielle","isHidden":false}]`)
	})

	people, err := c.SearchPeople(context.Background(), "Ma rie&x")
	if err != nil {
		t.Fatalf("SearchPeople: %v", err)
	}
	want := []Person{{ID: personID, Name: "Marie"}, {ID: otherAsset, Name: "Marielle"}}
	if len(people) != len(want) || people[0] != want[0] || people[1] != want[1] {
		t.Fatalf("people = %+v, want %+v", people, want)
	}
}

func TestSearchPeopleErrors(t *testing.T) {
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	if _, err := c.SearchPeople(context.Background(), "a"); !errors.Is(err, ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
	c, _ = newFake(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"people":[]}`)
	})
	if _, err := c.SearchPeople(context.Background(), "a"); !errors.Is(err, ErrUpstream) {
		t.Fatalf("object instead of array: err = %v, want ErrUpstream", err)
	}
}

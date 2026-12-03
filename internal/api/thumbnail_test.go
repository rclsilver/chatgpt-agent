package api

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func pngOf(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	img.Set(0, 0, color.Black)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// hugePNG is a PNG header announcing 60 megapixels (with no pixel data).
func hugePNG() string {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], 10000)
	binary.BigEndian.PutUint32(ihdr[4:], 6000)
	ihdr[8], ihdr[9] = 8, 2
	chunk := binary.BigEndian.AppendUint32(nil, 13)
	chunk = append(chunk, "IHDR"...)
	chunk = append(chunk, ihdr...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
	return "\x89PNG\r\n\x1a\n" + string(chunk)
}

func TestPhoneThumbnail(t *testing.T) {
	e := newEnv(t, nil)
	id := e.addPhone(t, "a.png", "image/png", pngOf(t, 1024, 768))

	for i := range 2 { // made, then served from the cache
		w := e.do("GET", "/api/phone/"+id+"/thumbnail", "")
		if w.Code != 200 {
			t.Fatalf("request %d: status %d body %s", i, w.Code, w.Body)
		}
		h := w.Header()
		if h.Get("Content-Type") != "image/jpeg" || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Cache-Control") != "private, max-age=86400" || h.Get("Content-Length") == "" {
			t.Errorf("request %d: headers %v", i, h)
		}
		img, err := jpeg.Decode(w.Body)
		if err != nil {
			t.Fatalf("request %d: not a JPEG: %v", i, err)
		}
		if b := img.Bounds(); b.Dx() != 512 || b.Dy() != 384 {
			t.Errorf("request %d: size %v, want 512x384", i, b)
		}
	}
	cached := filepath.Join(e.phoneDir, id+".thumb.jpg")
	if _, err := os.Stat(cached); err != nil {
		t.Fatalf("thumbnail not cached: %v", err)
	}
	// The cached file is what is served.
	if err := os.WriteFile(cached, []byte("cached"), 0o640); err != nil {
		t.Fatal(err)
	}
	if w := e.do("GET", "/api/phone/"+id+"/thumbnail", ""); w.Body.String() != "cached" || w.Header().Get("Content-Length") != "6" {
		t.Errorf("cached thumbnail not served: %q", w.Body)
	}

	if w := e.do("DELETE", "/api/phone/"+id, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", w.Code)
	}
	if _, err := os.Stat(cached); !os.IsNotExist(err) {
		t.Errorf("thumbnail kept after delete: %v", err)
	}
	wantError(t, e.do("GET", "/api/phone/"+id+"/thumbnail", ""), http.StatusNotFound, "not_found")
	wantError(t, e.do("GET", "/api/phone/nope/thumbnail", ""), http.StatusBadRequest, "invalid_id")
}

func TestPhoneThumbnailInvalidImage(t *testing.T) {
	e := newEnv(t, nil)
	for name, body := range map[string]string{
		"not an image":    "JPEG",
		"truncated":       pngOf(t, 64, 64)[:60],
		"too many pixels": hugePNG(),
	} {
		id := e.addPhone(t, "x.png", "image/png", body)
		wantError(t, e.do("GET", "/api/phone/"+id+"/thumbnail", ""), http.StatusUnprocessableEntity, "invalid_image")
		if _, err := os.Stat(filepath.Join(e.phoneDir, id+".thumb.jpg")); !os.IsNotExist(err) {
			t.Errorf("%s: a thumbnail was cached (%v)", name, err)
		}
	}
}

package thumb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"strings"
	"testing"

	"golang.org/x/image/webp"
)

// halves is a w×h image whose left half is red and right half blue.
func halves(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if x >= w/2 {
				c = color.RGBA{0, 0, 255, 255}
			}
			img.Set(x, y, c)
		}
	}
	return img
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func encodeJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// withExif inserts an EXIF APP1 segment holding orientation o right after SOI.
func withExif(jpg []byte, o uint16, bo binary.ByteOrder) []byte {
	tiff := make([]byte, 8+2+12+4)
	if bo == binary.LittleEndian {
		copy(tiff, "II")
	} else {
		copy(tiff, "MM")
	}
	bo.PutUint16(tiff[2:], 42)
	bo.PutUint32(tiff[4:], 8)
	bo.PutUint16(tiff[8:], 1)       // one entry
	bo.PutUint16(tiff[10:], 0x0112) // orientation
	bo.PutUint16(tiff[12:], 3)      // SHORT
	bo.PutUint32(tiff[14:], 1)      // count
	bo.PutUint16(tiff[18:], o)
	seg := append([]byte("Exif\x00\x00"), tiff...)
	app1 := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(app1[2:], uint16(len(seg)+2))
	out := append([]byte{}, jpg[:2]...)
	out = append(out, app1...)
	out = append(out, seg...)
	return append(out, jpg[2:]...)
}

func decodeJPEG(t *testing.T, b []byte) image.Image {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("thumbnail is not a JPEG: %v", err)
	}
	return img
}

func isRed(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return r > 0xC000 && g < 0x4000 && b < 0x4000
}

func isBlue(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return b > 0xC000 && g < 0x4000 && r < 0x4000
}

func TestMakeScalesDown(t *testing.T) {
	for _, tc := range []struct {
		name         string
		data         []byte
		wantW, wantH int
	}{
		{"landscape png", encodePNG(t, halves(1024, 600)), 512, 300},
		{"portrait jpeg", encodeJPEG(t, halves(300, 2048)), 75, 512},
		{"small png kept", encodePNG(t, halves(200, 100)), 200, 100},
	} {
		out, err := Make(bytes.NewReader(tc.data))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		img := decodeJPEG(t, out)
		if b := img.Bounds(); b.Dx() != tc.wantW || b.Dy() != tc.wantH {
			t.Errorf("%s: %dx%d, want %dx%d", tc.name, b.Dx(), b.Dy(), tc.wantW, tc.wantH)
		}
		b := img.Bounds()
		if !isRed(img.At(b.Dx()/8, b.Dy()/2)) || !isBlue(img.At(b.Dx()*7/8, b.Dy()/2)) {
			t.Errorf("%s: content not preserved", tc.name)
		}
	}
}

// testdata/gopher.webp is golang.org/x/image's gopher-doc.1bpp.lossless.webp.
func TestMakeWebP(t *testing.T) {
	data, err := os.ReadFile("testdata/gopher.webp")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := webp.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	out, err := Make(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if b := decodeJPEG(t, out).Bounds(); b.Dx() != cfg.Width || b.Dy() != cfg.Height {
		t.Errorf("size %v, want %dx%d", b, cfg.Width, cfg.Height)
	}
}

// The EXIF orientation of JPEG photos is applied: with orientation 6 (rotate
// 90° clockwise), the red left half ends up on top.
func TestMakeAppliesOrientation(t *testing.T) {
	src := encodeJPEG(t, halves(1024, 512))
	for _, tc := range []struct {
		o            uint16
		bo           binary.ByteOrder
		wantW, wantH int
		// red and blue sample points, as fractions of the output (in eighths)
		redX, redY, blueX, blueY int
	}{
		{1, binary.BigEndian, 512, 256, 1, 4, 7, 4},
		{2, binary.LittleEndian, 512, 256, 7, 4, 1, 4},
		{3, binary.BigEndian, 512, 256, 7, 4, 1, 4},
		{4, binary.BigEndian, 512, 256, 1, 4, 7, 4},
		{5, binary.LittleEndian, 256, 512, 4, 1, 4, 7},
		{6, binary.BigEndian, 256, 512, 4, 1, 4, 7},
		{7, binary.LittleEndian, 256, 512, 4, 7, 4, 1},
		{8, binary.LittleEndian, 256, 512, 4, 7, 4, 1},
		{9, binary.BigEndian, 512, 256, 1, 4, 7, 4}, // invalid: ignored
	} {
		out, err := Make(bytes.NewReader(withExif(src, tc.o, tc.bo)))
		if err != nil {
			t.Fatalf("orientation %d: %v", tc.o, err)
		}
		img := decodeJPEG(t, out)
		b := img.Bounds()
		if b.Dx() != tc.wantW || b.Dy() != tc.wantH {
			t.Errorf("orientation %d: %dx%d, want %dx%d", tc.o, b.Dx(), b.Dy(), tc.wantW, tc.wantH)
			continue
		}
		if !isRed(img.At(b.Dx()*tc.redX/8, b.Dy()*tc.redY/8)) || !isBlue(img.At(b.Dx()*tc.blueX/8, b.Dy()*tc.blueY/8)) {
			t.Errorf("orientation %d: wrong layout", tc.o)
		}
	}
}

// pngHeader returns a PNG made of a valid IHDR chunk for a w×h RGB image of
// the given bit depth, and nothing else.
func pngHeader(w, h uint32, depth byte) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = depth, 2 // RGB
	chunk := binary.BigEndian.AppendUint32(nil, 13)
	chunk = append(chunk, "IHDR"...)
	chunk = append(chunk, ihdr...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
	return append([]byte("\x89PNG\r\n\x1a\n"), chunk...)
}

func TestMakeRejects(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty":           nil,
		"text":            []byte("hello"),
		"gif":             []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"),
		"too many pixels": pngHeader(20000, 20000, 8),
		"truncated png":   pngHeader(100, 100, 8),
		"truncated jpeg":  encodeJPEG(t, halves(64, 64))[:300],
	} {
		if _, err := Make(bytes.NewReader(data)); !errors.Is(err, ErrInvalidImage) {
			t.Errorf("%s: err = %v, want ErrInvalidImage", name, err)
		}
	}
}

func TestJPEGOrientationGarbage(t *testing.T) {
	for _, data := range [][]byte{
		nil,
		{0xFF, 0xD8},
		{0xFF, 0xD8, 0xFF, 0xE1, 0x00},
		{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x01},
		append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x10}, "Exif\x00\x00MM\x00\x2a\xff\xff\xff\xff"...),
	} {
		if o := jpegOrientation(bytes.NewReader(data)); o != 1 {
			t.Errorf("%x: orientation %d", data, o)
		}
	}
}

// jpegHeader returns a JPEG made of SOI, a JFIF APP0 segment and a frame
// header (sof: 0xC0 baseline, 0xC2 progressive) for a w×h image with three
// components, and nothing else: enough for image.DecodeConfig.
func jpegHeader(sof byte, w, h uint16) []byte {
	b := []byte{0xFF, 0xD8}
	b = append(b, 0xFF, 0xE0, 0x00, 0x10)
	b = append(b, "JFIF\x00\x01\x02\x00\x00\x01\x00\x01\x00\x00"...)
	b = append(b, 0xFF, sof, 0x00, 0x11, 8)
	b = binary.BigEndian.AppendUint16(b, h)
	b = binary.BigEndian.AppendUint16(b, w)
	b = append(b, 3, 1, 0x22, 0, 2, 0x11, 1, 3, 0x11, 1)
	return b
}

// Images whose decoding would exceed the memory budget are refused from
// their header alone, before any decoding.
func TestMakeRefusesOverBudget(t *testing.T) {
	for name, data := range map[string][]byte{
		"progressive jpeg": jpegHeader(0xC2, 6000, 4000), // 24 MP × 15 B
		"16-bit png":       pngHeader(6000, 6000, 16),    // 36 MP × 8 B
		"huge 8-bit png":   pngHeader(20000, 20000, 8),
	} {
		_, err := Make(bytes.NewReader(data))
		if !errors.Is(err, ErrInvalidImage) || !strings.Contains(err.Error(), "to decode") {
			t.Errorf("%s: err = %v, want a refusal over the decode budget", name, err)
		}
	}
	// The same 6000×4000 frame header as a baseline JPEG passes the budget
	// check and only fails at decoding (no scan data).
	_, err := Make(bytes.NewReader(jpegHeader(0xC0, 6000, 4000)))
	if !errors.Is(err, ErrInvalidImage) || strings.Contains(err.Error(), "to decode") {
		t.Errorf("baseline jpeg: err = %v, want a decoding error", err)
	}
}

func TestJPEGFrame(t *testing.T) {
	for _, tc := range []struct {
		sof         byte
		progressive bool
	}{{0xC0, false}, {0xC1, false}, {0xC2, true}} {
		p, n, ok := jpegFrame(bytes.NewReader(jpegHeader(tc.sof, 640, 480)))
		if !ok || p != tc.progressive || n != 3 {
			t.Errorf("SOF %#x: progressive %v, components %d, ok %v", tc.sof, p, n, ok)
		}
	}
	if _, _, ok := jpegFrame(bytes.NewReader([]byte{0xFF, 0xD8, 0xFF, 0xD9})); ok {
		t.Error("frame found in a JPEG without one")
	}
}

func TestDecodeBytes(t *testing.T) {
	const budget = MaxDecodeBytes
	for _, tc := range []struct {
		name string
		h    header
		want int64
		ok   bool
	}{
		{"12 MP baseline jpeg", header{format: "jpeg", width: 4000, height: 3000, components: 3}, 36_000_000, true},
		{"48 MP baseline jpeg", header{format: "jpeg", width: 8000, height: 6000, components: 3}, 144_000_000, true},
		{"12 MP progressive jpeg", header{format: "jpeg", width: 4000, height: 3000, components: 3, progressive: true}, 180_000_000, true},
		{"24 MP progressive jpeg", header{format: "jpeg", width: 6000, height: 4000, components: 3, progressive: true}, 360_000_000, false},
		{"12 MP CMYK jpeg", header{format: "jpeg", width: 4000, height: 3000, components: 4}, 48_000_000, true},
		{"12 MP 8-bit png", header{format: "png", width: 4000, height: 3000, model: color.NRGBAModel}, 48_000_000, true},
		{"36 MP 16-bit png", header{format: "png", width: 6000, height: 6000, model: color.RGBA64Model}, 288_000_000, false},
		{"12 MP lossy webp", header{format: "webp", width: 4000, height: 3000, model: color.YCbCrModel}, 24_000_000, true},
		{"12 MP lossless webp", header{format: "webp", width: 4000, height: 3000, model: color.NRGBAModel}, 96_000_000, true},
		{"max lossless webp", header{format: "webp", width: 16383, height: 16383, model: color.NRGBAModel}, 16383 * 16383 * 8, false},
	} {
		got := decodeBytes(tc.h)
		if got != tc.want || (got <= budget) != tc.ok {
			t.Errorf("%s: %d bytes (within budget: %v), want %d (%v)", tc.name, got, got <= budget, tc.want, tc.ok)
		}
	}
}

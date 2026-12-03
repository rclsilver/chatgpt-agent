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

// pngHeader returns a PNG made of a valid IHDR chunk for w×h and nothing else.
func pngHeader(w, h uint32) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 2 // 8-bit RGB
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
		"too many pixels": pngHeader(10000, 5001),
		"truncated png":   pngHeader(100, 100),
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

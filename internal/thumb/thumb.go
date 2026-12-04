// Package thumb makes the JPEG thumbnails of phone photos.
package thumb

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png" // registers PNG with image.Decode
	"io"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers WebP with image.Decode
)

const (
	// MaxSide is the longest side of a thumbnail, in pixels.
	MaxSide = 512
	// MaxDecodeBytes bounds the memory an image may take while decoded, as
	// estimated by decodeBytes from its header (decompression bombs).
	MaxDecodeBytes = 256 << 20
	// Quality is the JPEG quality of thumbnails.
	Quality = 80
)

// ErrInvalidImage is returned for data that is not a decodable JPEG, PNG or
// WebP image, or whose decoding would take more than MaxDecodeBytes.
var ErrInvalidImage = errors.New("thumb: invalid image")

// Make decodes the JPEG, PNG or WebP image read from r, scales it down so
// that its longest side is at most MaxSide pixels, applies the EXIF
// orientation of JPEG images, and returns it encoded as JPEG.
func Make(r io.ReadSeeker) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(r)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidImage, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, fmt.Errorf("%w: %dx%d pixels", ErrInvalidImage, cfg.Width, cfg.Height)
	}
	hdr := header{format: format, width: cfg.Width, height: cfg.Height, model: cfg.ColorModel}
	if format == "jpeg" {
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		var ok bool
		if hdr.progressive, hdr.components, ok = jpegFrame(r); !ok {
			return nil, fmt.Errorf("%w: no JPEG frame header", ErrInvalidImage)
		}
	}
	if n := decodeBytes(hdr); n > MaxDecodeBytes {
		return nil, fmt.Errorf("%w: %dx%d %s would take %d MiB to decode",
			ErrInvalidImage, cfg.Width, cfg.Height, format, n>>20)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	src, _, err := image.Decode(r)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidImage, err)
	}

	orientation := 1
	if format == "jpeg" {
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		orientation = jpegOrientation(r)
	}

	b := src.Bounds()
	w, h := scaled(b.Dx(), b.Dy())
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, orient(dst, orientation), &jpeg.Options{Quality: Quality}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// header is what decodeBytes needs to know about an image.
type header struct {
	format        string // as registered with image: "jpeg", "png", "webp"
	width, height int
	model         color.Model
	// JPEG only, from the frame header (SOFn).
	progressive bool
	components  int
}

// decodeBytes estimates, conservatively, the memory taken by decoding the
// image described by h with the standard and x/image decoders.
func decodeBytes(h header) int64 {
	var perPixel int64
	switch h.format {
	case "jpeg":
		// The decoded image: YCbCr (1.5 to 3 bytes per pixel depending on
		// subsampling), Gray (1) or CMYK (4).
		perPixel = int64(max(3, h.components))
		if h.progressive {
			// Progressive decoding also keeps the coefficients of every
			// block of every component until the end: 64 int32 per 8×8
			// block, 4 bytes per pixel and component at most.
			perPixel += 4 * int64(max(1, h.components))
		}
	case "png":
		perPixel = 4 // RGBA, NRGBA, Gray, Paletted…
		switch h.model {
		case color.RGBA64Model, color.NRGBA64Model, color.Gray16Model:
			perPixel = 8
		}
	default: // webp
		// Lossy images without alpha decode to YCbCr 4:2:0 (1.5 bytes per
		// pixel). Lossless images and alpha planes go through VP8L, which
		// decodes 4 bytes per pixel and may copy them once more (color
		// indexing transform) before the result is built.
		perPixel = 8
		if h.model == color.YCbCrModel {
			perPixel = 2
		}
	}
	return int64(h.width) * int64(h.height) * perPixel
}

// scaled returns the size of a w×h image fitted in MaxSide×MaxSide (never
// enlarged, never below 1 pixel).
func scaled(w, h int) (int, int) {
	long := max(w, h)
	if long <= MaxSide {
		return w, h
	}
	return max(1, (w*MaxSide+long/2)/long), max(1, (h*MaxSide+long/2)/long)
}

// orient returns img transformed for display according to an EXIF
// orientation (1–8); other values leave it unchanged.
func orient(img *image.RGBA, o int) *image.RGBA {
	if o < 2 || o > 8 {
		return img
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for dy := 0; dy < dh; dy++ {
		for dx := 0; dx < dw; dx++ {
			var sx, sy int
			switch o {
			case 2: // mirrored horizontally
				sx, sy = w-1-dx, dy
			case 3: // rotated 180°
				sx, sy = w-1-dx, h-1-dy
			case 4: // mirrored vertically
				sx, sy = dx, h-1-dy
			case 5: // transposed
				sx, sy = dy, dx
			case 6: // needs a 90° clockwise rotation
				sx, sy = dy, h-1-dx
			case 7: // transversed
				sx, sy = w-1-dy, h-1-dx
			case 8: // needs a 90° counter-clockwise rotation
				sx, sy = w-1-dy, dx
			}
			si, di := img.PixOffset(sx, sy), dst.PixOffset(dx, dy)
			copy(dst.Pix[di:di+4], img.Pix[si:si+4])
		}
	}
	return dst
}

// jpegOrientation returns the EXIF orientation tag of the JPEG read from r,
// or 1 when there is none or the data cannot be parsed.
func jpegOrientation(r io.Reader) int {
	o := 1
	isAPP1 := func(marker byte) bool { return marker == 0xE1 }
	jpegSegments(r, isAPP1, func(_ byte, seg []byte) bool {
		if !bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
			return false
		}
		o = tiffOrientation(seg[6:])
		return true
	})
	return o
}

// jpegFrame reads the frame header (SOF0, SOF1 or SOF2: the frames Go
// decodes) of the JPEG read from r; ok is false when there is none.
func jpegFrame(r io.Reader) (progressive bool, components int, ok bool) {
	isSOF := func(marker byte) bool { return marker >= 0xC0 && marker <= 0xC2 }
	jpegSegments(r, isSOF, func(marker byte, seg []byte) bool {
		// sample precision (1), height (2), width (2), components (1)
		if len(seg) >= 6 {
			progressive, components, ok = marker == 0xC2, int(seg[5]), true
		}
		return true
	})
	return progressive, components, ok
}

// jpegSegments walks the marker segments of the JPEG read from r up to its
// first scan and calls visit with the payload of those whose marker is
// wanted, until visit returns true. It stops silently on malformed data.
func jpegSegments(r io.Reader, want func(marker byte) bool, visit func(marker byte, seg []byte) (done bool)) {
	br := bufio.NewReader(r)
	var soi [2]byte
	if _, err := io.ReadFull(br, soi[:]); err != nil || soi != [2]byte{0xFF, 0xD8} {
		return
	}
	for {
		c, err := br.ReadByte()
		if err != nil || c != 0xFF {
			return
		}
		marker := byte(0xFF)
		for marker == 0xFF { // fill bytes
			if marker, err = br.ReadByte(); err != nil {
				return
			}
		}
		switch {
		case marker == 0xD9 || marker == 0xDA: // end of image, start of scan
			return
		case marker >= 0xD0 && marker <= 0xD8 || marker == 0x01: // no length
			continue
		}
		var l [2]byte
		if _, err := io.ReadFull(br, l[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(l[:])) - 2
		if n < 0 {
			return
		}
		if !want(marker) {
			if _, err := br.Discard(n); err != nil {
				return
			}
			continue
		}
		seg := make([]byte, n)
		if _, err := io.ReadFull(br, seg); err != nil {
			return
		}
		if visit(marker, seg) {
			return
		}
	}
}

// tiffOrientation reads the orientation tag (0x0112) of IFD0 in an EXIF
// TIFF structure; it returns 1 when absent or invalid.
func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	if bo.Uint16(t[2:]) != 42 {
		return 1
	}
	off := int(bo.Uint32(t[4:]))
	if off < 8 || off > len(t)-2 {
		return 1
	}
	count := int(bo.Uint16(t[off:]))
	for i := 0; i < count; i++ {
		e := off + 2 + 12*i
		if e+12 > len(t) {
			return 1
		}
		if bo.Uint16(t[e:]) != 0x0112 {
			continue
		}
		if bo.Uint16(t[e+2:]) != 3 { // SHORT
			return 1
		}
		if v := int(bo.Uint16(t[e+8:])); v >= 1 && v <= 8 {
			return v
		}
		return 1
	}
	return 1
}

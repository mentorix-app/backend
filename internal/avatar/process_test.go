package avatar

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"testing"
)

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func encodeTestJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

// threeBands is w x h: the left quarter red, the right quarter blue, the middle half green.
// A wide image cropped to its centre square keeps only the green.
func threeBands(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			switch {
			case x < w/4:
				img.Set(x, y, color.NRGBA{R: 255, A: 255})
			case x >= w-w/4:
				img.Set(x, y, color.NRGBA{B: 255, A: 255})
			default:
				img.Set(x, y, color.NRGBA{G: 255, A: 255})
			}
		}
	}
	return img
}

// topBands is the same for a tall image: red on top, blue at the bottom.
func topBands(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			switch {
			case y < h/4:
				img.Set(x, y, color.NRGBA{R: 255, A: 255})
			case y >= h-h/4:
				img.Set(x, y, color.NRGBA{B: 255, A: 255})
			default:
				img.Set(x, y, color.NRGBA{G: 255, A: 255})
			}
		}
	}
	return img
}

func decodeJPEG(t *testing.T, data []byte) image.Image {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("output is not a JPEG: %v", err)
	}
	return img
}

func isGreen(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return r>>8 < 60 && g>>8 > 190 && b>>8 < 60
}

func assertAllGreen(t *testing.T, img image.Image) {
	t.Helper()
	b := img.Bounds()
	for _, p := range []image.Point{{4, 4}, {b.Dx() - 5, 4}, {4, b.Dy() - 5}, {b.Dx() - 5, b.Dy() - 5}, {b.Dx() / 2, b.Dy() / 2}} {
		if !isGreen(img.At(p.X, p.Y)) {
			t.Errorf("pixel %v = %v, want green (the centre crop)", p, img.At(p.X, p.Y))
		}
	}
}

func TestPrepare_pngAndJpegBecomeASquare512Jpeg(t *testing.T) {
	cases := map[string]struct {
		contentType string
		body        []byte
	}{
		"png":  {"image/png", encodePNG(t, threeBands(300, 300))},
		"jpeg": {"image/jpeg", encodeTestJPEG(t, threeBands(300, 300))},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := prepare(tc.contentType, tc.body)
			if err != nil {
				t.Fatalf("prepare: %v", err)
			}
			if got.Width != 512 || got.Height != 512 {
				t.Fatalf("size = %dx%d, want 512x512", got.Width, got.Height)
			}
			img := decodeJPEG(t, got.JPEG)
			if b := img.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
				t.Fatalf("decoded size = %v, want 512x512", b)
			}
		})
	}
}

func TestPrepare_cropsTheCentreSquare(t *testing.T) {
	wide, err := prepare("image/png", encodePNG(t, threeBands(800, 400)))
	if err != nil {
		t.Fatalf("wide: %v", err)
	}
	assertAllGreen(t, decodeJPEG(t, wide.JPEG))

	tall, err := prepare("image/jpeg", encodeTestJPEG(t, topBands(400, 800)))
	if err != nil {
		t.Fatalf("tall: %v", err)
	}
	assertAllGreen(t, decodeJPEG(t, tall.JPEG))
}

func TestPrepare_smallImageIsScaledUp(t *testing.T) {
	got, err := prepare("image/png", encodePNG(t, threeBands(40, 40)))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if got.Width != 512 || got.Height != 512 {
		t.Fatalf("size = %dx%d, want 512x512", got.Width, got.Height)
	}
}

func TestPrepare_transparentPixelsBecomeWhite(t *testing.T) {
	got, err := prepare("image/png", encodePNG(t, image.NewNRGBA(image.Rect(0, 0, 64, 64))))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	r, g, b, _ := decodeJPEG(t, got.JPEG).At(256, 256).RGBA()
	if r>>8 < 240 || g>>8 < 240 || b>>8 < 240 {
		t.Fatalf("centre pixel = %d,%d,%d, want near white", r>>8, g>>8, b>>8)
	}
}

// hasAPP1 walks the marker segments of a JPEG up to the start of the scan.
func hasAPP1(t *testing.T, data []byte) bool {
	t.Helper()
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		t.Fatal("not a JPEG")
	}
	for i := 2; i+4 <= len(data) && data[i] == 0xFF; {
		switch data[i+1] {
		case 0xE1:
			return true
		case 0xDA:
			return false
		}
		i += 2 + int(binary.BigEndian.Uint16(data[i+2:]))
	}
	return false
}

func withExif(t *testing.T, jpegData []byte) []byte {
	t.Helper()
	payload := append([]byte("Exif\x00\x00"), bytes.Repeat([]byte{0x42}, 40)...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2))
	seg = append(seg, payload...)
	out := append([]byte{0xFF, 0xD8}, seg...)
	return append(out, jpegData[2:]...)
}

func TestPrepare_dropsExif(t *testing.T) {
	in := withExif(t, encodeTestJPEG(t, threeBands(200, 200)))
	if !hasAPP1(t, in) {
		t.Fatal("test input has no APP1 segment")
	}
	got, err := prepare("image/jpeg", in)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if hasAPP1(t, got.JPEG) {
		t.Fatal("the output still carries an APP1 (Exif) segment")
	}
}

func TestPrepare_unsupportedContentType(t *testing.T) {
	body := encodePNG(t, threeBands(10, 10))
	for _, ct := range []string{"", "image/gif", "image/webp", "text/plain", "application/octet-stream", "image/", ";;;"} {
		if _, err := prepare(ct, body); !errors.Is(err, ErrUnsupportedMediaType) {
			t.Errorf("content type %q: error = %v, want ErrUnsupportedMediaType", ct, err)
		}
	}
}

func TestPrepare_contentTypeParametersAndCaseAreAccepted(t *testing.T) {
	body := encodePNG(t, threeBands(10, 10))
	for _, ct := range []string{"image/png; charset=binary", "IMAGE/PNG"} {
		if _, err := prepare(ct, body); err != nil {
			t.Errorf("content type %q: %v", ct, err)
		}
	}
}

func TestPrepare_contentTypeMustMatchTheBytes(t *testing.T) {
	pngBody := encodePNG(t, threeBands(10, 10))
	jpegBody := encodeTestJPEG(t, threeBands(10, 10))
	if _, err := prepare("image/jpeg", pngBody); !errors.Is(err, ErrInvalidImage) {
		t.Errorf("png sent as jpeg: error = %v, want ErrInvalidImage", err)
	}
	if _, err := prepare("image/png", jpegBody); !errors.Is(err, ErrInvalidImage) {
		t.Errorf("jpeg sent as png: error = %v, want ErrInvalidImage", err)
	}
}

func TestPrepare_notAnImage(t *testing.T) {
	for name, body := range map[string][]byte{
		"nil":       nil,
		"empty":     {},
		"text":      []byte("hello"),
		"gif bytes": []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"),
	} {
		for _, ct := range []string{"image/png", "image/jpeg"} {
			if _, err := prepare(ct, body); !errors.Is(err, ErrInvalidImage) {
				t.Errorf("%s as %s: error = %v, want ErrInvalidImage", name, ct, err)
			}
		}
	}
}

func TestPrepare_corruptDataIsInvalid(t *testing.T) {
	good := encodePNG(t, threeBands(64, 64))
	truncated := good[:len(good)/2]
	if _, err := prepare("image/png", truncated); !errors.Is(err, ErrInvalidImage) {
		t.Errorf("truncated png: error = %v, want ErrInvalidImage", err)
	}
	goodJPEG := encodeTestJPEG(t, threeBands(64, 64))
	if _, err := prepare("image/jpeg", goodJPEG[:len(goodJPEG)/2]); !errors.Is(err, ErrInvalidImage) {
		t.Errorf("truncated jpeg: error = %v, want ErrInvalidImage", err)
	}
	// A valid header followed by garbage: DecodeConfig passes, Decode must fail.
	garbled := append(pngHeader(t, 64, 64), bytes.Repeat([]byte{0xAB}, 64)...)
	if _, err := prepare("image/png", garbled); !errors.Is(err, ErrInvalidImage) {
		t.Errorf("header only: error = %v, want ErrInvalidImage", err)
	}
}

// pngHeader is a PNG signature and an IHDR chunk of the given size, nothing else: it is
// enough for image.DecodeConfig and costs no memory for a large size.
func pngHeader(t *testing.T, w, h uint32) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // truecolor
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(ihdr)))
	buf.Write(length[:])
	chunk := append([]byte("IHDR"), ihdr...)
	buf.Write(chunk)
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.ChecksumIEEE(chunk))
	buf.Write(crc[:])
	return buf.Bytes()
}

func TestPrepare_sideLimit(t *testing.T) {
	for name, size := range map[string][2]uint32{
		"wide":      {2049, 10},
		"tall":      {10, 2049},
		"huge":      {1 << 30, 1 << 30},
		"just over": {2049, 2049},
		"zero":      {0, 10},
		"zero2":     {10, 0},
	} {
		if _, err := prepare("image/png", pngHeader(t, size[0], size[1])); !errors.Is(err, ErrInvalidImage) {
			t.Errorf("%s %v: error = %v, want ErrInvalidImage", name, size, err)
		}
	}
}

func TestPrepare_sideLimitBoundaryIsInclusive(t *testing.T) {
	got, err := prepare("image/png", encodePNG(t, image.NewNRGBA(image.Rect(0, 0, 2048, 2))))
	if err != nil {
		t.Fatalf("2048x2: %v", err)
	}
	if got.Width != 512 || got.Height != 512 {
		t.Fatalf("size = %dx%d", got.Width, got.Height)
	}
}

func TestEncodeWithin_lowersTheQualityUntilItFits(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	noise := image.NewRGBA(image.Rect(0, 0, outputSide, outputSide))
	for i := range noise.Pix {
		noise.Pix[i] = uint8(rng.Intn(256))
	}
	atQuality := func(q int) []byte {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, noise, &jpeg.Options{Quality: q}); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	// A limit that the first two qualities exceed and the third meets exactly.
	third := atQuality(jpegQualities[2])
	if len(atQuality(jpegQualities[1])) <= len(third) {
		t.Fatal("test setup: a lower quality must give fewer bytes")
	}
	got, err := encodeWithin(noise, len(third))
	if err != nil {
		t.Fatalf("encodeWithin: %v", err)
	}
	if !bytes.Equal(got, third) {
		t.Fatalf("got %d bytes, want the output of quality %d (%d bytes)", len(got), jpegQualities[2], len(third))
	}

	// With room to spare the first quality is used.
	roomy, err := encodeWithin(noise, maxJPEGBytes)
	if err != nil {
		t.Fatalf("encodeWithin: %v", err)
	}
	if !bytes.Equal(roomy, atQuality(jpegQualities[0])) {
		t.Fatalf("a photo that fits at the first quality was encoded lower")
	}
}

func TestEncodeWithin_failsWhenNothingFits(t *testing.T) {
	if _, err := encodeWithin(threeBands(512, 512), 100); !errors.Is(err, ErrInvalidImage) {
		t.Fatalf("error = %v, want ErrInvalidImage", err)
	}
}

func TestPrepare_jpgIsAnAliasOfJpeg(t *testing.T) {
	got, err := prepare("image/jpg", encodeTestJPEG(t, threeBands(40, 40)))
	if err != nil {
		t.Fatalf("image/jpg: %v", err)
	}
	if _, err := jpeg.DecodeConfig(bytes.NewReader(got.JPEG)); err != nil {
		t.Fatalf("stored type is not JPEG: %v", err)
	}
	if _, err := prepare("image/jpg", encodePNG(t, threeBands(10, 10))); !errors.Is(err, ErrInvalidImage) {
		t.Errorf("png sent as image/jpg: error = %v, want ErrInvalidImage", err)
	}
}

func TestLimits(t *testing.T) {
	if maxSide != 2048 || maxPixels != 2048*2048 {
		t.Fatalf("maxSide = %d, maxPixels = %d, want 2048 and 2048*2048", maxSide, maxPixels)
	}
}

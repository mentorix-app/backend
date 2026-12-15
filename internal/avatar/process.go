package avatar

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"mime"
	"strings"

	xdraw "golang.org/x/image/draw"
)

const (
	// maxSide is the largest accepted width or height of an upload, in pixels, and maxPixels
	// the largest area. A decoded image takes several bytes per pixel, and the service runs on
	// a small instance, so both stay low.
	maxSide   = 2048
	maxPixels = maxSide * maxSide
	// outputSide is the side of the stored square photo.
	outputSide = 512
	// maxJPEGBytes is the largest stored photo; the database CHECK holds the same bound.
	maxJPEGBytes = 300 * 1024
)

// jpegQualities is tried in order until the photo fits maxJPEGBytes.
var jpegQualities = []int{85, 75, 65, 50}

type prepared struct {
	JPEG          []byte
	Width, Height int
}

// declaredFormat maps the Content-Type of an upload to the decoder name image.DecodeConfig
// reports for it.
func declaredFormat(contentType string) (string, error) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", ErrUnsupportedMediaType
	}
	switch strings.ToLower(mediaType) {
	case "image/jpeg", "image/jpg": // jpg is a common mistaken alias; the stored type is always image/jpeg
		return "jpeg", nil
	case "image/png":
		return "png", nil
	default:
		return "", ErrUnsupportedMediaType
	}
}

// prepare checks an upload and turns it into the stored photo: the centre square, scaled to
// 512x512, encoded as JPEG. Decoding and encoding again drops EXIF and every other metadata
// block. EXIF orientation is not applied: the app crops and compresses the photo on the
// device, which bakes the orientation in.
func prepare(contentType string, body []byte) (prepared, error) {
	want, err := declaredFormat(contentType)
	if err != nil {
		return prepared{}, err
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil {
		return prepared{}, fmt.Errorf("%w: not a readable JPEG or PNG", ErrInvalidImage)
	}
	if format != want {
		return prepared{}, fmt.Errorf("%w: the data is %s, not the declared %s", ErrInvalidImage, format, want)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxSide || cfg.Height > maxSide || cfg.Width*cfg.Height > maxPixels {
		return prepared{}, fmt.Errorf("%w: each side must be 1 to %d pixels", ErrInvalidImage, maxSide)
	}

	var src image.Image
	if format == "png" {
		src, err = png.Decode(bytes.NewReader(body))
	} else {
		src, err = jpeg.Decode(bytes.NewReader(body))
	}
	if err != nil {
		return prepared{}, fmt.Errorf("%w: the image data is damaged", ErrInvalidImage)
	}

	b := src.Bounds()
	side := min(b.Dx(), b.Dy())
	x0 := b.Min.X + (b.Dx()-side)/2
	y0 := b.Min.Y + (b.Dy()-side)/2
	crop := image.Rect(x0, y0, x0+side, y0+side)

	// A transparent PNG has no meaning in JPEG: put it on white first.
	dst := image.NewRGBA(image.Rect(0, 0, outputSide, outputSide))
	xdraw.Draw(dst, dst.Bounds(), image.White, image.Point{}, xdraw.Src)
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, xdraw.Over, nil)

	data, err := encodeWithin(dst, maxJPEGBytes)
	if err != nil {
		return prepared{}, err
	}
	return prepared{JPEG: data, Width: outputSide, Height: outputSide}, nil
}

// encodeWithin encodes img as JPEG at the first quality that gives at most limit bytes.
func encodeWithin(img image.Image, limit int) ([]byte, error) {
	for _, q := range jpegQualities {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
			return nil, fmt.Errorf("encode jpeg: %w", err)
		}
		if buf.Len() <= limit {
			return buf.Bytes(), nil
		}
	}
	return nil, fmt.Errorf("%w: the photo is too detailed to fit %d KiB", ErrInvalidImage, limit/1024)
}

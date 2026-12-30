// Package imagecap turns a PNG from Blender into image content an agent's
// provider will accept.
package imagecap

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/draw"
)

// MaxSide is the longest side sent. Anthropic's API rejects images over
// 2000 px on a side once a request holds more than 20 of them, and an agent
// iterating on a scene takes many captures: an over-size screenshot is
// accepted early in a session and then makes every later request fail.
const MaxSide = 2000

// maxPNGBytes is where a PNG gives way to JPEG. A full-detail render can
// encode to more than the 5 MB per-image limit even at 2000 px.
const maxPNGBytes = 3 << 20

// Image is a fitted capture.
type Image struct {
	Data          []byte
	MIMEType      string
	Width, Height int // as sent
	SrcW, SrcH    int // as Blender wrote it
}

// Scaled reports whether the image was shrunk to fit.
func (i Image) Scaled() bool { return i.Width != i.SrcW || i.Height != i.SrcH }

// Fit decodes src (PNG or JPEG), shrinks it so neither side exceeds MaxSide,
// and re-encodes it. An image already in bounds and small enough is
// returned unchanged.
func Fit(src []byte) (Image, error) {
	img, format, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		return Image{}, fmt.Errorf("decoding capture: %w", err)
	}
	b := img.Bounds()
	out := Image{SrcW: b.Dx(), SrcH: b.Dy(), Width: b.Dx(), Height: b.Dy()}
	if out.Width <= MaxSide && out.Height <= MaxSide && len(src) <= maxPNGBytes {
		out.Data, out.MIMEType = src, "image/"+format
		return out, nil
	}
	if out.Width > MaxSide || out.Height > MaxSide {
		out.Width, out.Height = fitSize(out.Width, out.Height)
		dst := image.NewRGBA(image.Rect(0, 0, out.Width, out.Height))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		img = dst
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return Image{}, err
	}
	out.MIMEType = "image/png"
	if buf.Len() > maxPNGBytes {
		buf.Reset()
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
			return Image{}, err
		}
		out.MIMEType = "image/jpeg"
	}
	out.Data = buf.Bytes()
	return out, nil
}

func fitSize(w, h int) (int, int) {
	if w >= h {
		return MaxSide, max(1, (h*MaxSide+w/2)/w)
	}
	return max(1, (w*MaxSide+h/2)/h), MaxSide
}

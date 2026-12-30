package imagecap

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// Tile is one labelled image of a contact sheet.
type Tile struct {
	Label string
	PNG   []byte
}

// Sheet lays tiles out in a near-square grid with a label bar above each,
// and returns it as PNG. One image instead of several saves the model a
// round trip per angle, and the labels say which view is which, so it can
// tell "on the ground" from "floating" without guessing the camera.
func Sheet(tiles []Tile) ([]byte, error) {
	if len(tiles) == 0 {
		return nil, fmt.Errorf("no tiles")
	}
	imgs := make([]image.Image, len(tiles))
	tw, th := 0, 0
	for i, t := range tiles {
		img, _, err := image.Decode(bytes.NewReader(t.PNG))
		if err != nil {
			return nil, fmt.Errorf("tile %q: %w", t.Label, err)
		}
		imgs[i] = img
		tw, th = max(tw, img.Bounds().Dx()), max(th, img.Bounds().Dy())
	}
	cols := int(math.Ceil(math.Sqrt(float64(len(tiles)))))
	rows := (len(tiles) + cols - 1) / cols
	const gap = 4
	bar := max(24, th/12)
	w := cols*tw + (cols+1)*gap
	h := rows*(th+bar) + (rows+1)*gap
	sheet := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(sheet, sheet.Bounds(), image.NewUniform(color.RGBA{24, 24, 28, 255}), image.Point{}, draw.Src)

	face, err := labelFace(float64(bar) * 0.62)
	if err != nil {
		return nil, err
	}
	for i, img := range imgs {
		x := gap + (i%cols)*(tw+gap)
		y := gap + (i/cols)*(th+bar+gap)
		draw.Draw(sheet, image.Rect(x, y, x+tw, y+bar), image.NewUniform(color.RGBA{48, 48, 56, 255}), image.Point{}, draw.Src)
		d := &font.Drawer{Dst: sheet, Src: image.NewUniform(color.RGBA{235, 235, 240, 255}), Face: face}
		d.Dot = fixed.P(x+bar/3, y+bar*3/4)
		d.DrawString(tiles[i].Label)
		b := img.Bounds()
		draw.Draw(sheet, image.Rect(x, y+bar, x+b.Dx(), y+bar+b.Dy()), img, b.Min, draw.Src)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, sheet); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func labelFace(size float64) (font.Face, error) {
	f, err := opentype.Parse(gobold.TTF)
	if err != nil {
		return nil, err
	}
	return opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
}

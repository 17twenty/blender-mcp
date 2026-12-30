package imagecap

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"testing"
)

func encodePNG(t *testing.T, w, h int, noisy bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(1, 2))
	for y := range h {
		for x := range w {
			c := color.RGBA{uint8(x), uint8(y), 128, 255}
			if noisy {
				c = color.RGBA{uint8(r.IntN(256)), uint8(r.IntN(256)), uint8(r.IntN(256)), 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFit(t *testing.T) {
	for _, tc := range []struct {
		name         string
		w, h         int
		noisy        bool
		wantW, wantH int
		wantMIME     string
		unchanged    bool
	}{
		{name: "in bounds is passed through", w: 1920, h: 1080, wantW: 1920, wantH: 1080, wantMIME: "image/png", unchanged: true},
		{name: "exactly the cap is passed through", w: 2000, h: 500, wantW: 2000, wantH: 500, wantMIME: "image/png", unchanged: true},
		{name: "wide is capped on width", w: 2400, h: 1350, wantW: 2000, wantH: 1125, wantMIME: "image/png"},
		{name: "tall is capped on height", w: 600, h: 2400, wantW: 500, wantH: 2000, wantMIME: "image/png"},
		// Noise does not compress: at 1200x1200 the PNG is ~4.3 MB, over the
		// 3 MB threshold (and near the 5 MB per-image limit), so it must go
		// out as JPEG even though no scaling is needed.
		{name: "an incompressible image falls back to JPEG", w: 1200, h: 1200, noisy: true, wantW: 1200, wantH: 1200, wantMIME: "image/jpeg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := encodePNG(t, tc.w, tc.h, tc.noisy)
			img, err := Fit(src)
			if err != nil {
				t.Fatal(err)
			}
			if img.Width != tc.wantW || img.Height != tc.wantH || img.MIMEType != tc.wantMIME {
				t.Fatalf("got %dx%d %s, want %dx%d %s", img.Width, img.Height, img.MIMEType, tc.wantW, tc.wantH, tc.wantMIME)
			}
			cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data))
			if err != nil || cfg.Width != tc.wantW || cfg.Height != tc.wantH {
				t.Fatalf("encoded image is %dx%d (%v), Image says %dx%d", cfg.Width, cfg.Height, err, img.Width, img.Height)
			}
			if tc.unchanged != bytes.Equal(img.Data, src) {
				t.Errorf("unchanged = %v, want %v", !tc.unchanged, tc.unchanged)
			}
			if len(img.Data) > 5<<20 {
				t.Errorf("%d bytes, over the 5 MB per-image limit", len(img.Data))
			}
		})
	}
}

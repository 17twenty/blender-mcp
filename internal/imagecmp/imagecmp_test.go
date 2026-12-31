package imagecmp

import (
	"image"
	"image/color"
	"math"
	"strings"
	"testing"
)

var (
	white = color.NRGBA{255, 255, 255, 255}
	red   = color.NRGBA{200, 40, 40, 255}
)

// rect draws a w x h image of bg with a filled rectangle r of fg.
func rect(w, h int, bg, fg color.NRGBA, r image.Rectangle) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if image.Pt(x, y).In(r) {
				img.SetNRGBA(x, y, fg)
			} else {
				img.SetNRGBA(x, y, bg)
			}
		}
	}
	return img
}

func TestCompare(t *testing.T) {
	clear := color.NRGBA{}
	square := image.Rect(20, 20, 60, 60) // 1600 px
	for _, tc := range []struct {
		name           string
		render, ref    image.Image
		opt            Options
		iou, mae       float64
		extra, missing int
		shift          [2]float64
		diffAt         image.Point
		diff           color.NRGBA
	}{
		{name: "identical", render: rect(80, 80, clear, red, square), ref: rect(80, 80, white, red, square),
			opt: Options{Background: white}, iou: 1, mae: 0, diffAt: image.Pt(40, 40), diff: white},
		{name: "shifted right by 10", render: rect(80, 80, clear, red, square.Add(image.Pt(10, 0))), ref: rect(80, 80, white, red, square),
			opt: Options{Background: white}, iou: 1200.0 / 2000, mae: 800 * 161.6667 / 2000, extra: 400, missing: 400, shift: [2]float64{10, 0},
			diffAt: image.Pt(65, 40), diff: color.NRGBA{255, 0, 0, 255}},
		{name: "missing on the left", render: rect(80, 80, clear, red, square.Add(image.Pt(10, 0))), ref: rect(80, 80, white, red, square),
			opt: Options{Background: white}, iou: 0.6, mae: 800 * 161.6667 / 2000, extra: 400, missing: 400, shift: [2]float64{10, 0},
			diffAt: image.Pt(25, 40), diff: color.NRGBA{0, 0, 255, 255}},
		{name: "right outline, wrong colour", render: rect(80, 80, clear, color.NRGBA{100, 40, 40, 255}, square), ref: rect(80, 80, white, red, square),
			opt: Options{Background: white}, iou: 1, mae: 100.0 / 3, diffAt: image.Pt(40, 40), diff: color.NRGBA{0, 255, 255, 255}},
		{name: "mask overrides the colour test", render: rect(80, 80, clear, red, square), ref: rect(80, 80, white, white, square),
			opt: Options{Background: white, Mask: rect(80, 80, color.NRGBA{0, 0, 0, 255}, white, square)}, iou: 1, mae: (55 + 215 + 215) / 3.0,
			diffAt: image.Pt(0, 0), diff: white},
		{name: "nothing rendered", render: rect(80, 80, clear, clear, square), ref: rect(80, 80, white, red, square),
			opt: Options{Background: white}, iou: 0, mae: (55 + 215 + 215) / 3.0, missing: 1600, diffAt: image.Pt(40, 40), diff: color.NRGBA{0, 0, 255, 255}},
		// (200,40,40) at alpha 100/255 over white is (233.43, 170.69, 170.69).
		{name: "faint antialiased edge counts as in the reference", render: rect(80, 80, clear, color.NRGBA{200, 40, 40, 100}, square), ref: rect(80, 80, white, color.NRGBA{233, 171, 171, 255}, square),
			opt: Options{Background: white}, iou: 1, mae: 0.35, diffAt: image.Pt(0, 0), diff: white},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Compare(tc.render, tc.ref, tc.opt)
			if err != nil {
				t.Fatal(err)
			}
			if math.Abs(r.IoU-tc.iou) > 1e-4 || math.Abs(r.MAE-tc.mae) > 0.01 {
				t.Errorf("iou %v mae %v, want %v %v", r.IoU, r.MAE, tc.iou, tc.mae)
			}
			if r.Extra != tc.extra || r.Missing != tc.missing {
				t.Errorf("extra %d missing %d, want %d %d", r.Extra, r.Missing, tc.extra, tc.missing)
			}
			if r.CentreShift != tc.shift {
				t.Errorf("centre shift %v, want %v", r.CentreShift, tc.shift)
			}
			if got := r.Diff.NRGBAAt(tc.diffAt.X, tc.diffAt.Y); got != tc.diff {
				t.Errorf("diff at %v = %v, want %v", tc.diffAt, got, tc.diff)
			}
			if got := r.Composite.NRGBAAt(0, 0); got != white {
				t.Errorf("transparent render should composite to the background, got %v", got)
			}
		})
	}
}

func TestCompareBoxes(t *testing.T) {
	r, err := Compare(rect(50, 40, color.NRGBA{}, red, image.Rect(5, 6, 15, 26)), rect(50, 40, white, red, image.Rect(30, 2, 40, 12)), Options{Background: white})
	if err != nil {
		t.Fatal(err)
	}
	if r.RenderBox != (Box{5, 6, 15, 26}) || r.RefBox != (Box{30, 2, 40, 12}) {
		t.Errorf("boxes %v %v", r.RenderBox, r.RefBox)
	}
	// No overlap, so the score is the colour part alone.
	if want := 40 * math.Max(0, 1-r.MAE/64); math.Abs(r.Score-want) > 0.01 {
		t.Errorf("score %v, want %v (60%% IoU + 40%% colour)", r.Score, want)
	}
}

func TestCompareErrors(t *testing.T) {
	a := rect(10, 10, white, white, image.Rectangle{})
	for _, tc := range []struct {
		name, want string
		render     image.Image
		opt        Options
	}{
		{"size mismatch", "render is 12x10", rect(12, 10, white, white, image.Rectangle{}), Options{}},
		{"mask size mismatch", "mask is 5x5", a, Options{Mask: rect(5, 5, white, white, image.Rectangle{})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Compare(tc.render, a, tc.opt)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCropAndBorder(t *testing.T) {
	img := rect(100, 50, color.NRGBA{10, 20, 30, 255}, red, image.Rect(40, 10, 60, 40))
	c, err := Crop(img, image.Rect(40, 10, 60, 40))
	if err != nil {
		t.Fatal(err)
	}
	if c.Bounds() != image.Rect(0, 0, 20, 30) || toNRGBA(c).NRGBAAt(0, 0) != red {
		t.Errorf("crop %v starts %v", c.Bounds(), toNRGBA(c).NRGBAAt(0, 0))
	}
	if _, err := Crop(img, image.Rect(90, 0, 120, 10)); err == nil || !strings.Contains(err.Error(), "outside the 100x50") {
		t.Errorf("crop past the edge: %v", err)
	}
	if got := BorderColour(img); got != (color.NRGBA{10, 20, 30, 255}) {
		t.Errorf("border colour %v", got)
	}
}

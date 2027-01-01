package server

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestProjectionFitRecoversShiftAndScale: a box mesh and a PNG of the same
// box drawn with a known origin and scale; the caller's origin is off by
// (-12, -9) px and its scale 10% too large. The tool must recover the true
// origin within 1 px and scale within 2%, and the recovered frame must
// line the box up (IoU > 0.95).
func TestProjectionFitRecoversShiftAndScale(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()

	// 2 m cube scaled to 0.5 x 0.4 x 1.8 m, standing on the ground at x 0.05..0.55.
	s.must("blender_create_object", map[string]any{"type": "CUBE", "name": "FitBox", "size": 2,
		"location": []float64{0.3, 0, 0.9}, "scale": []float64{0.25, 0.2, 0.9}})

	// Truth: origin (140, 420), 0.005 m/px -> the front view covers
	// x 150..250, y 60..420; the side view (RIGHT: +Y to the right) covers
	// y -0.2..0.2 -> x 100..180 about origin 140.
	const trueScale = 0.005
	trueOrigin := [2]float64{140, 420}
	sheet := image.NewNRGBA(image.Rect(0, 0, 400, 500))
	for y := 0; y < 500; y++ {
		for x := 0; x < 400; x++ {
			c := color.NRGBA{250, 250, 250, 255}
			if x >= 150 && x < 250 && y >= 60 && y < 420 {
				c = color.NRGBA{60, 40, 30, 255}
			}
			sheet.SetNRGBA(x, y, c)
		}
	}
	f, err := os.Create(filepath.Join(dir, "box.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, sheet); err != nil {
		t.Fatal(err)
	}
	f.Close()

	type fitReply struct {
		IoU       float64 `json:"iou"`
		RegionIoU float64 `json:"region_iou"`
		Fit       struct {
			Origin      []float64 `json:"origin"`
			Scale       float64   `json:"scale"`
			OffsetPx    []float64 `json:"offset_px"`
			ScaleFactor float64   `json:"scale_factor"`
			IoU         float64   `json:"region_iou"`
		} `json:"fit"`
		Centroid struct {
			OffsetPx []float64 `json:"offset_px"`
		} `json:"centroid"`
		Diff string `json:"diff"`
	}
	call := func(origin []float64, scale float64, diff string) fitReply {
		args := map[string]any{"image": filepath.Join(dir, "box.png"), "view": "FRONT", "origin": origin, "scale": scale,
			"region": []int{100, 20, 200, 460}, "objects": []string{"FitBox"}}
		if diff != "" {
			args["diff"] = diff
		}
		r := s.must("blender_projection_fit", args)
		var out fitReply
		if err := json.Unmarshal([]byte(r.text), &out); err != nil {
			t.Fatalf("%v: %s", err, r.text)
		}
		t.Logf("%s", r.text)
		return out
	}

	diff := filepath.Join(dir, "diff.png")
	got := call([]float64{128, 411}, 0.0055, diff)
	if got.RegionIoU > 0.8 {
		t.Errorf("the misplaced frame should line up badly, got region IoU %.3f", got.RegionIoU)
	}
	if len(got.Fit.Origin) != 2 || math.Abs(got.Fit.Origin[0]-trueOrigin[0]) > 1 || math.Abs(got.Fit.Origin[1]-trueOrigin[1]) > 1 {
		t.Errorf("fit origin %v, want %v within 1 px", got.Fit.Origin, trueOrigin)
	}
	if math.Abs(got.Fit.Scale/trueScale-1) > 0.02 {
		t.Errorf("fit scale %g, want %g within 2%%", got.Fit.Scale, trueScale)
	}
	if got.Fit.IoU < 0.95 {
		t.Errorf("fitted region IoU %.3f, want > 0.95", got.Fit.IoU)
	}

	// The diff shows mesh-only pixels red and image-only blue.
	df, err := os.Open(diff)
	if err != nil {
		t.Fatalf("diff not written: %v", err)
	}
	dimg, err := png.Decode(df)
	df.Close()
	if err != nil {
		t.Fatal(err)
	}
	var red, blue int
	b := dimg.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(dimg.At(x, y)).(color.NRGBA)
			switch c {
			case diffMeshOnly:
				red++
			case diffImageOnly:
				blue++
			}
		}
	}
	if red == 0 || blue == 0 {
		t.Errorf("diff should show both mesh-only (%d) and image-only (%d) pixels", red, blue)
	}

	// Fed back, the suggested frame lines up.
	again := call(got.Fit.Origin, got.Fit.Scale, "")
	if again.RegionIoU < 0.95 {
		t.Errorf("with the suggested origin/scale the region IoU is %.3f, want > 0.95", again.RegionIoU)
	}
	if math.Hypot(again.Centroid.OffsetPx[0], again.Centroid.OffsetPx[1]) > 1 {
		t.Errorf("centroids still %v px apart", again.Centroid.OffsetPx)
	}

	// The side view: RIGHT puts +Y to the right of the image; the box is
	// 0.4 m deep about y = 0, so with origin x 140 it spans 100..180.
	side := image.NewNRGBA(image.Rect(0, 0, 300, 500))
	for y := 0; y < 500; y++ {
		for x := 0; x < 300; x++ {
			c := color.NRGBA{250, 250, 250, 255}
			if x >= 100 && x < 180 && y >= 60 && y < 420 {
				c = color.NRGBA{60, 40, 30, 255}
			}
			side.SetNRGBA(x, y, c)
		}
	}
	sf, _ := os.Create(filepath.Join(dir, "side.png"))
	png.Encode(sf, side)
	sf.Close()
	r := s.must("blender_projection_fit", map[string]any{"image": filepath.Join(dir, "side.png"), "view": "RIGHT",
		"origin": []float64{140, 420}, "scale": trueScale, "objects": []string{"FitBox"}})
	var sr fitReply
	json.Unmarshal([]byte(r.text), &sr)
	if sr.IoU < 0.97 {
		t.Errorf("side view at the true frame: IoU %.3f, want ~1: %s", sr.IoU, r.text)
	}

	if r := s.call("blender_projection_fit", map[string]any{"image": filepath.Join(dir, "box.png"), "view": "TOP",
		"origin": []float64{0, 0}, "scale": 0.01, "objects": []string{"FitBox"}}); !r.isErr {
		t.Errorf("TOP should be refused: %s", r.text)
	}
}

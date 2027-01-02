package server

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func asNum(v any) float64 { f, _ := v.(float64); return f }

func asVec(v any) []float64 {
	xs, _ := v.([]any)
	out := make([]float64, len(xs))
	for i, x := range xs {
		out[i] = asNum(x)
	}
	return out
}

// TestReferenceImageRoundTrip builds, from boxes, the figure a sheet
// draws, then compares each view through the camera reference_image
// placed. Near-perfect overlap shows the scale, origins, regions and
// cameras agree with each other inside Blender, not just on paper.
func TestReferenceImageRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()

	// 0.01 m/px. Body: 0.4 m wide (X), 0.25 m deep (Y), 1.6 m tall. A
	// 0.2 m bump on its +X side at hip height, 0.1 m deep, shows on image
	// right from the front and image left from behind.
	img := turnaround(360, 200,
		image.Rect(40, 20, 80, 180), image.Rect(80, 140, 100, 160), // front
		image.Rect(160, 20, 185, 180),                                 // left
		image.Rect(260, 20, 300, 180), image.Rect(240, 140, 260, 160), // back
	)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	sheet := filepath.Join(dir, "sheet.png")
	if err := os.WriteFile(sheet, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, o := range []string{"Cube", "Light", "Camera"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}

	r := s.must("blender_reference_image", map[string]any{"image": sheet, "height": 1.6, "views": []string{"FRONT", "LEFT", "BACK"}})
	if asNum(r.json["scale"]) != 0.01 {
		t.Fatalf("scale %v, want 0.01: %s", r.json["scale"], r.text)
	}
	views, _ := r.json["views"].([]any)
	if len(views) != 3 {
		t.Fatalf("views: %s", r.text)
	}
	// World positions from the origins: front centre 70 -> body x -0.3..0.1,
	// bump x 0.1..0.3; side centre 172.5 -> body y -0.125..0.125.
	s.must("blender_create_object", map[string]any{"type": "cube", "name": "Body", "size": 1, "location": []float64{-0.1, 0, 0.8}, "scale": []float64{0.4, 0.25, 1.6}})
	s.must("blender_create_object", map[string]any{"type": "cube", "name": "Bump", "size": 1, "location": []float64{0.2, 0, 0.3}, "scale": []float64{0.2, 0.1, 0.2}})

	for _, v := range views {
		v := v.(map[string]any)
		view := v["view"].(string)
		t.Run(view, func(t *testing.T) {
			reg := asVec(v["region"])
			c := s.must("blender_compare_to_reference", map[string]any{
				"reference": sheet, "camera": v["camera"], "engine": "BLENDER_WORKBENCH",
				"region": []int{int(reg[0]), int(reg[1]), int(reg[2]), int(reg[3])},
				"path":   filepath.Join(dir, view+"-cmp.png"),
			})
			t.Logf("%s iou %v extra %v missing %v", view, c.json["iou"], c.json["extra_px"], c.json["missing_px"])
			// Exact framing leaves only the render's antialiased fringe: the
			// boxes agree to a pixel and nothing of the figure is missing.
			// (Measured: iou 0.956-0.969, all of it a 1 px fringe.)
			rb, fb := asVec(c.json["render_box"]), asVec(c.json["reference_box"])
			for i := range fb {
				if math.Abs(rb[i]-fb[i]) > 1 {
					t.Errorf("%s: render box %v vs reference box %v: framing is off (see %s)", view, rb, fb, filepath.Join(dir, view+"-cmp.png"))
					break
				}
			}
			if m := asNum(c.json["missing_px"]); m > 0.01*asNum(c.json["reference_px"]) {
				t.Errorf("%s: %v px of the figure missing: %s", view, m, c.text)
			}
			if iou := asNum(c.json["iou"]); iou < 0.9 {
				t.Errorf("%s through %v: iou %v, want >= 0.9 (see %s): %s", view, v["camera"], iou, filepath.Join(dir, view+"-cmp.png"), c.text)
			}
		})
	}

	// A rerun replaces the cameras rather than adding "Ref FRONT.001".
	again := s.must("blender_reference_image", map[string]any{"image": sheet, "height": 1.6, "views": []string{"FRONT", "LEFT", "BACK"}})
	for _, v := range again.json["views"].([]any) {
		if cam := v.(map[string]any)["camera"]; cam != "Ref "+v.(map[string]any)["view"].(string) {
			t.Errorf("rerun made camera %v", cam)
		}
	}
}

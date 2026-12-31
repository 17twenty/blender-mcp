package server

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"
)

// TestContactSheetFrames: several frames of an animation in one capture
// (approved by Nick; ahujasid's look has a frames mode). A cube moving
// from x -2 to x 2 must sit left in the frame-1 tile and right in the
// frame-24 tile, framed so both positions fit, and the scene must be left
// on the frame it was on.
func TestContactSheetFrames(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	for _, o := range []string{"Cube", "Light", "Camera"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}
	s.must("blender_create_object", map[string]any{"type": "CUBE", "name": "Mover", "size": 1})
	s.must("blender_set_keyframe", map[string]any{"object": "Mover", "frame": 1, "data_path": "location", "value": []float64{-2, 0, 0}})
	s.must("blender_set_keyframe", map[string]any{"object": "Mover", "frame": 24, "data_path": "location", "value": []float64{2, 0, 0}})
	s.must("blender_set_frame", map[string]any{"current": 7})

	for _, tc := range []struct {
		name    string
		args    map[string]any
		wantErr string
		check   func(t *testing.T, r reply)
	}{
		{name: "two frames, front view", args: map[string]any{"views": []string{"FRONT"}, "frames": []int{1, 24}, "size": 128}, check: func(t *testing.T, r reply) {
			if !strings.Contains(r.text, "at frames [1 24]") {
				t.Errorf("caption: %s", r.text)
			}
			img, err := png.Decode(bytes.NewReader(r.image))
			if err != nil {
				t.Fatal(err)
			}
			b := img.Bounds()
			half := b.Dx() / 2
			first := subjectX(img, image.Rect(b.Min.X, b.Min.Y, b.Min.X+half, b.Max.Y))
			last := subjectX(img, image.Rect(b.Min.X+half, b.Min.Y, b.Max.X, b.Max.Y))
			if first < 0 || last < 0 {
				t.Fatalf("the cube is missing from a tile (frame 1 at %.2f, frame 24 at %.2f)", first, last)
			}
			if first > 0.4 || last < 0.6 {
				t.Errorf("want the cube left at frame 1 and right at frame 24, got %.2f and %.2f across their tiles", first, last)
			}
		}},
		{name: "frames alone default to the three-quarter view", args: map[string]any{"frames": []int{1, 12, 24}, "size": 96}, check: func(t *testing.T, r reply) {
			if !strings.Contains(r.text, "ISO at frames [1 12 24]") {
				t.Errorf("caption: %s", r.text)
			}
		}},
		{name: "too many renders", args: map[string]any{"views": []string{"FRONT", "BACK", "LEFT", "RIGHT"}, "frames": []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}}, wantErr: "40 renders; at most 36"},
		{name: "the scene is back on frame 7", args: nil, check: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.args == nil {
				r := s.must("blender_get_scene_info", map[string]any{})
				if r.json["frame_current"] != 7.0 {
					t.Errorf("frame_current %v, want 7: %s", r.json["frame_current"], r.text)
				}
				return
			}
			r := s.call("blender_contact_sheet", tc.args)
			if tc.wantErr != "" {
				if !r.isErr || !strings.Contains(r.text, tc.wantErr) {
					t.Fatalf("want %q, got %s", tc.wantErr, r.text)
				}
				return
			}
			if r.isErr {
				t.Fatalf("%s", r.text)
			}
			tc.check(t, r)
		})
	}
}

// subjectX is the mean x (0-1 across rect) of pixels unlike the rect's
// lower-left corner, the backdrop below any label bar; -1 if none.
func subjectX(img image.Image, rect image.Rectangle) float64 {
	bg := color.NRGBAModel.Convert(img.At(rect.Min.X+6, rect.Max.Y-6)).(color.NRGBA)
	var sum, n float64
	for y := rect.Min.Y + rect.Dy()/4; y < rect.Max.Y-4; y++ {
		for x := rect.Min.X + 4; x < rect.Max.X-4; x++ {
			if p := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA); !closeColour(p, bg, 30) {
				sum += float64(x - rect.Min.X)
				n++
			}
		}
	}
	if n < 20 {
		return -1
	}
	return sum / n / float64(rect.Dx())
}

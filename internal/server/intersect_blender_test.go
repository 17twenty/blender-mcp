package server

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

type intersectGot struct {
	Frames []struct {
		Frame       int     `json:"frame"`
		Penetrating int     `json:"penetrating"`
		MaxDepth    float64 `json:"max_depth"`
	} `json:"frames"`
	WorstFrames []struct {
		Frame       int     `json:"frame"`
		Penetrating int     `json:"penetrating"`
		MaxDepth    float64 `json:"max_depth"`
		Deepest     struct {
			Object  string    `json:"object"`
			Vertex  int       `json:"vertex"`
			Against string    `json:"against"`
			At      []float64 `json:"location"`
		} `json:"deepest"`
	} `json:"worst_frames"`
	Against []struct {
		Name        string  `json:"name"`
		Closed      bool    `json:"closed"`
		Triangles   int     `json:"triangles"`
		Penetrating int     `json:"penetrating"`
		MaxDepth    float64 `json:"max_depth"`
	} `json:"against"`
	MostPenetrated string   `json:"most_penetrated"`
	VerticesTested int      `json:"vertices_tested"`
	Clean          bool     `json:"clean"`
	Warnings       []string `json:"warnings"`
}

func checkIntersections(s *session, args map[string]any) intersectGot {
	s.t.Helper()
	r := s.must("blender_check_intersections", args)
	var got intersectGot
	if err := json.Unmarshal([]byte(r.text), &got); err != nil {
		s.t.Fatalf("%v: %s", err, r.text)
	}
	s.t.Logf("%s", r.text)
	return got
}

// TestCheckIntersectionsBlender: a ball keyframed into a box over ten
// frames, a limb bent by its bones into a block, and an open sheet.
func TestCheckIntersectionsBlender(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s := newSession(t, ctx)

	// Box: faces at ±1. Ball: radius 0.5, centre x = 3 - 0.25 (f-1), so its
	// -X pole is 1.5 - x deep from frame 8 (0.25, 0.5, 0.75 m).
	s.must("blender_create_object", map[string]any{"type": "CUBE", "name": "Box", "size": 2})
	s.must("blender_create_object", map[string]any{"type": "UV_SPHERE", "name": "Ball", "size": 0.5, "location": []float64{3, 0, 0}})
	// A key on every frame: the test then does not depend on interpolation.
	var keys []map[string]any
	for f := 1; f <= 10; f++ {
		keys = append(keys, map[string]any{"frame": f, "value": []float64{3 - 0.25*float64(f-1), 0, 0}})
	}
	s.must("blender_animate", map[string]any{"object": "Ball", "data_path": "location", "keyframes": keys})
	s.must("blender_set_frame", map[string]any{"current": 4})

	got := checkIntersections(s, map[string]any{"objects": []string{"Ball"}, "against": []string{"Box"}, "frame_start": 1, "frame_end": 10})
	if len(got.Frames) != 10 {
		t.Fatalf("want 10 frames, got %d", len(got.Frames))
	}
	total := got.VerticesTested
	var counts [11]int
	for _, f := range got.Frames {
		counts[f.Frame] = f.Penetrating
		want := math.Max(0, 1.5-(3-0.25*float64(f.Frame-1)))
		if want < 0.001 {
			if f.Penetrating != 0 || f.MaxDepth != 0 {
				t.Errorf("frame %d: the ball is outside, got %d vertices %g deep", f.Frame, f.Penetrating, f.MaxDepth)
			}
			continue
		}
		if f.Penetrating == 0 || math.Abs(f.MaxDepth-want) > 0.1*want {
			t.Errorf("frame %d: got %d vertices %g deep, want some %g deep", f.Frame, f.Penetrating, f.MaxDepth, want)
		}
	}
	if !(counts[8] < counts[9] && counts[9] < counts[10]) {
		t.Errorf("counts should grow as the ball goes in: %v", counts[8:])
	}
	if got.Clean || got.MostPenetrated != "Box" || len(got.WorstFrames) == 0 || got.WorstFrames[0].Frame != 10 ||
		got.WorstFrames[0].Deepest.Object != "Ball" || got.WorstFrames[0].Deepest.Against != "Box" {
		t.Errorf("worst should be frame 10, Ball in Box: %+v", got)
	}
	if at := got.WorstFrames[0].Deepest.At; len(at) != 3 || math.Abs(at[0]-0.25) > 0.01 {
		t.Errorf("deepest vertex should be the ball's -X pole at x 0.25, got %v", at)
	}
	if r := s.must("blender_get", map[string]any{"path": "bpy.context.scene", "props": []string{"frame_current"}}); r.json["frame_current"] != 4.0 {
		t.Errorf("frame not put back to 4: %s", r.text)
	}

	// Default: the current frame only (4: outside).
	if got := checkIntersections(s, map[string]any{"objects": []string{"Ball"}, "against": []string{"Box"}}); len(got.Frames) != 1 || got.Frames[0].Frame != 4 || !got.Clean {
		t.Errorf("want frame 4 only and clean: %+v", got)
	}
	// Tolerance: at 0.3 m frame 8 (0.25 deep) is ignored, 9 is not.
	got = checkIntersections(s, map[string]any{"objects": []string{"Ball"}, "against": []string{"Box"}, "frame_start": 8, "frame_end": 10, "tolerance": 0.3})
	if got.Frames[0].Penetrating != 0 || got.Frames[1].Penetrating == 0 {
		t.Errorf("tolerance 0.3: %+v", got.Frames)
	}
	// Sample: every 5th vertex.
	got = checkIntersections(s, map[string]any{"objects": []string{"Ball"}, "against": []string{"Box"}, "frame_start": 10, "sample": 5})
	if want := (total + 4) / 5; got.VerticesTested != want {
		t.Errorf("sample 5 tested %d vertices, want %d of %d", got.VerticesTested, want, total)
	}
	if n := got.Frames[0].Penetrating; n == 0 || n >= counts[10] {
		t.Errorf("sampled count %d should be fewer than %d but not none", n, counts[10])
	}

	// The evaluated mesh: a limb bent by its bones into a block that the
	// rest pose is clear of.
	s.must("blender_create_object", map[string]any{"type": "CUBE", "name": "Limb", "location": []float64{10, 0, 1}, "size": 1, "scale": []float64{0.2, 0.2, 2}})
	s.must("blender_apply_transform", map[string]any{"name": "Limb"})
	s.must("blender_edit_mesh", map[string]any{"object": "Limb", "operations": []map[string]any{{"operator": "mesh.subdivide", "kwargs": map[string]any{"number_cuts": 8}}}})
	s.must("blender_create_armature", map[string]any{"name": "LimbRig", "location": []float64{10, 0, 0}, "bones": []map[string]any{
		{"name": "upper", "head": []float64{0, 0, 0}, "tail": []float64{0, 0, 1}},
		{"name": "lower", "head": []float64{0, 0, 1}, "tail": []float64{0, 0, 2}, "parent": "upper", "connected": true},
	}})
	s.must("blender_auto_skin", map[string]any{"mesh": "Limb", "armature": "LimbRig"})
	s.must("blender_create_object", map[string]any{"type": "CUBE", "name": "BlockA", "location": []float64{10, 1, 1}, "size": 0.6})
	s.must("blender_create_object", map[string]any{"type": "CUBE", "name": "BlockB", "location": []float64{10, -1, 1}, "size": 0.6})
	limb := map[string]any{"objects": []string{"Limb"}, "against": []string{"BlockA", "BlockB"}}
	if got := checkIntersections(s, limb); !got.Clean {
		t.Errorf("at rest the limb is clear of the blocks: %+v", got)
	}
	s.must("blender_pose_bone", map[string]any{"armature": "LimbRig", "bone": "lower", "rotation": []float64{90, 0, 0}})
	got = checkIntersections(s, limb)
	if got.Clean || got.Frames[0].Penetrating == 0 || got.Frames[0].MaxDepth < 0.1 {
		t.Errorf("the bent forearm goes into a block: %+v", got)
	}
	if got.MostPenetrated != "BlockA" && got.MostPenetrated != "BlockB" || got.Against[0].Penetrating == 0 || got.Against[1].Penetrating != 0 {
		t.Errorf("one block is hit, the other not: %+v", got.Against)
	}

	// An open mesh has no inside: a warning, not an error.
	s.must("blender_create_object", map[string]any{"type": "PLANE", "name": "Sheet", "location": []float64{0, 0, 5}})
	got = checkIntersections(s, map[string]any{"objects": []string{"Ball"}, "against": []string{"Box", "Sheet"}})
	if len(got.Warnings) == 0 || !strings.Contains(got.Warnings[0], "Sheet") || !strings.Contains(got.Warnings[0], "not closed") {
		t.Errorf("want a not-closed warning for Sheet: %v", got.Warnings)
	}
	for _, a := range got.Against {
		if a.Name == "Sheet" && a.Closed || a.Name == "Box" && !a.Closed {
			t.Errorf("closed flags wrong: %+v", got.Against)
		}
	}

	for _, bad := range []map[string]any{
		{"objects": []string{"Ball"}, "against": []string{"LimbRig"}},
		{"objects": []string{"Ball"}, "against": []string{"Box"}, "step": -1},
		{"objects": []string{"Ball"}},
		{"objects": []string{"Nope"}, "against": []string{"Box"}},
	} {
		if r := s.call("blender_check_intersections", bad); !r.isErr {
			t.Errorf("%v should fail, got %s", bad, r.text)
		}
	}
}

// TestCheckIntersectionsSpeedBlender times the G21 target: a 100k-vertex
// object against a 50k-triangle body for 100 frames. Set
// BLENDER_MCP_TIMING=1 to run it.
func TestCheckIntersectionsSpeedBlender(t *testing.T) {
	if os.Getenv("BLENDER_MCP_TIMING") == "" {
		t.Skip("set BLENDER_MCP_TIMING=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_create_object", map[string]any{"type": "UV_SPHERE", "name": "Body", "size": 0.3, "options": map[string]any{"segments": 160, "ring_count": 160}})
	s.must("blender_create_object", map[string]any{"type": "UV_SPHERE", "name": "Groom", "size": 0.32, "options": map[string]any{"segments": 450, "ring_count": 225}})
	s.must("blender_animate", map[string]any{"object": "Body", "data_path": "location", "keyframes": []map[string]any{
		{"frame": 1, "value": []float64{0, 0, 0}}, {"frame": 100, "value": []float64{0.06, 0, 0}},
	}})
	start := time.Now()
	got := checkIntersectionsQuiet(s, map[string]any{"objects": []string{"Groom"}, "against": []string{"Body"}, "frame_start": 1, "frame_end": 100})
	el := time.Since(start)
	t.Logf("%d vertices x %d frames against %d triangles: %v; worst %+v", got.VerticesTested, len(got.Frames), got.Against[0].Triangles, el, got.WorstFrames[0])
	if got.VerticesTested < 100_000 || got.Against[0].Triangles < 50_000 || len(got.Frames) != 100 || got.Clean {
		t.Fatalf("not the target setup: %+v", got.Against)
	}
}

func checkIntersectionsQuiet(s *session, args map[string]any) intersectGot {
	s.t.Helper()
	r := s.must("blender_check_intersections", args)
	var got intersectGot
	if err := json.Unmarshal([]byte(r.text), &got); err != nil {
		s.t.Fatalf("%v: %s", err, r.text)
	}
	return got
}

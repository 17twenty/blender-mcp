package server

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestCheckIntersectionsRealBlender runs the check on a copy of a real
// scene named by IXOPEN_BLEND (never the original): Hair Base and Hair Top
// against the open Head at frame 1. IXOPEN_DUMP also writes the evaluated
// meshes there as JSON for offline measurement.
func TestCheckIntersectionsRealBlender(t *testing.T) {
	path := os.Getenv("IXOPEN_BLEND")
	if path == "" {
		t.Skip("set IXOPEN_BLEND to a copy of a scene with Hair Base, Hair Top and Head")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_open_file", map[string]any{"path": path})
	if dump := os.Getenv("IXOPEN_DUMP"); dump != "" {
		s.must("blender_execute_python", map[string]any{"code": `import json
bpy.context.scene.frame_set(1)
dg = bpy.context.evaluated_depsgraph_get()
out = {}
for n in ("Head", "Hair Base", "Hair Top"):
    o = bpy.data.objects[n]
    me = o.evaluated_get(dg).data
    me.calc_loop_triangles()
    mw = o.matrix_world
    out[n] = {"co": [c for v in me.vertices for c in (mw @ v.co)],
              "tris": [i for t in me.loop_triangles for i in t.vertices]}
json.dump(out, open(` + pyQuote(dump) + `, "w"))
_result = {n: len(out[n]["co"]) // 3 for n in out}`})
	}
	for _, o := range []string{"Hair Base", "Hair Top"} {
		got := checkIntersections(s, map[string]any{"objects": []string{o}, "against": []string{"Head"}, "frame_start": 1, "sample": 20})
		t.Logf("%s vs Head, frame 1, sample 20: %d tested, %d penetrating, max depth %.4f", o, got.VerticesTested, got.Frames[0].Penetrating, got.Frames[0].MaxDepth)
	}
}

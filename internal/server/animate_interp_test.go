package server

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"
)

// TestAnimateInterpolation keys three values with blender_animate, on an
// object property and on a pose bone, with LINEAR and CONSTANT, and reads
// the F-curves back through the action's channelbag: every key inserted
// has to carry the interpolation asked for, and the curve between two keys
// has to be the straight-line midpoint (LINEAR) or hold the earlier key's
// value (CONSTANT). In Blender 5.3.1 the keys came out BEZIER.
func TestAnimateInterpolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)

	s.must("blender_create_object", map[string]any{"type": "CUBE", "name": "InterpBox"})
	s.must("blender_create_armature", map[string]any{"name": "InterpRig", "location": []float64{4, 0, 0}, "bones": []map[string]any{
		{"name": "arm", "head": []float64{0, 0, 0}, "tail": []float64{0, 0, 1}},
	}})

	// curves reads every F-curve on id's action for dataPath: its
	// array_index, its keys' interpolations and the value midway between
	// the first two keys (frame 6) and just before the second key (10.5).
	type curve struct {
		index  int
		interp []string
		mid    float64
		before float64
	}
	curves := func(id, dataPath string) map[int]curve {
		t.Helper()
		r := s.must("blender_execute_python", map[string]any{"code": fmt.Sprintf(`from bpy_extras import anim_utils
ad = bpy.data.objects[%q].animation_data
cb = anim_utils.action_get_channelbag_for_slot(ad.action, ad.action_slot)
_result = [[fc.array_index, [k.interpolation for k in fc.keyframe_points], fc.evaluate(6.0), fc.evaluate(10.5)] for fc in cb.fcurves if fc.data_path == %q]`, id, dataPath)})
		res, _ := r.json["result"].([]any)
		if len(res) == 0 {
			t.Fatalf("no F-curves for %s on %s: %s", dataPath, id, r.text)
		}
		out := map[int]curve{}
		for _, c := range res {
			a := c.([]any)
			var interp []string
			for _, k := range a[1].([]any) {
				interp = append(interp, k.(string))
			}
			out[int(asNum(a[0]))] = curve{int(asNum(a[0])), interp, asNum(a[2]), asNum(a[3])}
		}
		return out
	}

	keys := [][]float64{{0, 0, 0}, {2, 4, 6}, {0, 10, 0}}
	frames := []int{1, 11, 21}
	for _, interp := range []string{"LINEAR", "CONSTANT"} {
		for _, tc := range []struct {
			name, object, bone, dataPath, fcurvePath string
			scale                                    float64 // key units to F-curve units
		}{
			{"object", "InterpBox", "", "location", "location", 1},
			{"bone", "InterpRig", "arm", "rotation_euler", `pose.bones["arm"].rotation_euler`, math.Pi / 180 * 10},
		} {
			t.Run(interp+"/"+tc.name, func(t *testing.T) {
				var kf []map[string]any
				for i, f := range frames {
					v := make([]float64, 3)
					for j := range v {
						v[j] = keys[i][j]
						if tc.bone != "" {
							v[j] *= 10 // degrees: 0..100
						}
					}
					kf = append(kf, map[string]any{"frame": f, "value": v})
				}
				args := map[string]any{"object": tc.object, "data_path": tc.dataPath, "interpolation": interp, "keyframes": kf}
				if tc.bone != "" {
					args["bone"] = tc.bone
				}
				s.must("blender_animate", args)
				got := curves(tc.object, tc.fcurvePath)
				if len(got) != 3 {
					t.Fatalf("want 3 F-curves, got %v", got)
				}
				for j := range 3 {
					c := got[j]
					if len(c.interp) != 3 {
						t.Errorf("[%d]: want 3 keys, got %v", j, c.interp)
					}
					for k, ip := range c.interp {
						if ip != interp {
							t.Errorf("[%d] key %d: interpolation %s, want %s", j, k, ip, interp)
						}
					}
					a, b := keys[0][j]*tc.scale, keys[1][j]*tc.scale
					wantMid, wantBefore := (a+b)/2, a+(b-a)*0.95
					if interp == "CONSTANT" {
						wantMid, wantBefore = a, a
					}
					if math.Abs(c.mid-wantMid) > 1e-4 {
						t.Errorf("[%d] frame 6: %.6f, want %.6f", j, c.mid, wantMid)
					}
					if math.Abs(c.before-wantBefore) > 1e-4 {
						t.Errorf("[%d] frame 10.5: %.6f, want %.6f", j, c.before, wantBefore)
					}
				}
			})
		}
	}
}

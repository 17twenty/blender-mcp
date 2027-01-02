package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"
)

// springRigPy builds Rig: a "base" bone animated to slide 1 m along +X
// over frames 1-6 and then hold, and a 4-bone chain c0..c3 hanging 1 m
// straight down under it (c0 parented to base but not connected).
const springRigPy = `
scn = bpy.context.scene
scn.frame_start, scn.frame_end = 1, 60
scn.render.fps, scn.render.fps_base = 24, 1
bpy.ops.object.armature_add(location=(0, 0, 0))
o = bpy.context.object
o.name = "Rig"
bpy.ops.object.mode_set(mode='EDIT')
eb = o.data.edit_bones
b = eb[0]; b.name = "base"; b.head = (0, 0, 0); b.tail = (0, 0, 0.2); b.roll = 0
prev = b
for i in range(4):
    c = eb.new("c%d" % i)
    c.head = (0, 0, -0.25 * i); c.tail = (0, 0, -0.25 * (i + 1))
    c.parent = prev
    c.use_connect = i > 0
    prev = c
bpy.ops.object.mode_set(mode='OBJECT')
pb = o.pose.bones["base"]
for f, x in ((1, 0.0), (6, 1.0), (60, 1.0)):
    pb.location = (x, 0, 0)
    pb.keyframe_insert("location", frame=f)
_result = "ok"
`

// springSamplePy reads every chain joint's evaluated world position and
// base's head at every frame, then puts the frame back.
const springSamplePy = `
scn = bpy.context.scene
o = bpy.data.objects["Rig"]
keep = scn.frame_current
out = []
for f in range(1, 61):
    scn.frame_set(f)
    pts = [list(o.matrix_world @ o.pose.bones["c0"].head)]
    pts += [list(o.matrix_world @ o.pose.bones["c%d" % i].tail) for i in range(4)]
    out.append({"base": list(o.matrix_world @ o.pose.bones["base"].head), "joints": pts})
scn.frame_set(keep)
_result = out
`

type springSample struct {
	base   [3]float64
	joints [][3]float64 // c0 head, then c0..c3 tails
}

func springSamples(t *testing.T, s *session) []springSample {
	t.Helper()
	r := s.must("blender_execute_python", map[string]any{"code": springSamplePy})
	rows, _ := r.json["result"].([]any)
	if len(rows) != 60 {
		t.Fatalf("sampled %d frames: %s", len(rows), r.text)
	}
	out := make([]springSample, len(rows))
	for i, row := range rows {
		m := row.(map[string]any)
		copy(out[i].base[:], asVec(m["base"]))
		for _, j := range m["joints"].([]any) {
			var p [3]float64
			copy(p[:], asVec(j))
			out[i].joints = append(out[i].joints, p)
		}
	}
	return out
}

func dist3(a, b [3]float64) float64 {
	return math.Sqrt((a[0]-b[0])*(a[0]-b[0]) + (a[1]-b[1])*(a[1]-b[1]) + (a[2]-b[2])*(a[2]-b[2]))
}

// checkLengths fails when any chain bone's evaluated length drifts from
// its 0.25 m rest length.
func checkLengths(t *testing.T, smp []springSample) {
	t.Helper()
	for f, sm := range smp {
		for i := 1; i < len(sm.joints); i++ {
			if l := dist3(sm.joints[i-1], sm.joints[i]); math.Abs(l-0.25) > 1e-3 {
				t.Fatalf("frame %d: bone c%d is %.4f m long, rest 0.25", f+1, i-1, l)
			}
		}
	}
}

func TestSpringBake(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_execute_python", map[string]any{"code": springRigPy})
	s.must("blender_set_frame", map[string]any{"current": 17})

	t.Run("swings behind the move and settles", func(t *testing.T) {
		// Default stiffness and damping.
		r := s.must("blender_spring_bake", map[string]any{"armature": "Rig", "bones": []string{"c0"}})
		t.Log(r.text)
		if got := r.json["frames_baked"]; got != float64(60) {
			t.Errorf("frames_baked %v, want 60", got)
		}
		if keyed, _ := r.json["bones_keyed"].([]any); len(keyed) != 4 {
			t.Errorf("bones_keyed %v, want c0..c3", keyed)
		}
		chains, _ := r.json["chains"].([]any)
		if len(chains) != 1 {
			t.Fatalf("chains %v", r.json["chains"])
		}
		lag, _ := chains[0].(map[string]any)["max_tip_lag"].(float64)
		smp := springSamples(t, s)
		checkLengths(t, smp)
		tip := func(f int) [3]float64 { return smp[f-1].joints[4] }
		// During the move (frames 2-6) the tip trails the base in X.
		var moveLag float64
		for f := 2; f <= 6; f++ {
			moveLag = math.Max(moveLag, smp[f-1].base[0]-tip(f)[0])
		}
		if moveLag < 0.1 {
			t.Errorf("tip trails the base by at most %.3f m during the move, want a visible lag", moveLag)
		}
		if lag < moveLag-1e-3 {
			t.Errorf("reported max_tip_lag %.4f < measured lag %.4f", lag, moveLag)
		}
		// After the stop it swings past the base.
		var over float64
		for f := 7; f <= 40; f++ {
			over = math.Max(over, tip(f)[0]-1)
		}
		if over < 0.05 {
			t.Errorf("tip overshoots the stopped base by at most %.3f m, want a swing", over)
		}
		lastOff := 0
		for f := 7; f <= 60; f++ {
			if math.Hypot(tip(f)[0]-1, tip(f)[1]) > 0.05 {
				lastOff = f
			}
		}
		t.Logf("tip lag %.3f m during the move, overshoot %.3f m, last frame more than 0.05 m off: %d", moveLag, over, lastOff)
		// And at the default damping settles back under it, to within 5% of
		// the 1 m chain, by frame 30: 1 s after the stop at frame 6.
		for f := 30; f <= 60; f++ {
			if d := math.Hypot(tip(f)[0]-1, tip(f)[1]); d > 0.05 {
				t.Errorf("frame %d: tip still %.3f m off the base, not settled", f, d)
			}
		}
		if now := s.must("blender_get", map[string]any{"path": "bpy.context.scene", "props": []string{"frame_current"}}); fmt.Sprint(now.json["frame_current"]) != "17" {
			t.Errorf("scene frame is %v after the bake, want 17 restored", now.json["frame_current"])
		}
	})

	t.Run("stiffness 1 damping 1 follows rigidly", func(t *testing.T) {
		r := s.must("blender_spring_bake", map[string]any{
			"armature": "Rig", "prefix": "c", "stiffness": 1, "damping": 1,
		})
		t.Log(r.text)
		smp := springSamples(t, s)
		checkLengths(t, smp)
		for f, sm := range smp {
			for i, j := range sm.joints {
				want := [3]float64{sm.base[0], 0, -0.25 * float64(i)}
				if d := dist3(j, want); d > 1e-3 {
					t.Fatalf("frame %d joint %d at %v, rigid pose %v (off %.4f)", f+1, i, j, want, d)
				}
			}
		}
	})

	t.Run("collider keeps joints out", func(t *testing.T) {
		// A sphere riding on base, centred on the hanging chain's path.
		center := [3]float64{0.03, 0, -0.55}
		const radius = 0.2
		r := s.must("blender_spring_bake", map[string]any{
			"armature": "Rig", "bones": []string{"c0"}, "stiffness": 0.05, "damping": 0.1,
			"colliders": []map[string]any{{"bone": "base", "center": center[:], "radii": []float64{radius, radius, radius}}},
		})
		t.Log(r.text)
		if un, _ := r.json["collider_unresolved"].([]any); len(un) != 0 {
			t.Errorf("collider_unresolved %v", un)
		}
		smp := springSamples(t, s)
		checkLengths(t, smp)
		closest := math.Inf(1)
		for _, sm := range smp {
			c := [3]float64{center[0] + sm.base[0], center[1], center[2]}
			for _, j := range sm.joints {
				closest = math.Min(closest, dist3(j, c))
			}
		}
		t.Logf("closest baked joint %.6f m from the collider centre (radius %.2f)", closest, radius)
		for f, sm := range smp {
			c := [3]float64{center[0] + sm.base[0], center[1], center[2]}
			for i, j := range sm.joints {
				if d := dist3(j, c); d < radius-5e-4 {
					t.Fatalf("frame %d: joint %d is %.4f m from the collider centre, inside radius %.2f", f+1, i, d, radius)
				}
			}
		}
	})

	t.Run("collider keeps whole bones out", func(t *testing.T) {
		// G24: a sphere riding on base between the joints at z -0.25 and
		// -0.5 (both 0.128 m from its centre), so only bone c1 crosses it.
		center := [3]float64{0.03, 0, -0.375}
		const radius = 0.1
		r := s.must("blender_spring_bake", map[string]any{
			"armature": "Rig", "bones": []string{"c0"},
			"colliders": []map[string]any{{"bone": "base", "center": center[:], "radii": []float64{radius, radius, radius}}},
		})
		t.Log(r.text)
		if un, _ := r.json["collider_unresolved"].([]any); len(un) != 0 {
			t.Errorf("collider_unresolved %v", un)
		}
		smp := springSamples(t, s)
		checkLengths(t, smp)
		closest := math.Inf(1)
		for f, sm := range smp {
			c := vec3{center[0] + sm.base[0], center[1], center[2]}
			for i := 1; i < len(sm.joints); i++ {
				d := segDist(vec3(sm.joints[i-1]), vec3(sm.joints[i]), c)
				closest = math.Min(closest, d)
				if d < radius-1e-3 {
					t.Errorf("frame %d: bone c%d passes %.4f m from the collider centre, inside radius %.2f", f+1, i-1, d, radius)
				}
			}
		}
		t.Logf("closest baked bone segment %.5f m from the collider centre (radius %.2f, margin 0.005)", closest, radius)
	})

	t.Run("rerun replaces keys", func(t *testing.T) {
		args := map[string]any{"armature": "Rig", "bones": []string{"c0"}, "frame_start": 1, "frame_end": 30}
		s.must("blender_spring_bake", args)
		s.must("blender_spring_bake", args)
		r := s.must("blender_execute_python", map[string]any{"code": `from bpy_extras import anim_utils
o = bpy.data.objects["Rig"]
ad = o.animation_data
cb = anim_utils.action_get_channelbag_for_slot(ad.action, ad.action_slot)
_result = {fc.data_path + "[%d]" % fc.array_index: len(fc.keyframe_points) for fc in cb.fcurves if fc.data_path.startswith('pose.bones["c')}`})
		counts, _ := r.json["result"].(map[string]any)
		if len(counts) != 16 {
			t.Errorf("chain fcurves %v, want the 4 quaternion channels of c0..c3", counts)
		}
		for path, n := range counts {
			// Earlier subtests keyed 1-60; this bake replaced 1-30.
			if n != float64(60) {
				t.Errorf("%s has %v keys, want 60 (1-60, the 1-30 run replaced not stacked)", path, n)
			}
		}
	})

	// G29 test 4: consecutive baked quaternions stay on one hemisphere, so
	// interpolating between keys never swings the long way round.
	t.Run("baked quaternions are continuous", func(t *testing.T) {
		s.must("blender_spring_bake", map[string]any{"armature": "Rig", "bones": []string{"c0"}, "frame_start": 1, "frame_end": 60})
		r := s.must("blender_execute_python", map[string]any{"code": `from bpy_extras import anim_utils
o = bpy.data.objects["Rig"]
ad = o.animation_data
cb = anim_utils.action_get_channelbag_for_slot(ad.action, ad.action_slot)
q = {}
for fc in cb.fcurves:
    if fc.data_path.startswith('pose.bones["c') and fc.data_path.endswith('rotation_quaternion'):
        q.setdefault(fc.data_path, [[], [], [], []])[fc.array_index] = [k.co[1] for k in fc.keyframe_points]
_result = q`})
		q, _ := r.json["result"].(map[string]any)
		if len(q) != 4 {
			t.Fatalf("quaternion curves %v, want c0..c3", q)
		}
		for path, v := range q {
			ch, _ := v.([]any)
			comp := make([][]any, 4)
			for i := range comp {
				comp[i], _ = ch[i].([]any)
			}
			for f := 1; f < len(comp[0]); f++ {
				dot := 0.0
				for i := range comp {
					a, _ := comp[i][f-1].(float64)
					b, _ := comp[i][f].(float64)
					dot += a * b
				}
				if dot < 0 {
					t.Errorf("%s: keys %d and %d have dot %.3f, a sign flip", path, f, f+1, dot)
				}
			}
		}
	})

	// G36 A: a bake cancelled before its write phase leaves the scene as it
	// was: the previous bake's keys intact and the scene frame put back.
	for _, phase := range []string{"read", "sim"} {
		t.Run("cancel at "+phase+" keeps old keys", func(t *testing.T) {
			s.must("blender_spring_bake", map[string]any{"armature": "Rig", "bones": []string{"c0"}, "frame_start": 1, "frame_end": 60})
			s.must("blender_set_frame", map[string]any{"current": 23})
			snap := `from bpy_extras import anim_utils
o = bpy.data.objects["Rig"]
ad = o.animation_data
cb = anim_utils.action_get_channelbag_for_slot(ad.action, ad.action_slot)
_result = {"frame": bpy.context.scene.frame_current, "keys": {fc.data_path + "[%d]" % fc.array_index: [list(k.co) for k in fc.keyframe_points] for fc in cb.fcurves if fc.data_path.startswith('pose.bones["c')}}`
			before := s.must("blender_execute_python", map[string]any{"code": snap}).json["result"]
			springBakeHook = func(p string, cancel context.CancelFunc) {
				if p == phase {
					cancel()
				}
			}
			r := s.call("blender_spring_bake", map[string]any{"armature": "Rig", "bones": []string{"c0"}, "frame_start": 1, "frame_end": 60, "stiffness": 0.9})
			springBakeHook = nil
			if !r.isErr {
				t.Fatalf("cancelled bake succeeded: %s", r.text)
			}
			after := s.must("blender_execute_python", map[string]any{"code": snap}).json["result"]
			if !reflect.DeepEqual(before, after) {
				b, _ := json.Marshal(before)
				a, _ := json.Marshal(after)
				t.Errorf("cancelled bake changed the scene:\nbefore %.300s\nafter  %.300s", b, a)
			}
		})
	}
}

// G34: springPoseAt carries each sim bone's animated world rotation, with
// its scale taken out, for the rest-equilibrium term, and lerpPose
// interpolates it along the short arc.
func TestSpringPoseRotations(t *testing.T) {
	mat := func(q quat, s float64, at vec3) mat4 {
		var m mat4
		for c := 0; c < 3; c++ {
			var e vec3
			e[c] = s
			v := q.rot(e)
			m[c*4], m[c*4+1], m[c*4+2] = v[0], v[1], v[2]
		}
		m[12], m[13], m[14], m[15] = at[0], at[1], at[2], 1
		return m
	}
	a := quat{math.Cos(0.3), math.Sin(0.3), 0, 0}
	b := quat{math.Cos(0.6), 0, 0, math.Sin(0.6)}
	world := mat(quatIdentity, 1, vec3{1, 2, 3})
	bones := []springBone{{idx: 0, parent: -1, name: "a", leaf: true}}
	pa := springPoseAt(springFrame{world: world, pose: []mat4{mat(a, 2.5, vec3{})}}, bones, []float64{0.1}, nil)
	pb := springPoseAt(springFrame{world: world, pose: []mat4{mat(b, 2.5, vec3{})}}, bones, []float64{0.1}, nil)
	for _, c := range []struct {
		got, want quat
	}{{pa.rot[0], a}, {pb.rot[0], b}} {
		if d := c.got.rot(vec3{0.3, 0.5, 0.7}).sub(c.want.rot(vec3{0.3, 0.5, 0.7})).len(); d > 1e-9 {
			t.Errorf("pose rotation %v, want %v", c.got, c.want)
		}
	}
	neg := pb
	neg.rot = []quat{{-b[0], -b[1], -b[2], -b[3]}}
	m := lerpPose(pa, neg, 0.5).rot[0]
	want := quat{a[0] + b[0], a[1] + b[1], a[2] + b[2], a[3] + b[3]}.norm()
	if d := m.rot(vec3{1, 0, 0}).sub(want.rot(vec3{1, 0, 0})).len(); d > 1e-9 {
		t.Errorf("halfway rotation %v, want %v (short arc)", m, want)
	}
}

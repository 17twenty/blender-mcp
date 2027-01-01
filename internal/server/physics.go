package server

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type addPhysicsIn struct {
	Object    string         `json:"object"`
	Type      string         `json:"type" jsonschema:"CLOTH (fabric, straps, flags), COLLISION (what cloth and soft bodies hit), RIGID_ACTIVE (falls and tumbles), RIGID_PASSIVE (static ground for rigid bodies), SOFT_BODY"`
	Preset    string         `json:"preset,omitempty" jsonschema:"CLOTH only: SILK, COTTON (default), LEATHER, DENIM or RUBBER"`
	Weld      bool           `json:"weld,omitempty" jsonschema:"CLOTH/SOFT_BODY: merge duplicate vertices first. Imported meshes are often split into loose pieces, and cloth then tears apart along every seam"`
	PinNear   string         `json:"pin_near,omitempty" jsonschema:"CLOTH: pin the vertices inside this object's bounding box (e.g. a strap's ends to the camera body), so the rest hangs from them"`
	PinMargin float64        `json:"pin_margin,omitempty" jsonschema:"grow pin_near's box by this many metres (default 0)"`
	Pin       *clothPin      `json:"pin,omitempty" jsonschema:"CLOTH: pin with a weight gradient (1 follows the mesh's own deformation, e.g. its armature, exactly; 0 is free cloth). Give any of group, bones, above_z, below_z; the weights multiply. A skinned shirt: bones [the spine/chest bones] frees the sleeve ends, above_z the hem"`
	Mass      float64        `json:"mass,omitempty" jsonschema:"kg (cloth: per vertex)"`
	Settings  map[string]any `json:"settings,omitempty" jsonschema:"more physics properties, e.g. cloth {\"bending_stiffness\": 5}, rigid {\"friction\": 0.8, \"restitution\": 0.3, \"collision_shape\": \"MESH\"}"`
}

// clothPin says which cloth vertices hold on to the mesh underneath. Each
// term is a weight per vertex and they multiply, so "skinned to the torso
// bones and above the waist" is bones plus above_z: height alone cannot
// free a sleeve end, and skin weights alone cannot free a hem that is
// skinned to the torso as firmly as the shoulders are.
type clothPin struct {
	Group   string   `json:"group,omitempty" jsonschema:"an existing vertex group whose weights are the pin weights (e.g. one painted by hand)"`
	Bones   []string `json:"bones,omitempty" jsonschema:"pin by the skin weights of these bones: each vertex's weight is the sum of its weights in the bones' vertex groups (capped at 1), so the gradient follows the skinning"`
	AboveZ  *float64 `json:"above_z,omitempty" jsonschema:"pin vertices at or above this world height (rest pose), fading to free over falloff below it"`
	BelowZ  *float64 `json:"below_z,omitempty" jsonschema:"pin vertices at or below this world height (rest pose), fading to free over falloff above it"`
	Falloff float64  `json:"falloff,omitempty" jsonschema:"metres over which above_z/below_z fade from pinned to free (default 0: a hard edge)"`
}

// clothPresets are Blender's own cloth presets (scripts/presets/cloth).
var clothPresets = map[string]map[string]any{
	"SILK":    {"quality": 5, "mass": 0.15, "tension_stiffness": 5, "compression_stiffness": 5, "shear_stiffness": 5, "bending_stiffness": 0.05, "air_damping": 1},
	"COTTON":  {"quality": 5, "mass": 0.3, "tension_stiffness": 15, "compression_stiffness": 15, "shear_stiffness": 15, "bending_stiffness": 0.5, "air_damping": 1},
	"LEATHER": {"quality": 6, "mass": 0.4, "tension_stiffness": 80, "compression_stiffness": 80, "shear_stiffness": 80, "bending_stiffness": 150, "air_damping": 1},
	"DENIM":   {"quality": 12, "mass": 1, "tension_stiffness": 40, "compression_stiffness": 40, "shear_stiffness": 40, "bending_stiffness": 10, "air_damping": 1},
	"RUBBER":  {"quality": 7, "mass": 3, "tension_stiffness": 15, "compression_stiffness": 15, "shear_stiffness": 15, "bending_stiffness": 25, "air_damping": 1},
}

type simulateIn struct {
	FrameEnd   int      `json:"frame_end,omitempty" jsonschema:"simulate up to this frame; default the scene's frame_end (cloth left to settle needs about 40-80 frames)"`
	FrameStart int      `json:"frame_start,omitempty" jsonschema:"default the scene start"`
	Freeze     []string `json:"freeze,omitempty" jsonschema:"objects to freeze in their simulated state at frame_end: cloth and soft bodies keep the shape, rigid bodies keep where they landed, and their physics is removed"`
	Rewind     *bool    `json:"rewind,omitempty" jsonschema:"go back to frame_start after freezing (default true), so animation plays from the start with the frozen result in place"`
	Background bool     `json:"background,omitempty" jsonschema:"start as a background job and return {job_id} at once; follow it with blender_job_status and blender_job_cancel. Use it when the call may run for minutes: clients cut calls off after a fixed time"`
}

func (in simulateIn) inBackground() bool { return in.Background }

type setCameraIn struct {
	Camera        string    `json:"camera,omitempty" jsonschema:"default the scene camera"`
	Lens          float64   `json:"lens,omitempty" jsonschema:"focal length, mm"`
	FStop         float64   `json:"f_stop,omitempty" jsonschema:"aperture; setting it turns depth of field on. 1.4 is a shallow, dreamy focus, 8 keeps most things sharp"`
	FocusObject   string    `json:"focus_object,omitempty" jsonschema:"keep this object in focus (turns depth of field on)"`
	FocusDistance float64   `json:"focus_distance,omitempty" jsonschema:"metres, when not focusing on an object"`
	DOF           *bool     `json:"dof,omitempty" jsonschema:"depth of field on or off"`
	Ortho         float64   `json:"ortho_scale,omitempty" jsonschema:"switch to orthographic with this view width"`
	Perspective   bool      `json:"perspective,omitempty" jsonschema:"switch back to perspective"`
	Clip          []float64 `json:"clip,omitempty" jsonschema:"[near, far] metres"`
}

type constraintIn struct {
	Object    string         `json:"object"`
	Bone      string         `json:"bone,omitempty" jsonschema:"constrain this pose bone of the armature object instead of the object itself: eye aim (DAMPED_TRACK), IK chains, COPY_ROTATION between bones"`
	Type      string         `json:"type" jsonschema:"TRACK_TO (always face the target: cameras, lights), DAMPED_TRACK, COPY_LOCATION, COPY_ROTATION, CHILD_OF, FOLLOW_PATH (target a curve), LIMIT_LOCATION, FLOOR, IK, ..."`
	Target    string         `json:"target,omitempty" jsonschema:"target object"`
	Subtarget string         `json:"subtarget,omitempty" jsonschema:"when the target is an armature: aim at or copy this bone of it"`
	Name      string         `json:"name,omitempty"`
	Settings  map[string]any `json:"settings,omitempty" jsonschema:"constraint properties, e.g. {\"influence\": 0.5}; FOLLOW_PATH {\"use_curve_follow\": true}; IK {\"chain_count\": 2}"`
}

type removeConstraintIn struct {
	Object     string `json:"object"`
	Bone       string `json:"bone,omitempty" jsonschema:"the pose bone that has the constraint"`
	Constraint string `json:"constraint"`
}

// constraintOwner is the Python path of what owns the constraints: the
// object, or one of its pose bones.
func constraintOwner(object, bone string) string {
	if bone == "" {
		return bridge.Obj(object)
	}
	return bridge.Item(bridge.Obj(object)+".pose.bones", bone)
}

type textIn struct {
	Text     string    `json:"text"`
	Name     string    `json:"name,omitempty"`
	Location []float64 `json:"location,omitempty"`
	Rotation []float64 `json:"rotation,omitempty" jsonschema:"[x, y, z] degrees; [90, 0, 0] stands it upright facing -Y"`
	Size     float64   `json:"size,omitempty" jsonschema:"letter height, metres (default 1)"`
	Extrude  float64   `json:"extrude,omitempty" jsonschema:"depth, metres"`
	Bevel    float64   `json:"bevel,omitempty" jsonschema:"rounded edges, metres"`
	Align    string    `json:"align,omitempty" jsonschema:"LEFT, CENTER (default) or RIGHT"`
	Font     string    `json:"font,omitempty" jsonschema:"path to a .ttf/.otf; default Blender's built-in font"`
	ToMesh   bool      `json:"to_mesh,omitempty" jsonschema:"convert to a mesh (needed for some modifiers and for glTF export)"`
}

func (s *Server) registerPhysics() {
	add(s, &mcp.Tool{
		Name:        "blender_add_physics",
		Description: "Make an object physical: cloth (with presets, welding and pinning), collision, rigid bodies, soft bodies. Then run it with blender_simulate.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in addPhysicsIn) (any, error) {
		obj := bridge.Obj(in.Object)
		sel := selection(in.Object, nil)
		typ := strings.ToUpper(in.Type)
		var steps []bridge.Step
		if in.Weld && (typ == "CLOTH" || typ == "SOFT_BODY") {
			// Its own batch: welding renumbers vertices, and the pin below
			// reads them afterwards.
			if _, err := s.batch(ctx, req, "weld",
				bridge.Op("mesh.select_all", map[string]any{"action": "SELECT"}).Ctx(sel).Mode("EDIT"),
				bridge.Op("mesh.remove_doubles", map[string]any{"threshold": 0.0002}).Ctx(sel).Mode("EDIT")); err != nil {
				return nil, err
			}
		}
		settings := map[string]any{}
		pinned, pinGroupName := 0, ""
		switch typ {
		case "CLOTH":
			preset := strings.ToUpper(or(in.Preset, "COTTON"))
			p, ok := clothPresets[preset]
			if !ok {
				return nil, fmt.Errorf("preset %q: want one of %s", in.Preset, strings.Join(sortedKeys(clothPresets), ", "))
			}
			for k, v := range p {
				settings["settings."+k] = v
			}
			if in.Mass > 0 {
				settings["settings.mass"] = in.Mass
			}
			n := len(steps)
			steps = append(steps, bridge.Call(obj+".modifiers.new", "Cloth", "CLOTH"))
			mod := fmt.Sprintf("$%d", n)
			// Without a minimum distance scaled to the object, cloth at
			// real-world scale sinks into what it lands on.
			settings["collision_settings.distance_min"] = 0.008
			if in.Pin != nil && in.PinNear != "" {
				return nil, fmt.Errorf("give pin or pin_near, not both")
			}
			if in.Pin != nil {
				group, pinSteps, n, err := s.pinGroup(ctx, req, in.Object, *in.Pin, len(steps))
				if err != nil {
					return nil, err
				}
				steps = append(steps, pinSteps...)
				settings["settings.vertex_group_mass"] = group
				pinned, pinGroupName = n, group
			}
			if in.PinNear != "" {
				idx, err := s.verticesInside(ctx, req, in.Object, in.PinNear, in.PinMargin)
				if err != nil {
					return nil, err
				}
				g := len(steps)
				steps = append(steps,
					bridge.Call(obj+".vertex_groups.new").KW(map[string]any{"name": "pin"}),
					bridge.Call(fmt.Sprintf("$%d.add", g), idx, 1.0, "REPLACE"),
				)
				settings["settings.vertex_group_mass"] = "pin"
			}
			for k, v := range in.Settings {
				settings["settings."+k] = resolveRefs(v)
			}
			steps = append(steps, bridge.Set(mod, settings))
		case "COLLISION":
			steps = append(steps, bridge.Call(obj+".modifiers.new", "Collision", "COLLISION"))
			vals := map[string]any{"collision.thickness_outer": 0.01}
			for k, v := range in.Settings {
				vals["collision."+k] = v
			}
			steps = append(steps, bridge.Set(obj, vals))
		case "SOFT_BODY":
			steps = append(steps, bridge.Call(obj+".modifiers.new", "Softbody", "SOFT_BODY"))
			vals := map[string]any{"use_goal": false}
			if in.Mass > 0 {
				vals["mass"] = in.Mass
			}
			for k, v := range in.Settings {
				vals[k] = v
			}
			steps = append(steps, bridge.Set(fmt.Sprintf("$%d.settings", len(steps)-1), vals))
		case "RIGID_ACTIVE", "RIGID_PASSIVE":
			kind := strings.TrimPrefix(typ, "RIGID_")
			steps = append(steps, bridge.Op("rigidbody.object_add", map[string]any{"type": kind}).Ctx(sel))
			vals := map[string]any{}
			if in.Mass > 0 {
				vals["mass"] = in.Mass
			}
			for k, v := range in.Settings {
				vals[k] = v
			}
			steps = append(steps, bridge.Set(obj+".rigid_body", vals))
		default:
			return nil, fmt.Errorf("type %q: want CLOTH, COLLISION, SOFT_BODY, RIGID_ACTIVE or RIGID_PASSIVE", in.Type)
		}
		if _, err := s.batch(ctx, req, "add "+strings.ToLower(typ), steps...); err != nil {
			return nil, err
		}
		out := map[string]any{"object": in.Object, "physics": typ}
		if typ == "CLOTH" {
			steps := []bridge.Step{bridge.Get(obj + ".data").Props(map[string]string{"vertices": "=len(_o.vertices)"})}
			if in.PinNear != "" {
				steps = append(steps,
					bridge.Get(obj+`.vertex_groups["pin"]`, "index"),
					bridge.Nested(obj+".data.vertices", "groups", []string{"group"}, "group"))
			}
			res, err := s.batch(ctx, req, "", steps...)
			if err != nil {
				return nil, err
			}
			got, err := decode[map[string]any](res[0])
			if err != nil {
				return nil, err
			}
			if in.PinNear != "" {
				pin, err := decode[struct {
					Index int `json:"index"`
				}](res[1])
				if err != nil {
					return nil, err
				}
				nr, err := bridge.DecodeNested(res[2])
				if err != nil {
					return nil, err
				}
				in := map[int32]bool{}
				groups := nr.Ints["group"]
				for i, p := range nr.Parent {
					if i < len(groups) && int(groups[i]) == pin.Index {
						in[p] = true
					}
				}
				pinned = len(in)
			}
			out["vertices"], out["pinned"] = got["vertices"], pinned
			if pinGroupName != "" {
				out["pin_group"] = pinGroupName
			}
			out["preset"] = strings.ToUpper(or(in.Preset, "COTTON"))
		}
		return out, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_simulate",
		Description: "Run the physics (cloth, soft and rigid bodies) frame by frame up to frame_end, with progress, and bake it: every frame then replays as simulated, in any order (blender_render_animation), after later edits and in the saved .blend. Call it again after changing the physics or the animation. Optionally freeze objects in their final state so the result stays put. Watch it happen live in the GUI.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in simulateIn) (any, error) {
		res, err := s.batch(ctx, req, "", bridge.Get(scenePath, "frame_start", "frame_end"))
		if err != nil {
			return nil, err
		}
		scene, err := decode[struct {
			Start int `json:"frame_start"`
			End   int `json:"frame_end"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		start := in.FrameStart
		if start == 0 {
			start = scene.Start
		}
		if in.FrameEnd == 0 {
			in.FrameEnd = scene.End
		}
		if in.FrameEnd <= start {
			return nil, fmt.Errorf("frame_end %d must be after frame_start %d", in.FrameEnd, start)
		}
		// Cloth caches end at the scene's end frame by default; a sim run
		// past it silently stops moving.
		caches, err := s.pointCaches(ctx, req)
		if err != nil {
			return nil, err
		}
		if len(caches) == 0 {
			return nil, fmt.Errorf("nothing to simulate: add cloth, a soft body or a rigid body with blender_add_physics")
		}
		// A baked cache is read-only (its range too) and would only be
		// replayed, so free the last bake first.
		var cacheSteps []bridge.Step
		for _, c := range caches {
			cacheSteps = append(cacheSteps,
				bridge.Op("ptcache.free_bake", nil).Ctx(map[string]any{"point_cache": bridge.Ref(c)}),
				bridge.Set(c, map[string]any{"frame_start": start, "frame_end": in.FrameEnd}))
		}
		if _, err := s.batch(ctx, req, "", cacheSteps...); err != nil {
			return nil, err
		}
		// Chunks of frames, one batch each: Blender redraws between
		// batches, so the GUI shows the simulation running, and each chunk
		// is a progress notification.
		const chunk = 4
		total := in.FrameEnd - start + 1
		for f := start; f <= in.FrameEnd; f += chunk {
			var steps []bridge.Step
			for g := f; g < f+chunk && g <= in.FrameEnd; g++ {
				steps = append(steps, bridge.Call(scenePath+".frame_set", g))
			}
			if _, err := s.batch(ctx, req, "", steps...); err != nil {
				return nil, err
			}
			done := min(f+chunk-1, in.FrameEnd) - start + 1
			s.progress(ctx, req, float64(done), float64(total), fmt.Sprintf("frame %d of %d", min(f+chunk-1, in.FrameEnd), in.FrameEnd))
		}
		// Bake what was just stepped. An unbaked cache lives in memory and
		// any later edit (a material, the rig's display) marks it outdated:
		// frames are then recomputed only in order from the start, so
		// blender_render_animation's frame_set to frame 12 shows the wrong
		// cloth, and the .blend saves the outdated cache. A baked one
		// replays any frame in any order and is saved with the file.
		var bake []bridge.Step
		for _, c := range caches {
			bake = append(bake, bridge.Op("ptcache.bake_from_cache", nil).Ctx(map[string]any{"point_cache": bridge.Ref(c)}))
		}
		if _, err := s.batch(ctx, req, "bake", bake...); err != nil {
			return nil, err
		}
		frozen := []string{}
		for _, name := range in.Freeze {
			if err := s.freeze(ctx, req, name); err != nil {
				return nil, fmt.Errorf("freezing %s: %w", name, err)
			}
			frozen = append(frozen, name)
		}
		if len(frozen) > 0 && (in.Rewind == nil || *in.Rewind) {
			if _, err := s.batch(ctx, req, "simulate", bridge.Call(scenePath+".frame_set", start)); err != nil {
				return nil, err
			}
		}
		out := map[string]any{"simulated": []int{start, in.FrameEnd}, "frozen": frozen, "baked": len(caches)}
		if start > scene.Start || in.FrameEnd < scene.End {
			out["note"] = fmt.Sprintf("the scene runs %d-%d; frames outside %d-%d show the cloth's rest or last state", scene.Start, scene.End, start, in.FrameEnd)
		}
		return out, nil
	})
}

// pinGroup works out clothPin's weight for each of object's vertices and
// returns the vertex group to pin with, the steps that create it (step
// numbers from base on), and how many vertices it pins at all. A bare
// group is used as it is.
func (s *Server) pinGroup(ctx context.Context, req *mcp.CallToolRequest, object string, p clothPin, base int) (string, []bridge.Step, int, error) {
	if p.Group == "" && len(p.Bones) == 0 && p.AboveZ == nil && p.BelowZ == nil {
		return "", nil, 0, fmt.Errorf("pin: give group, bones, above_z or below_z")
	}
	if p.Falloff < 0 {
		return "", nil, 0, fmt.Errorf("pin.falloff is %g: want metres >= 0", p.Falloff)
	}
	obj := bridge.Obj(object)
	res, err := s.batch(ctx, req, "",
		bridge.Get(obj, "matrix_world").Depth(3),
		bridge.Array(obj+".data.vertices", "co", 3, "float"),
		bridge.List(obj+".vertex_groups", "name", "index"),
		bridge.Nested(obj+".data.vertices", "groups", []string{"group", "weight"}, "group"))
	if err != nil {
		return "", nil, 0, err
	}
	mw, err := decode[struct {
		M [][]float64 `json:"matrix_world"`
	}](res[0])
	if err != nil || len(mw.M) != 4 {
		return "", nil, 0, fmt.Errorf("reading %s's matrix: %v", object, err)
	}
	arr, err := decode[bridge.PackedArray](res[1])
	if err != nil {
		return "", nil, 0, err
	}
	co, err := arr.Floats()
	if err != nil {
		return "", nil, 0, err
	}
	groups, err := decode[[]struct {
		Name  string `json:"name"`
		Index int32  `json:"index"`
	}](res[2])
	if err != nil {
		return "", nil, 0, err
	}
	nr, err := bridge.DecodeNested(res[3])
	if err != nil {
		return "", nil, 0, err
	}
	index := map[string]int32{}
	var have []string
	for _, g := range groups {
		index[g.Name] = g.Index
		have = append(have, g.Name)
	}
	missing := func(n string) error {
		return fmt.Errorf("pin: %s has no vertex group %q (it has: %s)", object, n, strings.Join(have, ", "))
	}
	if p.Group != "" {
		if _, ok := index[p.Group]; !ok {
			return "", nil, 0, missing(p.Group)
		}
	}
	bones := map[int32]bool{}
	for _, b := range p.Bones {
		i, ok := index[b]
		if !ok {
			return "", nil, 0, missing(b)
		}
		bones[i] = true
	}
	n := len(co) / 3
	fromGroup, fromBones := make([]float64, n), make([]float64, n)
	gi := index[p.Group]
	for e, v := range nr.Parent {
		g, w := nr.Ints["group"][e], float64(nr.Floats["weight"][e])
		if p.Group != "" && g == gi {
			fromGroup[v] = w
		}
		if bones[g] {
			fromBones[v] += w
		}
	}
	if p.Group != "" && len(p.Bones) == 0 && p.AboveZ == nil && p.BelowZ == nil {
		pinned := 0
		for _, w := range fromGroup {
			if w > 0 {
				pinned++
			}
		}
		return p.Group, nil, pinned, nil
	}
	// 1 on the pinned side of z0, fading to 0 over falloff beyond it; side
	// is +1 for above_z, -1 for below_z.
	ramp := func(z, z0, side float64) float64 {
		d := (z - z0) * side
		if d >= 0 {
			return 1
		}
		if p.Falloff == 0 {
			return 0
		}
		return math.Max(0, 1+d/p.Falloff)
	}
	byWeight := map[int][]int{} // weight in thousandths -> vertices
	pinned := 0
	for v := range n {
		w := 1.0
		if p.Group != "" {
			w *= fromGroup[v]
		}
		if len(p.Bones) > 0 {
			w *= math.Min(1, fromBones[v])
		}
		z := mw.M[2][3]
		for c := range 3 {
			z += mw.M[2][c] * float64(co[3*v+c])
		}
		if p.AboveZ != nil {
			w *= ramp(z, *p.AboveZ, 1)
		}
		if p.BelowZ != nil {
			w *= ramp(z, *p.BelowZ, -1)
		}
		if k := int(math.Round(w * 1000)); k > 0 {
			byWeight[k] = append(byWeight[k], v)
			pinned++
		}
	}
	if pinned == 0 {
		return "", nil, 0, fmt.Errorf("pin: no vertex of %s gets any pin weight; check the bones and heights (see blender_get on its vertex_groups and bounds)", object)
	}
	// "pin" is this tool's own group: a previous call's is replaced,
	// unless it is the group the weights come from.
	name := "pin"
	var steps []bridge.Step
	if p.Group == "pin" {
		name = "pin.cloth"
	}
	if _, ok := index[name]; ok {
		steps = append(steps, bridge.Call(obj+".vertex_groups.remove", bridge.Ref(bridge.Item(obj+".vertex_groups", name))))
	}
	g := base + len(steps)
	steps = append(steps, bridge.Call(obj+".vertex_groups.new").KW(map[string]any{"name": name}))
	for _, k := range slices.Sorted(maps.Keys(byWeight)) {
		steps = append(steps, bridge.Call(fmt.Sprintf("$%d.add", g), byWeight[k], float64(k)/1000, "REPLACE"))
	}
	return name, steps, pinned, nil
}

// verticesInside returns the indices of object's vertices that lie, in
// world space, inside other's bounding box grown by margin.
func (s *Server) verticesInside(ctx context.Context, req *mcp.CallToolRequest, object, other string, margin float64) ([]int, error) {
	lo, hi, err := s.worldBounds(ctx, req, []string{other})
	if err != nil {
		return nil, err
	}
	obj := bridge.Obj(object)
	res, err := s.batch(ctx, req, "",
		bridge.Get(obj, "matrix_world").Depth(3),
		bridge.Array(obj+".data.vertices", "co", 3, "float"))
	if err != nil {
		return nil, err
	}
	mw, err := decode[struct {
		M [][]float64 `json:"matrix_world"`
	}](res[0])
	if err != nil || len(mw.M) != 4 {
		return nil, fmt.Errorf("reading %s's matrix: %v", object, err)
	}
	arr, err := decode[bridge.PackedArray](res[1])
	if err != nil {
		return nil, err
	}
	co, err := arr.Floats()
	if err != nil {
		return nil, err
	}
	idx := []int{}
	for i := 0; i+2 < len(co); i += 3 {
		local := [4]float64{float64(co[i]), float64(co[i+1]), float64(co[i+2]), 1}
		inside := true
		for r := 0; r < 3 && inside; r++ {
			w := 0.0
			for c := range 4 {
				w += mw.M[r][c] * local[c]
			}
			inside = w >= lo[r]-margin && w <= hi[r]+margin
		}
		if inside {
			idx = append(idx, i/3)
		}
	}
	return idx, nil
}

// pointCaches is the path of every physics cache a simulation should
// step: each cloth and soft-body modifier's, and the rigid-body world's
// if any active body is left in it (frozen active bodies leave only
// passive ones, which have nothing to move).
func (s *Server) pointCaches(ctx context.Context, req *mcp.CallToolRequest) ([]string, error) {
	res, err := s.batch(ctx, req, "",
		bridge.List(scenePath+".objects", "name"),
		bridge.Get(scenePath, "rigidbody_world.collection.name"))
	if err != nil {
		return nil, err
	}
	objs, err := names(res[0])
	if err != nil {
		return nil, err
	}
	rbw, _ := decode[map[string]*string](res[1])
	var steps []bridge.Step
	for _, o := range objs {
		steps = append(steps, bridge.List(bridge.Obj(o)+".modifiers", "name", "type"))
	}
	hasWorld := rbw["rigidbody_world.collection.name"] != nil
	if hasWorld {
		steps = append(steps, bridge.List(scenePath+".rigidbody_world.collection.objects").Props(map[string]string{"type": "rigid_body.type"}))
	}
	var caches []string
	if len(steps) == 0 {
		return caches, nil
	}
	if res, err = s.batch(ctx, req, "", steps...); err != nil {
		return nil, err
	}
	for i, o := range objs {
		mods, err := decode[[]struct {
			Name string `json:"name"`
			Type string `json:"type"`
		}](res[i])
		if err != nil {
			return nil, err
		}
		for _, m := range mods {
			if m.Type == "CLOTH" || m.Type == "SOFT_BODY" {
				caches = append(caches, modPath(o, m.Name)+".point_cache")
			}
		}
	}
	if hasWorld {
		bodies, err := decode[[]struct {
			Type *string `json:"type"`
		}](res[len(objs)])
		if err != nil {
			return nil, err
		}
		for _, b := range bodies {
			if b.Type != nil && *b.Type == "ACTIVE" {
				caches = append(caches, scenePath+".rigidbody_world.point_cache")
				break
			}
		}
	}
	return caches, nil
}

// freeze bakes an object's simulated state into it and removes its physics.
func (s *Server) freeze(ctx context.Context, req *mcp.CallToolRequest, name string) error {
	obj := bridge.Obj(name)
	res, err := s.batch(ctx, req, "",
		bridge.List(obj+".modifiers", "name", "type"),
		bridge.Get(obj, "rigid_body"))
	if err != nil {
		return err
	}
	mods, err := decode[[]struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}](res[0])
	if err != nil {
		return err
	}
	rb, _ := decode[map[string]json.RawMessage](res[1])
	var got struct {
		Mods  []string
		Rigid bool
	}
	for _, m := range mods {
		if m.Type == "CLOTH" || m.Type == "SOFT_BODY" {
			got.Mods = append(got.Mods, m.Name)
		}
	}
	got.Rigid = string(rb["rigid_body"]) != "null" && len(rb["rigid_body"]) > 0
	sel := selection(name, nil)
	var steps []bridge.Step
	for _, m := range got.Mods {
		steps = append(steps, bridge.Op("object.modifier_apply", map[string]any{"modifier": m}).Ctx(sel))
	}
	if got.Rigid {
		steps = append(steps,
			bridge.Op("object.visual_transform_apply", nil).Ctx(sel),
			bridge.Op("rigidbody.object_remove", nil).Ctx(sel))
	}
	if len(steps) == 0 {
		return fmt.Errorf("no cloth, soft body or rigid body to freeze")
	}
	_, err = s.batch(ctx, req, "freeze "+name, steps...)
	return err
}

// progress sends an MCP progress notification if the client asked for them.
func (s *Server) progress(ctx context.Context, req *mcp.CallToolRequest, n, total float64, msg string) {
	if sink := jobSink(ctx); sink != nil {
		frac := -1.0
		if total > 0 {
			frac = n / total
		}
		sink(frac, msg)
		return
	}
	if req == nil || req.Params == nil || req.Session == nil {
		return
	}
	token := req.Params.GetProgressToken()
	if token == nil {
		return
	}
	_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Progress: n, Total: total, Message: msg})
}

type separateIn struct {
	Object    string   `json:"object"`
	By        string   `json:"by,omitempty" jsonschema:"MATERIAL (default: one object per material) or LOOSE (one per unconnected part); ignored when materials is given"`
	Materials []string `json:"materials,omitempty" jsonschema:"pull only the faces with these materials off, into one new object"`
	Name      string   `json:"name,omitempty" jsonschema:"name for the new object when pulling materials off (default: the first material's name)"`
}

type partInfo struct {
	Name      string    `json:"name"`
	Materials []string  `json:"materials"`
	Faces     int       `json:"faces"`
	Center    []float64 `json:"center"`
	Original  bool      `json:"original"`
}

// materialsUsed is the set of material names a mesh's faces use, read as
// arrays and counted here, in Go.
func (s *Server) materialsUsed(ctx context.Context, req *mcp.CallToolRequest, object string) ([]string, int, error) {
	obj := bridge.Obj(object)
	res, err := s.batch(ctx, req, "",
		bridge.List(obj+".material_slots", "name"),
		bridge.Array(obj+".data.polygons", "material_index", 1, "int"))
	if err != nil {
		return nil, 0, err
	}
	slots, err := decode[[]struct {
		Name string `json:"name"`
	}](res[0])
	if err != nil {
		return nil, 0, err
	}
	arr, err := decode[bridge.PackedArray](res[1])
	if err != nil {
		return nil, 0, err
	}
	idx, err := arr.Ints()
	if err != nil {
		return nil, 0, err
	}
	seen := map[string]bool{}
	for _, i := range idx {
		if int(i) < len(slots) && slots[i].Name != "" {
			seen[slots[i].Name] = true
		}
	}
	return sortedKeys(seen), len(idx), nil
}

func (s *Server) objectNames(ctx context.Context, req *mcp.CallToolRequest) (map[string]bool, error) {
	res, err := s.batch(ctx, req, "", bridge.List("bpy.data.objects", "name"))
	if err != nil {
		return nil, err
	}
	objs, err := decode[[]struct {
		Name string `json:"name"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, o := range objs {
		out[o.Name] = true
	}
	return out, nil
}

func (s *Server) separate(ctx context.Context, req *mcp.CallToolRequest, in separateIn) (any, error) {
	obj := bridge.Obj(in.Object)
	sel := selection(in.Object, nil)
	before, err := s.objectNames(ctx, req)
	if err != nil {
		return nil, err
	}
	var steps []bridge.Step
	if len(in.Materials) > 0 {
		res, err := s.batch(ctx, req, "", bridge.List(obj+".material_slots", "name"))
		if err != nil {
			return nil, err
		}
		slots, err := decode[[]struct {
			Name string `json:"name"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		steps = append(steps, bridge.Op("mesh.select_all", map[string]any{"action": "DESELECT"}).Ctx(sel).Mode("EDIT"))
		for _, m := range in.Materials {
			slot := -1
			for i, sl := range slots {
				if sl.Name == m {
					slot = i
				}
			}
			if slot < 0 {
				names := make([]string, len(slots))
				for i, sl := range slots {
					names[i] = sl.Name
				}
				return nil, fmt.Errorf("%q has no material %q; it has %s", in.Object, m, strings.Join(names, ", "))
			}
			steps = append(steps,
				bridge.Set(obj, map[string]any{"active_material_index": slot}),
				bridge.Op("object.material_slot_select", nil).Ctx(sel).Mode("EDIT"))
		}
		steps = append(steps, bridge.Op("mesh.separate", map[string]any{"type": "SELECTED"}).Ctx(sel).Mode("EDIT"))
	} else {
		by := strings.ToUpper(or(in.By, "MATERIAL"))
		if by != "MATERIAL" && by != "LOOSE" {
			return nil, fmt.Errorf("by %q: want MATERIAL or LOOSE", in.By)
		}
		steps = append(steps,
			bridge.Op("mesh.select_all", map[string]any{"action": "SELECT"}).Ctx(sel).Mode("EDIT"),
			bridge.Op("mesh.separate", map[string]any{"type": by}).Ctx(sel).Mode("EDIT"))
	}
	if _, err := s.batch(ctx, req, "separate "+in.Object, steps...); err != nil {
		return nil, err
	}
	after, err := s.objectNames(ctx, req)
	if err != nil {
		return nil, err
	}
	var added []string
	for n := range after {
		if !before[n] {
			added = append(added, n)
		}
	}
	slices.Sort(added)

	// Name new parts for what they are, not "Camera_01.003". The original
	// object keeps its name: its children and constraints point at it.
	var renames []bridge.Step
	for i, n := range added {
		mats, _, err := s.materialsUsed(ctx, req, n)
		if err != nil {
			return nil, err
		}
		want := ""
		switch {
		case len(in.Materials) > 0 && in.Name != "":
			want = in.Name
		case len(mats) > 0:
			want = mats[0]
		}
		if want != "" && want != n {
			// Hold the object by reference, then rename through it: a path by
			// name stops resolving the moment the name changes.
			k := len(renames)
			renames = append(renames,
				bridge.Get(bridge.Obj(n)),
				bridge.Set(fmt.Sprintf("$%d", k), map[string]any{"name": want}),
				bridge.Get(fmt.Sprintf("$%d", k), "name"))
			added[i] = "" // filled from the rename's result below
		}
	}
	if len(renames) > 0 {
		res, err := s.batch(ctx, req, "separate "+in.Object, renames...)
		if err != nil {
			return nil, err
		}
		j := 0
		for i := range added {
			if added[i] == "" {
				// Blender may have added a .001 suffix; use what it chose.
				if added[i], err = nameOf(res[3*j+2]); err != nil {
					return nil, err
				}
				j++
			}
		}
	}
	parts := []partInfo{}
	for _, n := range append([]string{in.Object}, added...) {
		mats, faces, err := s.materialsUsed(ctx, req, n)
		if err != nil {
			return nil, err
		}
		lo, hi, err := s.worldBounds(ctx, req, []string{n})
		if err != nil {
			return nil, err
		}
		c := lo.add(hi).scale(0.5)
		parts = append(parts, partInfo{Name: n, Materials: mats, Faces: faces, Center: c[:], Original: n == in.Object})
	}
	return map[string]any{"parts": parts, "note": "the original object keeps its name, parent, children and constraints"}, nil
}

func (s *Server) registerShapes() {
	add(s, &mcp.Tool{
		Name:        "blender_separate",
		Description: "Split a mesh object: pull just some materials off into a new object (e.g. the lens off a camera body), or split it into one object per material or per loose part. The original object keeps its name, children and constraints; the result marks which part that is.",
	}, s.separate)

	add(s, &mcp.Tool{
		Name:        "blender_create_text",
		Description: "Add 3D text: signage, titles, logos. Extrude and bevel give it depth; an emission material makes it a neon sign.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in textIn) (any, error) {
		kw := map[string]any{}
		if in.Location != nil {
			kw["location"] = in.Location
		}
		if in.Rotation != nil {
			kw["rotation"] = deg(in.Rotation)
		}
		data := map[string]any{
			"body":    in.Text,
			"align_x": strings.ToUpper(or(in.Align, "CENTER")),
			"align_y": "CENTER",
		}
		if in.Size > 0 {
			data["size"] = in.Size
		}
		if in.Extrude > 0 {
			data["extrude"] = in.Extrude
		}
		if in.Bevel > 0 {
			data["bevel_depth"] = in.Bevel
			data["bevel_resolution"] = 3
		}
		if in.Font != "" {
			data["font"] = bridge.Ref("bpy.data.fonts.load(" + bridge.Py(absPath(in.Font)) + ", check_existing=True)")
		}
		steps := []bridge.Step{
			bridge.Op("object.text_add", kw),
			bridge.Set(activePath+".data", data),
			bridge.Set(activePath, map[string]any{"name": or(in.Name, "Text")}),
			bridge.Get(activePath, "name"),
		}
		res, err := s.batch(ctx, req, "create text", steps...)
		if err != nil {
			return nil, err
		}
		name, err := nameOf(res[3])
		if err != nil {
			return nil, err
		}
		if in.ToMesh {
			if _, err := s.batch(ctx, req, "text to mesh", bridge.Op("object.convert", map[string]any{"target": "MESH"}).Ctx(selection(name, nil))); err != nil {
				return nil, err
			}
		}
		return s.objectInfo(ctx, req, name)
	})
}

func (s *Server) registerCameraExtras() {
	add(s, &mcp.Tool{
		Name:        "blender_set_camera",
		Description: "Camera lens and focus: focal length, depth of field (f-stop, focus on an object or at a distance), orthographic or perspective, clipping.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in setCameraIn) (any, error) {
		cam := scenePath + ".camera"
		if in.Camera != "" {
			cam = bridge.Obj(in.Camera)
		}
		vals := map[string]any{}
		if in.Lens > 0 {
			vals["lens"] = in.Lens
		}
		if in.Ortho > 0 {
			vals["type"] = "ORTHO"
			vals["ortho_scale"] = in.Ortho
		} else if in.Perspective {
			vals["type"] = "PERSP"
		}
		if len(in.Clip) == 2 {
			vals["clip_start"], vals["clip_end"] = in.Clip[0], in.Clip[1]
		}
		dof := in.DOF
		if dof == nil && (in.FStop > 0 || in.FocusObject != "" || in.FocusDistance > 0) {
			dof = ptr(true)
		}
		if dof != nil {
			vals["dof.use_dof"] = *dof
		}
		if in.FStop > 0 {
			vals["dof.aperture_fstop"] = in.FStop
		}
		if in.FocusObject != "" {
			vals["dof.focus_object"] = bridge.Ref(bridge.Obj(in.FocusObject))
		} else if in.FocusDistance > 0 {
			vals["dof.focus_object"] = nil
			vals["dof.focus_distance"] = in.FocusDistance
		}
		res, err := s.batch(ctx, req, "camera settings",
			bridge.Set(cam+".data", vals),
			bridge.Get(cam).Props(map[string]string{
				"camera":         "name",
				"lens":           "data.lens",
				"type":           "data.type",
				"dof":            "data.dof.use_dof",
				"f_stop":         "data.dof.aperture_fstop",
				"focus_object":   "data.dof.focus_object.name",
				"focus_distance": "data.dof.focus_distance",
			}))
		if err != nil {
			if strings.Contains(err.Error(), "NoneType") {
				err = fmt.Errorf("the scene has no camera: create one with blender_create_camera (%w)", err)
			}
			return nil, err
		}
		return json.RawMessage(res[1]), nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_add_constraint",
		Description: "Add a constraint: make a camera or light always face a target (TRACK_TO), follow a curve, copy another object's transform, stay above a floor, and so on. Give bone to constrain a pose bone (eye aim, IK) and subtarget to aim at a bone.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in constraintIn) (any, error) {
		typ := strings.ToUpper(in.Type)
		vals := map[string]any{}
		if in.Name != "" {
			vals["name"] = in.Name
		}
		if in.Target != "" {
			vals["target"] = bridge.Ref(bridge.Obj(in.Target))
		}
		if in.Subtarget != "" {
			if in.Target == "" {
				return nil, fmt.Errorf("subtarget needs target: the armature that has bone %q", in.Subtarget)
			}
			vals["subtarget"] = in.Subtarget
		}
		if typ == "TRACK_TO" && in.Bone == "" {
			// Cameras and lights look down -Z with +Y up; Blender's
			// default (track Y, up Z) points them sideways. Bones aim
			// down their own Y, which is the default.
			vals["track_axis"], vals["up_axis"] = "TRACK_NEGATIVE_Z", "UP_Y"
		}
		for k, v := range in.Settings {
			vals[k] = resolveRefs(v)
		}
		steps := []bridge.Step{}
		if in.Bone != "" {
			// Look the bone up first: a wrong name fails as a KeyError
			// naming it, not as a constraint on nothing.
			steps = append(steps, bridge.Get(constraintOwner(in.Object, in.Bone), "name"))
		}
		if in.Subtarget != "" {
			steps = append(steps, bridge.Get(bridge.Item(bridge.Obj(in.Target)+".data.bones", in.Subtarget), "name"))
		}
		n := len(steps)
		ref := fmt.Sprintf("$%d", n)
		steps = append(steps,
			bridge.Call(constraintOwner(in.Object, in.Bone)+".constraints.new", typ),
			bridge.Set(ref, vals),
			bridge.Get(ref, "name", "type"))
		res, err := s.batch(ctx, req, "add constraint", steps...)
		if err != nil {
			return nil, err
		}
		got, err := decode[map[string]any](res[n+2])
		if err != nil {
			return nil, err
		}
		got["object"], got["target"] = in.Object, in.Target
		if in.Bone != "" {
			got["bone"] = in.Bone
		}
		if in.Subtarget != "" {
			got["subtarget"] = in.Subtarget
		}
		return got, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_remove_constraint",
		Description: "Remove a constraint from an object, or from one of its pose bones.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in removeConstraintIn) (any, error) {
		path := constraintOwner(in.Object, in.Bone) + ".constraints"
		_, err := s.batch(ctx, req, "remove constraint", bridge.Call(path+".remove", bridge.Ref(bridge.Item(path, in.Constraint))))
		out := map[string]any{"removed": in.Constraint, "object": in.Object}
		if in.Bone != "" {
			out["bone"] = in.Bone
		}
		return out, err
	})
}

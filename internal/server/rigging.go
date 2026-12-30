package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type mechPart struct {
	Object string    `json:"object"`
	Bone   string    `json:"bone,omitempty" jsonschema:"default the object's name"`
	Pivot  any       `json:"pivot,omitempty" jsonschema:"ORIGIN (default), CENTER, BASE, TOP, BACK, FRONT, LEFT, RIGHT (that face's middle) or [x, y, z]"`
	Axis   string    `json:"axis,omitempty" jsonschema:"world axis it turns about: X, Y, Z (default), -X, -Y, -Z"`
	Parent string    `json:"parent,omitempty" jsonschema:"bone it moves with (default root), e.g. a wheel's is the chassis"`
	Length float64   `json:"length,omitempty" jsonschema:"bone length, display only"`
	Dir    []float64 `json:"direction,omitempty" jsonschema:"[x, y, z] for a tilted axis"`
}

type rigMechIn struct {
	Name  string     `json:"name,omitempty" jsonschema:"armature name (default Rig)"`
	Parts []mechPart `json:"parts"`
}

type poseBoneIn struct {
	Armature string    `json:"armature"`
	Bone     string    `json:"bone"`
	Spin     *float64  `json:"spin,omitempty" jsonschema:"degrees about the bone's own axis: for a mechanical rig, the part's turning axis (open the door, turn the wheel)"`
	Rotation []float64 `json:"rotation,omitempty" jsonschema:"[x, y, z] degrees in the bone's local space (Y runs along the bone)"`
	Location []float64 `json:"location,omitempty" jsonschema:"[x, y, z] offset in the bone's local space"`
	Scale    []float64 `json:"scale,omitempty"`
	Reset    bool      `json:"reset,omitempty" jsonschema:"back to the rest pose first"`
	Frame    *int      `json:"frame,omitempty" jsonschema:"also keyframe the pose at this frame"`
}

var axisDirs = map[string]vec3{
	"X": {1, 0, 0}, "-X": {-1, 0, 0},
	"Y": {0, 1, 0}, "-Y": {0, -1, 0},
	"Z": {0, 0, 1}, "-Z": {0, 0, -1},
}

func (s *Server) registerRigging() {
	add(s, &mcp.Tool{
		Name:        "blender_rig_mechanical",
		Description: "Rig hard-surface parts to move: one bone per part at its pivot, along the axis it turns about, each part parented rigidly to its bone (no weights). For doors, lids, wheels, turrets, robot arms, lens rings. Pose it with blender_pose_bone; glTF export keeps each part attached to its bone.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in rigMechIn) (any, error) {
		return s.rigMechanical(ctx, req, in)
	})

	add(s, &mcp.Tool{
		Name:        "blender_pose_bone",
		Description: "Pose one bone of an armature (rotate, spin about its own axis, move, scale), optionally keyframing it. Works for mechanical rigs and skinned characters alike.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in poseBoneIn) (any, error) {
		pb := bridge.Item(bridge.Obj(in.Armature)+".pose.bones", in.Bone)
		vals := map[string]any{}
		steps := []bridge.Step{bridge.Set(pb, map[string]any{"rotation_mode": "XYZ"})}
		if in.Reset {
			vals["location"], vals["rotation_euler"], vals["scale"] = []float64{0, 0, 0}, []float64{0, 0, 0}, []float64{1, 1, 1}
		}
		rot := []float64{0, 0, 0}
		haveRot := false
		if in.Rotation != nil {
			if len(in.Rotation) != 3 {
				return nil, fmt.Errorf("rotation: want [x, y, z]")
			}
			copy(rot, in.Rotation)
			haveRot = true
		}
		if in.Spin != nil {
			rot[1] += *in.Spin
			haveRot = true
		}
		if haveRot {
			vals["rotation_euler"] = deg(rot)
		}
		if in.Location != nil {
			vals["location"] = in.Location
		}
		if in.Scale != nil {
			vals["scale"] = in.Scale
		}
		steps = append(steps, bridge.Set(pb, vals))
		if in.Frame != nil {
			for _, p := range []string{"rotation_euler", "location", "scale"} {
				steps = append(steps, bridge.Call(pb+".keyframe_insert").KW(map[string]any{"data_path": p, "frame": *in.Frame}))
			}
		}
		steps = append(steps, bridge.Get(pb, "name", "rotation_euler", "location", "scale"))
		res, err := s.batch(ctx, req, "pose "+in.Bone, steps...)
		if err != nil {
			return nil, err
		}
		got, err := decode[map[string]any](res[len(res)-1])
		if err != nil {
			return nil, err
		}
		var r struct {
			R []float64 `json:"rotation_euler"`
		}
		_ = json.Unmarshal(res[len(res)-1], &r)
		return map[string]any{"bone": got["name"], "rotation_degrees": degrees(r.R), "location": got["location"], "scale": got["scale"]}, nil
	})
}

func (s *Server) rigMechanical(ctx context.Context, req *mcp.CallToolRequest, in rigMechIn) (any, error) {
	if len(in.Parts) == 0 {
		return nil, fmt.Errorf("parts is required")
	}
	name := or(in.Name, "Rig")
	type planned struct {
		part       mechPart
		bone       string
		head, tail vec3
	}
	plan := make([]planned, len(in.Parts))
	bones := map[string]bool{}
	for i, p := range in.Parts {
		lo, hi, err := s.worldBounds(ctx, req, []string{p.Object})
		if err != nil {
			return nil, fmt.Errorf("part %s: %w", p.Object, err)
		}
		head, err := s.pivot(ctx, req, p, lo, hi)
		if err != nil {
			return nil, err
		}
		dir, err := partAxis(p)
		if err != nil {
			return nil, err
		}
		length := p.Length
		if length <= 0 {
			ext := hi.sub(lo)
			length = math.Max(math.Max(ext[0], math.Max(ext[1], ext[2]))/2, 0.05)
		}
		bone := or(p.Bone, p.Object)
		if bones[bone] || bone == "root" {
			return nil, fmt.Errorf("bone name %q used twice", bone)
		}
		bones[bone] = true
		plan[i] = planned{p, bone, head, head.add(dir.scale(length))}
	}
	for _, pl := range plan {
		if pl.part.Parent != "" && !bones[pl.part.Parent] {
			return nil, fmt.Errorf("part %s: parent %q is not one of the parts' bones", pl.part.Object, pl.part.Parent)
		}
	}

	// The armature sits at the world origin with no rotation, so bone
	// coordinates are world coordinates.
	res, err := s.batch(ctx, req, "rig "+name,
		bridge.Call("bpy.data.armatures.new", name),
		bridge.Call("bpy.data.objects.new", name, bridge.Ref("$0")),
		bridge.Call("bpy.context.scene.collection.objects.link", bridge.Ref("$1")),
		bridge.Set("$0", map[string]any{"display_type": "STICK"}),
		bridge.Set("$1", map[string]any{"show_in_front": true}),
		bridge.Get("$1", "name"),
	)
	if err != nil {
		return nil, err
	}
	arm, err := nameOf(res[5])
	if err != nil {
		return nil, err
	}
	all := []bone{{Name: "root", Head: []float64{0, 0, 0}, Tail: []float64{0, 0.3, 0}}}
	for _, pl := range plan {
		parent := or(pl.part.Parent, "root")
		all = append(all, bone{Name: pl.bone, Head: pl.head[:], Tail: pl.tail[:], Parent: parent})
	}
	// bpy.data.armatures.new starts with no bones, so nothing to replace.
	if _, err := s.batch(ctx, req, "rig "+name, boneSteps(arm, all, false)...); err != nil {
		return nil, err
	}
	// Bone parenting puts the child relative to the bone's tail; setting
	// matrix_world afterwards keeps each part exactly where it was.
	var steps []bridge.Step
	for _, pl := range plan {
		o := bridge.Obj(pl.part.Object)
		n := len(steps)
		steps = append(steps,
			bridge.Call(o+".matrix_world.copy"),
			bridge.Set(o, map[string]any{"parent": bridge.Ref(bridge.Obj(arm))}),
			bridge.Set(o, map[string]any{"parent_type": "BONE", "parent_bone": pl.bone}),
			bridge.Set(o, map[string]any{"matrix_world": bridge.Ref(fmt.Sprintf("$%d", n))}),
		)
	}
	if _, err := s.batch(ctx, req, "rig "+name, steps...); err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, pl := range plan {
		out = append(out, map[string]any{"part": pl.part.Object, "bone": pl.bone, "pivot": pl.head[:], "parent": or(pl.part.Parent, "root")})
	}
	return map[string]any{"armature": arm, "bones": out, "pose_with": "blender_pose_bone spin (degrees about each part's axis)"}, nil
}

type autoSkinIn struct {
	Mesh          string `json:"mesh"`
	Armature      string `json:"armature"`
	Method        string `json:"method,omitempty" jsonschema:"AUTOMATIC (default: heat weights from bone distance and the mesh's shape), ENVELOPE (from each bone's envelope) or EMPTY (named groups, no weights, for painting)"`
	MaxInfluences int    `json:"max_influences,omitempty" jsonschema:"bone weights kept per vertex (default 4, what game engines expect)"`
	NoRetry       bool   `json:"no_retry,omitempty" jsonschema:"do not weld the mesh and retry when heat weighting leaves vertices unweighted"`
}

// skinReport reads a skinned mesh's weights and counts them here: how many
// vertices have no weight, and the most bones any vertex follows.
func (s *Server) skinReport(ctx context.Context, req *mcp.CallToolRequest, object string) (map[string]any, error) {
	obj := bridge.Obj(object)
	res, err := s.batch(ctx, req, "",
		bridge.List(obj+".vertex_groups", "name"),
		bridge.Nested(obj+".data.vertices", "groups", []string{"weight"}),
		bridge.List(obj+".modifiers", "name", "type"))
	if err != nil {
		return nil, err
	}
	groups, err := names(res[0])
	if err != nil {
		return nil, err
	}
	nr, err := bridge.DecodeNested(res[1])
	if err != nil {
		return nil, err
	}
	mods, err := decode[[]struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}](res[2])
	if err != nil {
		return nil, err
	}
	weighted := make([]bool, nr.Count)
	weights := nr.Floats["weight"]
	for i, p := range nr.Parent {
		if i < len(weights) && weights[i] > 1e-6 && int(p) < nr.Count {
			weighted[p] = true
		}
	}
	unweighted := 0
	for _, ok := range weighted {
		if !ok {
			unweighted++
		}
	}
	var armature any
	for _, m := range mods {
		if m.Type != "ARMATURE" {
			continue
		}
		r, err := s.batch(ctx, req, "", bridge.Get(bridge.Item(obj+".modifiers", m.Name), "object.name"))
		if err != nil {
			return nil, err
		}
		if got, _ := decode[map[string]*string](r[0]); got["object.name"] != nil {
			armature = *got["object.name"]
			break
		}
	}
	return jsonShaped(map[string]any{
		"vertices":       nr.Count,
		"unweighted":     unweighted,
		"groups":         groups,
		"max_influences": maxInfluences(nr, 1e-6),
		"armature":       armature,
	})
}

// removeArmatureMods unbinds a mesh: its armature modifiers and its
// vertex groups.
func (s *Server) removeArmatureMods(ctx context.Context, req *mcp.CallToolRequest, object string) ([]bridge.Step, error) {
	obj := bridge.Obj(object)
	res, err := s.batch(ctx, req, "", bridge.List(obj+".modifiers", "name", "type"))
	if err != nil {
		return nil, err
	}
	mods, err := decode[[]struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	var steps []bridge.Step
	for _, m := range mods {
		if m.Type == "ARMATURE" {
			steps = append(steps, bridge.Call(obj+".modifiers.remove", bridge.Ref(bridge.Item(obj+".modifiers", m.Name))))
		}
	}
	return append(steps, bridge.Call(obj+".vertex_groups.clear")), nil
}

func (s *Server) registerSkinning() {
	add(s, &mcp.Tool{
		Name:        "blender_auto_skin",
		Description: "Bind a mesh to an armature with automatic weights, so posing the bones bends the mesh. Reports vertices left unweighted (heat weighting fails quietly on meshes split into loose pieces) and by default welds the mesh and retries once. Then caps the weights per vertex for the game engine and normalises them.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in autoSkinIn) (any, error) {
		method := strings.ToUpper(or(in.Method, "AUTOMATIC"))
		kind, ok := map[string]string{"AUTOMATIC": "ARMATURE_AUTO", "ENVELOPE": "ARMATURE_ENVELOPE", "EMPTY": "ARMATURE_NAME"}[method]
		if !ok {
			return nil, fmt.Errorf("method %q: want AUTOMATIC, ENVELOPE or EMPTY", in.Method)
		}
		maxInf := in.MaxInfluences
		if maxInf == 0 {
			maxInf = 4
		}
		mesh := bridge.Obj(in.Mesh)
		bind := func() (map[string]any, error) {
			if _, err := s.batch(ctx, req, "auto skin",
				bridge.Op("object.parent_set", map[string]any{"type": kind}).Ctx(selection(in.Armature, []string{in.Mesh, in.Armature}))); err != nil {
				return nil, err
			}
			return s.skinReport(ctx, req, in.Mesh)
		}
		report, err := bind()
		if err != nil {
			return nil, err
		}
		retried := false
		if n, _ := report["unweighted"].(float64); n > 0 && method == "AUTOMATIC" && !in.NoRetry {
			sel := selection(in.Mesh, nil)
			unbind, err := s.removeArmatureMods(ctx, req, in.Mesh)
			if err != nil {
				return nil, err
			}
			steps := append(unbind,
				bridge.Set(mesh, map[string]any{"parent": nil}),
				bridge.Op("mesh.select_all", map[string]any{"action": "SELECT"}).Ctx(sel).Mode("EDIT"),
				bridge.Op("mesh.remove_doubles", map[string]any{"threshold": 0.0001}).Ctx(sel).Mode("EDIT"))
			if _, err := s.batch(ctx, req, "auto skin", steps...); err != nil {
				return nil, err
			}
			if report, err = bind(); err != nil {
				return nil, err
			}
			retried = true
		}
		if method != "EMPTY" {
			sel := selection(in.Mesh, nil)
			if _, err := s.batch(ctx, req, "auto skin",
				bridge.Op("object.vertex_group_limit_total", map[string]any{"group_select_mode": "ALL", "limit": maxInf}).Ctx(sel),
				bridge.Op("object.vertex_group_normalize_all", map[string]any{"group_select_mode": "ALL", "lock_active": false}).Ctx(sel)); err != nil {
				return nil, err
			}
			if report, err = s.skinReport(ctx, req, in.Mesh); err != nil {
				return nil, err
			}
		}
		report["mesh"], report["method"], report["welded_and_retried"] = in.Mesh, method, retried
		if n, _ := report["unweighted"].(float64); n > 0 && method != "EMPTY" {
			report["warning"] = fmt.Sprintf("%d vertices have no weight and will not follow the bones. Run blender_mesh_check: loose parts, interior faces and non-manifold geometry defeat heat weighting", int(n))
		}
		return report, nil
	})
}

func partAxis(p mechPart) (vec3, error) {
	if len(p.Dir) > 0 {
		d, err := toVec3(p.Dir, "direction")
		if err != nil {
			return vec3{}, err
		}
		if d.len() < 1e-9 {
			return vec3{}, fmt.Errorf("direction is zero")
		}
		return d.unit(), nil
	}
	d, ok := axisDirs[strings.ToUpper(or(p.Axis, "Z"))]
	if !ok {
		return vec3{}, fmt.Errorf("axis %q: want X, Y, Z, -X, -Y or -Z", p.Axis)
	}
	return d, nil
}

func (s *Server) pivot(ctx context.Context, req *mcp.CallToolRequest, p mechPart, lo, hi vec3) (vec3, error) {
	c := lo.add(hi).scale(0.5)
	switch v := p.Pivot.(type) {
	case nil:
	case []any:
		f := make([]float64, len(v))
		for i, x := range v {
			n, ok := x.(float64)
			if !ok {
				return vec3{}, fmt.Errorf("pivot: want [x, y, z] numbers")
			}
			f[i] = n
		}
		return toVec3(f, "pivot")
	case string:
		switch strings.ToUpper(v) {
		case "ORIGIN":
		case "CENTER":
			return c, nil
		case "BASE":
			return vec3{c[0], c[1], lo[2]}, nil
		case "TOP":
			return vec3{c[0], c[1], hi[2]}, nil
		case "BACK":
			return vec3{c[0], hi[1], c[2]}, nil
		case "FRONT":
			return vec3{c[0], lo[1], c[2]}, nil
		case "LEFT":
			return vec3{lo[0], c[1], c[2]}, nil
		case "RIGHT":
			return vec3{hi[0], c[1], c[2]}, nil
		default:
			return vec3{}, fmt.Errorf("pivot %q: want ORIGIN, CENTER, BASE, TOP, BACK, FRONT, LEFT, RIGHT or [x, y, z]", v)
		}
	default:
		return vec3{}, fmt.Errorf("pivot: want a name or [x, y, z]")
	}
	res, err := s.batch(ctx, req, "", bridge.Get(bridge.Obj(p.Object)).Props(map[string]string{"at": "matrix_world.translation"}))
	if err != nil {
		return vec3{}, err
	}
	got, err := decode[struct {
		At []float64 `json:"at"`
	}](res[0])
	if err != nil {
		return vec3{}, err
	}
	return toVec3(got.At, "origin")
}

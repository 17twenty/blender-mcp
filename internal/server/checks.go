package server

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type meshCheckIn struct {
	Object string `json:"object"`
}

type meshRepairIn struct {
	Object        string   `json:"object"`
	MergeDistance float64  `json:"merge_distance,omitempty" jsonschema:"weld vertices closer than this, metres (default 0.0001)"`
	Steps         []string `json:"steps,omitempty" jsonschema:"which repairs, in order (default all but FILL_HOLES): MERGE (weld duplicate vertices), DELETE_LOOSE (stray vertices and edges), DISSOLVE_DEGENERATE (zero-area faces), INTERIOR (faces inside the volume), NORMALS (point all faces outward), FILL_HOLES"`
}

type gameReadyIn struct {
	Objects       []string `json:"objects,omitempty" jsonschema:"objects to check; default every mesh in the scene"`
	TriangleLimit int      `json:"triangle_limit,omitempty" jsonschema:"per-object budget (default 20000; mobile props often 1-5k)"`
	TextureLimit  int      `json:"texture_limit,omitempty" jsonschema:"largest texture side in px (default 2048)"`
	MaxInfluences int      `json:"max_influences,omitempty" jsonschema:"bone weights per vertex the engine keeps (default 4; Godot can use 8)"`
}

var meshCheckProps = map[string]string{
	"vertices":           "=len(_o.data.vertices)",
	"faces":              "=len(_o.data.polygons)",
	"triangles":          "=sum(len(p.vertices) - 2 for p in _o.data.polygons)",
	"ngons":              "=sum(1 for p in _o.data.polygons if len(p.vertices) > 4)",
	"degenerate_faces":   "=sum(1 for p in _o.data.polygons if p.area < 1e-10)",
	"duplicate_vertices": "=len(_o.data.vertices) - len({tuple(round(c, 5) for c in v.co) for v in _o.data.vertices})",
	// A heuristic, for closed shapes: faces whose normal points towards the
	// mesh centre. A bowl or a plane can show some legitimately.
	"inward_faces": "=(lambda c: sum(1 for p in _o.data.polygons if (p.center - c).dot(p.normal) < 0))(sum((v.co for v in _o.data.vertices), mathutils.Vector()) / max(1, len(_o.data.vertices)))",
}

// selectCount runs a select operator in edit mode and counts what it
// selected. The op step returns to object mode, which writes the edit
// selection back to the mesh, so the count reads plain mesh data.
func selectCount(object, op string, kw map[string]any) []bridge.Step {
	sel := selection(object, nil)
	return []bridge.Step{
		// select_non_manifold refuses face select mode, and the operator
		// that sets the mode reports CANCELLED when it is already set.
		bridge.Set(scenePath+".tool_settings", map[string]any{"mesh_select_mode": []bool{true, false, false}}),
		bridge.Op("mesh.select_all", map[string]any{"action": "DESELECT"}).Ctx(sel).Mode("EDIT"),
		bridge.Op(op, kw).Ctx(sel).Mode("EDIT"),
		bridge.Get(bridge.Obj(object)).Props(map[string]string{"n": "=sum(1 for v in _o.data.vertices if v.select)"}),
	}
}

// meshCheck reports a mesh's defects. Selection is the user's, so it is
// saved first and put back after.
func (s *Server) meshCheck(ctx context.Context, req *mcp.CallToolRequest, object string) (map[string]any, error) {
	obj := bridge.Obj(object)
	res, err := s.batch(ctx, req, "", bridge.Get(obj).Props(map[string]string{"type": "type"}))
	if err != nil {
		return nil, err
	}
	if t, _ := decode[map[string]any](res[0]); t["type"] != "MESH" {
		return nil, fmt.Errorf("%q is a %v, not a mesh", object, t["type"])
	}
	steps := []bridge.Step{
		bridge.Get(obj).Props(map[string]string{"saved": "=[v.index for v in _o.data.vertices if v.select]"}),
		bridge.Get(obj).Props(meshCheckProps),
	}
	checks := []struct {
		key, op string
		kw      map[string]any
	}{
		{"non_manifold_vertices", "mesh.select_non_manifold", map[string]any{"extend": false}},
		{"loose_vertices", "mesh.select_loose", map[string]any{"extend": false}},
		{"interior_face_vertices", "mesh.select_interior_faces", nil},
	}
	for _, c := range checks {
		steps = append(steps, selectCount(object, c.op, c.kw)...)
	}
	res, err = s.batch(ctx, req, "", steps...)
	if err != nil {
		return nil, err
	}
	saved, _ := decode[struct {
		Saved []int `json:"saved"`
	}](res[0])
	report, err := decode[map[string]any](res[1])
	if err != nil {
		return nil, err
	}
	for i, c := range checks {
		got, _ := decode[struct {
			N int `json:"n"`
		}](res[2+4*i+3])
		report[c.key] = got.N
	}
	// Put the user's selection back. MeshVertex has no select_set; the
	// whole selection is written in one foreach_set.
	nv := 0
	if f, ok := report["vertices"].(float64); ok {
		nv = int(f)
	}
	mask := make([]bool, nv)
	for _, i := range saved.Saved {
		if i >= 0 && i < nv {
			mask[i] = true
		}
	}
	if _, err := s.batch(ctx, req, "", bridge.Call(obj+".data.vertices.foreach_set", "select", mask)); err != nil {
		return nil, err
	}
	var problems []string
	add := func(cond bool, msg string) {
		if cond {
			problems = append(problems, msg)
		}
	}
	n := func(k string) int { f, _ := report[k].(float64); i, _ := report[k].(int); return i + int(f) }
	add(n("duplicate_vertices") > 0, fmt.Sprintf("%d duplicate vertices: the mesh is split along seams (cloth tears there, auto-weights fail). blender_mesh_repair MERGE", n("duplicate_vertices")))
	add(n("non_manifold_vertices") > 0, fmt.Sprintf("%d non-manifold vertices: holes, or edges shared by more than two faces. Fine for flat cards; a problem for 3D printing, booleans and solidify", n("non_manifold_vertices")))
	add(n("loose_vertices") > 0, fmt.Sprintf("%d loose vertices or edges with no face. blender_mesh_repair DELETE_LOOSE", n("loose_vertices")))
	add(n("interior_face_vertices") > 0, fmt.Sprintf("%d vertices on interior faces (hidden inside the volume). blender_mesh_repair INTERIOR", n("interior_face_vertices")))
	add(n("degenerate_faces") > 0, fmt.Sprintf("%d zero-area faces. blender_mesh_repair DISSOLVE_DEGENERATE", n("degenerate_faces")))
	add(n("inward_faces") > n("faces")/2 && n("faces") > 0, "most faces point inward: the normals are probably flipped. blender_mesh_repair NORMALS")
	add(n("ngons") > 0, fmt.Sprintf("%d n-gons (faces of 5+ sides): they triangulate unpredictably on export; fine if flat", n("ngons")))
	if problems == nil {
		problems = []string{}
	}
	report["object"] = object
	report["problems"] = problems
	report["clean"] = len(problems) == 0
	return report, nil
}

var repairSteps = map[string]func(string) bridge.Step{
	"DELETE_LOOSE": func(o string) bridge.Step {
		return bridge.Op("mesh.delete_loose", map[string]any{"use_verts": true, "use_edges": true, "use_faces": false})
	},
	"DISSOLVE_DEGENERATE": func(o string) bridge.Step {
		return bridge.Op("mesh.dissolve_degenerate", map[string]any{"threshold": 1e-6})
	},
	"NORMALS": func(o string) bridge.Step {
		return bridge.Op("mesh.normals_make_consistent", map[string]any{"inside": false})
	},
	"FILL_HOLES": func(o string) bridge.Step { return bridge.Op("mesh.fill_holes", map[string]any{"sides": 0}) },
}

func (s *Server) registerChecks() {
	add(s, &mcp.Tool{
		Name:        "blender_mesh_check",
		Description: "Find mesh defects: duplicate vertices (split seams), non-manifold geometry, loose vertices, interior faces, zero-area faces, flipped normals, n-gons. Each problem names its fix.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in meshCheckIn) (any, error) {
		return s.meshCheck(ctx, req, in.Object)
	})

	add(s, &mcp.Tool{
		Name:        "blender_mesh_repair",
		Description: "Fix mesh defects: weld duplicate vertices, delete loose geometry, dissolve zero-area faces, remove interior faces, make normals point outward, optionally fill holes. Returns the check before and after.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in meshRepairIn) (any, error) {
		before, err := s.meshCheck(ctx, req, in.Object)
		if err != nil {
			return nil, err
		}
		order := in.Steps
		if len(order) == 0 {
			order = []string{"MERGE", "DELETE_LOOSE", "DISSOLVE_DEGENERATE", "INTERIOR", "NORMALS"}
		}
		dist := in.MergeDistance
		if dist == 0 {
			dist = 0.0001
		}
		sel := selection(in.Object, nil)
		all := bridge.Op("mesh.select_all", map[string]any{"action": "SELECT"}).Ctx(sel).Mode("EDIT")
		var steps []bridge.Step
		for _, name := range order {
			name = strings.ToUpper(name)
			switch name {
			case "MERGE":
				steps = append(steps, all, bridge.Op("mesh.remove_doubles", map[string]any{"threshold": dist}).Ctx(sel).Mode("EDIT"))
			case "INTERIOR":
				steps = append(steps,
					bridge.Op("mesh.select_all", map[string]any{"action": "DESELECT"}).Ctx(sel).Mode("EDIT"),
					bridge.Op("mesh.select_interior_faces", nil).Ctx(sel).Mode("EDIT"),
					bridge.Op("mesh.delete", map[string]any{"type": "FACE"}).Ctx(sel).Mode("EDIT"))
			default:
				f, ok := repairSteps[name]
				if !ok {
					return nil, fmt.Errorf("repair step %q: want MERGE, DELETE_LOOSE, DISSOLVE_DEGENERATE, INTERIOR, NORMALS or FILL_HOLES", name)
				}
				steps = append(steps, all, f(in.Object).Ctx(sel).Mode("EDIT"))
			}
		}
		if _, err := s.batchTolerant(ctx, req, "repair "+in.Object, steps); err != nil {
			return nil, err
		}
		after, err := s.meshCheck(ctx, req, in.Object)
		if err != nil {
			return nil, err
		}
		return map[string]any{"object": in.Object, "steps": order, "before": before, "after": after}, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_check_game_ready",
		Description: "Check meshes against what a game engine (Godot) expects before export: triangle budget, unapplied scale and rotation, origin at the base, UVs present, material and texture counts and sizes, bone influences per vertex, and mesh defects. Each problem names its fix.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in gameReadyIn) (any, error) {
		limit := in.TriangleLimit
		if limit == 0 {
			limit = 20000
		}
		texLimit := in.TextureLimit
		if texLimit == 0 {
			texLimit = 2048
		}
		maxInf := in.MaxInfluences
		if maxInf == 0 {
			maxInf = 4
		}
		names := in.Objects
		if len(names) == 0 {
			res, err := s.batch(ctx, req, "", bridge.Get(scenePath).Props(map[string]string{"meshes": "=[o.name for o in _o.objects if o.type == 'MESH']"}))
			if err != nil {
				return nil, err
			}
			got, err := decode[struct {
				Meshes []string `json:"meshes"`
			}](res[0])
			if err != nil {
				return nil, err
			}
			names = got.Meshes
		}
		var reports []map[string]any
		totalTris, ready := 0, 0
		for _, name := range names {
			r, err := s.gameReady(ctx, req, name, limit, texLimit, maxInf)
			if err != nil {
				return nil, err
			}
			if t, ok := r["triangles"].(float64); ok {
				totalTris += int(t)
			}
			if r["ready"] == true {
				ready++
			}
			reports = append(reports, r)
		}
		return map[string]any{
			"objects":         reports,
			"ready":           ready,
			"not_ready":       len(reports) - ready,
			"total_triangles": totalTris,
			"budgets":         map[string]int{"triangles_per_object": limit, "texture_side": texLimit, "influences_per_vertex": maxInf},
		}, nil
	})
}

// batchTolerant runs repair steps one batch each, so an operator that has
// nothing to do (and reports CANCELLED) does not abandon the rest.
func (s *Server) batchTolerant(ctx context.Context, req *mcp.CallToolRequest, undo string, steps []bridge.Step) ([]string, error) {
	var skipped []string
	for _, st := range steps {
		if _, err := s.batch(ctx, req, undo, st); err != nil {
			if strings.Contains(err.Error(), "was cancelled") {
				skipped = append(skipped, fmt.Sprint(st["op"]))
				continue
			}
			return skipped, err
		}
	}
	return skipped, nil
}

func (s *Server) gameReady(ctx context.Context, req *mcp.CallToolRequest, name string, limit, texLimit, maxInf int) (map[string]any, error) {
	obj := bridge.Obj(name)
	res, err := s.batch(ctx, req, "", bridge.Get(obj).Props(map[string]string{
		"type":           "type",
		"triangles":      "=sum(len(p.vertices) - 2 for p in _o.data.polygons) if _o.type == 'MESH' else 0",
		"scale":          "scale",
		"rotation":       "rotation_euler",
		"uv_layers":      "=len(_o.data.uv_layers) if _o.type == 'MESH' else 0",
		"materials":      "=[s.material.name for s in _o.material_slots if s.material]",
		"empty_slots":    "=sum(1 for s in _o.material_slots if not s.material)",
		"textures":       "=sorted({(n.image.name, n.image.size[0], n.image.size[1]) for s in _o.material_slots if s.material and s.material.node_tree for n in s.material.node_tree.nodes if n.type == 'TEX_IMAGE' and n.image})",
		"origin_to_base": "=_o.matrix_world.translation.z - min((_o.matrix_world @ mathutils.Vector(c)).z for c in _o.bound_box)",
		"size":           "dimensions",
		"max_influences": "=max((sum(1 for g in v.groups if g.weight > 0) for v in _o.data.vertices), default=0) if _o.type == 'MESH' and _o.vertex_groups else 0",
		"armature":       "=next((m.object.name for m in _o.modifiers if m.type == 'ARMATURE' and m.object), None)",
		"modifiers":      "=[m.type for m in _o.modifiers]",
	}).Depth(3))
	if err != nil {
		return nil, err
	}
	r, err := decode[map[string]any](res[0])
	if err != nil {
		return nil, err
	}
	if r["type"] != "MESH" {
		return map[string]any{"object": name, "ready": false, "problems": []string{fmt.Sprintf("a %v, not a mesh", r["type"])}}, nil
	}
	var problems, notes []string
	num := func(k string) float64 { f, _ := r[k].(float64); return f }
	vec := func(k string) []float64 {
		a, _ := r[k].([]any)
		out := make([]float64, len(a))
		for i, x := range a {
			out[i], _ = x.(float64)
		}
		return out
	}
	if t := int(num("triangles")); t > limit {
		problems = append(problems, fmt.Sprintf("%d triangles, over the %d budget: blender_add_modifier DECIMATE (ratio %.2f), then apply", t, limit, float64(limit)/float64(t)))
	}
	if sc := vec("scale"); len(sc) == 3 && (math.Abs(sc[0]-1) > 1e-4 || math.Abs(sc[1]-1) > 1e-4 || math.Abs(sc[2]-1) > 1e-4) {
		problems = append(problems, fmt.Sprintf("scale %.3g x %.3g x %.3g is not applied: Godot imports it as a scaled node (physics and normals suffer). blender_apply_transform", sc[0], sc[1], sc[2]))
	}
	if rot := vec("rotation"); len(rot) == 3 && (math.Abs(rot[0]) > 1e-4 || math.Abs(rot[1]) > 1e-4) {
		notes = append(notes, "rotated about X or Y: fine if intended; apply it (blender_apply_transform) if the asset should import upright")
	}
	if num("uv_layers") == 0 {
		problems = append(problems, "no UV map: textures cannot be placed and Godot's lightmapper needs one. blender_uv_unwrap")
	}
	if mats, _ := r["materials"].([]any); len(mats) == 0 {
		problems = append(problems, "no material: it imports grey. blender_create_material + blender_assign_material")
	} else if len(mats) > 4 {
		notes = append(notes, fmt.Sprintf("%d materials: each is a separate draw call in Godot", len(mats)))
	}
	if num("empty_slots") > 0 {
		problems = append(problems, fmt.Sprintf("%d empty material slots", int(num("empty_slots"))))
	}
	if texs, _ := r["textures"].([]any); len(texs) > 0 {
		for _, t := range texs {
			tt, _ := t.([]any)
			if len(tt) == 3 {
				w, _ := tt[1].(float64)
				h, _ := tt[2].(float64)
				if int(w) > texLimit || int(h) > texLimit {
					problems = append(problems, fmt.Sprintf("texture %v is %dx%d, over %d px", tt[0], int(w), int(h), texLimit))
				}
			}
		}
	}
	height := 0.0
	if sz := vec("size"); len(sz) == 3 {
		height = sz[2]
	}
	if o := num("origin_to_base"); math.Abs(o) > 0.01*math.Max(height, 0.01)+1e-4 {
		notes = append(notes, fmt.Sprintf("origin is %.3g m above the base: a prop placed at y=0 in Godot will sink or float. blender_set_origin BOTTOM", o))
	}
	if mi := int(num("max_influences")); mi > maxInf {
		problems = append(problems, fmt.Sprintf("up to %d bone weights per vertex; the engine keeps %d, so skinning will change. Limit Total in weight paint, or set Godot's skin to 8 influences", mi, maxInf))
	}
	check, err := s.meshCheck(ctx, req, name)
	if err != nil {
		return nil, err
	}
	if dup, _ := check["duplicate_vertices"].(float64); dup > 0 {
		notes = append(notes, fmt.Sprintf("%d duplicate vertices (blender_mesh_check for detail)", int(dup)))
	}
	if probs, _ := check["problems"].([]string); len(probs) > 0 {
		for _, p := range probs {
			if strings.Contains(p, "flipped") || strings.Contains(p, "interior") {
				problems = append(problems, p)
			}
		}
	}
	if problems == nil {
		problems = []string{}
	}
	if notes == nil {
		notes = []string{}
	}
	return map[string]any{
		"object":    name,
		"ready":     len(problems) == 0,
		"triangles": r["triangles"],
		"materials": r["materials"],
		"armature":  r["armature"],
		"problems":  problems,
		"notes":     notes,
	}, nil
}

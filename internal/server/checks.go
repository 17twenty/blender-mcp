package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/meshcheck"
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

// readMesh fetches a mesh object's geometry as flat arrays. It reads data,
// not edit mode or the selection: a hidden object's edit-mode operators
// act on nothing, and counting "what got selected" then read the mesh's
// old selection: a clean hidden cube reported all 8 vertices as
// non-manifold, loose and interior, and the repair it recommended deletes
// selected faces.
func (s *Server) readMesh(ctx context.Context, req *mcp.CallToolRequest, object string) (meshcheck.Mesh, error) {
	obj := bridge.Obj(object)
	res, err := s.batch(ctx, req, "", bridge.Get(obj).Props(map[string]string{"type": "type", "mode": "mode"}))
	if err != nil {
		return meshcheck.Mesh{}, err
	}
	info, _ := decode[map[string]any](res[0])
	if info["type"] != "MESH" {
		return meshcheck.Mesh{}, fmt.Errorf("%q is a %v, not a mesh", object, info["type"])
	}
	var steps []bridge.Step
	if info["mode"] == "EDIT" {
		// The mesh data lags edit mode until it is written back.
		steps = append(steps, bridge.Call(obj+".update_from_editmode"))
	}
	me := obj + ".data"
	steps = append(steps,
		bridge.Array(me+".vertices", "co", 3, "float"),
		bridge.Array(me+".loops", "vertex_index", 1, "int"),
		bridge.Array(me+".polygons", "loop_start", 1, "int"),
		bridge.Array(me+".polygons", "loop_total", 1, "int"),
		bridge.Array(me+".edges", "vertices", 2, "int"),
	)
	res, err = s.batch(ctx, req, "", steps...)
	if err != nil {
		return meshcheck.Mesh{}, err
	}
	res = res[len(res)-5:]
	arrays := make([]bridge.PackedArray, 5)
	for i := range arrays {
		if arrays[i], err = decode[bridge.PackedArray](res[i]); err != nil {
			return meshcheck.Mesh{}, err
		}
	}
	var m meshcheck.Mesh
	if m.Co, err = arrays[0].Floats(); err != nil {
		return m, err
	}
	for i, dst := range []*[]int32{&m.LoopVert, &m.PolyStart, &m.PolyTotal, &m.EdgeVerts} {
		if *dst, err = arrays[i+1].Ints(); err != nil {
			return m, err
		}
	}
	return m, nil
}

// meshCheck reports a mesh's defects, each with the tool that fixes it.
func (s *Server) meshCheck(ctx context.Context, req *mcp.CallToolRequest, object string) (map[string]any, error) {
	m, err := s.readMesh(ctx, req, object)
	if err != nil {
		return nil, err
	}
	rep := meshcheck.Check(m)
	raw, _ := json.Marshal(rep)
	var report map[string]any
	_ = json.Unmarshal(raw, &report)

	var problems []string
	add := func(cond bool, msg string, args ...any) {
		if cond {
			problems = append(problems, fmt.Sprintf(msg, args...))
		}
	}
	add(rep.Duplicates > 0, "%d duplicate vertices: the mesh is split along seams (cloth tears there, auto-weights fail). blender_mesh_repair MERGE", rep.Duplicates)
	add(rep.NonManifold > 0, "%d non-manifold vertices (%d boundary edges, %d edges on 3+ faces, %d wire edges): fine for flat cards; a problem for 3D printing, booleans and solidify", rep.NonManifold, rep.BoundaryEdges, rep.MultiFaceEdges, rep.WireEdges)
	add(rep.Loose > 0, "%d loose vertices (on no face). blender_mesh_repair DELETE_LOOSE", rep.Loose)
	add(rep.InteriorVerts > 0, "%d vertices on interior faces (hidden inside the volume). blender_mesh_repair INTERIOR", rep.InteriorVerts)
	add(rep.DegenerateFaces > 0, "%d zero-area faces. blender_mesh_repair DISSOLVE_DEGENERATE", rep.DegenerateFaces)
	// A heuristic for closed shapes; a bowl or a plane can legitimately
	// have some faces pointing at the centre.
	add(rep.Faces > 0 && rep.InwardFaces > rep.Faces/2, "most faces point inward: the normals are probably flipped. blender_mesh_repair NORMALS")
	add(rep.NGons > 0, "%d n-gons (faces of 5+ sides): they triangulate unpredictably on export; fine if flat", rep.NGons)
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
		restore, err := s.unhideForEdit(ctx, req, in.Object)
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
		// Each operator runs as its own batch (one with nothing to do
		// reports CANCELLED and must not abandon the rest), so none of them
		// pushes undo. The object is hidden again first, then one push makes
		// the whole repair a single Ctrl-Z, including when a step failed
		// part-way. Pushing before the restore would let a redo bring back
		// the temporarily unhidden state.
		_, rerr := s.batchTolerant(ctx, req, steps)
		restore()
		if _, err := s.batch(ctx, req, "repair "+in.Object); err != nil && rerr == nil {
			rerr = err
		}
		if rerr != nil {
			return nil, rerr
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
			res, err := s.batch(ctx, req, "", bridge.List(scenePath+".objects", "name", "type"))
			if err != nil {
				return nil, err
			}
			all, err := decode[[]struct {
				Name string `json:"name"`
				Type string `json:"type"`
			}](res[0])
			if err != nil {
				return nil, err
			}
			for _, o := range all {
				if o.Type == "MESH" {
					names = append(names, o.Name)
				}
			}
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

// unhideForEdit makes a hidden object visible so edit-mode operators reach
// it (the shim refuses them on hidden objects), and returns a func that
// hides it again as it was.
func (s *Server) unhideForEdit(ctx context.Context, req *mcp.CallToolRequest, object string) (func(), error) {
	obj := bridge.Obj(object)
	res, err := s.batch(ctx, req, "", bridge.Get(obj).Props(map[string]string{
		"hidden": "=_o.hide_get()", "hide_viewport": "hide_viewport", "visible": "=_o.visible_get()",
	}))
	if err != nil {
		return nil, err
	}
	st, err := decode[struct {
		Hidden       bool `json:"hidden"`
		HideViewport bool `json:"hide_viewport"`
		Visible      bool `json:"visible"`
	}](res[0])
	if err != nil || st.Visible {
		return func() {}, err
	}
	res, err = s.batch(ctx, req, "",
		bridge.Call(obj+".hide_set", false),
		bridge.Set(obj, map[string]any{"hide_viewport": false}),
		bridge.Get(obj).Props(map[string]string{"visible": "=_o.visible_get()"}))
	restore := func() {
		_, _ = s.batch(context.WithoutCancel(ctx), req, "",
			bridge.Call(obj+".hide_set", st.Hidden),
			bridge.Set(obj, map[string]any{"hide_viewport": st.HideViewport}))
	}
	if err != nil {
		restore()
		return nil, err
	}
	if v, _ := decode[map[string]bool](res[2]); !v["visible"] {
		restore()
		return nil, s.collectionBlock(ctx, req, object)
	}
	return restore, nil
}

// collectionBlock explains why an object that is not hidden itself is
// still invisible: one of its collections is excluded from the view layer
// (the Outliner checkbox), or hidden in it (the eye) or disabled in
// viewports (the screen icon). They are different switches, and naming
// the wrong one sends the user to the wrong icon.
func (s *Server) collectionBlock(ctx context.Context, req *mcp.CallToolRequest, object string) error {
	res, err := s.batch(ctx, req, "", bridge.List(bridge.Obj(object)+".users_collection", "name"))
	if err != nil {
		return err
	}
	mine, err := decode[[]struct {
		Name string `json:"name"`
	}](res[0])
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, c := range mine {
		want[c.Name] = true
	}
	type node struct {
		path                 string
		excluded, hidden     bool
		excludedBy, hiddenBy string
		fix                  string
	}
	level := []node{{path: "bpy.context.view_layer.layer_collection"}}
	var excluded, hidden, fixes []string // "collection (because of ancestor)" descriptions; the calls that clear them
	for depth := 0; len(level) > 0 && depth < 16; depth++ {
		var next []node
		for _, n := range level {
			res, err := s.batch(ctx, req, "", bridge.List(n.path+".children").Props(map[string]string{
				"name": "name", "exclude": "exclude", "hide": "hide_viewport", "disabled": "collection.hide_viewport",
			}))
			if err != nil {
				return err
			}
			kids, err := decode[[]struct {
				Name     string `json:"name"`
				Exclude  bool   `json:"exclude"`
				Hide     bool   `json:"hide"`
				Disabled bool   `json:"disabled"`
			}](res[0])
			if err != nil {
				return err
			}
			for _, k := range kids {
				c := node{path: bridge.Item(n.path+".children", k.Name), excluded: n.excluded, hidden: n.hidden, excludedBy: n.excludedBy, hiddenBy: n.hiddenBy, fix: n.fix}
				// fix is the blender_set call that clears the outermost
				// block: the message used to say only "include it", with
				// no tool that could.
				if k.Exclude && !c.excluded {
					c.excluded, c.excludedBy = true, k.Name
					c.fix = fmt.Sprintf(`blender_set {"path": %q, "values": {"exclude": false}}`, c.path)
				}
				if (k.Hide || k.Disabled) && !c.hidden {
					c.hidden, c.hiddenBy = true, k.Name
					if !c.excluded {
						if k.Hide {
							c.fix = fmt.Sprintf(`blender_set {"path": %q, "values": {"hide_viewport": false}}`, c.path)
						} else {
							c.fix = fmt.Sprintf(`blender_set {"path": %q, "values": {"hide_viewport": false}}`, c.path+".collection")
						}
					}
				}
				if want[k.Name] {
					switch {
					case c.excluded:
						excluded = append(excluded, describe(k.Name, c.excludedBy))
						fixes = append(fixes, c.fix)
					case c.hidden:
						hidden = append(hidden, describe(k.Name, c.hiddenBy))
						fixes = append(fixes, c.fix)
					}
				}
				next = append(next, c)
			}
		}
		level = next
	}
	fix := strings.Join(slices.Compact(fixes), ", then ")
	switch {
	case len(excluded) > 0:
		return fmt.Errorf("%q is in %s, excluded from the view layer (the unticked checkbox in the Outliner), so it cannot be edited. To include it: %s", object, strings.Join(excluded, ", "), fix)
	case len(hidden) > 0:
		return fmt.Errorf("%q is in %s, hidden in the viewport (the eye or screen icon in the Outliner), so it cannot be edited. To show it: %s", object, strings.Join(hidden, ", "), fix)
	}
	return fmt.Errorf("%q is not visible in the view layer, and neither it nor its collections say why; check its local view or the viewport's filters", object)
}

func describe(coll, by string) string {
	if by == coll {
		return fmt.Sprintf("collection %q", coll)
	}
	return fmt.Sprintf("collection %q (inside %q)", coll, by)
}

// batchTolerant runs repair steps one batch each, so an operator that has
// nothing to do (and reports CANCELLED) does not abandon the rest. None of
// them pushes undo: the caller pushes one step for the whole repair.
func (s *Server) batchTolerant(ctx context.Context, req *mcp.CallToolRequest, steps []bridge.Step) ([]string, error) {
	var skipped []string
	for _, st := range steps {
		if _, err := s.batch(ctx, req, "", st); err != nil {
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
	r, err := s.gameFacts(ctx, req, name)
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

// gameFacts reads what check_game_ready judges, as plain data, and does
// the counting here: triangles from polygon sizes, bone influences from
// each vertex's group weights, the origin's height above the base from
// matrix_world and bound_box.
func (s *Server) gameFacts(ctx context.Context, req *mcp.CallToolRequest, name string) (map[string]any, error) {
	obj := bridge.Obj(name)
	res, err := s.batch(ctx, req, "",
		bridge.Get(obj, "type", "scale", "rotation_euler", "dimensions", "matrix_world", "bound_box").Depth(3),
		bridge.List(obj+".material_slots").Props(map[string]string{"name": "material.name"}),
		bridge.List(obj+".modifiers", "name", "type"),
		bridge.List(obj+".vertex_groups", "name"),
	)
	if err != nil {
		return nil, err
	}
	var base struct {
		Type string      `json:"type"`
		S    []float64   `json:"scale"`
		R    []float64   `json:"rotation_euler"`
		D    []float64   `json:"dimensions"`
		MW   [][]float64 `json:"matrix_world"`
		Box  [][]float64 `json:"bound_box"`
	}
	if err := json.Unmarshal(res[0], &base); err != nil {
		return nil, err
	}
	slots, err := decode[[]struct {
		Name *string `json:"name"`
	}](res[1])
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
	groups, err := names(res[3])
	if err != nil {
		return nil, err
	}

	r := map[string]any{"type": base.Type, "scale": base.S, "rotation": base.R, "size": base.D}
	materials := []any{}
	empty := 0
	seen := map[string]bool{}
	for _, sl := range slots {
		if sl.Name == nil {
			empty++
		} else if !seen[*sl.Name] {
			seen[*sl.Name] = true
			materials = append(materials, *sl.Name)
		}
	}
	r["materials"], r["empty_slots"] = materials, empty
	modTypes := make([]string, len(mods))
	var armatureMods []string
	for i, m := range mods {
		modTypes[i] = m.Type
		if m.Type == "ARMATURE" {
			armatureMods = append(armatureMods, m.Name)
		}
	}
	r["modifiers"] = modTypes
	r["armature"] = nil
	if len(base.MW) == 4 {
		corners := worldCorners(base.MW, base.Box)
		minZ := math.Inf(1)
		for _, c := range corners {
			minZ = math.Min(minZ, c[2])
		}
		if len(corners) > 0 {
			r["origin_to_base"] = base.MW[2][3] - minZ
		}
	}

	var steps []bridge.Step
	for _, m := range armatureMods {
		steps = append(steps, bridge.Get(bridge.Item(obj+".modifiers", m), "object.name"))
	}
	for _, m := range materials {
		steps = append(steps, bridge.Get(matPath(m.(string)), "node_tree.name"))
	}
	isMesh := base.Type == "MESH"
	if isMesh {
		steps = append(steps,
			bridge.Array(obj+".data.polygons", "loop_total", 1, "int"),
			bridge.List(obj+".data.uv_layers", "name"))
		if len(groups) > 0 {
			steps = append(steps, bridge.Nested(obj+".data.vertices", "groups", []string{"weight"}))
		}
	}
	if len(steps) == 0 {
		r["triangles"], r["uv_layers"], r["textures"], r["max_influences"] = 0, 0, []any{}, 0
		return jsonShaped(r)
	}
	res, err = s.batch(ctx, req, "", steps...)
	if err != nil {
		return nil, err
	}
	i := 0
	for range armatureMods {
		got, _ := decode[map[string]*string](res[i])
		if n := got["object.name"]; n != nil && r["armature"] == nil {
			r["armature"] = *n
		}
		i++
	}
	var withTree []string
	for _, m := range materials {
		got, _ := decode[map[string]*string](res[i])
		if got["node_tree.name"] != nil {
			withTree = append(withTree, m.(string))
		}
		i++
	}
	r["triangles"], r["uv_layers"], r["max_influences"] = 0, 0, 0
	if isMesh {
		arr, err := decode[bridge.PackedArray](res[i])
		if err != nil {
			return nil, err
		}
		sizes, err := arr.Ints()
		if err != nil {
			return nil, err
		}
		tris := 0
		for _, n := range sizes {
			tris += max(int(n)-2, 0)
		}
		r["triangles"] = tris
		uvs, err := names(res[i+1])
		if err != nil {
			return nil, err
		}
		r["uv_layers"] = len(uvs)
		if len(groups) > 0 {
			nr, err := bridge.DecodeNested(res[i+2])
			if err != nil {
				return nil, err
			}
			r["max_influences"] = maxInfluences(nr, 0)
		}
	}

	// Image textures across the object's materials, each image once. Node
	// types first: only image-texture nodes have an image attribute.
	textures := []any{}
	if len(withTree) > 0 {
		var reads []bridge.Step
		for _, m := range withTree {
			reads = append(reads, bridge.List(matPath(m)+".node_tree.nodes", "name", "type"))
		}
		res, err := s.batch(ctx, req, "", reads...)
		if err != nil {
			return nil, err
		}
		var imgReads []bridge.Step
		for j, raw := range res {
			nodes, err := decode[[]struct {
				Name string `json:"name"`
				Type string `json:"type"`
			}](raw)
			if err != nil {
				return nil, err
			}
			for _, n := range nodes {
				if n.Type == "TEX_IMAGE" {
					imgReads = append(imgReads, bridge.Get(bridge.Item(matPath(withTree[j])+".node_tree.nodes", n.Name)).Props(map[string]string{
						"image": "image.name", "size": "image.size",
					}))
				}
			}
		}
		if len(imgReads) > 0 {
			if res, err = s.batch(ctx, req, "", imgReads...); err != nil {
				return nil, err
			}
		} else {
			res = nil
		}
		images := map[string]bool{}
		for _, raw := range res {
			n, err := decode[struct {
				Image *string   `json:"image"`
				Size  []float64 `json:"size"`
			}](raw)
			if err != nil {
				return nil, err
			}
			if n.Image != nil && len(n.Size) == 2 && !images[*n.Image] {
				images[*n.Image] = true
				textures = append(textures, []any{*n.Image, n.Size[0], n.Size[1]})
			}
		}
	}
	r["textures"] = textures
	return jsonShaped(r)
}

// jsonShaped round-trips a map through JSON, so its numbers are float64
// and its lists []any: what the checks read it as. Without this a
// []float64 scale failed the []any assertion silently and the
// unapplied-scale check never fired.
func jsonShaped(m map[string]any) (map[string]any, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return decode[map[string]any](b)
}

// maxInfluences is the most groups any one vertex has a weight above
// threshold in, from a Nested(vertices, "groups", "weight") read.
func maxInfluences(nr bridge.NestedResult, threshold float64) int {
	per := make([]int, nr.Count)
	weights := nr.Floats["weight"]
	for i, p := range nr.Parent {
		if i < len(weights) && float64(weights[i]) > threshold && int(p) < len(per) {
			per[p]++
		}
	}
	m := 0
	for _, n := range per {
		m = max(m, n)
	}
	return m
}

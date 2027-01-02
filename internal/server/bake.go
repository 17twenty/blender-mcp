package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// bake_texture turns whatever drives a material's Base Color (a projection
// in world space, procedural masks, anything) into a UV image per object.
// A world-space projection stays where it is while the rig moves the mesh
// through it: posing the hill-climb character's arm slid the photo's skin
// onto its shirt. Baked, the colour belongs to the surface.
//
// A normal map does the same for procedural bump: the trousers' weave of
// Wave Textures into a Bump node aliased into moiré stripes in Material
// Preview, and glTF export drops a Bump node entirely. Baked to a
// tangent-space image behind a Normal Map node, it exports and filters.

type bakeIn struct {
	Objects    []string `json:"objects" jsonschema:"mesh objects to bake; each gets its own copy of its materials and its own image"`
	Dir        string   `json:"dir" jsonschema:"folder for the baked PNGs (created if missing); one <object>_albedo.png (and <object>_normal.png) each"`
	Maps       []string `json:"maps,omitempty" jsonschema:"what to bake: albedo (Base Color) and/or normal (a tangent-space normal map of the Normal input, e.g. procedural bump, wired back through a Normal Map node). Default [albedo]"`
	Size       int      `json:"size,omitempty" jsonschema:"image size in pixels, square (default 2048)"`
	Margin     int      `json:"margin,omitempty" jsonschema:"pixels of padding grown past each UV island, so seams do not show (default 16)"`
	Samples    int      `json:"samples,omitempty" jsonschema:"Cycles samples for the bake (default 16; colour needs few)"`
	Unwrap     bool     `json:"unwrap,omitempty" jsonschema:"smart-project fresh UVs even where the mesh has them (a modelled UV map may be too stretched to bake into)"`
	Keep       bool     `json:"keep_nodes,omitempty" jsonschema:"keep the nodes that only fed the baked inputs (by default they are removed: the images replace them)"`
	Background bool     `json:"background,omitempty" jsonschema:"start as a background job and return {job_id} at once; follow it with blender_job_status and blender_job_cancel. Use it when the call may run for minutes: clients cut calls off after a fixed time"`
}

func (in bakeIn) inBackground() bool { return in.Background }

type bakedObject struct {
	Object string `json:"object"`
	Image  string `json:"image,omitempty"`
	Path   string `json:"path,omitempty"`
	// NormalImage and NormalPath are set when maps includes normal.
	NormalImage string   `json:"normal_image,omitempty"`
	NormalPath  string   `json:"normal_path,omitempty"`
	Materials   []string `json:"materials"`
	Unwrapped   bool     `json:"unwrapped,omitempty"`
	Pruned      int      `json:"pruned_nodes"`
}

const (
	bakeNode       = "Baked Albedo"
	normalNode     = "Baked Normal"
	normalMapNode  = "Baked Normal Map"
	mapAlbedo      = "albedo"
	mapNormal      = "normal"
	bakeDefaultMap = mapAlbedo
)

// bakeMap is one image baked per object: albedo into Base Color, normal
// through a Normal Map node into Normal.
type bakeMap struct {
	kind  string // albedo or normal
	image string // "<object> Albedo"
	path  string
	node  string // the Image Texture node in each material copy
}

func bakeMaps(maps []string) (albedo, normal bool, err error) {
	if len(maps) == 0 {
		maps = []string{bakeDefaultMap}
	}
	for _, m := range maps {
		switch strings.ToLower(m) {
		case mapAlbedo:
			albedo = true
		case mapNormal:
			normal = true
		default:
			return false, false, fmt.Errorf("maps: %q is not albedo or normal", m)
		}
	}
	return albedo, normal, nil
}

func (s *Server) registerBake() {
	add(s, &mcp.Tool{
		Name: "blender_bake_texture",
		Description: "Bake each object's Base Color (projections, procedural masks, any node graph) into a UV image in the rest pose, " +
			"and rewire copies of its materials to read it, so the colour moves with the mesh when rigged or posed. " +
			"With maps [albedo, normal] it also bakes the Normal input (procedural bump, which aliases in Material Preview and glTF drops) " +
			"into a tangent-space normal map, Non-Color, wired through a Normal Map node. " +
			"Objects without UVs are unwrapped first. The rest of each material (roughness, subsurface, and bump unless baked) is kept.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in bakeIn) (any, error) {
		if len(in.Objects) == 0 {
			return nil, fmt.Errorf("objects: name at least one mesh to bake")
		}
		if in.Dir == "" {
			return nil, fmt.Errorf("dir is required: the folder for the baked images")
		}
		dir := absPath(in.Dir)
		if strings.HasPrefix(dir, "//") {
			return nil, fmt.Errorf("dir must be an absolute path, got %q", in.Dir)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		size, margin, samples := in.Size, in.Margin, in.Samples
		if size == 0 {
			size = 2048
		}
		if margin == 0 {
			margin = 16
		}
		if samples == 0 {
			samples = 16
		}
		if size < 16 || size > 16384 {
			return nil, fmt.Errorf("size must be 16-16384 pixels, got %d", size)
		}
		albedo, normal, err := bakeMaps(in.Maps)
		if err != nil {
			return nil, err
		}

		restore, err := s.bakeSetup(ctx, req, in.Objects, samples)
		defer restore()
		if err != nil {
			return nil, err
		}
		var out []bakedObject
		for i, o := range in.Objects {
			s.progress(ctx, req, float64(i), float64(len(in.Objects)), "baking "+o)
			b, err := s.bakeObject(ctx, req, o, dir, size, margin, albedo, normal, in.Unwrap, in.Keep)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", o, err)
			}
			out = append(out, b)
		}
		return map[string]any{"baked": out}, nil
	})
}

// bakeSetup switches to Cycles, puts every armature deforming the objects
// in its rest pose (the projection was set up on the rest pose), and
// returns a function that puts all of it back.
func (s *Server) bakeSetup(ctx context.Context, req *mcp.CallToolRequest, objects []string, samples int) (func(), error) {
	res, err := s.batch(ctx, req, "", bridge.Get(scenePath+".render", "engine"), bridge.Get(scenePath+".cycles", "samples"))
	if err != nil {
		return func() {}, err
	}
	engine, err := decode[struct {
		Engine string `json:"engine"`
	}](res[0])
	if err != nil {
		return func() {}, err
	}
	was, err := decode[struct {
		Samples int `json:"samples"`
	}](res[1])
	if err != nil {
		return func() {}, err
	}
	rigs := map[string]string{}
	for _, o := range objects {
		mods, err := s.modifiersOf(ctx, req, bridge.Obj(o))
		if err != nil {
			return func() {}, err
		}
		for _, m := range mods {
			if m.Type == "ARMATURE" && m.Object != nil {
				rigs[m.Object.Name] = ""
			}
		}
	}
	for rig := range rigs {
		r, err := s.batch(ctx, req, "", bridge.Get(bridge.Obj(rig)+".data", "pose_position"))
		if err != nil {
			return func() {}, err
		}
		p, err := decode[struct {
			Pose string `json:"pose_position"`
		}](r[0])
		if err != nil {
			return func() {}, err
		}
		rigs[rig] = p.Pose
	}
	steps := []bridge.Step{
		bridge.Set(scenePath+".render", map[string]any{"engine": "CYCLES"}),
		bridge.Set(scenePath+".cycles", map[string]any{"samples": samples}),
	}
	for rig := range rigs {
		steps = append(steps, bridge.Set(bridge.Obj(rig)+".data", map[string]any{"pose_position": "REST"}))
	}
	restore := func() {
		back := []bridge.Step{
			bridge.Set(scenePath+".render", map[string]any{"engine": engine.Engine}),
			bridge.Set(scenePath+".cycles", map[string]any{"samples": was.Samples}),
		}
		for rig, pose := range rigs {
			back = append(back, bridge.Set(bridge.Obj(rig)+".data", map[string]any{"pose_position": pose}))
		}
		_, _ = s.batch(context.WithoutCancel(ctx), req, "", back...)
	}
	_, err = s.batch(ctx, req, "", steps...)
	return restore, err
}

func (s *Server) bakeObject(ctx context.Context, req *mcp.CallToolRequest, o, dir string, size, margin int, albedo, normal, unwrap, keep bool) (bakedObject, error) {
	b := bakedObject{Object: o}
	obj := bridge.Obj(o)
	res, err := s.batch(ctx, req, "", bridge.Get(obj, "type"), bridge.List(obj+".material_slots").Props(map[string]string{"material": "material.name"}))
	if err != nil {
		return b, err
	}
	kind, err := decode[struct {
		Type string `json:"type"`
	}](res[0])
	if err != nil {
		return b, err
	}
	if kind.Type != "MESH" {
		return b, fmt.Errorf("is a %s; bake_texture bakes meshes", kind.Type)
	}
	slots, err := decode[[]struct {
		Material *string `json:"material"`
	}](res[1])
	if err != nil {
		return b, err
	}
	if len(slots) == 0 {
		return b, fmt.Errorf("has no materials to bake")
	}
	done, err := s.unwrapMeshes(ctx, req, []string{o}, unwrap)
	if err != nil {
		return b, err
	}
	b.Unwrapped = len(done) > 0

	// The images, then per slot a copy of the material (shared materials
	// would otherwise all read this object's image) with bake targets.
	file := filepath.Join(dir, strings.ReplaceAll(o, " ", "_"))
	var maps []bakeMap
	if albedo {
		maps = append(maps, bakeMap{kind: mapAlbedo, image: o + " Albedo", path: file + "_albedo.png", node: bakeNode})
		b.Image, b.Path = maps[len(maps)-1].image, maps[len(maps)-1].path
	}
	if normal {
		maps = append(maps, bakeMap{kind: mapNormal, image: o + " Normal", path: file + "_normal.png", node: normalNode})
		b.NormalImage, b.NormalPath = maps[len(maps)-1].image, maps[len(maps)-1].path
	}
	// A rerun replaces the old image rather than adding "<object> Albedo.001".
	r0, err := s.batch(ctx, req, "", bridge.List("bpy.data.images", "name"))
	if err != nil {
		return b, err
	}
	imgs, err := names(r0[0])
	if err != nil {
		return b, err
	}
	for _, m := range maps {
		var mk []bridge.Step
		if slices.Contains(imgs, m.image) {
			mk = append(mk, bridge.Call("bpy.data.images.remove", bridge.Ref(bridge.Item("bpy.data.images", m.image))))
		}
		k := len(mk)
		mk = append(mk,
			bridge.Call("bpy.data.images.new", m.image, size, size).KW(map[string]any{"alpha": false}),
			bridge.Set(fmt.Sprintf("$%d", k), map[string]any{"filepath_raw": m.path, "file_format": "PNG"}))
		if m.kind == mapNormal {
			// A normal map is data: sRGB decoding would bend every normal.
			mk = append(mk, bridge.Set(fmt.Sprintf("$%d", k), map[string]any{"colorspace_settings.name": "Non-Color"}))
		}
		if _, err := s.batch(ctx, req, "bake image", mk...); err != nil {
			return b, err
		}
	}
	for i, sl := range slots {
		if sl.Material == nil {
			continue
		}
		src := *sl.Material
		copyName := src
		if !strings.HasPrefix(src, o+" ") {
			copyName = o + " " + src
			// A rebake (after reassigning the source material to re-project
			// it) replaces this object's old copy rather than adding
			// "<object> <material>.001" beside it.
			r0, err := s.batch(ctx, req, "", bridge.List("bpy.data.materials", "name"))
			if err != nil {
				return b, err
			}
			mats, err := names(r0[0])
			if err != nil {
				return b, err
			}
			var pre []bridge.Step
			if slices.Contains(mats, copyName) {
				pre = append(pre, bridge.Call("bpy.data.materials.remove", bridge.Ref(matPath(copyName))))
			}
			k := len(pre)
			r, err := s.batch(ctx, req, "copy material", append(pre,
				bridge.Call(matPath(src)+".copy"),
				bridge.Set(fmt.Sprintf("$%d", k), map[string]any{"name": copyName}),
				bridge.Get(fmt.Sprintf("$%d", k), "name"),
				bridge.Set(fmt.Sprintf("%s.material_slots[%d]", obj, i), map[string]any{"material": bridge.Ref(fmt.Sprintf("$%d", k))}))...)
			if err != nil {
				return b, err
			}
			if copyName, err = nameOf(r[k+2]); err != nil {
				return b, err
			}
		}
		tree := matPath(copyName) + ".node_tree"
		r, err := s.batch(ctx, req, "", bridge.List(tree+".nodes", "name"))
		if err != nil {
			return b, err
		}
		existing, err := names(r[0])
		if err != nil {
			return b, err
		}
		var steps []bridge.Step
		for _, n := range existing {
			// Only the requested maps' nodes are replaced: an earlier
			// normal bake stays wired when a rerun bakes albedo alone.
			if (albedo && n == bakeNode) || (normal && (n == normalNode || n == normalMapNode)) {
				steps = append(steps, bridge.Call(tree+".nodes.remove", bridge.Ref(bridge.Item(tree+".nodes", n))))
			}
		}
		for i, m := range maps {
			k := len(steps)
			steps = append(steps,
				bridge.Call(tree+".nodes.new", "ShaderNodeTexImage"),
				bridge.Set(fmt.Sprintf("$%d", k), map[string]any{"name": m.node, "label": m.node,
					"image": bridge.Ref(bridge.Item("bpy.data.images", m.image)), "location": []float64{-300, 400 - 300*float64(i)}}))
		}
		if _, err := s.batch(ctx, req, "bake target", steps...); err != nil {
			return b, err
		}
		b.Materials = append(b.Materials, copyName)
	}

	// Each map bakes into the active Image Texture node of every material,
	// so each pass makes its own node active first. All passes run before
	// any rewiring: the normal pass reads the procedural bump.
	sel := selection(o, []string{o})
	for _, m := range maps {
		var steps []bridge.Step
		for _, mat := range b.Materials {
			tree := matPath(mat) + ".node_tree"
			steps = append(steps, bridge.Set(tree+".nodes", map[string]any{"active": bridge.Ref(bridge.Item(tree+".nodes", m.node))}))
		}
		args := map[string]any{"margin": margin, "use_clear": true, "target": "IMAGE_TEXTURES"}
		if m.kind == mapNormal {
			args["type"], args["normal_space"] = "NORMAL", "TANGENT"
		} else {
			args["type"], args["pass_filter"] = "DIFFUSE", bridge.Ref("{"+bridge.Py("COLOR")+"}")
		}
		steps = append(steps,
			bridge.Op("object.bake", args).Ctx(sel),
			bridge.Call(bridge.Item("bpy.data.images", m.image)+".save"))
		if _, err := s.batch(ctx, req, "bake "+m.kind, steps...); err != nil {
			return b, err
		}
	}

	for _, m := range b.Materials {
		bsdf, err := s.principled(ctx, req, m)
		if err != nil {
			return b, err
		}
		tree := matPath(m) + ".node_tree"
		nodes := tree + ".nodes"
		var wire []bridge.Step
		if albedo {
			wire = append(wire, bridge.Call(tree+".links.new",
				bridge.Ref(bridge.Item(nodes, bakeNode)+`.outputs["Color"]`),
				bridge.Ref(bsdf+`.inputs["Base Color"]`)))
		}
		if normal {
			// Linking into Normal replaces the Bump link; pruning below
			// then removes the procedural chain that fed it.
			k := len(wire)
			wire = append(wire,
				bridge.Call(nodes+".new", "ShaderNodeNormalMap"),
				bridge.Set(fmt.Sprintf("$%d", k), map[string]any{"name": normalMapNode, "label": normalMapNode, "location": []float64{0, -200}}),
				bridge.Call(tree+".links.new",
					bridge.Ref(bridge.Item(nodes, normalNode)+`.outputs["Color"]`),
					bridge.Ref(fmt.Sprintf(`$%d.inputs["Color"]`, k))),
				bridge.Call(tree+".links.new",
					bridge.Ref(fmt.Sprintf(`$%d.outputs["Normal"]`, k)),
					bridge.Ref(bsdf+`.inputs["Normal"]`)))
		}
		if _, err := s.batch(ctx, req, "use baked images", wire...); err != nil {
			return b, err
		}
		if !keep {
			n, err := s.pruneUnused(ctx, req, tree)
			if err != nil {
				return b, err
			}
			b.Pruned += n
		}
	}
	return b, nil
}

// pruneUnused removes every node with no path to an output node: after the
// bake, the projection and the colour masks feed nothing.
func (s *Server) pruneUnused(ctx context.Context, req *mcp.CallToolRequest, tree string) (int, error) {
	res, err := s.batch(ctx, req, "",
		bridge.List(tree+".nodes", "name", "type"),
		bridge.List(tree+".links").Props(map[string]string{"from": "from_node.name", "to": "to_node.name"}))
	if err != nil {
		return 0, err
	}
	nodes, err := decode[[]struct {
		Name, Type string
	}](res[0])
	if err != nil {
		return 0, err
	}
	links, err := decode[[]struct {
		From, To string
	}](res[1])
	if err != nil {
		return 0, err
	}
	feeds := map[string][]string{} // to -> froms
	for _, l := range links {
		feeds[l.To] = append(feeds[l.To], l.From)
	}
	keep := map[string]bool{}
	var walk func(string)
	walk = func(n string) {
		if keep[n] {
			return
		}
		keep[n] = true
		for _, f := range feeds[n] {
			walk(f)
		}
	}
	for _, n := range nodes {
		if n.Type == "OUTPUT_MATERIAL" {
			walk(n.Name)
		}
	}
	var steps []bridge.Step
	for _, n := range nodes {
		if !keep[n.Name] {
			steps = append(steps, bridge.Call(tree+".nodes.remove", bridge.Ref(bridge.Item(tree+".nodes", n.Name))))
		}
	}
	if len(steps) == 0 {
		return 0, nil
	}
	_, err = s.batch(ctx, req, "prune nodes", steps...)
	return len(steps), err
}

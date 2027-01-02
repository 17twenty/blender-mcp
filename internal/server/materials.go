package server

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg" // texture maps are often JPEG
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type pbr struct {
	Color            []float64 `json:"color,omitempty" jsonschema:"base colour [r, g, b] or [r, g, b, a], 0-1 linear"`
	Metallic         *float64  `json:"metallic,omitempty" jsonschema:"0-1"`
	Roughness        *float64  `json:"roughness,omitempty" jsonschema:"0-1"`
	Alpha            *float64  `json:"alpha,omitempty" jsonschema:"0-1; below 1 also switches the material to blended transparency"`
	IOR              *float64  `json:"ior,omitempty"`
	Emission         []float64 `json:"emission,omitempty" jsonschema:"emission colour [r, g, b]"`
	EmissionStrength *float64  `json:"emission_strength,omitempty"`
	Transmission     *float64  `json:"transmission,omitempty" jsonschema:"0-1, glass-like. EEVEE shows what is behind it only with ray tracing or a light probe; the result says what to turn on"`
	Coat             *float64  `json:"coat,omitempty" jsonschema:"clear-coat weight 0-1"`
	Subsurface       *float64  `json:"subsurface,omitempty" jsonschema:"subsurface weight 0-1 (skin, wax)"`
	SpecularIOR      *float64  `json:"specular,omitempty" jsonschema:"specular IOR level 0-1 (default 0.5)"`
}

type createMaterialIn struct {
	Name      string `json:"name"`
	EyeCornea bool   `json:"eye_cornea,omitempty" jsonschema:"build a clear eye cornea that shows the iris in EEVEE without ray tracing or a light probe, and in Cycles: transparent, with a mirror layer on its outside weighted by Fresnel (ior, default 1.376; roughness, default 0). Takes no other PBR fields"`
	pbr
}

// validate holds the fields to the original server's ranges (pydantic
// ge/le). Without it, roughness 7 went to Blender, which clamps the socket
// silently, so the agent believed a value that was never applied; IOR and
// strength have no upper bound there either.
func (p pbr) validate() error {
	for _, f := range []struct {
		name   string
		v      *float64
		lo, hi float64
	}{
		{"metallic", p.Metallic, 0, 1},
		{"roughness", p.Roughness, 0, 1},
		{"alpha", p.Alpha, 0, 1},
		{"transmission", p.Transmission, 0, 1},
		{"coat", p.Coat, 0, 1},
		{"subsurface", p.Subsurface, 0, 1},
		{"specular", p.SpecularIOR, 0, 1},
		{"ior", p.IOR, 0, math.Inf(1)},
		{"emission_strength", p.EmissionStrength, 0, math.Inf(1)},
	} {
		if f.v == nil {
			continue
		}
		if v := *f.v; math.IsNaN(v) || v < f.lo || v > f.hi {
			if math.IsInf(f.hi, 1) {
				return fmt.Errorf("%s is %g; it must be %g or more", f.name, v, f.lo)
			}
			return fmt.Errorf("%s is %g; it must be between %g and %g", f.name, v, f.lo, f.hi)
		}
	}
	return nil
}

type materialPBRIn struct {
	Material string `json:"material"`
	pbr
}

type materialColorIn struct {
	Material string    `json:"material"`
	Color    []float64 `json:"color" jsonschema:"[r, g, b] or [r, g, b, a], 0-1 linear"`
}

type assignMaterialIn struct {
	Object   string `json:"object"`
	Material string `json:"material"`
	Slot     *int   `json:"slot,omitempty" jsonschema:"material slot to fill; default the first (replacing it), -1 to add a new slot"`
}

func matPath(name string) string { return bridge.Item("bpy.data.materials", name) }

func rgba(c []float64) ([]float64, error) {
	switch len(c) {
	case 3:
		return []float64{c[0], c[1], c[2], 1}, nil
	case 4:
		return c, nil
	}
	return nil, fmt.Errorf("colour: want [r, g, b] or [r, g, b, a], got %d numbers", len(c))
}

// principled finds a material's Principled BSDF by type: a material
// imported or renamed by hand need not call it "Principled BSDF".
func (s *Server) principled(ctx context.Context, req *mcp.CallToolRequest, material string) (string, error) {
	res, err := s.batch(ctx, req, "", bridge.Get(matPath(material), "node_tree.name"))
	if err != nil {
		return "", err
	}
	var nodes []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if tree, _ := decode[map[string]*string](res[0]); tree["node_tree.name"] != nil {
		if res, err = s.batch(ctx, req, "", bridge.List(matPath(material)+".node_tree.nodes", "name", "type")); err != nil {
			return "", err
		}
		if nodes, err = decode[[]struct {
			Name string `json:"name"`
			Type string `json:"type"`
		}](res[0]); err != nil {
			return "", err
		}
	}
	for _, n := range nodes {
		if n.Type == "BSDF_PRINCIPLED" {
			return bridge.Item(matPath(material)+".node_tree.nodes", n.Name), nil
		}
	}
	return "", fmt.Errorf("material %q has no Principled BSDF node; edit its nodes with blender_add_node / blender_link_nodes", material)
}

// applyPBR sets whichever pbr fields are present on the Principled BSDF.
func (s *Server) applyPBR(ctx context.Context, req *mcp.CallToolRequest, material string, p pbr) (map[string]any, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	node, err := s.principled(ctx, req, material)
	if err != nil {
		return nil, err
	}
	vals := map[string]any{}
	updated := map[string]any{}
	in := func(socket string, v any, key string) {
		vals["inputs["+bridge.Py(socket)+"].default_value"] = v
		updated[key] = v
	}
	if p.Color != nil {
		c, err := rgba(p.Color)
		if err != nil {
			return nil, err
		}
		in("Base Color", c, "color")
	}
	for _, f := range []struct {
		v      *float64
		socket string
		key    string
	}{
		{p.Metallic, "Metallic", "metallic"},
		{p.Roughness, "Roughness", "roughness"},
		{p.Alpha, "Alpha", "alpha"},
		{p.IOR, "IOR", "ior"},
		{p.EmissionStrength, "Emission Strength", "emission_strength"},
		{p.Transmission, "Transmission Weight", "transmission"},
		{p.Coat, "Coat Weight", "coat"},
		{p.Subsurface, "Subsurface Weight", "subsurface"},
		{p.SpecularIOR, "Specular IOR Level", "specular"},
	} {
		if f.v != nil {
			in(f.socket, *f.v, f.key)
		}
	}
	if p.Emission != nil {
		c, err := rgba(p.Emission)
		if err != nil {
			return nil, err
		}
		in("Emission Color", c, "emission")
		if p.EmissionStrength == nil {
			in("Emission Strength", 1.0, "emission_strength")
		}
	}
	steps := []bridge.Step{bridge.Set(node, vals)}
	// The viewport display colour, separate from the shader's: it is what
	// Solid view and Workbench renders show. Left at its default, every
	// material looked the same grey in contact sheets and headless
	// viewport captures (seen on the README's treasure-chest prompt).
	view := map[string]any{}
	if c, ok := updated["color"].([]float64); ok {
		view["diffuse_color"] = c
	}
	if p.Metallic != nil {
		view["metallic"] = *p.Metallic
	}
	if p.Roughness != nil {
		view["roughness"] = *p.Roughness
	}
	if len(view) > 0 {
		steps = append(steps, bridge.Set(matPath(material), view))
	}
	if p.Alpha != nil && *p.Alpha < 1 {
		// Without blending the alpha socket does nothing in EEVEE, and the
		// glTF exporter writes alphaMode OPAQUE, so Godot ignores it too.
		steps = append(steps, bridge.Set(matPath(material), map[string]any{"surface_render_method": "BLENDED"}))
	}
	if p.Transmission != nil && *p.Transmission > 0 {
		// EEVEE's only way to show what is behind a transmissive surface
		// is a ray-traced refraction, and it needs this flag on the
		// material as well as ray tracing on the scene (measured in
		// TestIntegrationTransmissionEEVEE).
		steps = append(steps, bridge.Set(matPath(material), map[string]any{"use_raytrace_refraction": true}))
		updated["use_raytrace_refraction"] = true
	}
	if _, err := s.batch(ctx, req, "material "+material, steps...); err != nil {
		return nil, err
	}
	return updated, nil
}

// transmissionWarning is what EEVEE still needs, beyond the material, to
// show what lies behind a transmissive material. Measured in Blender 5.3
// (a red sphere inside a glass one, the centre pixel of an EEVEE render):
// use_raytrace_refraction, BLENDED, DITHERED and the Thickness output
// change nothing on their own; without ray tracing, refraction shows
// only the world or the nearest sphere light probe, so the glass looks
// like a mirror ball. Cycles needs none of this.
const transmissionWarning = "EEVEE (and Material Preview) shows what is behind a transmissive material only with ray tracing or a light probe; " +
	"no material setting does it, so as it stands the surface looks like a mirror ball of the world. Cycles is unaffected. " +
	"Either turn on Render Properties > Ray Tracing (scene.eevee.use_raytracing, scene-wide, can make other materials noisier; " +
	"when looking straight through, scene.eevee.ray_tracing_options.screen_trace_thickness must exceed the gap to the object behind, " +
	"e.g. 2.0 instead of 0.2), or, with no ray tracing (the less noisy route for scenes with hair or cloth), add a Sphere light probe inside the transmissive object, " +
	"between its surface and what is behind it (a bottle, a lens): blender_create_light_probe with inside=<this object's name> (and camera=<the render camera>) places and fits one. " +
	"For an eye's cornea neither works well (the probe sees only the pupil straight behind it): make it with blender_create_material eye_cornea=true instead, which shows the iris in EEVEE and Cycles. " +
	"This material has use_raytrace_refraction on for the ray-traced case."

// pbrResult adds transmissionWarning to a tool's result when it set a
// transmission.
func pbrResult(out map[string]any, p pbr) map[string]any {
	if p.Transmission != nil && *p.Transmission > 0 {
		out["warning"] = transmissionWarning
	}
	return out
}

// eyeCorneaNote is why eye_cornea exists. Measured on the hill-climb
// character (cornea front 0.4-0.7 mm in front of the iris) and in
// TestIntegrationEyeCornea: without ray tracing EEVEE refracts through a
// sphere light probe by direction alone, as if what it captured were
// infinitely far, so every pixel of the cornea looks straight back from
// the probe at the pupil behind it and the eye reads as a grey mirror.
// Moving the probe (0.3-3 mm gaps, or in front of the cornea), its clip,
// custom parallax, SLAB thickness or hiding the cornea from the capture
// did not bring the iris back. A transparent shader with a Fresnel mirror
// layer shows the iris in both engines.
//
// The mirror is on the outside only (Fresnel minus Backfacing): the
// Fresnel node inverts the IOR on backfaces, so on the inside of the
// cornea, where shadow rays from the iris leave for the light, it weighted
// the Glossy heavily (total internal reflection past 46.6° for IOR 1.376)
// and Cycles shaded the iris with the world alone (88,58,43
// against 162,111,79 with no cornea; hiding the cornea from shadow rays
// or zeroing the backface Fresnel gave 160-161; 64 transparent and total
// bounces changed nothing). EEVEE was unaffected.
//
// Magnification is dropped. Measured in Cycles at 384 px: with the iris
// 0.4 mm behind the cornea's front (the character's gap) a glass cornea
// (Principled, transmission 1, IOR 1.376) renders the iris at the same
// radius as no cornea (52.3 px both); 3 mm behind, glass magnifies it
// 1.088x (52.2 vs 47.9 px) but blocks the light's shadow rays (126,84,59
// against 161,111,79), and glass made transparent to shadow rays (Light
// Path Is Shadow Ray) gives 1.095x at 172,124,94. A Cycles-only glass
// output would therefore make the two engines disagree on the iris size
// in deep eyes for no gain at the character's gap, so it is not built.
const eyeCorneaNote = "Transparent BSDF mixed with a Glossy BSDF by Fresnel on the outside only: the iris shows through in EEVEE (no ray tracing or light probe needed) and Cycles, " +
	"as bright as with no cornea, with the cornea's reflections of lights and world on top. It does not magnify the iris as a real cornea does (nothing measurable when the iris is under a millimetre behind the cornea, about 9% at 3 mm). Assign it to the cornea object; a light probe inside the cornea is not needed and does not help. " +
	"It has no Principled BSDF, so set_material_pbr does not apply; edit the Fresnel (IOR) and Glossy (Roughness) nodes with blender_set_node."

// createEyeCornea builds the eye_cornea material: Transparent and Glossy
// BSDFs mixed by a Fresnel node that is zero on backfaces, in place of the
// Principled BSDF.
func (s *Server) createEyeCornea(ctx context.Context, req *mcp.CallToolRequest, in createMaterialIn) (any, error) {
	p := in.pbr
	if p.Color != nil || p.Metallic != nil || p.Alpha != nil || p.Emission != nil || p.EmissionStrength != nil ||
		p.Transmission != nil || p.Coat != nil || p.Subsurface != nil || p.SpecularIOR != nil {
		return nil, fmt.Errorf("eye_cornea takes only ior and roughness: the cornea is clear, so colour, metallic, alpha, emission, transmission, coat, subsurface and specular do not apply")
	}
	ior, rough := 1.376, 0.0
	if p.IOR != nil {
		ior = *p.IOR
	}
	if p.Roughness != nil {
		rough = *p.Roughness
	}
	res, err := s.batch(ctx, req, "create material", bridge.Call("bpy.data.materials.new", in.Name), bridge.Get("$0", "name"))
	if err != nil {
		return nil, err
	}
	name, err := nameOf(res[1])
	if err != nil {
		return nil, err
	}
	bsdf, err := s.principled(ctx, req, name)
	if err != nil {
		return nil, err
	}
	tree := matPath(name) + ".node_tree"
	node := func(n string) string { return bridge.Item(tree+".nodes", n) }
	nodes := []struct {
		typ, name string
		x, y      int
		vals      map[string]any
	}{
		{"ShaderNodeFresnel", "Cornea Fresnel", -400, 200, map[string]any{`inputs["IOR"].default_value`: ior}},
		{"ShaderNodeBsdfTransparent", "Cornea Transparent", -400, 0, nil},
		{"ShaderNodeBsdfGlossy", "Cornea Glossy", -400, -150, map[string]any{`inputs["Roughness"].default_value`: rough}},
		{"ShaderNodeNewGeometry", "Cornea Geometry", -650, 350, nil},
		{"ShaderNodeMath", "Cornea Front Only", -400, 350, map[string]any{"operation": "SUBTRACT", "use_clamp": true}},
		{"ShaderNodeMixShader", "Cornea Mix", -150, 0, nil},
	}
	steps := []bridge.Step{bridge.Call(tree+".nodes.remove", bridge.Ref(bsdf))}
	for _, n := range nodes {
		v := map[string]any{"name": n.name, "label": n.name, "location": []int{n.x, n.y}}
		for k, x := range n.vals {
			v[k] = x
		}
		steps = append(steps, bridge.Call(tree+".nodes.new", n.typ), bridge.Set(fmt.Sprintf("$%d", len(steps)), v))
	}
	for _, l := range [][4]string{
		{"Cornea Fresnel", "Fac", "Cornea Front Only", "0"},
		{"Cornea Geometry", "Backfacing", "Cornea Front Only", "1"},
		{"Cornea Front Only", "Value", "Cornea Mix", "0"},
		{"Cornea Transparent", "BSDF", "Cornea Mix", "1"},
		{"Cornea Glossy", "BSDF", "Cornea Mix", "2"},
		{"Cornea Mix", "Shader", "Material Output", "Surface"},
	} {
		steps = append(steps, bridge.Call(tree+".links.new",
			bridge.Ref(socket(node(l[0]), "outputs", l[1])), bridge.Ref(socket(node(l[2]), "inputs", l[3]))))
	}
	// Solid view and Workbench: a faint, nearly clear grey.
	steps = append(steps, bridge.Set(matPath(name), map[string]any{"diffuse_color": []float64{0.8, 0.8, 0.8, 0.1}, "roughness": rough}))
	if _, err := s.batch(ctx, req, "eye cornea nodes", steps...); err != nil {
		return nil, err
	}
	return map[string]any{"created": name, "eye_cornea": map[string]any{"ior": ior, "roughness": rough}, "note": eyeCorneaNote}, nil
}

func (s *Server) registerMaterials() {
	add(s, &mcp.Tool{
		Name:        "blender_list_materials",
		Description: "Every material, with how many objects use it.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ empty) (any, error) {
		res, err := s.batch(ctx, req, "", bridge.List("bpy.data.materials").Props(map[string]string{"name": "name", "users": "users"}))
		if err != nil {
			return nil, err
		}
		return json.RawMessage(res[0]), nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_create_material",
		Description: "Create a node-based PBR material (Principled BSDF), optionally setting colour, metallic, roughness and the rest in the same call. These map straight onto Godot's StandardMaterial3D on glTF export.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in createMaterialIn) (any, error) {
		// Before creating it: a bad value must not leave a half-made
		// material behind.
		if err := in.pbr.validate(); err != nil {
			return nil, err
		}
		if in.EyeCornea {
			return s.createEyeCornea(ctx, req, in)
		}
		res, err := s.batch(ctx, req, "create material",
			bridge.Call("bpy.data.materials.new", in.Name),
			bridge.Get("$0", "name"))
		if err != nil {
			return nil, err
		}
		name, err := nameOf(res[1])
		if err != nil {
			return nil, err
		}
		updated, err := s.applyPBR(ctx, req, name, in.pbr)
		return pbrResult(map[string]any{"created": name, "set": updated}, in.pbr), err
	})

	add(s, &mcp.Tool{
		Name:        "blender_assign_material",
		Description: "Put a material on an object (replacing the first slot by default).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in assignMaterialIn) (any, error) {
		slot := 0
		if in.Slot != nil {
			slot = *in.Slot
		}
		got, err := s.putInSlotAt(ctx, req, in.Object, slot, in.Material)
		return map[string]any{"object": in.Object, "material": in.Material, "slot": got}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_material_color",
		Description: "Set a material's base colour.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in materialColorIn) (any, error) {
		updated, err := s.applyPBR(ctx, req, in.Material, pbr{Color: in.Color})
		return map[string]any{"material": in.Material, "set": updated}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_material_pbr",
		Description: "Set a material's PBR properties: colour, metallic, roughness, alpha, IOR, emission, transmission, coat, subsurface, specular.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in materialPBRIn) (any, error) {
		updated, err := s.applyPBR(ctx, req, in.Material, in.pbr)
		return pbrResult(map[string]any{"material": in.Material, "set": updated}, in.pbr), err
	})
}

// ---------------------------------------------------------------------------
// Node trees: materials, the world, and geometry-node groups
// ---------------------------------------------------------------------------

type treeRef struct {
	Material  string `json:"material,omitempty" jsonschema:"edit this material's nodes"`
	World     bool   `json:"world,omitempty" jsonschema:"edit the scene world's nodes instead"`
	NodeGroup string `json:"node_group,omitempty" jsonschema:"edit this node group (e.g. a geometry-nodes modifier's) instead"`
}

func (t treeRef) path() (string, error) {
	switch {
	case t.Material != "" && !t.World && t.NodeGroup == "":
		return matPath(t.Material) + ".node_tree", nil
	case t.World && t.Material == "" && t.NodeGroup == "":
		return "bpy.context.scene.world.node_tree", nil
	case t.NodeGroup != "" && t.Material == "" && !t.World:
		return bridge.Item("bpy.data.node_groups", t.NodeGroup), nil
	}
	return "", fmt.Errorf("give exactly one of material, world or node_group")
}

type addNodeIn struct {
	treeRef
	Type       string         `json:"type" jsonschema:"node bl_idname, e.g. ShaderNodeTexImage, ShaderNodeTexNoise, ShaderNodeMixRGB, ShaderNodeBump, ShaderNodeNormalMap, ShaderNodeValToRGB (color ramp), ShaderNodeMapping, ShaderNodeTexCoord, GeometryNodeMeshGrid, ..."`
	Name       string         `json:"name,omitempty"`
	Location   []float64      `json:"location,omitempty" jsonschema:"[x, y] in the node editor"`
	Inputs     map[string]any `json:"inputs,omitempty" jsonschema:"input socket name → default value, e.g. {\"Scale\": 5.0}"`
	Properties map[string]any `json:"properties,omitempty" jsonschema:"node properties, e.g. {\"image\": {\"$image\": \"/path/tex.png\"}} for an image texture, {\"blend_type\": \"MULTIPLY\"} for a mix"`
}

type nodeIn struct {
	treeRef
	Node string `json:"node"`
}

type setNodeIn struct {
	treeRef
	Node       string         `json:"node"`
	Inputs     map[string]any `json:"inputs,omitempty" jsonschema:"input socket name → default value"`
	Properties map[string]any `json:"properties,omitempty"`
}

type linkIn struct {
	treeRef
	FromNode   string `json:"from_node"`
	FromSocket string `json:"from_socket" jsonschema:"output socket name (e.g. Color, BSDF, Fac) or index"`
	ToNode     string `json:"to_node"`
	ToSocket   string `json:"to_socket" jsonschema:"input socket name (e.g. Base Color, Normal) or index"`
}

type textureIn struct {
	Material string `json:"material"`
	Image    string `json:"image" jsonschema:"path to the image file"`
	Input    string `json:"input,omitempty" jsonschema:"Principled BSDF input to drive: Base Color (default), Roughness, Metallic, Normal, Alpha, Emission Color"`
}

func socket(node, kind, s string) string {
	if _, err := strconv.Atoi(s); err == nil {
		return node + "." + kind + "[" + s + "]"
	}
	return bridge.Item(node+"."+kind, s)
}

func nodeValues(inputs, props map[string]any) map[string]any {
	vals := map[string]any{}
	for k, v := range props {
		vals[k] = resolveRefs(v)
	}
	for k, v := range inputs {
		// a numeric key is an index: Math and Vector Math name both
		// operands "Value"/"Vector", so only an index reaches the second
		key := bridge.Py(k)
		if _, err := strconv.Atoi(k); err == nil {
			key = k
		}
		vals["inputs["+key+"].default_value"] = resolveRefs(v)
	}
	return vals
}

type sockInfo struct {
	Name       string `json:"name"`
	Identifier string `json:"identifier"`
	Enabled    bool   `json:"enabled"`
}

// pickSocket finds key among a node's sockets: an index, a unique
// identifier (A_Color), or a name. Several nodes reuse a name across data
// types (ShaderNodeMix has float, vector and colour sockets all called "A"),
// and only the ones for the node's current type are enabled, so a name
// picks the enabled socket first.
func pickSocket(socks []sockInfo, key, kind, node string) (int, error) {
	if i, err := strconv.Atoi(key); err == nil {
		if i < 0 || i >= len(socks) {
			return 0, fmt.Errorf("node %q has %d %s; index %d is out of range", node, len(socks), kind, i)
		}
		return i, nil
	}
	for i, sk := range socks {
		if sk.Identifier == key {
			return i, nil
		}
	}
	first := -1
	for i, sk := range socks {
		if sk.Name == key {
			if sk.Enabled {
				return i, nil
			}
			if first < 0 {
				first = i
			}
		}
	}
	if first >= 0 {
		return first, nil
	}
	var names []string
	for _, sk := range socks {
		if sk.Enabled && !slices.Contains(names, sk.Name) {
			names = append(names, sk.Name)
		}
	}
	return 0, fmt.Errorf("node %q has no %s socket %q; it has: %s", node, strings.TrimSuffix(kind, "s"), key, strings.Join(names, ", "))
}

func (s *Server) nodeSockets(ctx context.Context, req *mcp.CallToolRequest, node, kind string) ([]sockInfo, error) {
	res, err := s.batch(ctx, req, "", bridge.List(node+"."+kind, "name", "identifier", "enabled"))
	if err != nil {
		return nil, err
	}
	return decode[[]sockInfo](res[0])
}

// inputValues maps input socket keys to indexed default_value paths on node.
func (s *Server) inputValues(ctx context.Context, req *mcp.CallToolRequest, node, nodeName string, inputs map[string]any) (map[string]any, error) {
	vals := map[string]any{}
	if len(inputs) == 0 {
		return vals, nil
	}
	socks, err := s.nodeSockets(ctx, req, node, "inputs")
	if err != nil {
		return nil, err
	}
	for k, v := range inputs {
		i, err := pickSocket(socks, k, "inputs", nodeName)
		if err != nil {
			return nil, err
		}
		vals[fmt.Sprintf("inputs[%d].default_value", i)] = resolveRefs(v)
	}
	return vals, nil
}

// socketPath resolves key on node to an indexed socket path.
func (s *Server) socketPath(ctx context.Context, req *mcp.CallToolRequest, node, nodeName, kind, key string) (string, error) {
	socks, err := s.nodeSockets(ctx, req, node, kind)
	if err != nil {
		return "", err
	}
	i, err := pickSocket(socks, key, kind, nodeName)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s.%s[%d]", node, kind, i), nil
}

func (s *Server) registerNodes() {
	add(s, &mcp.Tool{
		Name:        "blender_list_nodes",
		Description: "The nodes and links of a material, the world, or a node group.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in treeRef) (any, error) {
		tree, err := in.path()
		if err != nil {
			return nil, err
		}
		res, err := s.batch(ctx, req, "",
			bridge.List(tree+".nodes").Props(map[string]string{"name": "name", "type": "bl_idname", "label": "label", "location": "location"}),
			bridge.List(tree+".links").Props(map[string]string{
				"from_node": "from_node.name", "from_socket": "from_socket.name",
				"to_node": "to_node.name", "to_socket": "to_socket.name",
			}))
		if err != nil {
			return nil, err
		}
		return map[string]any{"nodes": json.RawMessage(res[0]), "links": json.RawMessage(res[1])}, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_get_node",
		Description: "One node's inputs (with values and whether they are linked), outputs and properties.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in nodeIn) (any, error) {
		tree, err := in.path()
		if err != nil {
			return nil, err
		}
		node := bridge.Item(tree+".nodes", in.Node)
		res, err := s.batch(ctx, req, "",
			bridge.Get(node).Props(map[string]string{"name": "name", "type": "bl_idname"}),
			bridge.List(node+".inputs").Props(map[string]string{
				"name": "name", "type": "type", "linked": "is_linked",
				"value": "=getattr(_o, 'default_value', None)",
			}).Depth(2),
			bridge.List(node+".outputs").Props(map[string]string{"name": "name", "type": "type", "linked": "is_linked"}),
		)
		if err != nil {
			return nil, err
		}
		info, err := decode[map[string]any](res[0])
		if err != nil {
			return nil, err
		}
		// A node's own settings, not the ones every node has (name,
		// location, ...).
		props, err := s.rnaProps(ctx, req, node, "bpy.types.Node")
		if err != nil {
			return nil, err
		}
		info["inputs"] = json.RawMessage(res[1])
		info["outputs"] = json.RawMessage(res[2])
		info["properties"] = props
		return info, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_add_node",
		Description: "Add a node to a material, the world or a node group, set its inputs and properties. Wire it up with blender_link_nodes." + refsHelp,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in addNodeIn) (any, error) {
		tree, err := in.path()
		if err != nil {
			return nil, err
		}
		vals := nodeValues(nil, in.Properties)
		if in.Name != "" {
			vals["name"] = in.Name
			vals["label"] = in.Name
		}
		if in.Location != nil {
			vals["location"] = in.Location
		}
		// Properties first: a node's type settings (Mix data_type) decide
		// which of its sockets are enabled, and so which one a name means.
		res, err := s.batch(ctx, req, "add node",
			bridge.Call(tree+".nodes.new", in.Type),
			bridge.Set("$0", vals),
			bridge.Get("$0", "name"))
		if err != nil {
			return nil, err
		}
		name, err := nameOf(res[2])
		if err != nil {
			return nil, err
		}
		if len(in.Inputs) > 0 {
			node := bridge.Item(tree+".nodes", name)
			iv, err := s.inputValues(ctx, req, node, name, in.Inputs)
			if err != nil {
				return nil, err
			}
			if _, err := s.batch(ctx, req, "set node inputs", bridge.Set(node, iv)); err != nil {
				return nil, err
			}
		}
		return map[string]any{"node": name, "type": in.Type}, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_node",
		Description: "Set a node's input values and properties. Inputs are named (the enabled socket wins when several share a name, as on Mix), by identifier (A_Color) or by index." + refsHelp,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in setNodeIn) (any, error) {
		tree, err := in.path()
		if err != nil {
			return nil, err
		}
		node := bridge.Item(tree+".nodes", in.Node)
		if len(in.Properties) > 0 {
			if _, err := s.batch(ctx, req, "set node", bridge.Set(node, nodeValues(nil, in.Properties))); err != nil {
				return nil, err
			}
		}
		if len(in.Inputs) > 0 {
			iv, err := s.inputValues(ctx, req, node, in.Node, in.Inputs)
			if err != nil {
				return nil, err
			}
			if _, err := s.batch(ctx, req, "set node", bridge.Set(node, iv)); err != nil {
				return nil, err
			}
		}
		return map[string]any{"node": in.Node, "inputs": in.Inputs, "properties": in.Properties}, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_link_nodes",
		Description: "Connect an output socket of one node to an input socket of another (replacing whatever drove that input). Sockets are named (the enabled one wins when several share a name), by identifier or by index.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in linkIn) (any, error) {
		tree, err := in.path()
		if err != nil {
			return nil, err
		}
		from, err := s.socketPath(ctx, req, bridge.Item(tree+".nodes", in.FromNode), in.FromNode, "outputs", in.FromSocket)
		if err != nil {
			return nil, err
		}
		to, err := s.socketPath(ctx, req, bridge.Item(tree+".nodes", in.ToNode), in.ToNode, "inputs", in.ToSocket)
		if err != nil {
			return nil, err
		}
		_, err = s.batch(ctx, req, "link nodes", bridge.Call(tree+".links.new", bridge.Ref(from), bridge.Ref(to)))
		return map[string]any{"linked": in.FromNode + "." + in.FromSocket + " → " + in.ToNode + "." + in.ToSocket}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_remove_node",
		Description: "Delete a node (and its links).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in nodeIn) (any, error) {
		tree, err := in.path()
		if err != nil {
			return nil, err
		}
		_, err = s.batch(ctx, req, "remove node", bridge.Call(tree+".nodes.remove", bridge.Ref(bridge.Item(tree+".nodes", in.Node))))
		return map[string]any{"removed": in.Node}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_add_texture",
		Description: "Load an image and wire it into a material's Principled BSDF (base colour by default; normal maps get a Normal Map node and non-colour data). The object needs UVs: see blender_uv_unwrap.",
	}, s.addTexture)
}

// putInSlotAt puts material in object's slot, appending a slot when slot
// is past the end, and returns the slot used.
func (s *Server) putInSlotAt(ctx context.Context, req *mcp.CallToolRequest, object string, slot int, material string) (int, error) {
	obj := bridge.Obj(object)
	res, err := s.batch(ctx, req, "", bridge.Get(obj).Props(map[string]string{"slots": "=len(_o.material_slots)", "has_data": "=_o.data is not None and hasattr(_o.data, 'materials')"}))
	if err != nil {
		return 0, err
	}
	got, err := decode[struct {
		Slots   int  `json:"slots"`
		HasData bool `json:"has_data"`
	}](res[0])
	if err != nil {
		return 0, err
	}
	if !got.HasData {
		return 0, fmt.Errorf("%q cannot hold materials (it is not a mesh, curve or text)", object)
	}
	var step bridge.Step
	switch {
	case slot < 0 || slot >= got.Slots:
		step = bridge.Call(obj+".data.materials.append", bridge.Ref(matPath(material)))
		slot = got.Slots
	default:
		step = bridge.Set(obj+".material_slots["+strconv.Itoa(slot)+"]", map[string]any{"material": bridge.Ref(matPath(material))})
	}
	_, err = s.batch(ctx, req, "assign material", step)
	return slot, err
}

func (s *Server) putInSlot(ctx context.Context, req *mcp.CallToolRequest, object string, slot int, material string) error {
	_, err := s.putInSlotAt(ctx, req, object, slot, material)
	return err
}

func (s *Server) addTexture(ctx context.Context, req *mcp.CallToolRequest, in textureIn) (any, error) {
	node, err := s.principled(ctx, req, in.Material)
	if err != nil {
		return nil, err
	}
	input := in.Input
	if input == "" {
		input = "Base Color"
	}
	// An image texture with no UVs samples one texel everywhere, so the
	// material showed a flat colour and nothing said why.
	unwrapped, err := s.unwrapUsersWithoutUVs(ctx, req, in.Material)
	if err != nil {
		return nil, err
	}
	nodes := matPath(in.Material) + ".node_tree.nodes"
	links := matPath(in.Material) + ".node_tree.links"
	colour := input == "Base Color" || input == "Emission Color"
	steps := []bridge.Step{
		bridge.Call(nodes+".new", "ShaderNodeTexImage"),
		bridge.Set("$0", map[string]any{
			"image":    bridge.Ref("bpy.data.images.load(" + bridge.Py(absPath(in.Image)) + ", check_existing=True)"),
			"location": bridge.Ref("(" + node + ".location.x - 400, " + node + ".location.y)"),
			"label":    input,
		}),
	}
	if !colour {
		// Roughness, metal and normal maps are data, not colour: sRGB
		// decoding would skew every value.
		steps = append(steps, bridge.Set("$0.image", map[string]any{"colorspace_settings.name": "Non-Color"}))
	}
	if strings.EqualFold(input, "Normal") {
		n := len(steps)
		steps = append(steps,
			bridge.Call(nodes+".new", "ShaderNodeNormalMap"),
			bridge.Set(fmt.Sprintf("$%d", n), map[string]any{"location": bridge.Ref("(" + node + ".location.x - 200, " + node + ".location.y - 300)")}),
			bridge.Call(links+".new", bridge.Ref(`$0.outputs["Color"]`), bridge.Ref(fmt.Sprintf(`$%d.inputs["Color"]`, n))),
			bridge.Call(links+".new", bridge.Ref(fmt.Sprintf(`$%d.outputs["Normal"]`, n)), bridge.Ref(node+`.inputs["Normal"]`)),
		)
	} else {
		out := "Color"
		if input == "Alpha" && usesAlpha(in.Image) {
			// An image with real transparency carries its own alpha. A
			// separate mask is grey, or RGB(A) with every pixel opaque: its
			// Alpha output is 1 everywhere, so wiring that made every mask
			// fully opaque.
			out = "Alpha"
		}
		steps = append(steps, bridge.Call(links+".new", bridge.Ref(`$0.outputs[`+bridge.Py(out)+`]`), bridge.Ref(node+".inputs["+bridge.Py(input)+"]")))
	}
	steps = append(steps, bridge.Get("$0", "name"))
	res, err := s.batch(ctx, req, "add texture", steps...)
	if err != nil {
		return nil, err
	}
	name, err := nameOf(res[len(res)-1])
	out := map[string]any{"material": in.Material, "node": name, "drives": input}
	if len(unwrapped) > 0 {
		out["uv_unwrapped"] = unwrapped
	}
	return out, err
}

// unwrapUsersWithoutUVs smart-projects every mesh using material that has
// no UV map, and returns their names.
func (s *Server) unwrapUsersWithoutUVs(ctx context.Context, req *mcp.CallToolRequest, material string) ([]string, error) {
	res, err := s.batch(ctx, req, "", bridge.List("bpy.data.objects").Props(map[string]string{
		"name": "name", "type": "type", "slots": "material_slots",
	}))
	if err != nil {
		return nil, err
	}
	objs, err := decode[[]struct {
		Name  string `json:"name"`
		Type  string `json:"type"`
		Slots []struct {
			Name string `json:"name"`
		} `json:"slots"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	var users []string
	for _, o := range objs {
		if o.Type != "MESH" {
			continue
		}
		for _, sl := range o.Slots {
			if sl.Name == material {
				users = append(users, o.Name)
				break
			}
		}
	}
	return s.ensureUVs(ctx, req, users)
}

// ensureUVs smart-projects those of objects that are meshes with no UV
// map, and returns their names.
func (s *Server) ensureUVs(ctx context.Context, req *mcp.CallToolRequest, objects []string) ([]string, error) {
	return s.unwrapMeshes(ctx, req, objects, false)
}

// unwrapMeshes smart-projects meshes among objects: those with no UV map,
// or all of them when force is set (a modelled UV map can be too stretched
// to bake into: the hill-climb head's put one eye across half the image).
func (s *Server) unwrapMeshes(ctx context.Context, req *mcp.CallToolRequest, objects []string, force bool) ([]string, error) {
	var done []string
	for _, o := range objects {
		res, err := s.batch(ctx, req, "", bridge.Get(bridge.Obj(o)).Props(map[string]string{"type": "type"}))
		if err != nil {
			return nil, err
		}
		kind, err := decode[struct {
			Type string `json:"type"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		if kind.Type != "MESH" {
			continue
		}
		res, err = s.batch(ctx, req, "", bridge.Get(bridge.Obj(o)+".data").Props(map[string]string{"uvs": "uv_layers"}))
		if err != nil {
			return nil, err
		}
		st, err := decode[struct {
			UVs []json.RawMessage `json:"uvs"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		if len(st.UVs) > 0 && !force {
			continue
		}
		// pack_islands after: smart_project alone packed a lone quad into
		// the bottom-left third of UV space (0-0.333 in Blender 5.3, with
		// or without scale_to_bounds), so a third of the texture showed,
		// stretched. Packing fills the square (measured: 0.001-0.999).
		sel := selection(o, nil)
		if _, err := s.batch(ctx, req, "",
			bridge.Op("mesh.select_all", map[string]any{"action": "SELECT"}).Ctx(sel).Mode("EDIT"),
			bridge.Op("uv.smart_project", map[string]any{"angle_limit": 66 * math.Pi / 180, "island_margin": 0.02}).Ctx(sel).Mode("EDIT"),
			bridge.Op("uv.pack_islands", map[string]any{"margin": 0.01, "rotate": false}).Ctx(sel).Mode("EDIT"),
		); err != nil {
			return nil, fmt.Errorf("unwrapping %s, which has no UVs: %w", o, err)
		}
		done = append(done, o)
	}
	return done, nil
}

// usesAlpha reports whether the image file has any pixel that is not fully
// opaque. Files Go cannot decode (EXR, TGA and so on) count as using it,
// which was the behaviour before.
func usesAlpha(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return true
	}
	if o, ok := img.(interface{ Opaque() bool }); ok {
		return !o.Opaque()
	}
	return true
}

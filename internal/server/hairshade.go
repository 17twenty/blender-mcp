package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// hairShading asks blender_hair_strands to build the groom's material.
// The groom is mesh ribbons, not curves, so the Principled Hair BSDF
// (curves only in Cycles) does not apply: the highlight comes from an
// anisotropic Principled BSDF whose tangent is the HairUV map's.
type hairShading struct {
	BaseColor          []float64 `json:"base_color,omitempty" jsonschema:"linear RGB of the hair (default brown [0.065, 0.045, 0.03])"`
	Roughness          *float64  `json:"roughness,omitempty" jsonschema:"specular roughness, 0-1 (default 0.3)"`
	Anisotropic        *float64  `json:"anisotropic,omitempty" jsonschema:"how far the highlight stretches into a band across the strands, 0-1 (default 0.9; 0 gives a round highlight)"`
	StrandVariation    *float64  `json:"strand_variation,omitempty" jsonschema:"per-strand brightness spread, +/- this fraction, 0-0.5 (default 0.3)"`
	HueVariation       *float64  `json:"hue_variation,omitempty" jsonschema:"per-strand hue spread, +/- this share of the colour wheel, 0-0.1 (default 0.01)"`
	RoughnessVariation *float64  `json:"roughness_variation,omitempty" jsonschema:"per-strand roughness spread, +/- this, 0-0.5 (default 0.05)"`
	RootValue          *float64  `json:"root_value,omitempty" jsonschema:"brightness multiplier at the root, 0-2 (default 0.7: roots darker)"`
	TipValue           *float64  `json:"tip_value,omitempty" jsonschema:"brightness multiplier at the tip, 0-2 (default 1.1: tips lighter)"`
	EeveeValue         *float64  `json:"eevee_value,omitempty" jsonschema:"EEVEE only: brightness multiplier on the EEVEE output, 0-2 (default 0.8; EEVEE does not shadow strand on strand, so hair renders lighter there than in Cycles; raise it for sparse or thin hair, lower it for dense)"`
	EeveeSpecular      *float64  `json:"eevee_specular,omitempty" jsonschema:"EEVEE only: Specular IOR Level of the EEVEE output, 0-1 (default 0.3; EEVEE has no anisotropy, so the sheen is round and spread over the groom rather than a band)"`
}

// hairPrefix names the nodes the tool adds, so they read as its own.
const hairPrefix = "Hair "

func orDefault(p *float64, d float64) float64 {
	if p == nil {
		return d
	}
	return *p
}

// hairGraph plans the shading nodes and links, and the values for the
// Principled BSDF (linked by the caller under the name "BSDF").
func hairGraph(sh hairShading) (nodes []projNode, links []projLink, bsdf map[string]any, err error) {
	base := sh.BaseColor
	if base == nil {
		base = []float64{0.065, 0.045, 0.03}
	}
	if len(base) != 3 {
		return nil, nil, nil, fmt.Errorf("shading.base_color must be linear [r, g, b], got %v", base)
	}
	rough := orDefault(sh.Roughness, 0.3)
	aniso := orDefault(sh.Anisotropic, 0.9)
	sv := orDefault(sh.StrandVariation, 0.3)
	hv := orDefault(sh.HueVariation, 0.01)
	rv := orDefault(sh.RoughnessVariation, 0.05)
	root := orDefault(sh.RootValue, 0.7)
	tip := orDefault(sh.TipValue, 1.1)
	// The EEVEE branch's brightness and Specular IOR Level (Principled
	// default 0.5): the defaults make its mean colour match the Cycles
	// branch's on the hair shading EEVEE test scene and on a character.
	eeveeValue := orDefault(sh.EeveeValue, 0.8)
	eeveeSpecular := orDefault(sh.EeveeSpecular, 0.3)
	for _, c := range []struct {
		name      string
		v, lo, hi float64
	}{
		{"roughness", rough, 0, 1}, {"anisotropic", aniso, 0, 1}, {"strand_variation", sv, 0, 0.5},
		{"hue_variation", hv, 0, 0.1}, {"roughness_variation", rv, 0, 0.5}, {"root_value", root, 0, 2}, {"tip_value", tip, 0, 2},
		{"eevee_value", eeveeValue, 0, 2}, {"eevee_specular", eeveeSpecular, 0, 1},
	} {
		if c.v < c.lo || c.v > c.hi {
			return nil, nil, nil, fmt.Errorf("shading.%s must be %g-%g, got %g", c.name, c.lo, c.hi, c.v)
		}
	}
	node := func(name, typ string, inputs, props map[string]any) {
		nodes = append(nodes, projNode{hairPrefix + name, typ, nodeValues(inputs, props)})
	}
	link := func(from, o, to, i string) {
		links = append(links, projLink{hairPrefix + from, o, hairPrefix + to, i})
	}
	node("Strand", "ShaderNodeAttribute", nil, map[string]any{"attribute_name": "hair_strand"})
	node("Root Tip", "ShaderNodeAttribute", nil, map[string]any{"attribute_name": "hair_root_tip"})
	// spread maps a 0..1 attribute onto [lo, hi].
	spread := func(name, from string, lo, hi float64, invert bool) {
		fmin, fmax := 0.0, 1.0
		if invert { // decorrelates roughness from brightness on one random
			fmin, fmax = 1, 0
		}
		node(name, "ShaderNodeMapRange", map[string]any{"From Min": fmin, "From Max": fmax, "To Min": lo, "To Max": hi}, nil)
		link(from, "Fac", name, "Value")
	}
	spread("Strand Value", "Strand", 1-sv, 1+sv, false)
	spread("Strand Hue", "Strand", 0.5-hv, 0.5+hv, false)
	spread("Length Value", "Root Tip", root, tip, false)
	spread("Strand Roughness", "Strand", max(0, rough-rv), min(1, rough+rv), true)
	node("Value", "ShaderNodeMath", nil, map[string]any{"operation": "MULTIPLY"})
	link("Strand Value", "Result", "Value", "0")
	link("Length Value", "Result", "Value", "1")
	node("Colour", "ShaderNodeHueSaturation", map[string]any{"Color": []float64{base[0], base[1], base[2], 1}}, nil)
	link("Strand Hue", "Result", "Colour", "Hue")
	link("Value", "Value", "Colour", "Value")
	// The HairUV tangent runs along U, across the ribbon; with rotation 0
	// the Principled BSDF then stretches the highlight across the strands
	// into a band, as on real straight hair (measured in the hair
	// shading test: rotation 0.25 streaks it along the strands instead).
	node("Tangent", "ShaderNodeTangent", nil, map[string]any{"direction_type": "UV_MAP", "uv_map": "HairUV"})
	link("Colour", "Color", "BSDF", "Base Color")
	link("Strand Roughness", "Result", "BSDF", "Roughness")
	link("Tangent", "Tangent", "BSDF", "Tangent")
	// EEVEE has no anisotropic GGX (Anisotropic and Tangent change nothing
	// there) and its shadow maps cannot shade one ribbon from the next, so
	// the graph above renders lighter and greyer in it than in Cycles: an
	// isotropic sheen over the whole groom instead of a band, on diffuse
	// that is never shadowed between strands. The Cycles output above is
	// kept for Cycles only; EEVEE gets its own BSDF on the same colour with
	// the brightness and the specular scaled down (eevee_value, eevee_specular)
	// to match Cycles' mean colour (measured in the hair shading EEVEE test
	// and on a character).
	node("EEVEE Value", "ShaderNodeMath", map[string]any{"1": eeveeValue}, map[string]any{"operation": "MULTIPLY"})
	link("Value", "Value", "EEVEE Value", "0")
	node("EEVEE Colour", "ShaderNodeHueSaturation", map[string]any{"Color": []float64{base[0], base[1], base[2], 1}}, nil)
	link("Strand Hue", "Result", "EEVEE Colour", "Hue")
	link("EEVEE Value", "Value", "EEVEE Colour", "Value")
	node("EEVEE BSDF", "ShaderNodeBsdfPrincipled", map[string]any{"IOR": 1.55, "Specular IOR Level": eeveeSpecular}, nil)
	link("EEVEE Colour", "Color", "EEVEE BSDF", "Base Color")
	link("Strand Roughness", "Result", "EEVEE BSDF", "Roughness")
	node("EEVEE Output", "ShaderNodeOutputMaterial", nil, map[string]any{"target": "EEVEE"})
	link("EEVEE BSDF", "BSDF", "EEVEE Output", "Surface")
	bsdf = nodeValues(map[string]any{"Anisotropic": aniso, "Anisotropic Rotation": 0.0, "IOR": 1.55}, nil)
	return nodes, links, bsdf, nil
}

// buildHairMaterial creates the material named name (Blender may suffix
// it) and wires the hair graph into its Principled BSDF.
func (s *Server) buildHairMaterial(ctx context.Context, req *mcp.CallToolRequest, name string, sh hairShading) (string, error) {
	nodes, links, vals, err := hairGraph(sh)
	if err != nil {
		return "", err
	}
	res, err := s.batch(ctx, req, "hair material", bridge.Call("bpy.data.materials.new", name), bridge.Get("$0", "name"))
	if err != nil {
		return "", err
	}
	if name, err = nameOf(res[1]); err != nil {
		return "", err
	}
	bsdf, err := s.principled(ctx, req, name)
	if err != nil {
		return "", err
	}
	tree := matPath(name) + ".node_tree"
	// The Principled BSDF's output node renders Cycles only; hairGraph
	// adds the EEVEE one.
	steps := []bridge.Step{bridge.Set(bsdf, vals), bridge.Set(bsdf+".outputs[0].links[0].to_node", map[string]any{"target": "CYCLES"})}
	for i, n := range nodes {
		idx := len(steps)
		v := map[string]any{"name": n.Name, "label": strings.TrimPrefix(n.Name, hairPrefix),
			"location": bridge.Ref(fmt.Sprintf("(%s.location.x - %d, %s.location.y - %d)", bsdf, 900-220*(i/4), bsdf, 250*(i%4)))}
		for k, x := range n.Values {
			v[k] = x
		}
		steps = append(steps, bridge.Call(tree+".nodes.new", n.Type), bridge.Set(fmt.Sprintf("$%d", idx), v))
	}
	for _, l := range links {
		to := bsdf
		if l.To != hairPrefix+"BSDF" {
			to = bridge.Item(tree+".nodes", l.To)
		}
		steps = append(steps, bridge.Call(tree+".links.new",
			bridge.Ref(socket(bridge.Item(tree+".nodes", l.From), "outputs", l.Out)),
			bridge.Ref(socket(to, "inputs", l.In))))
	}
	if _, err := s.batch(ctx, req, "hair material nodes", steps...); err != nil {
		return "", err
	}
	return name, nil
}

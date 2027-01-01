package server

import (
	"context"
	"fmt"
	"math"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/hair"
)

type hairIn struct {
	Name     string       `json:"name"`
	Material string       `json:"material,omitempty" jsonschema:"existing material to assign; it can read the per-vertex attributes hair_root_tip (0 root to 1 tip) and hair_strand (random per strand) with an Attribute node. With shading, the name for the new material instead (default '<name> Hair')"`
	Shading  *hairShading `json:"shading,omitempty" jsonschema:"build a hair material for this groom (and assign it) instead of using an existing one: anisotropic highlight banded across the strands, per-strand colour and roughness variation, darker roots. Give {} for the brown defaults; reuse the returned material on further layers"`
	hair.Params
}

func (s *Server) registerHair() {
	add(s, &mcp.Tool{
		Name: "blender_hair_strands",
		Description: "Grow mesh hair: tapered ribbon strands rooted on a skull ellipsoid above a hairline, combed away from a parting, " +
			"falling under gravity, clumped and frizzed, kept out of the skull and of collider ellipsoids (neck, shoulders, back). " +
			"Fit skull to the head mesh (blender_measure). For volume, call it more than once: a short dense under-layer, then longer top layers. " +
			"Hairline heights are world Z: front_z at the forehead, side_z at the temples, back_z at the nape. " +
			"cut_z gives a clean hemline (grow strands longer than it); front_length and side_length shorten the strands toward the face " +
			"(length is then the nape's; a shortened strand follows the path a full-length one would and ends sooner), so face-framing strands do not hang down the front. " +
			"part_cover lets a share of the strands beside the parting (part_cover_fraction, default 0.2) comb over it, so a thin parting still shows. " +
			"The mesh gets a HairUV map (U across each strand, V root to tip) for anisotropic shading along the strand. " +
			"shading builds that material: a Principled BSDF made anisotropic on the HairUV tangent, so under a key light Cycles draws the thin highlight band across the strands that straight hair has " +
			"(a plain Principled gives a round, blotchy highlight), with per-strand brightness, hue and roughness from hair_strand and root-to-tip shading from hair_root_tip. " +
			"(The Principled Hair BSDF needs curves, and this groom is mesh ribbons.) " +
			"Defaults: count 4000, segments 16, width 0.0012, taper 0.2, gravity 0.5. Seeded, so the same call gives the same groom.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in hairIn) (any, error) {
		if in.Name == "" {
			return nil, fmt.Errorf("name is required")
		}
		if in.Shading != nil { // bad shading fails before the mesh is built
			if _, _, _, err := hairGraph(*in.Shading); err != nil {
				return nil, err
			}
		}
		g, err := hair.Generate(in.Params)
		if err != nil {
			return nil, err
		}
		verts := make([][]float64, len(g.Verts))
		for i, v := range g.Verts {
			verts[i] = []float64{round5(v[0]), round5(v[1]), round5(v[2])}
		}
		faces := make([][]int, len(g.Faces))
		for i, f := range g.Faces {
			faces[i] = f[:]
		}
		info, err := s.buildMesh(ctx, req, "hair strands", createMeshIn{Name: in.Name, Vertices: verts, Faces: faces, Smooth: true})
		if err != nil {
			return nil, err
		}
		name := in.Name
		if m, ok := info.(map[string]any); ok {
			if n, ok := m["name"].(string); ok {
				name = n
			}
		}
		me := bridge.Obj(name) + ".data"
		material := in.Material
		if in.Shading != nil {
			if material == "" {
				material = name + " Hair"
			}
			if material, err = s.buildHairMaterial(ctx, req, material, *in.Shading); err != nil {
				return nil, err
			}
		}
		// UV along each strand: U 0..1 across the ribbon, V 0 at the root
		// to 1 at the tip, one entry per face corner. With no tangent along
		// the strand the shader could not be anisotropic, and the hair
		// showed one broad plastic highlight down the back.
		uv := make([]float32, 0, len(g.Faces)*8)
		for _, f := range g.Faces {
			for _, v := range f {
				uv = append(uv, float32(v%2), g.RootTip[v])
			}
		}
		steps := []bridge.Step{
			bridge.Call(me+".attributes.new", "hair_root_tip", "FLOAT", "POINT"),
			bridge.Call("$0.data.foreach_set", "value", g.RootTip),
			bridge.Call(me+".attributes.new", "hair_strand", "FLOAT", "POINT"),
			bridge.Call("$2.data.foreach_set", "value", g.Strand),
			bridge.Call(me + ".uv_layers.new").KW(map[string]any{"name": "HairUV"}),
			bridge.Call("$4.data.foreach_set", "uv", uv),
		}
		if material != "" {
			steps = append(steps, bridge.Call(me+".materials.append", bridge.Ref(bridge.Item("bpy.data.materials", material))))
		}
		if _, err := s.batch(ctx, req, "hair attributes", steps...); err != nil {
			return nil, err
		}
		return map[string]any{"name": name, "strands": g.Strands, "vertices": len(g.Verts), "faces": len(g.Faces),
			"attributes": []string{"hair_root_tip", "hair_strand"}, "uv_map": "HairUV", "material": material}, nil
	})
}

func round5(v float64) float64 { return math.Round(v*1e5) / 1e5 }

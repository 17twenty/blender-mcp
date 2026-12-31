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
	Name     string `json:"name"`
	Material string `json:"material,omitempty" jsonschema:"existing material to assign; it can read the per-vertex attributes hair_root_tip (0 root to 1 tip) and hair_strand (random per strand) with an Attribute node"`
	hair.Params
}

func (s *Server) registerHair() {
	add(s, &mcp.Tool{
		Name: "blender_hair_strands",
		Description: "Grow mesh hair: tapered ribbon strands rooted on a skull ellipsoid above a hairline, combed away from a parting, " +
			"falling under gravity, clumped and frizzed, kept out of the skull and of collider ellipsoids (neck, shoulders, back). " +
			"Fit skull to the head mesh (blender_measure). For volume, call it more than once: a short dense under-layer, then longer top layers. " +
			"Hairline heights are world Z: front_z at the forehead, side_z at the temples, back_z at the nape. " +
			"Defaults: count 4000, segments 16, width 0.0012, taper 0.2, gravity 0.5. Seeded, so the same call gives the same groom.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in hairIn) (any, error) {
		if in.Name == "" {
			return nil, fmt.Errorf("name is required")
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
		steps := []bridge.Step{
			bridge.Call(me+".attributes.new", "hair_root_tip", "FLOAT", "POINT"),
			bridge.Call("$0.data.foreach_set", "value", g.RootTip),
			bridge.Call(me+".attributes.new", "hair_strand", "FLOAT", "POINT"),
			bridge.Call("$2.data.foreach_set", "value", g.Strand),
		}
		if in.Material != "" {
			steps = append(steps, bridge.Call(me+".materials.append", bridge.Ref(bridge.Item("bpy.data.materials", in.Material))))
		}
		if _, err := s.batch(ctx, req, "hair attributes", steps...); err != nil {
			return nil, err
		}
		return map[string]any{"name": name, "strands": g.Strands, "vertices": len(g.Verts), "faces": len(g.Faces),
			"attributes": []string{"hair_root_tip", "hair_strand"}, "material": in.Material}, nil
	})
}

func round5(v float64) float64 { return math.Round(v*1e5) / 1e5 }

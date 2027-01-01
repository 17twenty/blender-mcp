package server

import (
	"context"
	"fmt"
	"math"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/deform"
)

type softDeformIn struct {
	Object string      `json:"object"`
	Ops    []deform.Op `json:"ops" jsonschema:"soft edits applied in order, regions in world space"`
}

// affineInverse inverts a 4x4 row-major affine matrix (rotation, scale,
// shear and translation; no projection).
func affineInverse(m [4][4]float64) ([4][4]float64, error) {
	a := [3][3]float64{{m[0][0], m[0][1], m[0][2]}, {m[1][0], m[1][1], m[1][2]}, {m[2][0], m[2][1], m[2][2]}}
	det := a[0][0]*(a[1][1]*a[2][2]-a[1][2]*a[2][1]) - a[0][1]*(a[1][0]*a[2][2]-a[1][2]*a[2][0]) + a[0][2]*(a[1][0]*a[2][1]-a[1][1]*a[2][0])
	if math.Abs(det) < 1e-12 {
		return m, fmt.Errorf("the object's transform is singular (a zero scale), so its vertices cannot be edited in world space")
	}
	var inv [4][4]float64
	inv[0][0] = (a[1][1]*a[2][2] - a[1][2]*a[2][1]) / det
	inv[0][1] = (a[0][2]*a[2][1] - a[0][1]*a[2][2]) / det
	inv[0][2] = (a[0][1]*a[1][2] - a[0][2]*a[1][1]) / det
	inv[1][0] = (a[1][2]*a[2][0] - a[1][0]*a[2][2]) / det
	inv[1][1] = (a[0][0]*a[2][2] - a[0][2]*a[2][0]) / det
	inv[1][2] = (a[0][2]*a[1][0] - a[0][0]*a[1][2]) / det
	inv[2][0] = (a[1][0]*a[2][1] - a[1][1]*a[2][0]) / det
	inv[2][1] = (a[0][1]*a[2][0] - a[0][0]*a[2][1]) / det
	inv[2][2] = (a[0][0]*a[1][1] - a[0][1]*a[1][0]) / det
	for i := range 3 {
		inv[i][3] = -(inv[i][0]*m[0][3] + inv[i][1]*m[1][3] + inv[i][2]*m[2][3])
	}
	inv[3][3] = 1
	return inv, nil
}

func xform(m [4][4]float64, p []float64) {
	x, y, z := p[0], p[1], p[2]
	for i := range 3 {
		p[i] = m[i][0]*x + m[i][1]*y + m[i][2]*z + m[i][3]
	}
}

// worldNormals takes per-vertex object-space normals to world space (by the
// inverse transpose of the object's matrix, so a squashed object's normals
// stay perpendicular to its surface), as unit vectors.
func worldNormals(inv [4][4]float64, n32 []float32) []float64 {
	out := make([]float64, len(n32))
	for i := 0; i+2 < len(n32); i += 3 {
		var l float64
		for r := range 3 {
			out[i+r] = inv[0][r]*float64(n32[i]) + inv[1][r]*float64(n32[i+1]) + inv[2][r]*float64(n32[i+2])
			l += out[i+r] * out[i+r]
		}
		if l = math.Sqrt(l); l > 0 {
			for r := range 3 {
				out[i+r] /= l
			}
		}
	}
	return out
}

func (s *Server) registerSoftDeform() {
	add(s, &mcp.Tool{
		Name: "blender_soft_deform",
		Description: "Reshape a mesh like proportional editing: move (offset), scale, rotate (about a pivot, by the angle x each vertex's falloff weight) or smooth the vertices inside a soft spherical or ellipsoidal region, " +
			"with a falloff to its edge; mirror_x applies the same edit on both sides. Use it to sculpt existing geometry, " +
			"e.g. round a face (widen the cheeks, shorten the chin, narrow the nose) instead of rebuilding the mesh, " +
			"or smooth away a hard step or crease (where a forearm meets a hand) while keeping the limb's girth. Vertices outside every region are left exactly as they were. " +
			"Regions are in world space; edits apply to the base mesh, under its modifiers. One Ctrl-Z undoes the call.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in softDeformIn) (any, error) {
		if len(in.Ops) == 0 {
			return nil, fmt.Errorf("ops: give at least one edit")
		}
		obj := bridge.Obj(in.Object)
		res, err := s.batch(ctx, req, "", bridge.Get(obj, "type", "matrix_world").Depth(3))
		if err != nil {
			return nil, err
		}
		info, err := decode[struct {
			Type string      `json:"type"`
			MW   [][]float64 `json:"matrix_world"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		if info.Type != "MESH" {
			return nil, fmt.Errorf("%q is a %s; soft_deform edits meshes", in.Object, info.Type)
		}
		var mw [4][4]float64
		for i := 0; i < 4 && i < len(info.MW); i++ {
			copy(mw[i][:], info.MW[i])
		}
		inv, err := affineInverse(mw)
		if err != nil {
			return nil, err
		}
		smoothing := false
		for _, op := range in.Ops {
			smoothing = smoothing || op.Smooth != 0
		}
		cmds := []bridge.Step{bridge.Array(obj+".data.vertices", "co", 3, "float")}
		if smoothing {
			cmds = append(cmds,
				bridge.Array(obj+".data.edges", "vertices", 2, "int"),
				bridge.Array(obj+".data.vertices", "normal", 3, "float"))
		}
		res, err = s.batch(ctx, req, "", cmds...)
		if err != nil {
			return nil, err
		}
		f32, err := decodeFloats(res[0])
		if err != nil {
			return nil, err
		}
		co := make([]float64, len(f32))
		for i, v := range f32 {
			co[i] = float64(v)
		}
		for i := 0; i < len(co); i += 3 {
			xform(mw, co[i:i+3])
		}
		var topo *deform.Topology
		if smoothing {
			topo = &deform.Topology{}
			if topo.Edges, err = decodeInts(res[1]); err != nil {
				return nil, err
			}
			n32, err := decodeFloats(res[2])
			if err != nil {
				return nil, err
			}
			topo.Normals = worldNormals(inv, n32)
		}
		world := append([]float64(nil), co...)
		moved, most, err := deform.Apply(co, topo, in.Ops)
		if err != nil {
			return nil, err
		}
		// A vertex no op moved keeps its exact float32 coordinates rather
		// than taking the round trip through the world transform.
		out := append([]float32(nil), f32...)
		for i := 0; i < len(co); i += 3 {
			p := co[i : i+3]
			if p[0] == world[i] && p[1] == world[i+1] && p[2] == world[i+2] {
				continue
			}
			xform(inv, p)
			for k := range 3 {
				out[i+k] = float32(p[k])
			}
		}
		if _, err := s.batch(ctx, req, "soft deform",
			bridge.Call(obj+".data.vertices.foreach_set", "co", out),
			bridge.Call(obj+".data.update")); err != nil {
			return nil, err
		}
		return map[string]any{"object": in.Object, "vertices": len(co) / 3, "moved": moved, "largest_move": math.Round(most*1e5) / 1e5}, nil
	})
}

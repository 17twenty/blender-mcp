package server

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// buildMesh links a new mesh object made from raw geometry and returns its
// info. create_mesh and the tools that compute geometry in Go share it.
func (s *Server) buildMesh(ctx context.Context, req *mcp.CallToolRequest, label string, in createMeshIn) (any, error) {
	edges, faces := in.Edges, in.Faces
	if edges == nil {
		edges = [][]int{}
	}
	if faces == nil {
		faces = [][]int{}
	}
	steps := []bridge.Step{
		bridge.Call("bpy.data.meshes.new", in.Name),
		bridge.Call("$0.from_pydata", in.Vertices, edges, faces),
		bridge.Call("$0.validate"),
		bridge.Call("bpy.data.objects.new", in.Name, bridge.Ref("$0")),
		bridge.Call("bpy.context.collection.objects.link", bridge.Ref("$3")),
	}
	if in.Location != nil {
		steps = append(steps, bridge.Set("$3", map[string]any{"location": in.Location}))
	}
	if in.Smooth {
		steps = append(steps, bridge.Call("$0.shade_smooth"))
	}
	steps = append(steps, bridge.Get("$3", "name"))
	res, err := s.batch(ctx, req, label, steps...)
	if err != nil {
		return nil, err
	}
	name, err := nameOf(res[len(res)-1])
	if err != nil {
		return nil, err
	}
	return s.objectInfo(ctx, req, name)
}

type loftRing struct {
	Points     [][]float64 `json:"points,omitempty" jsonschema:"the ring as explicit [[x, y, z], ...]; every ring must then have the same count"`
	Center     []float64   `json:"center,omitempty" jsonschema:"[x, y, z]: centre of a superellipse ring (use instead of points)"`
	Width      float64     `json:"width,omitempty" jsonschema:"full size across the ring's first axis: X for axis Z or Y, Y for axis X"`
	Depth      float64     `json:"depth,omitempty" jsonschema:"full size across its second axis: Y for axis Z, Z for axis X or Y"`
	Squareness float64     `json:"squareness,omitempty" jsonschema:"superellipse exponent: 2 is an ellipse (default), 3 to 5 a rounded box like a torso, 1 a diamond"`
}

type loftIn struct {
	Name     string     `json:"name"`
	Rings    []loftRing `json:"rings" jsonschema:"cross-sections in order along the shape, at least 2 (e.g. hips to shoulders, or shoulder to wrist)"`
	Axis     string     `json:"axis,omitempty" jsonschema:"X, Y or Z (default Z): the axis superellipse rings are stacked along; they lie flat across it"`
	Segments int        `json:"segments,omitempty" jsonschema:"points per superellipse ring (default 32)"`
	Open     bool       `json:"open,omitempty" jsonschema:"rings are open curves, making a sheet rather than a tube"`
	CapStart bool       `json:"cap_start,omitempty" jsonschema:"close the first ring with a fan of triangles"`
	CapEnd   bool       `json:"cap_end,omitempty" jsonschema:"close the last ring"`
	Smooth   bool       `json:"smooth,omitempty" jsonschema:"smooth shading"`
	Location []float64  `json:"location,omitempty"`
}

// loftMesh skins rings into quads, ring i to ring i+1. It is the maths the
// T-pose build had to do in outside numpy (geo.py `loft` and `se`) before
// create_mesh, which an agent with only this server could not.
func loftMesh(in loftIn) (verts [][]float64, faces [][]int, err error) {
	if len(in.Rings) < 2 {
		return nil, nil, fmt.Errorf("at least 2 rings are needed, got %d", len(in.Rings))
	}
	segs := in.Segments
	if segs == 0 {
		segs = 32
	}
	if segs < 3 || segs > 4096 {
		return nil, nil, fmt.Errorf("segments must be 3 to 4096, got %d", segs)
	}
	// e1, e2 span the ring's plane; e1 is "width", e2 "depth".
	var e1, e2 [3]float64
	switch strings.ToUpper(in.Axis) {
	case "", "Z":
		e1, e2 = [3]float64{1, 0, 0}, [3]float64{0, 1, 0}
	case "X":
		e1, e2 = [3]float64{0, 1, 0}, [3]float64{0, 0, 1}
	case "Y":
		e1, e2 = [3]float64{1, 0, 0}, [3]float64{0, 0, 1}
	default:
		return nil, nil, fmt.Errorf("axis must be X, Y or Z, got %q", in.Axis)
	}

	rings := make([][][3]float64, len(in.Rings))
	for i, r := range in.Rings {
		switch {
		case r.Points != nil && r.Center != nil:
			return nil, nil, fmt.Errorf("ring %d: give points or center, not both", i)
		case r.Points != nil:
			for j, p := range r.Points {
				if len(p) != 3 {
					return nil, nil, fmt.Errorf("ring %d point %d: want [x, y, z], got %v", i, j, p)
				}
				rings[i] = append(rings[i], [3]float64{p[0], p[1], p[2]})
			}
		case r.Center != nil:
			if len(r.Center) != 3 {
				return nil, nil, fmt.Errorf("ring %d: center must be [x, y, z]", i)
			}
			if r.Width < 0 || r.Depth < 0 {
				return nil, nil, fmt.Errorf("ring %d: width and depth must not be negative", i)
			}
			n := r.Squareness
			if n == 0 {
				n = 2
			}
			if n < 0.1 || n > 100 {
				return nil, nil, fmt.Errorf("ring %d: squareness must be 0.1 to 100, got %g", i, n)
			}
			rings[i] = superellipse([3]float64{r.Center[0], r.Center[1], r.Center[2]}, e1, e2, r.Width/2, r.Depth/2, n, segs, in.Open)
		default:
			return nil, nil, fmt.Errorf("ring %d: give points, or center with width and depth", i)
		}
	}
	m := len(rings[0])
	for i, r := range rings {
		if len(r) != m {
			return nil, nil, fmt.Errorf("ring %d has %d points but ring 0 has %d: every ring needs the same count (superellipse rings have segments points)", i, len(r), m)
		}
	}
	if m < 2 || (!in.Open && m < 3) {
		return nil, nil, fmt.Errorf("rings need at least %d points", map[bool]int{true: 2, false: 3}[in.Open])
	}
	if in.Open && (in.CapStart || in.CapEnd) {
		return nil, nil, fmt.Errorf("an open loft has no ends to cap")
	}

	// Wind each ring anticlockwise about the direction the rings advance,
	// so the faces point outwards whatever order the agent listed the rings
	// in (and whichever way it walked round each ring). An open strip has no
	// inside, so it is left as given.
	if !in.Open {
		dir := sub(centroid(rings[len(rings)-1]), centroid(rings[0]))
		if norm(dir) == 0 {
			dir = newell(rings[0])
		}
		for _, r := range rings {
			if dot(newell(r), dir) < 0 {
				// Keep point 0 where it is: a plain reverse shifts every
				// point by one against the next ring and twists the skin.
				for a, b := 1, len(r)-1; a < b; a, b = a+1, b-1 {
					r[a], r[b] = r[b], r[a]
				}
			}
		}
	}

	for _, r := range rings {
		for _, p := range r {
			verts = append(verts, []float64{p[0], p[1], p[2]})
		}
	}
	around := m
	if in.Open {
		around = m - 1
	}
	for i := 0; i+1 < len(rings); i++ {
		for j := 0; j < around; j++ {
			k := (j + 1) % m
			faces = append(faces, []int{i*m + j, i*m + k, (i+1)*m + k, (i+1)*m + j})
		}
	}
	for _, c := range []struct {
		on   bool
		ring int
		flip bool
	}{{in.CapStart, 0, true}, {in.CapEnd, len(rings) - 1, false}} {
		if !c.on {
			continue
		}
		cen := centroid(rings[c.ring])
		q := len(verts)
		verts = append(verts, []float64{cen[0], cen[1], cen[2]})
		base := c.ring * m
		for j := 0; j < m; j++ {
			a, b := base+j, base+(j+1)%m
			if c.flip {
				a, b = b, a
			}
			faces = append(faces, []int{q, a, b})
		}
	}
	return verts, faces, nil
}

// superellipse samples |u/a|^n + |v/b|^n = 1, anticlockwise from +e1.
func superellipse(c, e1, e2 [3]float64, a, b, n float64, segs int, open bool) [][3]float64 {
	pts := make([][3]float64, segs)
	div := float64(segs)
	if open {
		div = float64(segs - 1) // an open curve runs the full turn, end to end
	}
	for j := range pts {
		t := 2 * math.Pi * float64(j) / div
		u := a * signedPow(math.Cos(t), 2/n)
		v := b * signedPow(math.Sin(t), 2/n)
		for k := 0; k < 3; k++ {
			pts[j][k] = c[k] + u*e1[k] + v*e2[k]
		}
	}
	return pts
}

func signedPow(x, p float64) float64 {
	return math.Copysign(math.Pow(math.Abs(x), p), x)
}

func centroid(r [][3]float64) [3]float64 {
	var c [3]float64
	for _, p := range r {
		for k := range c {
			c[k] += p[k] / float64(len(r))
		}
	}
	return c
}

// newell is the area-weighted normal of a closed polygon, which stays
// meaningful for the non-planar rings an agent may pass as points.
func newell(r [][3]float64) [3]float64 {
	var n [3]float64
	for i, p := range r {
		q := r[(i+1)%len(r)]
		n[0] += (p[1] - q[1]) * (p[2] + q[2])
		n[1] += (p[2] - q[2]) * (p[0] + q[0])
		n[2] += (p[0] - q[0]) * (p[1] + q[1])
	}
	return n
}

func sub(a, b [3]float64) [3]float64 { return [3]float64{a[0] - b[0], a[1] - b[1], a[2] - b[2]} }
func dot(a, b [3]float64) float64    { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
func norm(a [3]float64) float64      { return math.Sqrt(dot(a, a)) }

func (s *Server) registerLoft() {
	add(s, &mcp.Tool{
		Name: "blender_loft",
		Description: "Skin a mesh through cross-sections: torsos, limbs, sleeves, necks, bottles, hulls. " +
			"Give each ring as a superellipse (center, width, depth, squareness) or as explicit points. " +
			"Faces point outwards whichever order the rings are in; cap the ends to close the solid.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in loftIn) (any, error) {
		if in.Name == "" {
			return nil, fmt.Errorf("name is required")
		}
		verts, faces, err := loftMesh(in)
		if err != nil {
			return nil, err
		}
		return s.buildMesh(ctx, req, "loft", createMeshIn{
			Name: in.Name, Vertices: verts, Faces: faces, Location: in.Location, Smooth: in.Smooth,
		})
	})
}

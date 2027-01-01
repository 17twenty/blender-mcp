// Package deform does proportional edits on a vertex array: move, scale or
// smooth the vertices inside a soft ellipsoidal region, as Blender's
// proportional editing does, so an existing mesh can be reshaped (a face
// sculpted, a hard step at a joint relaxed) by typed calls instead of
// recomputing every vertex outside the server.
package deform

import (
	"fmt"
	"math"
	"strings"
)

// Op is one soft edit. Points are in the same space as the vertices.
type Op struct {
	Center  [3]float64 `json:"center" jsonschema:"[x, y, z] centre of the region (world space)"`
	Radius  float64    `json:"radius,omitempty" jsonschema:"region radius in metres; or give radii"`
	Radii   [3]float64 `json:"radii,omitempty" jsonschema:"[rx, ry, rz]: an ellipsoidal region instead of a sphere"`
	Offset  [3]float64 `json:"offset,omitempty" jsonschema:"[dx, dy, dz] move the region's centre by this; the rest follows with the falloff"`
	Scale   [3]float64 `json:"scale,omitempty" jsonschema:"[sx, sy, sz] scale the region about its centre, e.g. [0.9, 1, 1] narrows it"`
	Falloff string     `json:"falloff,omitempty" jsonschema:"SMOOTH (default), SPHERE, LINEAR, SHARP or CONSTANT"`
	MirrorX bool       `json:"mirror_x,omitempty" jsonschema:"also apply the edit mirrored across x = 0 (both cheeks, both ears)"`

	Smooth       float64 `json:"smooth,omitempty" jsonschema:"0-1 strength: relax the region instead of moving it, evening out steps, ridges and creases (where a forearm meets a hand). Its own op: not with offset or scale"`
	Iterations   int     `json:"iterations,omitempty" jsonschema:"smoothing passes (default 20); more spread a step over a longer, gentler blend"`
	SmoothMethod string  `json:"smooth_method,omitempty" jsonschema:"CURVATURE (default): evens out the surface's curvature, so a limb keeps its girth and a step becomes a ramp; LAPLACIAN: moves each vertex toward the average of its neighbours, which also shrinks a limb or rounded region toward its middle"`
}

func (o Op) radii() ([3]float64, error) {
	r := o.Radii
	if r == ([3]float64{}) {
		r = [3]float64{o.Radius, o.Radius, o.Radius}
	}
	for _, v := range r {
		if v <= 0 {
			return r, fmt.Errorf("radius (or every radii entry) must be positive, got %v", r)
		}
	}
	return r, nil
}

func weight(kind string, d float64) (float64, error) {
	if d >= 1 {
		return 0, nil
	}
	switch strings.ToUpper(kind) {
	case "", "SMOOTH":
		return 1 - d*d*(3-2*d), nil
	case "SPHERE":
		return math.Sqrt(1 - d*d), nil
	case "LINEAR":
		return 1 - d, nil
	case "SHARP":
		return (1 - d) * (1 - d), nil
	case "CONSTANT":
		return 1, nil
	}
	return 0, fmt.Errorf("falloff %q: want SMOOTH, SPHERE, LINEAR, SHARP or CONSTANT", kind)
}

// Apply edits co (x, y, z per vertex) in place and returns how many
// vertices moved and the largest move. A mirrored op uses the reflected
// centre and offset for vertices on the other side of x = 0. topo is only
// read by smoothing ops (nil will do without them); a vertex outside every
// op's region is never written.
func Apply(co []float64, topo *Topology, ops []Op) (moved int, most float64, err error) {
	n := len(co) / 3
	touched := make([]bool, n)
	start := append([]float64(nil), co...)
	var nbrs [][]int32
	for _, op := range ops {
		r, err := op.radii()
		if err != nil {
			return 0, 0, err
		}
		if _, err := weight(op.Falloff, 0.5); err != nil {
			return 0, 0, err
		}
		sm, err := op.smoothing()
		if err != nil {
			return 0, 0, err
		}
		if sm != nil {
			if nbrs == nil {
				if nbrs, err = topo.neighbours(n); err != nil {
					return 0, 0, err
				}
			}
			if err := sm.run(co, topo, nbrs, regionWeights(co, op, r), r); err != nil {
				return 0, 0, err
			}
			continue
		}
		sc := op.Scale
		if sc == ([3]float64{}) {
			sc = [3]float64{1, 1, 1}
		}
		variants := [][2][3]float64{{op.Center, op.Offset}}
		if op.MirrorX {
			variants = append(variants, [2][3]float64{{-op.Center[0], op.Center[1], op.Center[2]}, {-op.Offset[0], op.Offset[1], op.Offset[2]}})
		}
		for _, v := range variants {
			c, off := v[0], v[1]
			for i := range n {
				p := co[3*i : 3*i+3]
				var d2 float64
				for k := range 3 {
					q := (p[k] - c[k]) / r[k]
					d2 += q * q
				}
				w, _ := weight(op.Falloff, math.Sqrt(d2))
				if w == 0 {
					continue
				}
				var mv float64
				for k := range 3 {
					target := c[k] + (p[k]-c[k])*sc[k] + off[k]
					delta := (target - p[k]) * w
					p[k] += delta
					mv += delta * delta
				}
				if mv > 0 {
					touched[i] = true
				}
			}
		}
	}
	for i, t := range touched {
		var d2 float64
		for k := range 3 {
			d := co[3*i+k] - start[3*i+k]
			d2 += d * d
		}
		if t || d2 > 0 {
			moved++
			most = math.Max(most, math.Sqrt(d2))
		}
	}
	return moved, most, nil
}

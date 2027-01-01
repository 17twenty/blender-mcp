// Package deform does proportional edits on a vertex array: move, scale,
// rotate or smooth the vertices inside a soft ellipsoidal region, as Blender's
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
	Center  [3]float64  `json:"center" jsonschema:"[x, y, z] centre of the region (world space)"`
	Radius  float64     `json:"radius,omitempty" jsonschema:"region radius in metres; or give radii"`
	Radii   [3]float64  `json:"radii,omitempty" jsonschema:"[rx, ry, rz]: an ellipsoidal region instead of a sphere"`
	Offset  [3]float64  `json:"offset,omitempty" jsonschema:"[dx, dy, dz] move the region's centre by this; the rest follows with the falloff"`
	Scale   [3]float64  `json:"scale,omitempty" jsonschema:"[sx, sy, sz] scale the region about its centre, e.g. [0.9, 1, 1] narrows it"`
	Falloff string      `json:"falloff,omitempty" jsonschema:"SMOOTH (default), SPHERE, LINEAR, SHARP or CONSTANT"`
	MirrorX bool        `json:"mirror_x,omitempty" jsonschema:"also apply the edit mirrored across x = 0 (both cheeks, both ears)"`
	Rotate  *Rotation   `json:"rotate,omitempty" jsonschema:"turn the region about pivot: each vertex by angle x its falloff weight, so it keeps its distance to the pivot (an eyelid closing over the eyeball, a jaw opening about its hinge, a finger curling). Applied before scale and offset in the same op; not with smooth"`
	Pivot   *[3]float64 `json:"pivot,omitempty" jsonschema:"[x, y, z] point the rotation turns about (world space), e.g. the eyeball's centre or the jaw hinge; default the region's center. Mirrored with mirror_x"`

	Smooth       float64 `json:"smooth,omitempty" jsonschema:"0-1 strength: relax the region instead of moving it, evening out steps, ridges and creases (where a forearm meets a hand). Its own op: not with offset or scale"`
	Iterations   int     `json:"iterations,omitempty" jsonschema:"smoothing passes (default 20); more spread a step over a longer, gentler blend"`
	SmoothMethod string  `json:"smooth_method,omitempty" jsonschema:"CURVATURE (default): evens out the surface's curvature, so a limb keeps its girth and a step becomes a ramp; LAPLACIAN: moves each vertex toward the average of its neighbours, which also shrinks a limb or rounded region toward its middle"`
}

// Rotation turns a region about an axis through the op's pivot.
type Rotation struct {
	Axis  [3]float64 `json:"axis" jsonschema:"[x, y, z] rotation axis (world space, any length), e.g. [1, 0, 0] for a blink or a nod; right-handed: a positive angle turns counter-clockwise looking down the axis"`
	Angle float64    `json:"angle" jsonschema:"degrees at full weight; a vertex with falloff weight w turns by angle x w"`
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
// centre, offset, pivot and rotation for vertices on the other side of x = 0. topo is only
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
		rot, err := op.rotation()
		if err != nil {
			return 0, 0, err
		}
		sc := op.Scale
		if sc == ([3]float64{}) {
			sc = [3]float64{1, 1, 1}
		}
		pv := op.Center
		if op.Pivot != nil {
			pv = *op.Pivot
		}
		type variant struct{ c, off, pivot, axis [3]float64 }
		variants := []variant{{op.Center, op.Offset, pv, rot.axis}}
		if op.MirrorX {
			// Reflecting across x = 0 flips a point's x; a rotation axis is a
			// pseudovector, so its y and z flip instead.
			variants = append(variants, variant{
				[3]float64{-op.Center[0], op.Center[1], op.Center[2]},
				[3]float64{-op.Offset[0], op.Offset[1], op.Offset[2]},
				[3]float64{-pv[0], pv[1], pv[2]},
				[3]float64{rot.axis[0], -rot.axis[1], -rot.axis[2]}})
		}
		for _, v := range variants {
			c, off := v.c, v.off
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
				before := [3]float64{p[0], p[1], p[2]}
				if rot.angle != 0 {
					rotate(p, v.pivot, v.axis, rot.angle*w)
				}
				for k := range 3 {
					target := c[k] + (p[k]-c[k])*sc[k] + off[k]
					p[k] += (target - p[k]) * w
				}
				if p[0] != before[0] || p[1] != before[1] || p[2] != before[2] {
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

type rotation struct {
	axis  [3]float64 // unit
	angle float64    // radians at full weight
}

// rotation checks a rotating op; the zero value means no rotation.
func (o Op) rotation() (rotation, error) {
	if o.Rotate == nil {
		if o.Pivot != nil {
			return rotation{}, fmt.Errorf("pivot needs rotate: it is the point the rotation turns about")
		}
		return rotation{}, nil
	}
	a := o.Rotate.Axis
	l := math.Sqrt(a[0]*a[0] + a[1]*a[1] + a[2]*a[2])
	if !(l > 0) || math.IsInf(l, 0) {
		return rotation{}, fmt.Errorf("rotate: axis %v must be a non-zero [x, y, z] direction", a)
	}
	if math.IsNaN(o.Rotate.Angle) || math.IsInf(o.Rotate.Angle, 0) {
		return rotation{}, fmt.Errorf("rotate: angle %v must be a finite number of degrees", o.Rotate.Angle)
	}
	return rotation{[3]float64{a[0] / l, a[1] / l, a[2] / l}, o.Rotate.Angle * math.Pi / 180}, nil
}

// rotate turns p by angle radians about the unit axis k through pivot
// (Rodrigues' formula).
func rotate(p []float64, pivot, k [3]float64, angle float64) {
	s, c := math.Sincos(angle)
	v := [3]float64{p[0] - pivot[0], p[1] - pivot[1], p[2] - pivot[2]}
	kv := k[0]*v[0] + k[1]*v[1] + k[2]*v[2]
	x := [3]float64{k[1]*v[2] - k[2]*v[1], k[2]*v[0] - k[0]*v[2], k[0]*v[1] - k[1]*v[0]}
	for i := range 3 {
		p[i] = pivot[i] + v[i]*c + x[i]*s + k[i]*kv*(1-c)
	}
}

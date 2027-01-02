package meshcheck

import "math"

// Box is an axis-aligned world-space extent.
type Box struct {
	Min [3]float64 `json:"min"`
	Max [3]float64 `json:"max"`
}

// Empty reports whether the box has had no points added.
func (b Box) Empty() bool { return b.Min[0] > b.Max[0] }

// EmptyBox returns a box that any added point replaces.
func EmptyBox() Box {
	inf := math.Inf(1)
	return Box{Min: [3]float64{inf, inf, inf}, Max: [3]float64{-inf, -inf, -inf}}
}

// Add grows the box to hold p.
func (b *Box) Add(p [3]float64) {
	for i := range 3 {
		b.Min[i] = math.Min(b.Min[i], p[i])
		b.Max[i] = math.Max(b.Max[i], p[i])
	}
}

// Union grows the box to hold o.
func (b *Box) Union(o Box) {
	if !o.Empty() {
		b.Add(o.Min)
		b.Add(o.Max)
	}
}

// Section is where a horizontal plane at height Z cuts a mesh's edges.
type Section struct {
	Z    float64
	Box  Box // only X and Y are meaningful
	Hits int // edges crossed
}

// Transform applies a row-major 4x4 matrix to a point.
func Transform(m [4][4]float64, p [3]float64) [3]float64 {
	var r [3]float64
	for i := range 3 {
		r[i] = m[i][0]*p[0] + m[i][1]*p[1] + m[i][2]*p[2] + m[i][3]
	}
	return r
}

// Measure returns the world bounds of the vertices co (3 per vertex)
// under matrix m, and for each height the X/Y extent of the points where
// the plane z = height crosses an edge (2 vertex indices per edge).
// Interpolating along edges keeps a coarse mesh's width exact between rings.
func Measure(co []float32, edges []int32, m [4][4]float64, heights []float64) (Box, []Section) {
	n := len(co) / 3
	world := make([][3]float64, n)
	box := EmptyBox()
	for i := range n {
		world[i] = Transform(m, [3]float64{float64(co[3*i]), float64(co[3*i+1]), float64(co[3*i+2])})
		box.Add(world[i])
	}
	secs := make([]Section, len(heights))
	for k, z := range heights {
		secs[k] = Section{Z: z, Box: EmptyBox()}
	}
	for e := 0; e+1 < len(edges); e += 2 {
		a, b := world[edges[e]], world[edges[e+1]]
		lo, hi := math.Min(a[2], b[2]), math.Max(a[2], b[2])
		for k := range secs {
			z := secs[k].Z
			if z < lo || z > hi {
				continue
			}
			var p [3]float64
			if hi == lo {
				p = a
			} else {
				t := (z - a[2]) / (b[2] - a[2])
				p = [3]float64{a[0] + t*(b[0]-a[0]), a[1] + t*(b[1]-a[1]), z}
			}
			secs[k].Box.Add(p)
			secs[k].Hits++
		}
	}
	return box, secs
}

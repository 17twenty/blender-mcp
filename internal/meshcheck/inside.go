package meshcheck

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync"
)

// Inside-tests against a closed triangle mesh.
//
// A point's depth is its distance to the nearest point of the surface;
// which side it is on comes from the angle-weighted pseudonormal of the
// feature (face, edge or vertex) that nearest point lies on (Bærentzen and
// Aanæs 2005). On a closed, consistently wound mesh that sign is exact,
// with no ray to graze an edge or pass through a vertex, and the distance
// is the penetration depth the check reports anyway: one query gives both.
//
// A mesh with holes or non-manifold edges (eye sockets, a neck opening, a
// lid modelled facing in) has no trustworthy sign from its nearest face:
// behind the inside of an eye socket is outside the head. For such a mesh
// the side comes instead from ray parity, the number of times a ray from the
// point crosses the surface, odd inside and even outside, voted over
// parityRays rays in spread directions. Parity ignores which way the faces
// point, and a hole only misleads the rays that escape through it, so a
// point counts as inside only when all but one of the rays agree: one
// leaving through an eye socket is outvoted, but a point in the mouth of a
// hole, which half the rays leave by, is not inside. The depth is still the
// distance to the nearest surface point.

// Topology is the connectivity of a triangle mesh, shared by every frame
// of an animation: loop triangles do not change as bones move.
type Topology struct {
	NVerts int
	tris   [][3]int32
	// triEdge[t][k] is the edge from corner k to corner k+1.
	triEdge [][3]int32
	// uses counts the triangles on each edge: 2 on a closed mesh.
	uses     []int32
	Open     int // edges on one triangle: the rims of holes
	NonManif int // edges on three or more
	nodes    []bvhNode
	order    []int32
}

// Closed reports whether every edge joins exactly two triangles.
func (t *Topology) Closed() bool { return t.Open == 0 && t.NonManif == 0 }

// Triangles is how many triangles the mesh has.
func (t *Topology) Triangles() int { return len(t.tris) }

// NewTopology indexes triangles (3 vertex indices each) over nverts vertices.
func NewTopology(tris []int32, nverts int) (*Topology, error) {
	if len(tris)%3 != 0 {
		return nil, fmt.Errorf("%d triangle indices is not a multiple of 3", len(tris))
	}
	n := len(tris) / 3
	t := &Topology{NVerts: nverts, tris: make([][3]int32, n), triEdge: make([][3]int32, n)}
	ids := make(map[uint64]int32, n*3/2)
	for i := range n {
		for k := range 3 {
			v := tris[3*i+k]
			if v < 0 || int(v) >= nverts {
				return nil, fmt.Errorf("triangle %d uses vertex %d of %d", i, v, nverts)
			}
			t.tris[i][k] = v
		}
		for k := range 3 {
			a, b := t.tris[i][k], t.tris[i][(k+1)%3]
			if a > b {
				a, b = b, a
			}
			key := uint64(a)<<32 | uint64(b)
			id, ok := ids[key]
			if !ok {
				id = int32(len(t.uses))
				ids[key] = id
				t.uses = append(t.uses, 0)
			}
			t.uses[id]++
			t.triEdge[i][k] = id
		}
	}
	for _, u := range t.uses {
		switch {
		case u == 1:
			t.Open++
		case u > 2:
			t.NonManif++
		}
	}
	return t, nil
}

type bvhNode struct {
	lo, hi [3]float64
	// A leaf holds order[first : first+count]; an inner node's children
	// are nodes[first] and nodes[first+1].
	first, count int32
}

const bvhLeaf = 4

// build lays out the hierarchy over the triangles' first positions. Later
// frames only refit the boxes: a deforming character keeps its triangles
// where they were relative to each other closely enough.
func (t *Topology) build(p [][3]float64) {
	n := len(t.tris)
	t.order = make([]int32, n)
	cent := make([][3]float64, n)
	for i, tr := range t.tris {
		t.order[i] = int32(i)
		for k := range 3 {
			cent[i][k] = (p[tr[0]][k] + p[tr[1]][k] + p[tr[2]][k]) / 3
		}
	}
	t.nodes = make([]bvhNode, 1, 2*n/bvhLeaf+2)
	var split func(node int, lo, hi int)
	split = func(node, lo, hi int) {
		if hi-lo <= bvhLeaf {
			t.nodes[node].first, t.nodes[node].count = int32(lo), int32(hi-lo)
			return
		}
		b := EmptyBox()
		for _, i := range t.order[lo:hi] {
			b.Add(cent[i])
		}
		ax := 0
		for k := 1; k < 3; k++ {
			if b.Max[k]-b.Min[k] > b.Max[ax]-b.Min[ax] {
				ax = k
			}
		}
		slices.SortFunc(t.order[lo:hi], func(x, y int32) int {
			switch a, b := cent[x][ax], cent[y][ax]; {
			case a < b:
				return -1
			case a > b:
				return 1
			}
			return 0
		})
		mid := (lo + hi) / 2
		c := len(t.nodes)
		t.nodes = append(t.nodes, bvhNode{}, bvhNode{})
		t.nodes[node].first = int32(c)
		split(c, lo, mid)
		split(c+1, mid, hi)
	}
	if n > 0 {
		split(0, 0, n)
	}
}

// Solid is the mesh at one frame, in world space, ready for queries.
type Solid struct {
	t     *Topology
	p     [][3]float64
	fn    [][3]float64 // unit face normals; zero for a degenerate triangle
	en    [][3]float64 // edge pseudonormals
	vn    [][3]float64 // angle-weighted vertex pseudonormals
	nodes []bvhNode
	// tp holds each triangle's corners in the hierarchy's leaf order, so a
	// leaf's triangles are read from one run of memory.
	tp     [][3][3]float64
	Box    Box
	closed bool // the pseudonormal sign is exact; else ray parity
}

// Solid places the mesh: co is 3 floats per vertex in object space and mw
// the row-major object-to-world matrix.
func (t *Topology) Solid(co []float32, mw [4][4]float64) (*Solid, error) {
	if len(co) != 3*t.NVerts {
		return nil, fmt.Errorf("%d vertices, the triangles were for %d", len(co)/3, t.NVerts)
	}
	s := &Solid{t: t, p: World(co, mw, 1), fn: make([][3]float64, len(t.tris)),
		en: make([][3]float64, len(t.uses)), vn: make([][3]float64, t.NVerts), Box: EmptyBox(), closed: t.Closed()}
	for _, q := range s.p {
		s.Box.Add(q)
	}
	for i, tr := range t.tris {
		a, b, c := s.p[tr[0]], s.p[tr[1]], s.p[tr[2]]
		n := cross(sub(b, a), sub(c, a))
		l := norm(n)
		if l == 0 {
			continue
		}
		n = scale(n, 1/l)
		s.fn[i] = n
		corner := [3][3]float64{a, b, c}
		for k := range 3 {
			e := &s.en[t.triEdge[i][k]]
			*e = add(*e, n)
			u := sub(corner[(k+1)%3], corner[k])
			w := sub(corner[(k+2)%3], corner[k])
			ang := math.Atan2(norm(cross(u, w)), dot(u, w))
			v := &s.vn[tr[k]]
			*v = add(*v, scale(n, ang))
		}
	}
	if t.nodes == nil {
		t.build(s.p)
	}
	s.nodes = slices.Clone(t.nodes)
	s.tp = make([][3][3]float64, len(t.order))
	for j, ti := range t.order {
		tr := t.tris[ti]
		s.tp[j] = [3][3]float64{s.p[tr[0]], s.p[tr[1]], s.p[tr[2]]}
	}
	s.refit(0)
	return s, nil
}

func (s *Solid) refit(i int32) (lo, hi [3]float64) {
	nd := &s.nodes[i]
	b := EmptyBox()
	if nd.count > 0 {
		for _, c := range s.tp[nd.first : nd.first+nd.count] {
			b.Add(c[0])
			b.Add(c[1])
			b.Add(c[2])
		}
	} else {
		l0, h0 := s.refit(nd.first)
		l1, h1 := s.refit(nd.first + 1)
		b.Add(l0)
		b.Add(h0)
		b.Add(l1)
		b.Add(h1)
	}
	nd.lo, nd.hi = b.Min, b.Max
	return nd.lo, nd.hi
}

// Nearest-point features of a triangle.
const (
	onFace = iota
	onEdge // edge k: corner k to corner k+1
	onVert // corner k
)

// Depth is how far p lies inside the solid: 0 when it is outside or on the
// surface.
func (s *Solid) Depth(p [3]float64) float64 {
	d, _ := s.depth(p, -1)
	return d
}

// depth also returns the position (in leaf order) of the nearest
// triangle. seed, when not -1, is such a position from a query nearby:
// starting from its distance prunes most of the tree at once.
func (s *Solid) depth(p [3]float64, seed int32) (float64, int32) {
	if len(s.t.tris) == 0 || !s.Box.contains(p) {
		return 0, seed
	}
	best := math.Inf(1)
	var bt, bj int32 = -1, -1
	var bc [3]float64
	var bf, bk int
	if seed >= 0 {
		tc := &s.tp[seed]
		c, f, k := closestOnTriangle(p, tc[0], tc[1], tc[2])
		best, bt, bj, bc, bf, bk = dist2(p, c), s.t.order[seed], seed, c, f, k
	}
	stack := make([]int32, 0, 64)
	stack = append(stack, 0)
	for len(stack) > 0 {
		i := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		nd := &s.nodes[i]
		if boxDist2(p, nd.lo, nd.hi) >= best {
			continue
		}
		if nd.count > 0 {
			for j := nd.first; j < nd.first+nd.count; j++ {
				tc := &s.tp[j]
				c, f, k := closestOnTriangle(p, tc[0], tc[1], tc[2])
				if d := dist2(p, c); d < best {
					best, bt, bj, bc, bf, bk = d, s.t.order[j], j, c, f, k
				}
			}
			continue
		}
		l, r := nd.first, nd.first+1
		dl := boxDist2(p, s.nodes[l].lo, s.nodes[l].hi)
		dr := boxDist2(p, s.nodes[r].lo, s.nodes[r].hi)
		if dl < dr {
			l, r = r, l
		}
		// The nearer child is pushed last, so searched first.
		stack = append(stack, l, r)
	}
	if bt < 0 {
		return 0, seed
	}
	if !s.closed {
		if !s.parityInside(p) {
			return 0, bj
		}
		return math.Sqrt(best), bj
	}
	var n [3]float64
	switch bf {
	case onFace:
		n = s.fn[bt]
	case onEdge:
		n = s.en[s.t.triEdge[bt][bk]]
	case onVert:
		n = s.vn[s.t.tris[bt][bk]]
	}
	if dot(sub(p, bc), n) >= 0 {
		return 0, bj
	}
	return math.Sqrt(best), bj
}

// parityRays are the directions parityInside votes over, spread over the sphere, none along an axis or diagonal that a modelled
// mesh's edges and vertices tend to line up with.
var parityRays = func() [5][3]float64 {
	d := [5][3]float64{
		{0.5377, 0.1834, 0.8225},
		{-0.8621, 0.3188, -0.3931},
		{0.2177, -0.9412, 0.2588},
		{-0.1024, 0.6711, -0.7343},
		{0.7137, 0.3391, -0.6128},
	}
	for i := range d {
		d[i] = scale(d[i], 1/norm(d[i]))
	}
	return d
}()

// parityInside reports whether all but at most one of parityRays from p
// cross the surface an odd number of times. It stops once two rays say
// outside: most points tested are outside, and cost two rays.
func (s *Solid) parityInside(p [3]float64) bool {
	out := 0
	for _, d := range parityRays {
		if s.crossings(p, d)%2 == 0 {
			if out++; out > 1 {
				return false
			}
		}
	}
	return true
}

// crossings counts the triangles the ray p + t*d, t > 0, passes through.
func (s *Solid) crossings(p, d [3]float64) int {
	var inv [3]float64
	for k := range 3 {
		inv[k] = 1 / d[k] // d has no zero component
	}
	n := 0
	var buf [64]int32
	stack := append(buf[:0], 0)
	for len(stack) > 0 {
		i := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		nd := &s.nodes[i]
		if !rayHitsBox(p, inv, nd.lo, nd.hi) {
			continue
		}
		if nd.count > 0 {
			for j := nd.first; j < nd.first+nd.count; j++ {
				tc := &s.tp[j]
				if rayHitsTriangle(p, d, tc[0], tc[1], tc[2]) {
					n++
				}
			}
			continue
		}
		stack = append(stack, nd.first, nd.first+1)
	}
	return n
}

// rayHitsBox is the slab test for the ray p + t*d, t >= 0, inv = 1/d.
func rayHitsBox(p, inv, lo, hi [3]float64) bool {
	t0, t1 := 0.0, math.Inf(1)
	for k := range 3 {
		a, b := (lo[k]-p[k])*inv[k], (hi[k]-p[k])*inv[k]
		if a > b {
			a, b = b, a
		}
		t0, t1 = max(t0, a), min(t1, b)
		if t0 > t1 {
			return false
		}
	}
	return true
}

// rayHitsTriangle is Möller and Trumbore's test for the ray p + t*d, t > 0.
func rayHitsTriangle(p, d, a, b, c [3]float64) bool {
	e1, e2 := sub(b, a), sub(c, a)
	h := cross(d, e2)
	det := dot(e1, h)
	if det == 0 {
		return false
	}
	f := 1 / det
	sv := sub(p, a)
	u := f * dot(sv, h)
	if u < 0 || u > 1 {
		return false
	}
	q := cross(sv, e1)
	v := f * dot(d, q)
	if v < 0 || u+v > 1 {
		return false
	}
	return f*dot(e2, q) > 0
}

// Depths fills out[i] with the depth of pts[i], spread over the CPUs.
// It is quickest when neighbouring points are neighbours in pts, as the
// vertices of a mesh mostly are.
func (s *Solid) Depths(pts [][3]float64, out []float64) {
	workers := runtime.GOMAXPROCS(0)
	chunk := (len(pts) + workers - 1) / workers
	if chunk < 256 {
		chunk = 256
	}
	var wg sync.WaitGroup
	for lo := 0; lo < len(pts); lo += chunk {
		hi := min(lo+chunk, len(pts))
		wg.Add(1)
		go func(lo, hi int) {
			defer wg.Done()
			// Neighbouring vertices usually have neighbouring nearest
			// triangles: each query seeds the next.
			var seed int32 = -1
			for i := lo; i < hi; i++ {
				out[i], seed = s.depth(pts[i], seed)
			}
		}(lo, hi)
	}
	wg.Wait()
}

// World transforms every sample-th vertex of co (3 floats each) by mw.
func World(co []float32, mw [4][4]float64, sample int) [][3]float64 {
	if sample < 1 {
		sample = 1
	}
	n := len(co) / 3
	out := make([][3]float64, 0, (n+sample-1)/sample)
	for i := 0; i < n; i += sample {
		out = append(out, Transform(mw, [3]float64{float64(co[3*i]), float64(co[3*i+1]), float64(co[3*i+2])}))
	}
	return out
}

// closestOnTriangle is Ericson's (Real-Time Collision Detection 5.1.5),
// also saying which feature the point is on.
func closestOnTriangle(p, a, b, c [3]float64) ([3]float64, int, int) {
	ab, ac, ap := sub(b, a), sub(c, a), sub(p, a)
	d1, d2 := dot(ab, ap), dot(ac, ap)
	if d1 <= 0 && d2 <= 0 {
		return a, onVert, 0
	}
	bp := sub(p, b)
	d3, d4 := dot(ab, bp), dot(ac, bp)
	if d3 >= 0 && d4 <= d3 {
		return b, onVert, 1
	}
	vc := d1*d4 - d3*d2
	if vc <= 0 && d1 >= 0 && d3 <= 0 {
		return add(a, scale(ab, d1/(d1-d3))), onEdge, 0
	}
	cp := sub(p, c)
	d5, d6 := dot(ab, cp), dot(ac, cp)
	if d6 >= 0 && d5 <= d6 {
		return c, onVert, 2
	}
	vb := d5*d2 - d1*d6
	if vb <= 0 && d2 >= 0 && d6 <= 0 {
		return add(a, scale(ac, d2/(d2-d6))), onEdge, 2
	}
	va := d3*d6 - d5*d4
	if va <= 0 && d4-d3 >= 0 && d5-d6 >= 0 {
		return add(b, scale(sub(c, b), (d4-d3)/((d4-d3)+(d5-d6)))), onEdge, 1
	}
	den := va + vb + vc
	if den == 0 { // degenerate: fall back to a corner
		return a, onVert, 0
	}
	return add(a, add(scale(ab, vb/den), scale(ac, vc/den))), onFace, 0
}

func (b Box) contains(p [3]float64) bool {
	for k := range 3 {
		if p[k] < b.Min[k] || p[k] > b.Max[k] {
			return false
		}
	}
	return true
}

func boxDist2(p, lo, hi [3]float64) float64 {
	var d float64
	for k := range 3 {
		if p[k] < lo[k] {
			d += (lo[k] - p[k]) * (lo[k] - p[k])
		} else if p[k] > hi[k] {
			d += (p[k] - hi[k]) * (p[k] - hi[k])
		}
	}
	return d
}

func scale(a [3]float64, s float64) [3]float64 {
	return [3]float64{a[0] * s, a[1] * s, a[2] * s}
}
func norm(a [3]float64) float64     { return math.Sqrt(dot(a, a)) }
func dist2(a, b [3]float64) float64 { d := sub(a, b); return dot(d, d) }

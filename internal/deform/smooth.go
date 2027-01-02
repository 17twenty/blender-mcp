package deform

import (
	"fmt"
	"math"
	"strings"
)

// Topology is what smoothing needs beyond the vertex positions.
type Topology struct {
	Edges   []int32   // vertex index pairs, flattened
	Normals []float64 // a unit normal per vertex (x, y, z), in the vertices' space; CURVATURE smoothing only
}

const (
	maxIterations     = 1000
	defaultIterations = 20
	// The CURVATURE solve stops when no vertex moves by more than this
	// fraction of the region's largest radius in a pass, or after
	// maxSolvePasses.
	solveTolerance = 1e-9
	maxSolvePasses = 20000
)

type smoothing struct {
	strength  float64
	passes    int
	curvature bool
}

// smoothing checks a smoothing op; nil means the op moves or scales.
func (o Op) smoothing() (*smoothing, error) {
	if o.Smooth == 0 {
		if o.Iterations != 0 || o.SmoothMethod != "" {
			return nil, fmt.Errorf("iterations and smooth_method need smooth (a strength above 0, at most 1)")
		}
		return nil, nil
	}
	if !(o.Smooth > 0 && o.Smooth <= 1) {
		return nil, fmt.Errorf("smooth %v: want a strength above 0, at most 1", o.Smooth)
	}
	if o.Offset != ([3]float64{}) || o.Scale != ([3]float64{}) || o.Rotate != nil || o.Pivot != nil {
		return nil, fmt.Errorf("an op either smooths or moves: give smooth in its own op, without offset, scale or rotate")
	}
	sm := &smoothing{strength: o.Smooth, passes: o.Iterations}
	if sm.passes == 0 {
		sm.passes = defaultIterations
	}
	if sm.passes < 0 || sm.passes > maxIterations {
		return nil, fmt.Errorf("iterations %d: want 1 to %d", o.Iterations, maxIterations)
	}
	switch strings.ToUpper(o.SmoothMethod) {
	case "", "CURVATURE":
		sm.curvature = true
	case "LAPLACIAN":
	default:
		return nil, fmt.Errorf("smooth_method %q: want CURVATURE or LAPLACIAN", o.SmoothMethod)
	}
	return sm, nil
}

// regionWeights is each vertex's falloff weight in op's region (the larger
// of the two sides' when mirrored), measured before the op moves anything.
func regionWeights(co []float64, op Op, r [3]float64) []float64 {
	centres := [][3]float64{op.Center}
	if op.MirrorX {
		centres = append(centres, [3]float64{-op.Center[0], op.Center[1], op.Center[2]})
	}
	w := make([]float64, len(co)/3)
	for i := range w {
		for _, c := range centres {
			var d2 float64
			for k := range 3 {
				q := (co[3*i+k] - c[k]) / r[k]
				d2 += q * q
			}
			x, _ := weight(op.Falloff, math.Sqrt(d2))
			w[i] = math.Max(w[i], x)
		}
	}
	return w
}

func (t *Topology) neighbours(n int) ([][]int32, error) {
	if t == nil || len(t.Edges) == 0 {
		return nil, fmt.Errorf("smoothing needs the mesh's edges, and it has none")
	}
	if len(t.Edges)%2 != 0 {
		return nil, fmt.Errorf("edges: want vertex index pairs, got %d indices", len(t.Edges))
	}
	nb := make([][]int32, n)
	for i := 0; i < len(t.Edges); i += 2 {
		a, b := t.Edges[i], t.Edges[i+1]
		if a < 0 || b < 0 || int(a) >= n || int(b) >= n {
			return nil, fmt.Errorf("edge %d-%d: a vertex index outside the mesh's %d vertices", a, b, n)
		}
		if a != b {
			nb[a] = append(nb[a], b)
			nb[b] = append(nb[b], a)
		}
	}
	return nb, nil
}

// laplacian is the umbrella vector at vertex i: the average of its
// neighbours less the vertex.
func laplacian(co []float64, nb []int32, i int) (d [3]float64) {
	for _, j := range nb {
		for k := range 3 {
			d[k] += co[3*int(j)+k]
		}
	}
	for k := range 3 {
		d[k] = d[k]/float64(len(nb)) - co[3*i+k]
	}
	return d
}

// run smooths co in place. Only vertices with a weight above zero (and at
// least one edge) are written; the ones around them take part in the
// averages as fixed anchors, so the region blends into the mesh around it.
//
// LAPLACIAN moves each vertex strength * weight of the way to the average
// of its neighbours, every pass from the previous pass's positions. That
// is the textbook smoother, and it shrinks: on a limb every ring's
// neighbours average to a point inside the ring, so in 20 passes a
// 16-sided tube with a wrist-like step loses a fifth to a quarter of its
// radius around the step.
//
// CURVATURE smooths the surface's curvature instead of its positions. Each
// vertex's umbrella vector splits into a normal part (the mean curvature,
// near enough: a signed length along the vertex normal) and a tangential
// part (how unevenly its neighbours are spread, plus whatever of a sharp
// feature the normal, tilted across it, does not see). The passes diffuse
// both across the region, weighted by the falloff: the normal part as a
// scalar, so the even curvature of a limb's rings is not averaged away,
// and the tangential part as a vector. The positions are then solved so
// every vertex in the region again sits at its neighbours' average less
// the new umbrella vector. A tube of even girth is left where it was (its
// curvature is already even and its tangential parts zero) and a step,
// whose curvature is a spike, becomes a ramp. (Taubin's lambda/mu filter, the usual remedy for
// shrinking, held the girth but only took a 6 mm step to 3.4 mm in the
// same 20 passes, and began to inflate the tube with more.)
func (sm *smoothing) run(co []float64, topo *Topology, nbrs [][]int32, w []float64, radii [3]float64) error {
	n := len(co) / 3
	var active []int
	for i := range n {
		if w[i] > 0 && len(nbrs[i]) > 0 {
			active = append(active, i)
		}
	}
	if len(active) == 0 {
		return nil
	}
	next := make([]float64, 3*n)
	if !sm.curvature {
		for range sm.passes {
			for _, i := range active {
				d := laplacian(co, nbrs[i], i)
				for k := range 3 {
					next[3*i+k] = co[3*i+k] + sm.strength*w[i]*d[k]
				}
			}
			for _, i := range active {
				copy(co[3*i:3*i+3], next[3*i:3*i+3])
			}
		}
		return nil
	}

	if len(topo.Normals) != len(co) {
		return fmt.Errorf("CURVATURE smoothing needs a normal per vertex: got %d values for %d vertices", len(topo.Normals), n)
	}
	nrm := topo.Normals
	// The curvature field h over every vertex the region's averages reach
	// (the region and its one-ring), and the tangential parts to keep.
	h := make([]float64, n)
	tan := make([]float64, 3*n)
	for i := range n {
		if len(nbrs[i]) == 0 {
			continue
		}
		d := laplacian(co, nbrs[i], i)
		h[i] = d[0]*nrm[3*i] + d[1]*nrm[3*i+1] + d[2]*nrm[3*i+2]
		for k := range 3 {
			tan[3*i+k] = d[k] - h[i]*nrm[3*i+k]
		}
	}
	nh := make([]float64, n)
	copy(nh, h)
	nt := append([]float64(nil), tan...)
	for range sm.passes {
		for _, i := range active {
			var avg float64
			var at [3]float64
			for _, j := range nbrs[i] {
				avg += h[j]
				for k := range 3 {
					at[k] += tan[3*int(j)+k]
				}
			}
			f := sm.strength * w[i]
			nh[i] = h[i] + f*(avg/float64(len(nbrs[i]))-h[i])
			for k := range 3 {
				nt[3*i+k] = tan[3*i+k] + f*(at[k]/float64(len(nbrs[i]))-tan[3*i+k])
			}
		}
		for _, i := range active {
			h[i] = nh[i]
			copy(tan[3*i:3*i+3], nt[3*i:3*i+3])
		}
	}
	// Solve p_i = avg(p_j) - tan_i - h_i n_i over the region (Jacobi, so a
	// mirrored region stays mirror-exact), starting from the current mesh,
	// which already solves it for the old curvature.
	tol := solveTolerance * math.Max(radii[0], math.Max(radii[1], radii[2]))
	for range maxSolvePasses {
		var most float64
		for _, i := range active {
			d := laplacian(co, nbrs[i], i)
			for k := range 3 {
				v := co[3*i+k] + d[k] - tan[3*i+k] - h[i]*nrm[3*i+k]
				most = math.Max(most, math.Abs(v-co[3*i+k]))
				next[3*i+k] = v
			}
		}
		for _, i := range active {
			copy(co[3*i:3*i+3], next[3*i:3*i+3])
		}
		if most <= tol {
			break
		}
	}
	return nil
}

package hair

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
)

// RigParams shapes the bone chains rigged onto a groom.
type RigParams struct {
	Chains        int     // number of bone chains (clusters of strands)
	BonesPerChain int     // segments per chain
	RootWeight    float64 // hair_root_tip below which a vertex is all on the parent bone
	// MaxBlendDistance, if positive, caps cross-chain blending: a chain
	// farther than this (mean distance along the strand at rest, metres)
	// gets no weight from the strand. 0 blends between the nearest two.
	MaxBlendDistance float64
}

// Influence is one vertex-group weight. Group 0 is the parent bone; group
// 1 + i*BonesPerChain + j is segment j of chain i.
type Influence struct {
	Group  int
	Weight float64
}

// Rig is the result of RigGroom: the chains' joints (BonesPerChain+1
// points each, root first, in the space the vertices were given in) and
// each vertex's weights, normalised, at most MaxInfluences of them.
type Rig struct {
	Chains  [][]Vec
	Weights [][]Influence
	Strands int
}

// MaxInfluences is the most bones one vertex is weighted to.
const MaxInfluences = 4

// pathSamples is how many arc-length samples a strand path is compared
// and averaged at.
const pathSamples = 24

// Strand is one strand of a groom: the indices of its vertices and their
// centreline (the mean of the vertices that share a hair_root_tip), root
// first.
type Strand struct {
	Verts []int
	Path  []Vec
}

// SplitStrands finds the strands in a groom's vertices. blender_hair_strands
// writes each strand as a run of vertices whose hair_root_tip rises from 0
// at the root to 1 at the tip, two (across the ribbon) at each point, so a
// strand starts wherever hair_root_tip falls.
func SplitStrands(co []Vec, rootTip []float32) ([]Strand, error) {
	if len(co) != len(rootTip) {
		return nil, fmt.Errorf("%d vertices but %d hair_root_tip values", len(co), len(rootTip))
	}
	var out []Strand
	for i := 0; i < len(co); {
		s := Strand{}
		for j := i; j < len(co) && (j == i || rootTip[j] >= rootTip[j-1]); {
			// the vertices at one point share its hair_root_tip
			k, sum := j, Vec{}
			for ; k < len(co) && rootTip[k] == rootTip[j]; k++ {
				sum = sum.add(co[k])
				s.Verts = append(s.Verts, k)
			}
			s.Path = append(s.Path, sum.mul(1/float64(k-j)))
			j = k
		}
		if len(s.Path) < 2 {
			return nil, fmt.Errorf("vertex %d starts a strand with a single point: the mesh's hair_root_tip does not run root to tip along each strand (is it a blender_hair_strands groom?)", i)
		}
		i += len(s.Verts)
		out = append(out, s)
	}
	return out, nil
}

// arcResample resamples a polyline to n points evenly by arc length.
func arcResample(pts []Vec, n int) ([]Vec, float64) {
	arc := make([]float64, len(pts))
	for i := 1; i < len(pts); i++ {
		arc[i] = arc[i-1] + pts[i].sub(pts[i-1]).len()
	}
	return resample(pts, arc, arc[len(arc)-1], n), arc[len(arc)-1]
}

// RigGroom clusters the strands into chains and weights every vertex.
// rootTip has one value per vertex; every vertex must be in a strand.
func RigGroom(strands []Strand, rootTip []float32, p RigParams) (Rig, error) {
	if p.BonesPerChain < 1 {
		return Rig{}, fmt.Errorf("bones_per_chain must be at least 1")
	}
	if p.Chains < 1 {
		return Rig{}, fmt.Errorf("chains must be at least 1")
	}
	if p.RootWeight < 0 || p.RootWeight >= 1 {
		return Rig{}, fmt.Errorf("root_weight must be in [0, 1), got %g", p.RootWeight)
	}
	if len(strands) == 0 {
		return Rig{}, fmt.Errorf("the groom has no strands")
	}
	k := min(p.Chains, len(strands))
	paths := make([][]Vec, len(strands))
	for i, s := range strands {
		paths[i], _ = arcResample(s.Path, pathSamples)
	}
	assign := kmeans(paths, k)

	// mean path per cluster
	means := make([][]Vec, k)
	counts := make([]int, k)
	for c := range means {
		means[c] = make([]Vec, pathSamples)
	}
	for i, c := range assign {
		counts[c]++
		for j, q := range paths[i] {
			means[c][j] = means[c][j].add(q)
		}
	}
	for c := range means {
		for j := range means[c] {
			means[c][j] = means[c][j].mul(1 / float64(counts[c]))
		}
	}
	// order chains round the head (by the angle of the root about the
	// roots' centroid in X-Y), so neighbouring indices are mostly
	// neighbouring chains and the order does not depend on the seeding
	var centre Vec
	for _, m := range means {
		centre = centre.add(m[0])
	}
	centre = centre.mul(1 / float64(k))
	order := make([]int, k)
	for i := range order {
		order[i] = i
	}
	ang := func(c int) float64 {
		d := means[c][0].sub(centre)
		return math.Atan2(d[0], d[1])
	}
	sort.SliceStable(order, func(a, b int) bool { return ang(order[a]) < ang(order[b]) })
	sorted := make([][]Vec, k)
	for i, c := range order {
		sorted[i] = means[c]
	}
	means = sorted

	rig := Rig{Strands: len(strands), Chains: make([][]Vec, k)}
	for c, m := range means {
		joints, length := arcResample(m, p.BonesPerChain+1)
		if length/float64(p.BonesPerChain) < 1e-4 {
			return Rig{}, fmt.Errorf("chain %d's mean strand is %.2g m long, too short for %d bones", c, length, p.BonesPerChain)
		}
		rig.Chains[c] = joints
	}

	// weights
	rig.Weights = make([][]Influence, len(rootTip))
	for i, s := range strands {
		chainW := chainBlend(paths[i], means, p.MaxBlendDistance)
		for _, v := range s.Verts {
			rig.Weights[v] = vertexWeights(float64(rootTip[v]), chainW, p)
		}
	}
	for v, w := range rig.Weights {
		if w == nil {
			return Rig{}, fmt.Errorf("vertex %d is in no strand", v)
		}
	}
	return rig, nil
}

// pathDist is the mean distance between two paths sampled alike.
func pathDist(a, b []Vec) float64 {
	d := 0.0
	for i := range a {
		d += a[i].sub(b[i]).len()
	}
	return d / float64(len(a))
}

// kmeans clusters strand paths by root and tip position (k-means++ seeded
// deterministically, then Lloyd iterations), returning each strand's
// cluster. Every cluster ends up non-empty.
func kmeans(paths [][]Vec, k int) []int {
	n := len(paths)
	feat := make([][6]float64, n)
	for i, p := range paths {
		r, t := p[0], p[len(p)-1]
		feat[i] = [6]float64{r[0], r[1], r[2], t[0], t[1], t[2]}
	}
	d2 := func(a, b [6]float64) float64 {
		s := 0.0
		for i := range a {
			s += (a[i] - b[i]) * (a[i] - b[i])
		}
		return s
	}
	rng := rand.New(rand.NewPCG(19, 7))
	cent := [][6]float64{feat[rng.IntN(n)]}
	best := make([]float64, n)
	for len(cent) < k {
		total := 0.0
		for i, f := range feat {
			best[i] = math.Inf(1)
			for _, c := range cent {
				best[i] = math.Min(best[i], d2(f, c))
			}
			total += best[i]
		}
		pick := 0
		if total > 0 {
			r := rng.Float64() * total
			for pick = 0; pick < n-1 && r >= best[pick]; pick++ {
				r -= best[pick]
			}
		} else {
			pick = len(cent) // all strands coincide; any distinct index
		}
		cent = append(cent, feat[pick])
	}
	assign := make([]int, n)
	for iter := 0; iter < 50; iter++ {
		changed := iter == 0
		for i, f := range feat {
			bc, bd := 0, math.Inf(1)
			for c := range cent {
				if d := d2(f, cent[c]); d < bd {
					bc, bd = c, d
				}
			}
			if assign[i] != bc {
				assign[i], changed = bc, true
			}
		}
		sum := make([][6]float64, k)
		cnt := make([]int, k)
		for i, c := range assign {
			cnt[c]++
			for j := range 6 {
				sum[c][j] += feat[i][j]
			}
		}
		for c := range cent {
			if cnt[c] == 0 {
				// refill an empty cluster with the strand furthest from its centre
				far, fd := 0, -1.0
				for i, f := range feat {
					if cnt[assign[i]] > 1 {
						if d := d2(f, cent[assign[i]]); d > fd {
							far, fd = i, d
						}
					}
				}
				cnt[assign[far]]--
				assign[far], cnt[c], changed = c, 1, true
				cent[c] = feat[far]
				continue
			}
			for j := range 6 {
				cent[c][j] = sum[c][j] / float64(cnt[c])
			}
		}
		if !changed {
			break
		}
	}
	return assign
}

// chainBlend weights a strand between its nearest two chains by its
// distance to each at rest: u = 1/d - 1/d3, with d3 the third nearest, so
// a weight reaches 0 just where that chain stops being among the nearest
// two and neighbouring strands blend without a seam. With maxDist > 0
// the cutoff is min(d3, maxDist): a second chain's weight falls to 0 as
// its distance reaches maxDist, still without a seam, and a strand with no
// chain nearer than maxDist is all on its nearest.
func chainBlend(path []Vec, chains [][]Vec, maxDist float64) []Influence {
	type cd struct {
		c int
		d float64
	}
	ds := make([]cd, len(chains))
	for c, m := range chains {
		ds[c] = cd{c, pathDist(path, m)}
	}
	sort.Slice(ds, func(a, b int) bool { return ds[a].d < ds[b].d || ds[a].d == ds[b].d && ds[a].c < ds[b].c })
	if len(ds) == 1 || ds[0].d < 1e-9 {
		return []Influence{{ds[0].c, 1}}
	}
	cut := math.Inf(1)
	if len(ds) > 2 {
		cut = ds[2].d
	}
	if maxDist > 0 {
		if ds[0].d >= maxDist {
			return []Influence{{ds[0].c, 1}}
		}
		cut = math.Min(cut, maxDist)
	}
	inv3 := 1 / cut
	u1, u2 := 1/ds[0].d-inv3, 1/ds[1].d-inv3
	if u2 <= 0 { // ties with the third, or past maxDist
		return []Influence{{ds[0].c, 1}}
	}
	return []Influence{{ds[0].c, u1 / (u1 + u2)}, {ds[1].c, u2 / (u1 + u2)}}
}

// vertexWeights weights a vertex at hair_root_tip t: all on the parent
// bone up to root_weight, easing onto the chain over one segment's length
// after it; along the chain it blends linearly between the two segments
// whose midpoints bracket t.
func vertexWeights(t float64, chains []Influence, p RigParams) []Influence {
	b := p.BonesPerChain
	ramp := 1 / float64(b)
	h := 1.0
	if t > p.RootWeight {
		h = 1 - smooth(math.Min(1, (t-p.RootWeight)/ramp))
	}
	acc := map[int]float64{}
	if h > 0 {
		acc[0] = h
	}
	if h < 1 {
		// segment j's midpoint sits at (j+0.5)/b along the strand
		x := t*float64(b) - 0.5
		j0 := int(math.Floor(x))
		f := x - float64(j0)
		segs := [][2]float64{{float64(j0), 1 - f}, {float64(j0 + 1), f}}
		for _, ch := range chains {
			for _, sg := range segs {
				j := max(0, min(b-1, int(sg[0])))
				if w := (1 - h) * ch.Weight * sg[1]; w > 0 {
					acc[1+ch.Group*b+j] += w
				}
			}
		}
	}
	out := make([]Influence, 0, len(acc))
	for g, w := range acc {
		out = append(out, Influence{g, w})
	}
	sort.Slice(out, func(a, b int) bool {
		return out[a].Weight > out[b].Weight || out[a].Weight == out[b].Weight && out[a].Group < out[b].Group
	})
	if len(out) > MaxInfluences {
		out = out[:MaxInfluences]
	}
	total := 0.0
	for _, w := range out {
		total += w.Weight
	}
	for i := range out {
		out[i].Weight /= total
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Group < out[b].Group })
	return out
}

// WeightBits is the precision the weights are written at: 1/2^WeightBits.
const WeightBits = 12

// WeightCall is one vertex_group.add(verts, weight, 'ADD') call.
type WeightCall struct {
	Group  int
	Weight float64
	Verts  []int
}

// WeightCalls writes the weights as few vertex-group calls: each weight is
// rounded to a whole number of 1/2^WeightBits units, the units of a vertex
// summing to exactly 2^WeightBits (largest remainder), and split into its
// binary digits. Group g's vertices with digit b set get 2^(b-WeightBits)
// added, so each group takes at most WeightBits+1 calls however many
// distinct weights it has, and the sums are exactly 1 in float32.
func WeightCalls(weights [][]Influence, groups int) []WeightCall {
	const unit = 1 << WeightBits
	bits := make([][WeightBits + 1][]int, groups)
	for v, ws := range weights {
		units := make([]int, len(ws))
		type rem struct {
			i int
			r float64
		}
		rs := make([]rem, len(ws))
		left := unit
		for i, w := range ws {
			x := w.Weight * unit
			units[i] = int(math.Floor(x))
			rs[i] = rem{i, x - float64(units[i])}
			left -= units[i]
		}
		sort.Slice(rs, func(a, b int) bool { return rs[a].r > rs[b].r || rs[a].r == rs[b].r && rs[a].i < rs[b].i })
		for i := 0; i < left; i++ {
			units[rs[i%len(rs)].i]++
		}
		for i, w := range ws {
			for b := 0; b <= WeightBits; b++ {
				if units[i]&(1<<b) != 0 {
					bits[w.Group][b] = append(bits[w.Group][b], v)
				}
			}
		}
	}
	var out []WeightCall
	for g := range bits {
		for b := WeightBits; b >= 0; b-- {
			if len(bits[g][b]) > 0 {
				out = append(out, WeightCall{g, math.Ldexp(1, b-WeightBits), bits[g][b]})
			}
		}
	}
	return out
}

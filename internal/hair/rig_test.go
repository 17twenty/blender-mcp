package hair

import (
	"math"
	"testing"
)

func smallGroom(t *testing.T) (Groom, []Strand) {
	t.Helper()
	g, err := Generate(Params{Skull: Ellipsoid{Radii: Vec{0.1, 0.1, 0.1}}, FrontZ: 0.03, SideZ: 0, BackZ: -0.03,
		Count: 300, Segments: 10, Length: 0.15, Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	ss, err := SplitStrands(g.Verts, g.RootTip)
	if err != nil {
		t.Fatal(err)
	}
	return g, ss
}

func TestSplitStrands(t *testing.T) {
	g, ss := smallGroom(t)
	if len(ss) != g.Strands {
		t.Fatalf("%d strands, want %d", len(ss), g.Strands)
	}
	for i, s := range ss {
		if len(s.Verts) != 20 || len(s.Path) != 10 {
			t.Fatalf("strand %d: %d verts, %d points", i, len(s.Verts), len(s.Path))
		}
	}
	if _, err := SplitStrands([]Vec{{}, {}}, []float32{0, 0}); err == nil {
		t.Error("a strand of one point was accepted")
	}
}

func TestRigGroom(t *testing.T) {
	g, ss := smallGroom(t)
	p := RigParams{Chains: 8, BonesPerChain: 4, RootWeight: 0.15}
	r, err := RigGroom(ss, g.RootTip, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Chains) != 8 {
		t.Fatalf("%d chains", len(r.Chains))
	}
	for c, j := range r.Chains {
		if len(j) != 5 {
			t.Fatalf("chain %d has %d joints", c, len(j))
		}
		// evenly spaced by arc length
		l0 := j[1].sub(j[0]).len()
		for k := 1; k < 4; k++ {
			if l := j[k+1].sub(j[k]).len(); math.Abs(l-l0) > 0.35*l0 {
				t.Errorf("chain %d: segment %d is %.4f m, segment 0 %.4f m", c, k, l, l0)
			}
		}
		// roots near the scalp (radius 0.1)
		if d := j[0].len(); d < 0.08 || d > 0.13 {
			t.Errorf("chain %d root %.3f m from the head centre", c, d)
		}
	}
	for v, ws := range r.Weights {
		if len(ws) == 0 || len(ws) > MaxInfluences {
			t.Fatalf("vertex %d: %d influences", v, len(ws))
		}
		sum := 0.0
		for _, w := range ws {
			sum += w.Weight
		}
		if math.Abs(sum-1) > 1e-9 {
			t.Fatalf("vertex %d weights sum to %g", v, sum)
		}
		tip := float64(g.RootTip[v])
		if tip <= p.RootWeight && (len(ws) != 1 || ws[0].Group != 0) {
			t.Fatalf("vertex %d at %.2f below root_weight is not all on the parent: %v", v, tip, ws)
		}
		if tip == 1 {
			for _, w := range ws {
				if w.Group == 0 {
					t.Fatalf("tip vertex %d still on the parent bone: %v", v, ws)
				}
			}
		}
	}
	// the same call gives the same rig
	r2, _ := RigGroom(ss, g.RootTip, p)
	if r2.Chains[3][4] != r.Chains[3][4] {
		t.Error("rig is not deterministic")
	}
	// fewer strands than chains: one chain per strand
	r3, err := RigGroom(ss[:3], g.RootTip[:60], p)
	if err != nil || len(r3.Chains) != 3 {
		t.Errorf("3 strands gave %d chains, %v", len(r3.Chains), err)
	}
	if _, err := RigGroom(ss, g.RootTip, RigParams{Chains: 4, BonesPerChain: 4, RootWeight: 1}); err == nil {
		t.Error("root_weight 1 accepted")
	}
}

// Neighbouring strands blend: the chain weights vary continuously as a
// strand slides between chains, with no jump where the nearest pair changes.
func TestChainBlendContinuous(t *testing.T) {
	line := func(x float64) []Vec {
		out := make([]Vec, pathSamples)
		for i := range out {
			out[i] = Vec{x, 0, -float64(i) * 0.01}
		}
		return out
	}
	chains := [][]Vec{line(0), line(1), line(2), line(3)}
	weightOf := func(ws []Influence, c int) float64 {
		for _, w := range ws {
			if w.Group == c {
				return w.Weight
			}
		}
		return 0
	}
	prev := chainBlend(line(0), chains)
	for x := 0.001; x <= 3; x += 0.001 {
		cur := chainBlend(line(x), chains)
		for c := range chains {
			if d := math.Abs(weightOf(cur, c) - weightOf(prev, c)); d > 0.02 {
				t.Fatalf("chain %d weight jumps by %.3f at x=%.3f", c, d, x)
			}
		}
		prev = cur
	}
}

func TestWeightCalls(t *testing.T) {
	ws := [][]Influence{{{0, 1}}, {{0, 0.3}, {2, 0.7}}, {{1, 1.0 / 3}, {2, 1.0 / 3}, {3, 1.0 / 3}}}
	sum := make([]map[int]float64, len(ws))
	for i := range sum {
		sum[i] = map[int]float64{}
	}
	for _, c := range WeightCalls(ws, 4) {
		for _, v := range c.Verts {
			sum[v][c.Group] += c.Weight
		}
	}
	for v, in := range ws {
		total := 0.0
		for _, w := range in {
			if d := math.Abs(sum[v][w.Group] - w.Weight); d > 1.0/(1<<WeightBits) {
				t.Errorf("vertex %d group %d: %g, want %g", v, w.Group, sum[v][w.Group], w.Weight)
			}
			total += sum[v][w.Group]
		}
		if total != 1 {
			t.Errorf("vertex %d sums to %v", v, total)
		}
	}
}

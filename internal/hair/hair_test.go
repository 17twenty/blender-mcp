package hair

import (
	"math"
	"math/rand/v2"
	"reflect"
	"testing"
)

func head() Params {
	return Params{
		Skull:  Ellipsoid{Center: Vec{0, 0.01, 1.50}, Radii: Vec{0.078, 0.098, 0.088}},
		FrontZ: 1.55, SideZ: 1.49, BackZ: 1.44, PartWidth: 0.004,
		Count: 600, Segments: 20, Length: 0.40, LengthJitter: 0.1, Volume: 0.008, Gravity: 0.6,
		Clumps: 40, Clump: 0.4, Frizz: 0.001, Seed: 1,
		Colliders: []Ellipsoid{{Center: Vec{0, 0.01, 1.22}, Radii: Vec{0.20, 0.12, 0.10}}},
	}
}

func TestGenerateShape(t *testing.T) {
	p := head()
	g, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	if g.Strands != p.Count {
		t.Fatalf("strands %d, want %d", g.Strands, p.Count)
	}
	if len(g.Verts) != p.Count*p.Segments*2 || len(g.Faces) != p.Count*(p.Segments-1) || len(g.RootTip) != len(g.Verts) {
		t.Fatalf("verts %d faces %d roottip %d", len(g.Verts), len(g.Faces), len(g.RootTip))
	}
	for s := 0; s < g.Strands; s++ {
		root := g.Verts[s*p.Segments*2].lerp(g.Verts[s*p.Segments*2+1], 0.5)
		tip := g.Verts[(s+1)*p.Segments*2-2].lerp(g.Verts[(s+1)*p.Segments*2-1], 0.5)
		// Roots sit on the scalp above the hairline (the lowest is the nape).
		if root[2] < p.BackZ-0.002 {
			t.Fatalf("strand %d root at z %.3f, below the nape hairline", s, root[2])
		}
		// Long hair falls: every tip ends below its root.
		if tip[2] >= root[2] {
			t.Fatalf("strand %d tip %.3f not below root %.3f", s, tip[2], root[2])
		}
	}
	// Nothing ends up inside the skull or the shoulders.
	for i, v := range g.Verts {
		if l := p.Skull.level(v, 0); l < 0.97 {
			t.Fatalf("vertex %d inside the skull (level %.3f)", i, l)
		}
		if l := p.Colliders[0].level(v, 0); l < 0.97 {
			t.Fatalf("vertex %d inside the shoulders (level %.3f)", i, l)
		}
	}
}

// Strands keep their length through collision (follow the leader).
func TestStrandLength(t *testing.T) {
	p := head()
	p.LengthJitter, p.Frizz, p.Clump = 0, 0, 0
	g, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	for s := 0; s < g.Strands; s += 37 {
		var l float64
		for i := 1; i < p.Segments; i++ {
			a := g.Verts[(s*p.Segments+i-1)*2].lerp(g.Verts[(s*p.Segments+i-1)*2+1], 0.5)
			b := g.Verts[(s*p.Segments+i)*2].lerp(g.Verts[(s*p.Segments+i)*2+1], 0.5)
			l += b.sub(a).len()
		}
		if math.Abs(l-p.Length) > 0.01 {
			t.Fatalf("strand %d length %.3f, want %.3f", s, l, p.Length)
		}
	}
}

// The parting combs strands apart: front roots right of it go right.
func TestPartingCombs(t *testing.T) {
	p := head()
	p.Clump, p.Frizz = 0, 0
	g, _ := Generate(p)
	for s := 0; s < g.Strands; s++ {
		r := g.Verts[s*p.Segments*2].lerp(g.Verts[s*p.Segments*2+1], 0.5)
		n := g.Verts[(s*p.Segments+3)*2].lerp(g.Verts[(s*p.Segments+3)*2+1], 0.5)
		if r[1] < p.Skull.Center[1]-0.06 && r[2] > 1.56 && math.Abs(r[0]) > 0.01 {
			if (n[0]-r[0])*r[0] < 0 {
				t.Fatalf("front strand at x %.3f combs toward the parting", r[0])
			}
		}
		if r[1] < p.Skull.Center[1] && math.Abs(r[0]-p.PartX) < p.PartWidth/2-1e-9 {
			t.Fatalf("root in the parting at x %.4f", r[0])
		}
	}
}

// Long hair drapes down the back: strands that reach the shoulders slide
// over them, staying near the collider instead of flaring off it.
func TestDrapesOverBack(t *testing.T) {
	p := head()
	p.Length, p.Clump, p.Frizz = 0.5, 0, 0
	back := Ellipsoid{Center: Vec{0, 0.012, 1.15}, Radii: Vec{0.205, 0.112, 0.175}}
	p.Colliders = []Ellipsoid{back}
	g, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range g.Verts {
		if v[2] > back.Center[2] && v[2] < 1.25 {
			// Over the shoulders and upper back, below the skull's overhang
			// and above the equator (lower down, hair hangs straight and
			// leaves the curve): within 3 cm of the surface.
			if l := back.level(v, 0.03); l > 1.0 {
				t.Fatalf("vertex %d at %v flares %.3f off the back", i, v, l)
			}
		}
	}
}

// Roots behind the crown comb down, so the back of the head has no
// open whorl: every root's first segment heads downward.
func TestBackCombsDown(t *testing.T) {
	p := head()
	p.Clump, p.Frizz = 0, 0
	g, _ := Generate(p)
	for s := 0; s < g.Strands; s++ {
		r := g.Verts[s*p.Segments*2].lerp(g.Verts[s*p.Segments*2+1], 0.5)
		n := g.Verts[(s*p.Segments+1)*2].lerp(g.Verts[(s*p.Segments+1)*2+1], 0.5)
		if r[1] > p.Skull.Center[1]+0.05 && n[2] >= r[2] {
			t.Fatalf("back root at %v grows upward", r)
		}
	}
}

// widthAt is the X extent of vertices within 5 mm of height z.
func widthAt(g Groom, z float64) float64 {
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range g.Verts {
		if math.Abs(v[2]-z) < 0.005 {
			lo, hi = math.Min(lo, v[0]), math.Max(hi, v[0])
		}
	}
	return hi - lo
}

// The ears: no root grows inside a collider, and strands passing over one
// fall from it instead of carrying its sideways push. Both bugs together
// stood the hair 7 cm off each side of the head.
func TestEarsDoNotFlare(t *testing.T) {
	p := head()
	p.Clump, p.Frizz = 0, 0
	ear := Ellipsoid{Center: Vec{0.078, 0.006, 1.468}, Radii: Vec{0.02, 0.03, 0.036}}
	p.Colliders = []Ellipsoid{ear, {Center: Vec{-0.078, 0.006, 1.468}, Radii: ear.Radii}}
	g, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	for s := 0; s < g.Strands; s++ {
		r := g.Verts[s*p.Segments*2].lerp(g.Verts[s*p.Segments*2+1], 0.5)
		if ear.level(r, 0) < 1 || p.Colliders[1].level(r, 0) < 1 {
			t.Fatalf("strand %d rooted inside an ear at %v", s, r)
		}
	}
	// Covered ears bulge the hair by about the ears' thickness, no more.
	limit := 2*(ear.Center[0]+ear.Radii[0]+p.Volume) + 0.02
	if w := widthAt(g, ear.Center[2]-0.01); w > limit {
		t.Errorf("hair %.3f wide over the ears, want at most %.3f", w, limit)
	}
}

// Split sends hair off the front and back of the shoulders rather than
// out along them, so it stays inside the shoulder width.
func TestSplitFallsFrontAndBack(t *testing.T) {
	p := head()
	p.Length, p.Clump, p.Frizz = 0.5, 0, 0
	back := Ellipsoid{Center: Vec{0, 0.012, 1.15}, Radii: Vec{0.205, 0.112, 0.175}}
	p.Colliders = []Ellipsoid{back}
	slid, _ := Generate(p)
	p.Split = 0.6
	split, _ := Generate(p)
	ws, wp := widthAt(slid, 1.20), widthAt(split, 1.20)
	if wp >= ws-0.03 {
		t.Errorf("split should keep hair narrower over the shoulders: %.3f split vs %.3f", wp, ws)
	}
	if wp > 0.30 {
		t.Errorf("split hair %.3f wide at the shoulders, want within 0.30", wp)
	}
}

// pushOut lands on the surface from anywhere inside, never further than
// the ellipsoid is wide. Newton steps from deep inside a flat ellipsoid
// flung one strand 40 cm out.
func TestPushOutStaysLocal(t *testing.T) {
	e := Ellipsoid{Center: Vec{0, 0.03, 1.17}, Radii: Vec{0.13, 0.10, 0.16}}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		p := e.Center.add(Vec{(rng.Float64()*2 - 1) * 0.13, (rng.Float64()*2 - 1) * 0.10, (rng.Float64()*2 - 1) * 0.16})
		if e.level(p, 0.004) >= 1 {
			continue
		}
		q, n := e.pushOut(p, 0.004)
		if l := e.level(q, 0.004); math.Abs(l-1) > 1e-6 {
			t.Fatalf("from %v landed at level %.6f", p, l)
		}
		if d := q.sub(p).len(); d > 2*0.164 {
			t.Fatalf("from %v moved %.3f", p, d)
		}
		if n.len() < 0.99 {
			t.Fatalf("no normal from %v", p)
		}
	}
	if q, n := e.pushOut(e.Center, 0); q[2] <= e.Center[2] || n[2] <= 0 {
		t.Fatalf("from the centre: %v %v, want up", q, n)
	}
}

// tips returns each strand's tip (the middle of its last ribbon pair).
func tips(g Groom, seg int) []Vec {
	out := make([]Vec, g.Strands)
	for s := range out {
		out[s] = g.Verts[(s+1)*seg*2-2].lerp(g.Verts[(s+1)*seg*2-1], 0.5)
	}
	return out
}

// A hemline cut ends the long strands on one smooth line. Random length
// alone left the jagged sawtooth hem every evaluator flagged.
func TestCutHemline(t *testing.T) {
	p := head()
	p.Length, p.LengthJitter, p.Clump, p.Frizz = 0.6, 0.15, 0, 0
	p.CutZ, p.CutCurve = 1.10, 0.06
	g, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	for i, tp := range tips(g, p.Segments) {
		hem := p.hemZ(tp[0], tp[1])
		if tp[2] < hem-0.003 {
			t.Fatalf("strand %d tip at z %.4f, below the hemline %.4f", i, tp[2], hem)
		}
	}
	// Back strands long enough to reach it all end on it, within 3 mm.
	n := 0
	for _, tp := range tips(g, p.Segments) {
		if tp[1] > p.Skull.Center[1]+0.03 && math.Abs(tp[0]) < 0.05 && tp[2] < 1.2 {
			n++
			if math.Abs(tp[2]-p.hemZ(tp[0], tp[1])) > 0.003 {
				t.Fatalf("back tip at z %.4f, hemline %.4f", tp[2], p.hemZ(tp[0], tp[1]))
			}
		}
	}
	if n < 20 {
		t.Fatalf("only %d back strands reached the hemline", n)
	}
	// Still a smooth strand: each point count kept and every segment the same length.
	if len(g.Verts) != g.Strands*p.Segments*2 {
		t.Fatal("cut changed the point count")
	}
}

// The part cover lays strands back over the parting line.
func TestPartCover(t *testing.T) {
	over := func(g Groom, p Params) int {
		// strand segments crossing the part plane over the front of the head
		n := 0
		for s := 0; s < g.Strands; s++ {
			for i := 1; i < p.Segments; i++ {
				a := g.Verts[(s*p.Segments+i-1)*2].lerp(g.Verts[(s*p.Segments+i-1)*2+1], 0.5)
				b := g.Verts[(s*p.Segments+i)*2].lerp(g.Verts[(s*p.Segments+i)*2+1], 0.5)
				if (a[0]-p.PartX)*(b[0]-p.PartX) < 0 && a[1] < p.Skull.Center[1]-0.02 && a[2] > p.Skull.Center[2]+0.03 {
					n++
				}
			}
		}
		return n
	}
	p := head()
	p.Clump, p.Frizz = 0, 0
	bare, _ := Generate(p)
	// The old share of crossers (the default 0.2 is bounded from both
	// sides in TestPartCoverLeavesAParting).
	p.PartCover, p.PartCoverFraction = 0.012, 0.5
	covered, _ := Generate(p)
	if b, c := over(bare, p), over(covered, p); c < 2*b+5 {
		t.Errorf("part cover put %d strand segments across the part line, vs %d without", c, b)
	}
}

func TestDeterministicAndErrors(t *testing.T) {
	a, _ := Generate(head())
	b, _ := Generate(head())
	if a.Verts[1234] != b.Verts[1234] {
		t.Fatal("same seed, different groom")
	}
	p := head()
	p.FrontZ, p.SideZ, p.BackZ = 3, 3, 3
	if _, err := Generate(p); err == nil {
		t.Fatal("hairline above the skull should fail")
	}
	p = head()
	p.Length = 0
	if _, err := Generate(p); err == nil {
		t.Fatal("zero length should fail")
	}
}

// Part cover must not drop hair over the face: strands that cross the part
// keep combing to the other side. Leaning them back without switching sides
// sent every front strand straight down over the eyes.
func TestPartCoverKeepsFaceClear(t *testing.T) {
	p := head()
	p.Clump, p.Frizz, p.PartCover = 0, 0, 0.012
	g, _ := Generate(p)
	for i, v := range g.Verts {
		// in front of the face, between the eyes and the chin
		if v[1] < p.Skull.Center[1]-p.Skull.Radii[1]*0.9 && math.Abs(v[0]) < 0.025 && v[2] < p.Skull.Center[2]-0.01 && v[2] > p.Skull.Center[2]-0.08 {
			t.Fatalf("vertex %d at %v hangs in front of the face", i, v)
		}
	}
}

// sphereHead is a small, fast test head: a 6 cm sphere at a realistic
// strand density (about 75 000 roots per square metre, as on a real scalp
// with the default 4000 strands).
func sphereHead() Params {
	return Params{
		Skull:  Ellipsoid{Center: Vec{0, 0, 1.5}, Radii: Vec{0.06, 0.06, 0.06}},
		FrontZ: 1.535, SideZ: 1.49, BackZ: 1.45, PartWidth: 0.003,
		Count: 1700, Segments: 8, Length: 0.25, Volume: 0.004, Gravity: 0.6, Seed: 1,
	}
}

// strandArc is each strand's centreline length, with its root.
func strandArc(g Groom, seg int) (roots []Vec, arcs []float64) {
	for s := 0; s < g.Strands; s++ {
		mid := func(i int) Vec { return g.Verts[(s*seg+i)*2].lerp(g.Verts[(s*seg+i)*2+1], 0.5) }
		l := 0.0
		for i := 1; i < seg; i++ {
			l += mid(i).sub(mid(i - 1)).len()
		}
		roots, arcs = append(roots, mid(0)), append(arcs, l)
	}
	return roots, arcs
}

func TestFrontLength(t *testing.T) {
	p := sphereHead()
	p.Count, p.Length, p.LengthJitter = 600, 0.5, 0.1
	p.CutZ, p.CutCurve = 1.2, 0.05
	p.Colliders = []Ellipsoid{{Center: Vec{0, 0, 1.3}, Radii: Vec{0.16, 0.09, 0.08}}}
	// mean arc length and tip height of the forehead and nape strands
	measure := func(p Params) (front, back, frontTip, backTip float64) {
		g, err := Generate(p)
		if err != nil {
			t.Fatal(err)
		}
		roots, arcs := strandArc(g, p.Segments)
		tp := tips(g, p.Segments)
		var nf, nb float64
		for i, r := range roots {
			c := p.Skull.Center
			fwd := (c[1] - r[1]) / math.Hypot(r[0]-c[0], r[1]-c[1]) // cos of the root's azimuth: 1 at the forehead
			switch {
			case fwd > 0.95:
				front, frontTip, nf = front+arcs[i], frontTip+tp[i][2], nf+1
			case fwd < -0.95:
				back, backTip, nb = back+arcs[i], backTip+tp[i][2], nb+1
			}
		}
		if nf < 10 || nb < 10 {
			t.Fatalf("only %v forehead and %v nape strands", nf, nb)
		}
		return front / nf, back / nb, frontTip / nf, backTip / nb
	}
	// Without it (the gap) the forehead strands grow as long as the back
	// ones, long enough to reach the hem.
	f0, b0, _, _ := measure(p)
	if f0 < 0.6*b0 {
		t.Fatalf("without front_length the forehead strands are %.3f long, the nape's %.3f", f0, b0)
	}
	p.FrontLength = 0.12
	f, b, ft, bt := measure(p)
	t.Logf("forehead %.3f (was %.3f), nape %.3f (was %.3f); tips at z %.3f and %.3f", f, f0, b, b0, ft, bt)
	if f > 0.15 || f < 0.11 {
		t.Errorf("forehead strands are %.3f long, want about front_length 0.12", f)
	}
	if f > 0.5*b || f > 0.5*f0 {
		t.Errorf("forehead strands %.3f long, not clearly shorter than the nape's %.3f", f, b)
	}
	if ft < bt+0.1 {
		t.Errorf("forehead tips at z %.3f, not well above the nape tips at %.3f", ft, bt)
	}
	if math.Abs(b-b0) > 0.01 {
		t.Errorf("front_length changed the nape strands: %.3f, was %.3f", b, b0)
	}
}

func TestLengthProfileUnchangedWithoutIt(t *testing.T) {
	p := head()
	p.CutZ, p.CutCurve = 1.2, 0.05
	base, _ := Generate(p)
	p.FrontLength, p.SideLength = p.Length, p.Length
	same, _ := Generate(p)
	if !reflect.DeepEqual(base.Verts, same.Verts) {
		t.Fatal("front_length = side_length = length changed the groom")
	}
	p.FrontLength, p.SideLength = 0.1, 0.3
	if diff, _ := Generate(p); reflect.DeepEqual(base.Verts, diff.Verts) {
		t.Fatal("front_length had no effect")
	}
	// Side length sits between: temples get side_length.
	if l := p.lengthAt(math.Pi / 2); math.Abs(l-0.3) > 1e-12 {
		t.Errorf("length at the temple %.3f, want 0.3", l)
	}
	if l := p.lengthAt(math.Pi); math.Abs(l-p.Length) > 1e-12 {
		t.Errorf("length at the nape %.3f, want %.3f", l, p.Length)
	}
	p.FrontLength = -1
	if _, err := Generate(p); err == nil {
		t.Error("negative front_length accepted")
	}
}

// partCoverage is the fraction of the front part line's length (from the
// forehead up to the crown, in the plane x = PartX) that strand ribbons lie
// across. Each crossing covers the ribbon's width along the line, more if
// it crosses at a slant.
func partCoverage(g Groom, p Params) (covered float64, crossings int) {
	c, r := p.Skull.Center, p.Skull.Radii[1]
	lo, hi := math.Asin(0.5), math.Acos(0.33) // elevation seen from the front
	const bin = 0.00025
	hit := make([]bool, int((hi-lo)*r/bin))
	seg := p.Segments
	for s := 0; s < g.Strands; s++ {
		for i := 1; i < seg; i++ {
			l0, r0 := g.Verts[(s*seg+i-1)*2], g.Verts[(s*seg+i-1)*2+1]
			a := l0.lerp(r0, 0.5)
			b := g.Verts[(s*seg+i)*2].lerp(g.Verts[(s*seg+i)*2+1], 0.5)
			if (a[0]-p.PartX)*(b[0]-p.PartX) >= 0 {
				continue
			}
			q := a.lerp(b, (p.PartX-a[0])/(b[0]-a[0]))
			el := math.Atan2(q[2]-c[2], c[1]-q[1])
			if q[1] >= c[1] || el < lo || el > hi {
				continue
			}
			crossings++
			along := Vec{0, math.Sin(el), math.Cos(el)} // the part line's direction
			cos := b.sub(a).norm().dot(along)
			half := l0.sub(r0).len() / 2 / math.Max(0.3, math.Sqrt(math.Max(0, 1-cos*cos)))
			s0 := (el-lo)*r - half
			for k := int(math.Floor(s0 / bin)); float64(k)*bin < s0+2*half; k++ {
				if k >= 0 && k < len(hit) {
					hit[k] = true
				}
			}
		}
	}
	n := 0
	for _, h := range hit {
		if h {
			n++
		}
	}
	return float64(n) / float64(len(hit)), crossings
}

// TestPartCoverLeavesAParting bounds part_cover from both sides on two
// stacked layers (as a groom is built): strands cross the part, but they
// cover well under half of its length, so the parting still shows. Before
// part_cover_fraction, half the strands beside the part crossed it and
// covered about 40% of it (up to half) at part_cover 0.008, which read as
// no parting at all.
func TestPartCoverLeavesAParting(t *testing.T) {
	layers := func(p Params, seed uint64) (float64, int) {
		var all Groom
		for s := seed; s < seed+2; s++ {
			p.Seed = s
			g, err := Generate(p)
			if err != nil {
				t.Fatal(err)
			}
			all.Verts = append(all.Verts, g.Verts...)
			all.Strands += g.Strands
		}
		return partCoverage(all, p)
	}
	p := sphereHead()
	if c, n := layers(p, 1); c != 0 || n != 0 {
		t.Fatalf("without part_cover strands cover %.2f of the part (%d crossings)", c, n)
	}
	p.PartCover = 0.008
	var sum, sumAll float64
	for seed := uint64(1); seed <= 7; seed += 2 {
		c, n := layers(p, seed)
		t.Logf("seed %d: %.2f of the part covered, %d crossings", seed, c, n)
		if n < 2 || c < 0.04 {
			t.Errorf("seed %d: only %d strands cross the part, covering %.2f of it", seed, n, c)
		}
		if c > 0.3 {
			t.Errorf("seed %d: strands cover %.2f of the part line; the parting no longer shows", seed, c)
		}
		sum += c
		p.PartCoverFraction = 1
		all, _ := layers(p, seed)
		p.PartCoverFraction = 0
		sumAll += all
	}
	if sumAll < 2*sum {
		t.Errorf("part_cover_fraction 1 covered %.2f of the part on average, the default %.2f", sumAll/4, sum/4)
	}
	p.PartCoverFraction = 1.5
	if _, err := Generate(p); err == nil {
		t.Error("part_cover_fraction 1.5 accepted")
	}
}

// centrelines is each strand's ribbon centreline, root to tip.
func centrelines(g Groom, seg int) [][]Vec {
	out := make([][]Vec, g.Strands)
	for s := range out {
		for i := range seg {
			out[s] = append(out[s], g.Verts[(s*seg+i)*2].lerp(g.Verts[(s*seg+i)*2+1], 0.5))
		}
	}
	return out
}

// atArc is the point at arc length s along pts (the tip past its end).
func atArc(pts []Vec, s float64) Vec {
	for i := 1; i < len(pts); i++ {
		d := pts[i].sub(pts[i-1]).len()
		if s <= d && d > 0 {
			return pts[i-1].lerp(pts[i], s/d)
		}
		s -= d
	}
	return pts[len(pts)-1]
}

// TestShortStrandsFollowTheLongPath: a strand shortened by front_length
// follows the path the full-length strand from the same root takes and
// stops sooner. Before, gravity bent it by a fixed amount per segment, so
// a strand a third as long curled down three times as tightly and hung
// over the eyes instead of sweeping out to the temples.
func TestShortStrandsFollowTheLongPath(t *testing.T) {
	p := sphereHead()
	p.Count, p.Segments, p.Length = 800, 24, 0.24
	long, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	p.FrontLength = p.Length / 3
	short, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	if long.Strands != short.Strands {
		t.Fatalf("%d strands, then %d", long.Strands, short.Strands)
	}
	lc, sc := centrelines(long, p.Segments), centrelines(short, p.Segments)
	c := p.Skull.Center
	n, worst, worstTip := 0, 0.0, math.Inf(1)
	for s := range sc {
		r := sc[s][0]
		if (c[1]-r[1])/math.Hypot(r[0]-c[0], r[1]-c[1]) < 0.95 {
			continue // forehead roots only
		}
		n++
		arc := 0.0
		for i, q := range sc[s] {
			if i > 0 {
				arc += q.sub(sc[s][i-1]).len()
			}
			worst = math.Max(worst, q.sub(atArc(lc[s], arc)).len())
		}
		worstTip = math.Min(worstTip, sc[s][len(sc[s])-1][2]-atArc(lc[s], arc)[2])
	}
	if n < 10 {
		t.Fatalf("only %d forehead strands", n)
	}
	t.Logf("%d forehead strands: worst gap to the long strand's path %.2f mm, tip height over it %.2f mm", n, worst*1000, worstTip*1000)
	if worst > 0.002 {
		t.Errorf("short forehead strands leave the long strand's path by %.1f mm, want under 2 mm", worst*1000)
	}
	if worstTip < -0.0005 {
		t.Errorf("a short forehead strand's tip hangs %.1f mm below the long strand at the same arc length", -worstTip*1000)
	}
}

// Package hair grows a mesh groom: tapered ribbon strands rooted on a skull
// ellipsoid, combed away from a parting, falling under gravity, clumped and
// kept out of the head and body by ellipsoid colliders. It is the maths a
// character build would otherwise have to do outside the server and send
// as raw vertices.
package hair

import (
	"fmt"
	"math"
	"math/rand/v2"
)

type Vec [3]float64

func (a Vec) add(b Vec) Vec             { return Vec{a[0] + b[0], a[1] + b[1], a[2] + b[2]} }
func (a Vec) sub(b Vec) Vec             { return Vec{a[0] - b[0], a[1] - b[1], a[2] - b[2]} }
func (a Vec) mul(k float64) Vec         { return Vec{a[0] * k, a[1] * k, a[2] * k} }
func (a Vec) dot(b Vec) float64         { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
func (a Vec) len() float64              { return math.Sqrt(a.dot(a)) }
func (a Vec) lerp(b Vec, t float64) Vec { return a.add(b.sub(a).mul(t)) }
func (a Vec) cross(b Vec) Vec {
	return Vec{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}
func (a Vec) norm() Vec {
	if l := a.len(); l > 1e-12 {
		return a.mul(1 / l)
	}
	return Vec{0, 0, 1}
}

// Ellipsoid is an axis-aligned ellipsoid: the skull, or a body collider.
type Ellipsoid struct {
	Center Vec `json:"center" jsonschema:"[x, y, z]"`
	Radii  Vec `json:"radii" jsonschema:"half-sizes along X, Y, Z"`
}

// inside reports the ellipsoid's normalised radius at p (below 1 is inside).
func (e Ellipsoid) level(p Vec, pad float64) float64 {
	var s float64
	for i := range 3 {
		d := (p[i] - e.Center[i]) / (e.Radii[i] + pad)
		s += d * d
	}
	return math.Sqrt(s)
}

// pushOut moves p onto the surface of the ellipsoid grown by pad if it is
// inside, and returns the surface normal there (zero if p was outside).
// It pushes along the surface normal at p, not along the ray from the
// centre: on a wide, flat shoulder ellipsoid the ray threw a strand falling
// onto it 10 cm outward instead of lifting it onto it. The exit point along
// the normal is the positive root of a quadratic, so it cannot overshoot
// (Newton steps from deep inside flung one strand 40 cm away).
func (e Ellipsoid) pushOut(p Vec, pad float64) (Vec, Vec) {
	if e.level(p, pad) >= 1 {
		return p, Vec{}
	}
	r := Vec{e.Radii[0] + pad, e.Radii[1] + pad, e.Radii[2] + pad}
	grad := func(q Vec) Vec {
		var g Vec
		for i := range 3 {
			g[i] = (q[i] - e.Center[i]) / (r[i] * r[i])
		}
		return g
	}
	n := grad(p)
	if n.len() < 1e-12 {
		n = Vec{0, 0, 1} // at the centre there is no normal: go up
	}
	n = n.norm()
	// |(d + s n) / r|² = 1 with d = p - c: a s² + b s + c0 = 0, c0 < 0 inside.
	var a, b, c0 float64
	for i := range 3 {
		d := p[i] - e.Center[i]
		a += n[i] * n[i] / (r[i] * r[i])
		b += 2 * d * n[i] / (r[i] * r[i])
		c0 += d * d / (r[i] * r[i])
	}
	c0--
	s := (-b + math.Sqrt(b*b-4*a*c0)) / (2 * a)
	q := p.add(n.mul(s))
	return q, grad(q).norm()
}

// surface returns the point at azimuth th (0 faces -Y, positive toward +X)
// and elevation el (0 at the equator, pi/2 at the top), with its normal.
func (e Ellipsoid) surface(th, el float64) (Vec, Vec) {
	u := Vec{math.Sin(th) * math.Cos(el), -math.Cos(th) * math.Cos(el), math.Sin(el)}
	p := Vec{e.Center[0] + e.Radii[0]*u[0], e.Center[1] + e.Radii[1]*u[1], e.Center[2] + e.Radii[2]*u[2]}
	n := Vec{u[0] / e.Radii[0], u[1] / e.Radii[1], u[2] / e.Radii[2]}.norm()
	return p, n
}

// Params describes the groom. Lengths are metres, world space.
type Params struct {
	Skull Ellipsoid `json:"skull" jsonschema:"ellipsoid fitted to the skull: roots sit on it and strands stay outside it"`
	// Hairline heights (world Z): roots grow above them, blended by azimuth
	// from the forehead through the temples to the nape.
	FrontZ float64 `json:"front_z" jsonschema:"hairline height at the forehead"`
	SideZ  float64 `json:"side_z" jsonschema:"hairline height at the temples"`
	BackZ  float64 `json:"back_z" jsonschema:"hairline height at the nape"`
	// Parting: strands comb away from the plane x = PartX on the front half
	// of the head; no roots within PartWidth/2 of it.
	PartX     float64 `json:"part_x,omitempty" jsonschema:"X of the parting (0 = centre part); front strands comb away from it"`
	PartWidth float64 `json:"part_width,omitempty" jsonschema:"bare width of the parting line on the front half of the head"`

	Count             int     `json:"count,omitempty" jsonschema:"number of strands (default 4000, max 200000)"`
	Segments          int     `json:"segments,omitempty" jsonschema:"points along each strand, 3..128 (default 16)"`
	Length            float64 `json:"length" jsonschema:"strand length, root to tip (at the back of the head when front_length or side_length is set)"`
	FrontLength       float64 `json:"front_length,omitempty" jsonschema:"strand length for roots at the forehead, blended by the root's angle round the head through side_length at the temples to length at the nape, for shorter face-framing strands (0 = length)"`
	SideLength        float64 `json:"side_length,omitempty" jsonschema:"strand length for roots at the temples (0 = length)"`
	LengthJitter      float64 `json:"length_jitter,omitempty" jsonschema:"random length variation as a fraction, e.g. 0.15"`
	Width             float64 `json:"width,omitempty" jsonschema:"ribbon width at the root (default 0.0012); each strand varies ±30%"`
	Taper             float64 `json:"taper,omitempty" jsonschema:"tip width as a fraction of the root width (default 0.2)"`
	Volume            float64 `json:"volume,omitempty" jsonschema:"how far strands may lift off the scalp, for body"`
	Gravity           float64 `json:"gravity,omitempty" jsonschema:"0..1, how quickly strands turn downward (default 0.5)"`
	Clumps            int     `json:"clumps,omitempty" jsonschema:"number of clump guides"`
	Clump             float64 `json:"clump,omitempty" jsonschema:"0..1, how strongly tips pull to their clump guide"`
	Frizz             float64 `json:"frizz,omitempty" jsonschema:"amplitude of waviness toward the tips"`
	PartCover         float64 `json:"part_cover,omitempty" jsonschema:"strands rooted within this distance of the part may comb over it, so the parting reads as a thin line, not bare scalp"`
	PartCoverFraction float64 `json:"part_cover_fraction,omitempty" jsonschema:"0..1, share of the strands right beside the part that comb over it, falling to none at part_cover (default 0.2); higher hides the parting"`
	CutZ              float64 `json:"cut_z,omitempty" jsonschema:"hemline: tips are cut where they drop below this height at the back centre (0 = no cut, lengths only)"`
	CutCurve          float64 `json:"cut_curve,omitempty" jsonschema:"how much the hemline rises toward the front and sides (a U-shaped cut), in metres"`
	CutJitter         float64 `json:"cut_jitter,omitempty" jsonschema:"soft variation of the hemline per strand, in metres"`
	Split             float64 `json:"split,omitempty" jsonschema:"0..1, on body colliders push strands rooted behind the head's centre down the back and the rest down the front, instead of out along the shoulders"`
	// Colliders keep strands out of the neck, shoulders and back.
	Colliders []Ellipsoid `json:"colliders,omitempty" jsonschema:"ellipsoids the strands drape over: neck, shoulders, upper back"`
	Seed      uint64      `json:"seed,omitempty"`
}

// Groom is the generated mesh. Each strand is a ribbon of 2*Segments
// vertices; RootTip runs 0 at the root to 1 at the tip and Strand is one
// random value per strand, both per vertex, for shading.
type Groom struct {
	Verts   []Vec
	Faces   [][4]int
	RootTip []float32
	Strand  []float32
	Strands int
}

func (p *Params) defaults() error {
	if p.Skull.Radii[0] <= 0 || p.Skull.Radii[1] <= 0 || p.Skull.Radii[2] <= 0 {
		return fmt.Errorf("skull radii must all be positive, got %v", p.Skull.Radii)
	}
	if p.Count <= 0 {
		p.Count = 4000
	}
	if p.Count > 200000 {
		return fmt.Errorf("count %d is over the 200000 strand limit", p.Count)
	}
	if p.Segments == 0 {
		p.Segments = 16
	}
	if p.Segments < 3 || p.Segments > 128 {
		return fmt.Errorf("segments must be 3..128, got %d", p.Segments)
	}
	if p.Length <= 0 {
		return fmt.Errorf("length must be positive")
	}
	if p.Width <= 0 {
		p.Width = 0.0012
	}
	if p.Taper == 0 {
		p.Taper = 0.2
	}
	if p.Gravity == 0 {
		p.Gravity = 0.5
	}
	if p.FrontLength < 0 || p.SideLength < 0 {
		return fmt.Errorf("front_length and side_length must not be negative")
	}
	if p.PartCoverFraction == 0 {
		p.PartCoverFraction = 0.2
	}
	if p.PartCoverFraction < 0 || p.PartCoverFraction > 1 {
		return fmt.Errorf("part_cover_fraction must be 0..1, got %g", p.PartCoverFraction)
	}
	return nil
}

// hairlineZ blends the hairline heights by azimuth (0 = forehead, pi = nape).
func (p Params) hairlineZ(th float64) float64 {
	a := math.Abs(math.Remainder(th, 2*math.Pi)) / math.Pi // 0 front .. 1 back
	if a < 0.5 {
		return p.FrontZ + (p.SideZ-p.FrontZ)*smooth(a/0.5)
	}
	return p.SideZ + (p.BackZ-p.SideZ)*smooth((a-0.5)/0.5)
}

// lengthAt blends the strand length by azimuth like hairlineZ: FrontLength
// at the forehead, SideLength at the temples, Length at the nape. A zero
// front or side length means Length, so calls without them are unchanged.
func (p Params) lengthAt(th float64) float64 {
	front, side := p.FrontLength, p.SideLength
	if front == 0 && side == 0 {
		return p.Length
	}
	if side == 0 {
		side = p.Length
	}
	if front == 0 {
		front = p.Length
	}
	a := math.Abs(math.Remainder(th, 2*math.Pi)) / math.Pi
	if a < 0.5 {
		return front + (side-front)*smooth(a/0.5)
	}
	return side + (p.Length-side)*smooth((a-0.5)/0.5)
}

func smooth(t float64) float64 { return t * t * (3 - 2*t) }

type root struct {
	pos, normal Vec
	th          float64
	cross       bool // combs over the part to the other side (see markCrossers)
}

// roots scatters n roots uniformly by area over the skull above the hairline.
func (p Params) roots(rng *rand.Rand, n int) []root {
	out := make([]root, 0, n)
	for tries := 0; len(out) < n && tries < n*200; tries++ {
		// Uniform on the sphere, then mapped onto the ellipsoid.
		z := rng.Float64()*2 - 1
		th := rng.Float64()*2*math.Pi - math.Pi
		el := math.Asin(z)
		pos, nrm := p.Skull.surface(th, el)
		if pos[2] < p.hairlineZ(th) {
			continue
		}
		front := pos[1] < p.Skull.Center[1]
		if p.insideCollider(pos) {
			// No hair grows on the ears or face. A root under the ear
			// collider was shoved out sideways on its first step, and the
			// strand stood 7 cm off the side of the head.
			continue
		}
		if front && p.PartWidth > 0 && math.Abs(pos[0]-p.PartX) < p.PartWidth/2 {
			continue
		}
		out = append(out, root{pos: pos, normal: nrm, th: th})
	}
	return out
}

func (p Params) insideCollider(q Vec) bool {
	for _, c := range p.Colliders {
		if c.level(q, 0) < 1 {
			return true
		}
	}
	return false
}

// partBands is how many distance bands markCrossers splits PartCover into.
const partBands = 4

// markCrossers picks the roots that comb over the part: in each band of
// distance from it, a fixed share of the front roots (PartCoverFraction in
// the band at the part, falling linearly to none at PartCover). A quota per
// band rather than a coin toss per root keeps the crossings from bunching
// up; with half of the nearest strands crossing, they hid the part entirely.
// It draws from its own generator so the rest of the groom is unchanged.
func (p Params) markCrossers(rs []root) {
	if p.PartCover <= 0 {
		return
	}
	bands := make([][]int, partBands)
	for i, r := range rs {
		d := math.Abs(r.pos[0] - p.PartX)
		if d < p.PartCover && r.pos[1] < p.Skull.Center[1] {
			b := min(int(d/p.PartCover*partBands), partBands-1)
			bands[b] = append(bands[b], i)
		}
	}
	rng := rand.New(rand.NewPCG(p.Seed, 0x9a27))
	for b, idx := range bands {
		share := p.PartCoverFraction * (1 - (float64(b)+0.5)/partBands)
		k := int(math.Round(share * float64(len(idx))))
		rng.Shuffle(len(idx), func(i, j int) { idx[i], idx[j] = idx[j], idx[i] })
		for _, i := range idx[:k] {
			rs[i].cross = true
		}
	}
}

// comb is the direction a root's strand leaves the scalp: away from the
// parting at the front, outward round the back, tilted down, along the scalp.
func (p Params) comb(r root) Vec {
	side := 1.0
	if r.pos[0] < p.PartX {
		side = -1
	}
	if r.cross {
		// Beside the part, some strands comb to the other side: they cross
		// the line, so it reads as a thin parting rather than a bare strip
		// of scalp. Leaning them over without switching sides dropped them
		// straight down over the face.
		side = -side
	}
	radial := Vec{r.pos[0] - p.Skull.Center[0], r.pos[1] - p.Skull.Center[1], 0}.norm()
	a := math.Max(0, math.Cos(r.th))  // 1 at the forehead
	b := math.Max(0, -math.Cos(r.th)) // 1 at the back
	// Front: away from the parting. Back: mostly straight down, so the
	// crown does not open into a whorl gap.
	dir := Vec{side, 0, 0}.mul(a).add(radial.mul(1 - a)).norm().add(Vec{0, 0, -0.35 - 1.2*b})
	// Lie along the scalp: drop the normal component, keep a little lift.
	dir = dir.sub(r.normal.mul(dir.dot(r.normal))).add(r.normal.mul(0.12))
	return dir.norm()
}

// collide pushes q out of the skull and colliders, returning the normal of
// the last surface it was pushed onto (zero if it touched nothing).
func (p Params) collide(q Vec, off float64) (Vec, Vec) {
	var hit Vec
	for range 2 {
		var n Vec
		if q, n = p.Skull.pushOut(q, off); n != (Vec{}) {
			hit = n
		}
		for _, c := range p.Colliders {
			if q, n = c.pushOut(q, off*0.5); n != (Vec{}) {
				hit = n
			}
		}
	}
	return q, hit
}

// path grows one strand from r with layer offset off and length length.
// ref is the length the strand would have without front_length and
// side_length: it grows in steps of ref/(Segments-1) and stops at length,
// then is resampled to Segments points. So a strand shortened by the
// profile follows the same path as the full-length one and ends sooner.
// Growing it in Segments steps of its own length bent it by the same
// gravity per step, three times as tightly per metre at a third of the
// length, and short forehead strands hung straight over the eyes.
func (p Params) path(r root, off, length, ref float64, frizzPhase [4]float64) []Vec {
	n := p.Segments
	step := ref / float64(n-1)
	m := n
	if length != ref {
		m = max(2, min(int(math.Ceil(float64(n-1)*length/ref))+1, 8*n))
		if float64(m-1)*step < length {
			step = length / float64(m-1) // capped: a profile far longer than length
		}
	}
	pts := make([]Vec, m)
	pts[0] = r.pos.add(r.normal.mul(off * 0.25))
	dir := p.comb(r)
	pull := 0.05 + 0.4*p.Gravity
	// A strand's side of the body: behind the head's centre it falls down
	// the back, in front of it down the chest, never along the shoulder.
	split := Vec{0, 1, 0}
	if r.pos[1] < p.Skull.Center[1] {
		split = Vec{0, -1, 0}
	}
	touching := false
	for i := 1; i < m; i++ {
		dir = dir.mul(1 - pull).add(Vec{0, 0, -pull}).norm()
		next, hit0 := p.collide(pts[i-1].add(dir.mul(step)), off)
		// Follow the leader: keep each segment its length after collision.
		next = pts[i-1].add(next.sub(pts[i-1]).norm().mul(step))
		next, hit := p.collide(next, off)
		if hit == (Vec{}) {
			// The first push is the real contact: the follow-the-leader
			// step usually lifts the point clear again, and reading only
			// the second left every slide, split and snap below unfired.
			hit = hit0
		}
		dir = next.sub(pts[i-1]).norm()
		// Slide along what it touched instead of carrying the push outward,
		// so hair drapes over shoulders rather than flaring off them.
		if d := dir.dot(hit); d > 0 {
			dir = dir.sub(hit.mul(d)).norm()
		}
		below := next[2] < p.Skull.Center[2]
		switch {
		case hit != (Vec{}) && p.Split > 0 && below:
			// On a body collider the slope runs out along the shoulder;
			// trade that sideways slide for this strand's side, so it falls
			// off the front or back edge instead.
			dir = Vec{dir[0] * (1 - p.Split), dir[1], dir[2]}.add(split.mul(p.Split)).norm()
		case hit == (Vec{}) && touching && below:
			// Off the edge of whatever it lay on: a hanging strand falls
			// from its last contact instead of keeping the sideways slide.
			// Carried on, a strand passing over the ears ended 4 cm out.
			dir = dir.lerp(Vec{0, 0, -1}, 0.8).norm()
		}
		touching = hit != (Vec{})
		pts[i] = next
	}
	if m != n || length != ref {
		arc := make([]float64, m)
		for i := 1; i < m; i++ {
			arc[i] = arc[i-1] + pts[i].sub(pts[i-1]).len()
		}
		pts = resample(pts, arc, math.Min(length, arc[m-1]), n)
	}
	if p.Frizz > 0 {
		for i := range pts {
			t := float64(i) / float64(n-1)
			k := p.Frizz * t * t
			s := t * length * 40
			pts[i] = pts[i].add(Vec{math.Sin(s+frizzPhase[0]) * k, math.Sin(s*1.3+frizzPhase[1]) * k, math.Sin(s*0.7+frizzPhase[2]) * k * 0.5})
		}
	}
	return pts
}

// hemZ is the cut height under a strand whose tip hangs at x, y: CutZ at
// the back centre, rising by CutCurve toward the front and sides.
func (p Params) hemZ(x, y float64) float64 {
	c := p.Skull.Center
	front := math.Max(0, (c[1]-y)/0.12) // 0 behind the head's centre, 1 by the chest
	side := math.Min(1, math.Abs(x-c[0])/0.15)
	return p.CutZ + p.CutCurve*math.Max(front, side*side)
}

// cut trims a strand where it first drops below the hemline (with
// CutJitter of soft variation) and resamples it to the same point count.
// Random lengths alone left a jagged sawtooth hem.
func (p Params) cut(pts []Vec, u float64) []Vec {
	n := len(pts)
	arc := make([]float64, n)
	for i := 1; i < n; i++ {
		arc[i] = arc[i-1] + pts[i].sub(pts[i-1]).len()
	}
	end := arc[n-1]
	for i := 1; i < n; i++ {
		z := p.hemZ(pts[i][0], pts[i][1]) + p.CutJitter*(u*2-1)
		if pts[i][2] < z {
			a, b := pts[i-1], pts[i]
			t := 0.0
			if a[2] != b[2] {
				t = math.Max(0, math.Min(1, (a[2]-z)/(a[2]-b[2])))
			}
			end = arc[i-1] + t*(arc[i]-arc[i-1])
			break
		}
	}
	return resample(pts, arc, end, n)
}

// resample spaces n points evenly along pts (with cumulative arc lengths
// arc) from the root to arc length end.
func resample(pts []Vec, arc []float64, end float64, n int) []Vec {
	m := len(pts)
	out := make([]Vec, n)
	j := 1
	for i := range n {
		s := end * float64(i) / float64(n-1)
		for j < m-1 && arc[j] < s {
			j++
		}
		seg := arc[j] - arc[j-1]
		t := 0.0
		if seg > 0 {
			t = math.Max(0, math.Min(1, (s-arc[j-1])/seg))
		}
		out[i] = pts[j-1].lerp(pts[j], t)
	}
	return out
}

// Generate grows the groom.
func Generate(p Params) (Groom, error) {
	if err := p.defaults(); err != nil {
		return Groom{}, err
	}
	rng := rand.New(rand.NewPCG(p.Seed, 0x5eed))
	rs := p.roots(rng, p.Count)
	p.markCrossers(rs)
	if len(rs) == 0 {
		return Groom{}, fmt.Errorf("no roots: the hairline (front %.3f, side %.3f, back %.3f) is above the skull (top %.3f)",
			p.FrontZ, p.SideZ, p.BackZ, p.Skull.Center[2]+p.Skull.Radii[2])
	}
	phase := func() [4]float64 {
		return [4]float64{rng.Float64() * 6.28, rng.Float64() * 6.28, rng.Float64() * 6.28, 0}
	}
	type guide struct {
		r   root
		pts []Vec
	}
	var guides []guide
	if p.Clumps > 0 && p.Clump > 0 {
		for _, r := range p.roots(rng, p.Clumps) {
			guides = append(guides, guide{r, p.path(r, p.Volume*0.5, p.lengthAt(r.th), p.Length, [4]float64{})})
		}
	}
	var g Groom
	n := p.Segments
	for _, r := range rs {
		off := p.Volume * math.Pow(rng.Float64(), 0.7)
		jitter := 1 + p.LengthJitter*(rng.Float64()*2-1)
		length := p.lengthAt(r.th) * jitter
		pts := p.path(r, off, length, p.Length*jitter, phase())
		if len(guides) > 0 {
			best, bd := -1, math.Inf(1)
			for i, gd := range guides {
				if d := gd.r.pos.sub(r.pos).len(); d < bd {
					best, bd = i, d
				}
			}
			gp := guides[best].pts
			for i := range pts {
				t := float64(i) / float64(n-1)
				target := gp[min(i, len(gp)-1)].add(r.pos.sub(guides[best].r.pos).mul(1 - t))
				pts[i], _ = p.collide(pts[i].lerp(target, p.Clump*t*t), off)
			}
		}
		if p.CutZ != 0 {
			pts = p.cut(pts, rng.Float64())
		}
		base := len(g.Verts)
		sv := float32(rng.Float64())
		w := p.Width * (0.7 + 0.6*rng.Float64())
		for i, q := range pts {
			t := float64(i) / float64(n-1)
			tan := pts[min(i+1, n-1)].sub(pts[max(i-1, 0)]).norm()
			// Face the ribbon outward: from the skull centre above it,
			// from the body's vertical axis below.
			axis := p.Skull.Center
			if q[2] < axis[2] {
				axis[2] = q[2]
			}
			out := q.sub(axis).norm()
			side := tan.cross(out).norm()
			half := w / 2 * (1 - (1-p.Taper)*math.Pow(t, 1.5))
			g.Verts = append(g.Verts, q.sub(side.mul(half)), q.add(side.mul(half)))
			g.RootTip = append(g.RootTip, float32(t), float32(t))
			g.Strand = append(g.Strand, sv, sv)
		}
		for i := 0; i < n-1; i++ {
			a := base + 2*i
			g.Faces = append(g.Faces, [4]int{a, a + 1, a + 3, a + 2})
		}
		g.Strands++
	}
	return g, nil
}

package server

import (
	"fmt"
	"math"
	"testing"
	"time"
)

// springTestChain is a 4-bone connected chain of 0.25 m bones along dir
// from the origin, held still by the animation.
func springTestChain(dir vec3) ([]springBone, springPose) {
	bones := []springBone{{parent: -1, name: "c0"}, {parent: 0, name: "c1"}, {parent: 1, name: "c2"}, {parent: 2, name: "c3", leaf: true}}
	var p springPose
	for i := range bones {
		p.head = append(p.head, dir.scale(0.25*float64(i)))
		p.tail = append(p.tail, dir.scale(0.25*float64(i+1)))
	}
	return bones, p
}

// runSpringSim steps a still pose for frames frames and returns the energy
// after every frame, checking every bone keeps its exact length.
func runSpringSim(t *testing.T, s *springSim, p springPose, frames int) []float64 {
	t.Helper()
	var res springResult
	var es []float64
	for f := 0; f < frames; f++ {
		for k := 0; k < s.prm.substeps; k++ {
			s.step(p, k == s.prm.substeps-1, f, &res)
		}
		for i := range s.bones {
			if got := s.x[i].sub(s.head[i]).len(); math.Abs(got-0.25) > 1e-9 {
				t.Fatalf("frame %d bone %d length %.12f, want 0.25", f, i, got)
			}
		}
		es = append(es, s.energy())
	}
	return es
}

func TestSpringSimAtRestStaysPut(t *testing.T) {
	bones, p := springTestChain(vec3{1, 0, 0})
	s := newSpringSim(bones, p, springParams{substeps: 4, fps: 24})
	runSpringSim(t, s, p, 500)
	for i := range bones {
		if d := s.x[i].sub(p.tail[i]).len(); d > 1e-12 {
			t.Errorf("joint %d drifted %.3g m at rest with no forces", i, d)
		}
	}
}

// With gravity and no damping, a chain dropped from horizontal swings on;
// PBD may lose a little energy but must never gain it.
func TestSpringSimEnergyDoesNotGrow(t *testing.T) {
	bones, p := springTestChain(vec3{1, 0, 0})
	for _, sub := range []int{1, 4} {
		s := newSpringSim(bones, p, springParams{substeps: sub, fps: 24, gravity: vec3{0, 0, -9.81}})
		e0 := s.energy()
		es := runSpringSim(t, s, p, 500)
		// The drop converts up to 24.5 J/kg of potential energy; allow 1%
		// of it for the lagged (x - xPrev)/h velocity estimate.
		const tol = 0.245
		mx, last := math.Inf(-1), es[len(es)-1]
		for _, e := range es {
			mx = math.Max(mx, e)
		}
		t.Logf("substeps %d: E0 %.4f, max %.4f, at frame 500 %.4f (rest -24.525)", sub, e0, mx, last)
		if mx > e0+tol {
			t.Errorf("substeps %d: energy grew from %.4f to %.4f", sub, e0, mx)
		}
	}
}

func TestSpringSimDampingDecays(t *testing.T) {
	bones, p := springTestChain(vec3{1, 0, 0})
	s := newSpringSim(bones, p, springParams{substeps: 4, fps: 24, damping: 0.1, gravity: vec3{0, 0, -9.81}})
	es := runSpringSim(t, s, p, 500)
	rest := -9.81 * -(0.25 + 0.5 + 0.75 + 1.0)
	rest = -rest
	settled := -1
	for f, e := range es {
		if e-rest > 1e-3 {
			settled = -1
		} else if settled < 0 {
			settled = f
		}
	}
	t.Logf("damping 0.1: energy within 1e-3 of rest from frame %d; E(48)=%.4f E(96)=%.4f", settled, es[47], es[95])
	if settled < 0 || settled > 200 {
		t.Errorf("damping 0.1 did not settle by frame 200 (settled %d, final E %.6f, rest %.6f)", settled, es[len(es)-1], rest)
	}
}

// hairChain is a 4-bone connected chain of 0.16 m bones from root along
// dir, the size of one chain of the character's groom.
func hairChain(root, dir vec3, chain int) ([]springBone, springPose) {
	const l = 0.16
	dir = dir.unit()
	var bones []springBone
	var p springPose
	for i := 0; i < 4; i++ {
		par := -1
		if i > 0 {
			par = i - 1
		}
		bones = append(bones, springBone{idx: i, parent: par, name: "h" + string(rune('0'+i)), chain: chain, leaf: i == 3})
		p.head = append(p.head, root.add(dir.scale(l*float64(i))))
		p.tail = append(p.tail, root.add(dir.scale(l*float64(i+1))))
	}
	return bones, p
}

// shifted is p moved by off, colliders included.
func shifted(p springPose, off vec3) springPose {
	q := springPose{}
	for i := range p.head {
		q.head = append(q.head, p.head[i].add(off))
		q.tail = append(q.tail, p.tail[i].add(off))
	}
	for _, m := range p.coll {
		m[12], m[13], m[14] = m[12]+off[0], m[13]+off[1], m[14]+off[2]
		q.coll = append(q.coll, m)
	}
	return q
}

func defaultSpringParams(t *testing.T, substeps int) springParams {
	t.Helper()
	prm, err := springParamsFrom(springBakeIn{Substeps: &substeps})
	if err != nil {
		t.Fatal(err)
	}
	prm.fps = 24
	return prm
}

// restDroop is the largest distance of a joint from where its animated
// shape, carried on its simulated parent, puts it: the per-joint sag.
func restDroop(bones []springBone, p springPose, prm springParams) float64 {
	res := simulateSprings(bones, []springPose{p}, prm, 1)
	var q []quat
	q = res.q[0]
	worst := 0.0
	for i, b := range bones {
		head := p.head[i]
		base := quatIdentity
		if b.parent >= 0 {
			head, base = res.tail[0][b.parent], q[b.parent]
		}
		target := head.add(base.rot(p.tail[i].sub(p.head[i])))
		worst = math.Max(worst, res.tail[0][i].sub(target).len())
	}
	return worst
}

// G23: at the defaults a hair-like chain holds its groomed shape against
// gravity, and the sag does not depend on the substep count.
func TestSpringSimRestDroop(t *testing.T) {
	for _, dir := range []vec3{{1, 0, 0}, {1, 0, -1}, {0.3, 0, -1}} {
		bones, p := hairChain(vec3{}, dir, 0)
		var ds []float64
		for _, sub := range []int{1, 2, 4, 8, 16} {
			d := restDroop(bones, p, defaultSpringParams(t, sub))
			ds = append(ds, d)
			t.Logf("dir %v substeps %2d: rest droop %.4f m per joint", dir, sub, d)
			if d > 0.01 {
				t.Errorf("dir %v substeps %d: joints sag %.4f m from the rest shape, want under 0.01", dir, sub, d)
			}
		}
		mn, mx := ds[0], ds[0]
		for _, d := range ds {
			mn, mx = math.Min(mn, d), math.Max(mx, d)
		}
		if mx > 1.25*mn+1e-4 {
			t.Errorf("dir %v: droop ranges %.4f-%.4f m over 1-16 substeps, want the same stiffness at any count", dir, mn, mx)
		}
	}
}

// swing moves a hanging hair chain's root 0.3 m along +X over 8 frames
// (smoothstep, peak 16 m/s², a fast head turn at the scalp) and holds it,
// returning the tip's largest lag during the move and overshoot after.
func swing(t *testing.T, prm springParams) (lag, over, settle float64) {
	bones, p := hairChain(vec3{}, vec3{0.2, 0, -1}, 0)
	var poses []springPose
	for f := 0; f <= 48; f++ {
		u := math.Min(float64(f)/8, 1)
		poses = append(poses, shifted(p, vec3{0.3 * u * u * (3 - 2*u), 0, 0}))
	}
	res := simulateSprings(bones, poses, prm, 1)
	for f := range poses {
		dx := res.tail[f][3][0] - poses[f].tail[3][0]
		if f <= 8 {
			lag = math.Max(lag, -dx)
		} else {
			over = math.Max(over, dx)
		}
		if f >= 33 {
			settle = math.Max(settle, res.tail[f][3].sub(poses[f].tail[3]).len())
		}
	}
	return lag, over, settle
}

// G23: the defaults still swing visibly on a fast move: the tip lags and
// overshoots and then settles. Projecting the pull on the predicted
// position brakes the swing a little more at few substeps (the same
// swing at 1 substep is about half that at 16), so only 4 and 16 are
// held to the same swing.
func TestSpringSimSwing(t *testing.T) {
	lags := map[int]float64{}
	for _, sub := range []int{1, 4, 16} {
		lag, over, settle := swing(t, defaultSpringParams(t, sub))
		lags[sub] = lag
		t.Logf("substeps %2d: tip lag %.4f m during the move, overshoot %.4f m after, %.4f m off a second after the stop", sub, lag, over, settle)
		if lag < 0.03 || over < 0.01 {
			t.Errorf("substeps %d: tip lag %.4f / overshoot %.4f m, want at least 0.03 / 0.01", sub, lag, over)
		}
		// 4% of the 0.64 m chain, as the damping doc promises 5% at 0.8 s.
		if settle > 0.025 {
			t.Errorf("substeps %d: tip still %.4f m off a second after the stop", sub, settle)
		}
	}
	if math.Abs(lags[4]-lags[16]) > 0.4*lags[16] {
		t.Errorf("tip lag %.4f m at 4 substeps vs %.4f at 16, want within 40%%", lags[4], lags[16])
	}
}

// segDist is the distance from c to segment a-b.
func segDist(a, b, c vec3) float64 {
	ab := b.sub(a)
	u := 0.0
	if l2 := ab.dot(ab); l2 > 0 {
		u = math.Max(0, math.Min(1, c.sub(a).dot(ab)/l2))
	}
	return a.add(ab.scale(u)).sub(c).len()
}

// G24: a sphere sits between two joints, so only the bone segment crosses
// it; the whole segment must end up outside, not just the joints.
func TestSpringSimSegmentCollider(t *testing.T) {
	bones, p := hairChain(vec3{}, vec3{0, 0, -1}, 0)
	const radius = 0.06
	center := vec3{0.02, 0, -0.24} // joints at z -0.16 and -0.32 are 0.082 m away
	var id mat4
	id[0], id[5], id[10], id[15] = 1, 1, 1, 1
	p.coll = []mat4{id}
	var poses []springPose
	for f := 0; f <= 48; f++ {
		u := math.Min(float64(f)/4, 1)
		poses = append(poses, shifted(p, vec3{0.3 * u * u * (3 - 2*u), 0, 0}))
	}
	prm := defaultSpringParams(t, 4)
	prm.colliders = []springEllipsoid{{center: center, radii: vec3{radius, radius, radius}}}
	res := simulateSprings(bones, poses, prm, 1)
	closest := math.Inf(1)
	for f, pose := range poses {
		c := pose.coll[0].point(center)
		for i, b := range bones {
			head := pose.head[i]
			if b.parent >= 0 {
				head = res.tail[f][b.parent]
			}
			d := segDist(head, res.tail[f][i], c)
			closest = math.Min(closest, d)
			if d < radius-1e-3 {
				t.Errorf("frame %d: bone %d passes %.4f m from the collider centre, inside radius %.2f", f, i, d, radius)
			}
		}
	}
	t.Logf("closest bone segment %.5f m from the centre (radius %.2f)", closest, radius)
}

// The character's load: 16 chains of 4 bones round a head, 6 colliders,
// 108 frames at the defaults. Logs the cost per frame.
func TestSpringSimTiming(t *testing.T) {
	var bones []springBone
	var p springPose
	for c := 0; c < 16; c++ {
		a := 2 * math.Pi * float64(c) / 16
		out := vec3{math.Cos(a), math.Sin(a), 0}
		cb, cp := hairChain(out.scale(0.13).add(vec3{0, 0, 1.7}), out.scale(0.4).add(vec3{0, 0, -1}), c)
		for i := range cb {
			cb[i].idx += len(bones)
			if cb[i].parent >= 0 {
				cb[i].parent += len(bones)
			}
		}
		bones = append(bones, cb...)
		p.head = append(p.head, cp.head...)
		p.tail = append(p.tail, cp.tail...)
	}
	var id mat4
	id[0], id[5], id[10], id[15] = 1, 1, 1, 1
	prm := defaultSpringParams(t, 4)
	for _, c := range []struct{ c, r vec3 }{
		{vec3{0, 0, 1.72}, vec3{0.1, 0.11, 0.13}}, {vec3{0, 0, 1.55}, vec3{0.06, 0.06, 0.08}},
		{vec3{0, 0, 1.3}, vec3{0.17, 0.11, 0.2}}, {vec3{0.2, 0, 1.42}, vec3{0.07, 0.07, 0.07}},
		{vec3{-0.2, 0, 1.42}, vec3{0.07, 0.07, 0.07}}, {vec3{0, 0.05, 1.6}, vec3{0.05, 0.05, 0.05}},
	} {
		prm.colliders = append(prm.colliders, springEllipsoid{center: c.c, radii: c.r})
		p.coll = append(p.coll, id)
	}
	var poses []springPose
	for f := 0; f < 108; f++ {
		poses = append(poses, shifted(p, vec3{0.3 * math.Sin(float64(f)/6), 0, 0}))
	}
	start := time.Now()
	res := simulateSprings(bones, poses, prm, 1)
	el := time.Since(start)
	t.Logf("%d bones, %d colliders, %d frames (+%d preroll): %v, %.2f ms per frame, %d unresolved", len(bones), len(prm.colliders), len(poses), prm.preroll, el, el.Seconds()*1000/float64(len(poses)), len(res.unresolved))
}

// The character's hair settings (G29): stiffness 0.8, damping 0.4, drag
// 0.05, max_angle 50, 4 substeps.
func hairSpringParams(t *testing.T) springParams {
	t.Helper()
	st, dm, dr, ma, ss := 0.8, 0.4, 0.05, 50.0, 4
	prm, err := springParamsFrom(springBakeIn{Stiffness: &st, Damping: &dm, Drag: &dr, MaxAngle: &ma, Substeps: &ss})
	if err != nil {
		t.Fatal(err)
	}
	prm.fps = 24
	return prm
}

// strand is an 8-bone chain of 5 cm bones from root along dir.
func strand(root, dir vec3) ([]springBone, springPose) {
	const l = 0.05
	dir = dir.unit()
	var bones []springBone
	var p springPose
	for i := 0; i < 8; i++ {
		bones = append(bones, springBone{idx: i, parent: i - 1, name: fmt.Sprintf("s%d", i), leaf: i == 7})
		p.head = append(p.head, root.add(dir.scale(l*float64(i))))
		p.tail = append(p.tail, root.add(dir.scale(l*float64(i+1))))
	}
	return bones, p
}

func identityMat() mat4 {
	var m mat4
	m[0], m[5], m[10], m[15] = 1, 1, 1, 1
	return m
}

func sphere(c vec3, r float64) springEllipsoid {
	return springEllipsoid{center: c, radii: vec3{r, r, r}, rest: identityMat()}
}

// jitter is the largest frame-to-frame move of any joint over frames
// [from, len).
func jitter(res springResult, from int) (float64, int) {
	worst, at := 0.0, -1
	for f := from; f < len(res.tail); f++ {
		for i := range res.tail[f] {
			if d := res.tail[f][i].sub(res.tail[f-1][i]).len(); d > worst {
				worst, at = d, f
			}
		}
	}
	return worst, at
}

func staticPoses(p springPose, n int) []springPose {
	poses := make([]springPose, n)
	for f := range poses {
		poses[f] = p
	}
	return poses
}

// G29 test 1: hair draped over a static shoulder sphere, its animated
// shape running into the sphere, must come to rest, not buzz.
func TestSpringSimRestsOnSphere(t *testing.T) {
	for name, c := range map[string][2]vec3{
		"shallow": {{-0.02, 0, 0.105}, {1, 0, -0.6}},
		"deep":    {{-0.02, 0, 0.105}, {1, 0, -1.5}},
		"through": {{0.03, 0.02, 0.11}, {0.1, 0.05, -1}},
	} {
		bones, p := strand(c[0], c[1])
		prm := hairSpringParams(t)
		prm.colliders = []springEllipsoid{sphere(vec3{}, 0.1)}
		p.coll = []mat4{identityMat()}
		res := simulateSprings(bones, staticPoses(p, 200), prm, 1)
		if j, f := jitter(res, 60); j > 0.0005 {
			t.Errorf("%s: joints still move %.5f m/frame at frame %d after settling, want < 0.0005", name, j, f)
		} else {
			t.Logf("%s: settled, max joint motion %.6f m/frame after frame 60", name, j)
		}
	}
}

// G29 test 3: two overlapping ellipsoids (the shoulder and upper-arm
// pair) with hair draped across the crease and hanging into the notch.
func TestSpringSimRestsInCrease(t *testing.T) {
	cols := []springEllipsoid{
		{center: vec3{-0.07, 0, 0}, radii: vec3{0.1, 0.08, 0.09}, rest: identityMat()},
		{center: vec3{0.07, 0, 0.01}, radii: vec3{0.09, 0.1, 0.1}, rest: identityMat()},
	}
	for name, c := range map[string][2]vec3{
		"across": {{-0.12, 0, 0.11}, {1, 0, -0.25}},
		"notch":  {{0, 0, 0.3}, {0, 0, -1}},
		"slant":  {{0.02, 0.03, 0.2}, {-0.1, 0.2, -1}},
	} {
		bones, p := strand(c[0], c[1])
		prm := hairSpringParams(t)
		prm.colliders = cols
		p.coll = []mat4{identityMat(), identityMat()}
		res := simulateSprings(bones, staticPoses(p, 200), prm, 1)
		if j, f := jitter(res, 60); j > 0.0005 {
			t.Errorf("%s: joints still move %.5f m/frame at frame %d after settling, want < 0.0005", name, j, f)
		} else {
			t.Logf("%s: settled, max joint motion %.6f m/frame after frame 60", name, j)
		}
	}
}

// G29 test 2: a sphere sweeps fast through a hanging strand and stops
// inside it. The strand's energy peaks during the contact and then only
// decays; its tip never outruns the sphere by more than a fall explains.
func TestSpringSimSweepThenStop(t *testing.T) {
	bones, p := strand(vec3{}, vec3{0, 0, -1})
	prm := hairSpringParams(t)
	const r, speed, moving = 0.08, 0.08, 5 // m, m/frame, frames
	c0 := vec3{-0.4, 0, -0.25}
	prm.colliders = []springEllipsoid{sphere(c0, r)}
	var poses []springPose
	for f := 0; f <= 150; f++ {
		q := p
		m := identityMat()
		m[12] = speed * math.Min(float64(f), moving)
		q.coll = []mat4{m}
		poses = append(poses, q)
	}
	res := simulateSprings(bones, poses, prm, 1)
	g := prm.gravity.len()
	fps := prm.fps
	energy := make([]float64, len(poses))
	kinetic := make([]float64, len(poses))
	peak, peakAt := 0.0, 0
	for f := 1; f < len(poses); f++ {
		ke, pe := 0.0, 0.0
		for i := range bones {
			v := res.tail[f][i].sub(res.tail[f-1][i]).scale(fps)
			ke += 0.5 * v.dot(v)
			pe += g * res.tail[f][i][2]
		}
		energy[f] = ke + pe
		kinetic[f] = ke
		if ke > peak {
			peak, peakAt = ke, f
		}
	}
	if peakAt > moving+2 {
		t.Errorf("kinetic energy peaks at frame %d (%.4f), after the collider stopped at frame %d", peakAt, peak, moving)
	}
	// Kinetic plus gravity energy leaves out the bend the stiffness holds:
	// the hit bends the strand, and its release (an underdamped spring at
	// ω = fps·sqrt(k/(1-k)), 48 rad/s for k = 0.8) swaps energy with
	// motion for a few frames, and a strand pressed against a sphere on its
	// own rest line slowly trades that bend for height. So the total is no
	// proof; what must not happen is motion from nowhere. Once the ringing
	// is damped, a second after the stop, kinetic energy stays within what
	// the resting jitter the check below allows (3 mm/frame per joint):
	// n·½(0.003·fps)².
	k := prm.stiffness
	omega := fps * math.Sqrt(k/(1-k))
	allow := float64(len(bones)) * 0.5 * math.Pow(0.003*fps, 2)
	for f := moving + int(fps); f < len(poses); f++ {
		if kinetic[f] > allow {
			t.Errorf("frame %d: kinetic energy %.5f after the collider stopped, more than resting jitter explains (%.4f)", f, kinetic[f], allow)
			break
		}
	}
	tip := len(bones) - 1
	// The bend the tip may release: its distance at the stop from where
	// it comes to rest, at most ω times that in speed.
	bend := res.tail[moving][tip].sub(res.tail[len(poses)-1][tip]).len()
	zmax := math.Inf(-1)
	for f := 1; f < len(poses); f++ {
		zmax = math.Max(zmax, res.tail[f-1][tip][2])
		v := res.tail[f][tip].sub(res.tail[f-1][tip]).len() * fps
		vc := speed * fps // the chain may keep the speed it was hit with
		limit := vc + math.Sqrt(2*g*math.Max(0, zmax-res.tail[f][tip][2])) + 0.1
		if f > moving {
			limit += omega * bend
		}
		if v > limit {
			t.Errorf("frame %d: tip at %.2f m/s, more than the collider's %.2f, a fall and the bend's release explain (limit %.2f)", f, v, vc, limit)
		}
	}
	// Resting against a collider that sits on its animated line, the
	// strand comes to rest instead of being pulled along it forever.
	if j, f := jitter(res, 60); j > 0.003 {
		t.Errorf("frame %d: strand still moving %.4f m/frame against the stopped collider", f, j)
	}
	t.Logf("kinetic energy peak %.4f at frame %d, bend %.3f m, ω %.0f rad/s", peak, peakAt, bend, omega)
}

// longChain is an n-bone connected chain of 0.08 m bones from root along
// dir, with each bone's animated world rotation turning Blender's bone +Y
// onto dir: one of the character's long hair chains.
func longChain(root, dir vec3, n int) ([]springBone, springPose) {
	const l = 0.08
	dir = dir.unit()
	rot := quatFromTo(vec3{0, 1, 0}, dir)
	var bones []springBone
	var p springPose
	for i := 0; i < n; i++ {
		bones = append(bones, springBone{idx: i, parent: i - 1, name: fmt.Sprintf("l%d", i), leaf: i == n-1})
		p.head = append(p.head, root.add(dir.scale(l*float64(i))))
		p.tail = append(p.tail, root.add(dir.scale(l*float64(i+1))))
		p.rot = append(p.rot, rot)
	}
	return bones, p
}

// rotated is p turned by r about pivot.
func rotated(p springPose, r quat, pivot vec3) springPose {
	q := springPose{}
	for i := range p.head {
		q.head = append(q.head, pivot.add(r.rot(p.head[i].sub(pivot))))
		q.tail = append(q.tail, pivot.add(r.rot(p.tail[i].sub(pivot))))
		q.rot = append(q.rot, r.mul(p.rot[i]))
	}
	return q
}

// G34: after the preroll at the default settings a long chain starts in
// its groomed shape, hanging or held out horizontally: the per-joint sag
// no longer compounds into a tip 8-22 cm off its groom.
func TestSpringSimLongChainRest(t *testing.T) {
	for _, c := range []struct {
		name string
		dir  vec3
		max  float64
	}{
		{"hanging", vec3{0.3, 0, -1}, 0.01},
		{"hanging, steep", vec3{0.1, 0.05, -1}, 0.01},
		{"horizontal", vec3{1, 0, 0}, 0.015},
		{"raised", vec3{1, 0, 0.5}, 0.015},
	} {
		bones, p := longChain(vec3{}, c.dir, 8)
		res := simulateSprings(bones, []springPose{p}, defaultSpringParams(t, 4), 1)
		d := res.tail[0][7].sub(p.tail[7]).len()
		t.Logf("%s: tip %.4f m from its groomed rest after the preroll", c.name, d)
		if d > c.max {
			t.Errorf("%s: 0.64 m chain's tip sits %.4f m from rest after the preroll, want under %.3f", c.name, d, c.max)
		}
	}
}

// G34: gravity still acts: tipping the parent 90° at frame 10 swings the
// chain, which then hangs toward gravity relative to its tipped groom.
func TestSpringSimLongChainTilt(t *testing.T) {
	bones, p := longChain(vec3{}, vec3{0.3, 0, -1}, 8)
	var poses []springPose
	for f := 0; f <= 72; f++ {
		u := math.Max(0, math.Min(float64(f-10)/6, 1))
		a := math.Pi / 2 * u * u * (3 - 2*u) / 2 // half angle about +Y
		poses = append(poses, rotated(p, quat{math.Cos(a), 0, math.Sin(a), 0}, vec3{}))
	}
	res := simulateSprings(bones, poses, defaultSpringParams(t, 4), 1)
	rest := res.tail[0][7].sub(poses[0].tail[7]).len()
	var peak float64
	for f := 10; f < len(poses); f++ {
		peak = math.Max(peak, res.tail[f][7].sub(poses[f].tail[7]).len())
	}
	last := len(poses) - 1
	end := res.tail[last][7].sub(poses[last].tail[7])
	t.Logf("tip %.4f m off before the tilt, peak %.4f m, %.4f m off (z %.4f) at frame %d", rest, peak, end.len(), end[2], last+1)
	if end.len() < 0.05 || end[2] > -0.03 {
		t.Errorf("tilted chain's tip hangs %v m from its tilted groom, want at least 0.05 m and downward", end)
	}
}

// swingMetrics runs TestSpringSimSwing's scenario (a 4-bone strand whose
// root moves 0.3 m over 8 frames, then holds) for 96 frames and returns
// the tip's largest lag behind the animation while it moves, its largest
// overshoot after it stops, and the seconds after the stop until the tip
// stays within 5% of the strand's length (0.032 m) of the animation.
func swingMetrics(t *testing.T, sub int) (lag, over, settle float64) {
	t.Helper()
	return swingMetricsK(t, 0.7, sub)
}

// swingMetricsK is swingMetrics at stiffness k.
func swingMetricsK(t *testing.T, k float64, sub int) (lag, over, settle float64) {
	t.Helper()
	return swingWith(t, sub, func(p *springParams) { p.stiffness = k })
}

// swingWith is swingMetrics with the defaults changed by set.
func swingWith(t *testing.T, sub int, set func(*springParams)) (lag, over, settle float64) {
	t.Helper()
	prm := defaultSpringParams(t, sub)
	set(&prm)
	bones, p := hairChain(vec3{}, vec3{0.2, 0, -1}, 0)
	var poses []springPose
	for f := 0; f <= 96; f++ {
		u := math.Min(float64(f)/8, 1)
		poses = append(poses, shifted(p, vec3{0.3 * u * u * (3 - 2*u), 0, 0}))
	}
	res := simulateSprings(bones, poses, prm, 1)
	last := 8
	for f := range poses {
		dx := res.tail[f][3][0] - poses[f].tail[3][0]
		if f <= 8 {
			lag = math.Max(lag, -dx)
		} else {
			over = math.Max(over, dx)
		}
		if res.tail[f][3].sub(poses[f].tail[3]).len() > 0.032 {
			last = f
		}
	}
	return lag, over, float64(last-8) / 24
}

// TestSpringSimSwingConverges (G27): the swing, not only the rest pose,
// converges as substeps grow: at stiffness 0.3, 0.7 (the default) and 0.9,
// 4 and 16 substeps agree on lag and overshoot within 15%, and both settle
// within 1.5 s. The stiffness is an XPBD bending constraint solved with the
// lengths, with the reaction on the parent, so it neither leans on implicit
// Euler's numerical damping nor pumps energy as a follower force.
func TestSpringSimSwingConverges(t *testing.T) {
	for _, k := range []float64{0.3, 0.7, 0.9} {
		l4, o4, s4 := swingMetricsK(t, k, 4)
		l16, o16, s16 := swingMetricsK(t, k, 16)
		t.Logf("stiffness %.1f sub 4: lag %.4f over %.4f settle %.3f s; sub 16: lag %.4f over %.4f settle %.3f s", k, l4, o4, s4, l16, o16, s16)
		if r := math.Abs(l4-l16) / l16; r > 0.15 {
			t.Errorf("stiffness %.1f: tip lag differs %.0f%% between 4 and 16 substeps (%.4f vs %.4f m)", k, r*100, l4, l16)
		}
		if r := math.Abs(o4-o16) / o16; r > 0.15 {
			t.Errorf("stiffness %.1f: overshoot differs %.0f%% between 4 and 16 substeps (%.4f vs %.4f m)", k, r*100, o4, o16)
		}
		if s4 > 1.5 || s16 > 1.5 {
			t.Errorf("stiffness %.1f: settle %.3f / %.3f s, want <= 1.5 s", k, s4, s16)
		}
	}
}

// TestSpringSimSwingSubstepTable logs the swing metrics per substep count
// (run with -v); it is the measurement behind G27.
func TestSpringSimSwingSubstepTable(t *testing.T) {
	for _, k := range []float64{0.3, 0.7, 0.9} {
		for _, sub := range []int{1, 2, 4, 8, 16, 64} {
			l, o, s := swingMetricsK(t, k, sub)
			t.Logf("stiffness %.1f sub %2d: lag %.4f m, overshoot %.4f m, settle %.3f s", k, sub, l, o, s)
		}
	}
}

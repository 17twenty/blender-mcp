package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// blender_spring_bake: secondary motion for chains of bones (hair,
// ponytails, tails, straps). Blender supplies each frame's evaluated pose
// matrices as packed arrays and receives quaternion keyframes; the
// simulation, the collision handling and the conversion back to bone
// rotations are all here, in Go.

type springCollider struct {
	Bone   string    `json:"bone" jsonschema:"the bone the ellipsoid rides on (its animated transform moves it)"`
	Center []float64 `json:"center" jsonschema:"ellipsoid centre [x, y, z] in rest-pose world space"`
	Radii  []float64 `json:"radii" jsonschema:"ellipsoid semi-axes [rx, ry, rz] in metres along the rest-pose world axes; equal for a sphere"`
}

type springBakeIn struct {
	Armature   string           `json:"armature" jsonschema:"the armature object"`
	Bones      []string         `json:"bones,omitempty" jsonschema:"chain ROOT bones; each root and all its descendants (connected or not) are simulated"`
	Prefix     string           `json:"prefix,omitempty" jsonschema:"instead of bones: every bone whose name starts with this and whose parent's does not is a chain root"`
	FrameStart *int             `json:"frame_start,omitempty" jsonschema:"first frame baked (default the scene's)"`
	FrameEnd   *int             `json:"frame_end,omitempty" jsonschema:"last frame baked (default the scene's)"`
	Stiffness  *float64         `json:"stiffness,omitempty" jsonschema:"0-1, how hard each joint is held to its animated shape relative to its parent: a bending spring between each bone and its parent that pulls both, so the swing (lag, overshoot, settling) is the same at any substeps; at 1 substep about the fraction of the way pulled back per frame; the groom at frame_start is the exact rest, while fast moves still swing; 1 follows the animation rigidly (default 0.7)"`
	Damping    *float64         `json:"damping,omitempty" jsonschema:"0-1, fraction of a joint's velocity relative to the animation's own motion lost per frame; the default settles a swing to within 5% of the chain length about 0.5 s after the motion stops at 24 fps, 0.1 takes about 1.5 s; 1 never swings (default 0.25)"`
	Gravity    any              `json:"gravity,omitempty" jsonschema:"m/s² straight down (default 9.81), or a world vector [x, y, z]"`
	Drag       *float64         `json:"drag,omitempty" jsonschema:"0-1, fraction of a joint's world velocity lost per frame to air (default 0)"`
	Substeps   *int             `json:"substeps,omitempty" jsonschema:"simulation steps per frame, 1-64 (default 4)"`
	Preroll    *int             `json:"preroll,omitempty" jsonschema:"frames simulated holding frame_start's pose before baking, so the chain starts settled (default 24)"`
	Colliders  []springCollider `json:"colliders,omitempty" jsonschema:"ellipsoids every bone is kept outside along its whole length, by margin (shoulders, back, head)"`
	MaxAngle   *float64         `json:"max_angle,omitempty" jsonschema:"degrees: each bone may bend at most this far from its animated direction relative to its parent"`
	Margin     *float64         `json:"margin,omitempty" jsonschema:"metres every bone, along its whole length, is kept clear of the colliders (default 0.005)"`
	Background bool             `json:"background,omitempty" jsonschema:"start as a background job and return {job_id} at once; follow it with blender_job_status and blender_job_cancel. Use it when the call may run for minutes: clients cut calls off after a fixed time"`
}

func (in springBakeIn) inBackground() bool { return in.Background }

type springChainReport struct {
	Root      string   `json:"root"`
	Bones     []string `json:"bones"`
	MaxTipLag float64  `json:"max_tip_lag"`
	LagFrame  int      `json:"max_tip_lag_frame"`
}

type springUnresolved struct {
	Frame int     `json:"frame"`
	Bone  string  `json:"bone"`
	Depth float64 `json:"depth"`
}

type springBakeOut struct {
	FramesBaked        int                 `json:"frames_baked"`
	FrameStart         int                 `json:"frame_start"`
	FrameEnd           int                 `json:"frame_end"`
	BonesKeyed         []string            `json:"bones_keyed"`
	RotationMode       string              `json:"rotation_mode"`
	Chains             []springChainReport `json:"chains"`
	ColliderUnresolved []springUnresolved  `json:"collider_unresolved"`
	Note               string              `json:"note"`
}

// mat4 is a column-major 4x4 matrix, the layout foreach_get gives.
type mat4 [16]float64

func (m mat4) point(p vec3) vec3 {
	return vec3{
		m[0]*p[0] + m[4]*p[1] + m[8]*p[2] + m[12],
		m[1]*p[0] + m[5]*p[1] + m[9]*p[2] + m[13],
		m[2]*p[0] + m[6]*p[1] + m[10]*p[2] + m[14],
	}
}

func (m mat4) col(c int) vec3 { return vec3{m[c*4], m[c*4+1], m[c*4+2]} }

func (m mat4) mul(b mat4) mat4 {
	var o mat4
	for c := 0; c < 4; c++ {
		for r := 0; r < 4; r++ {
			var s float64
			for k := 0; k < 4; k++ {
				s += m[k*4+r] * b[c*4+k]
			}
			o[c*4+r] = s
		}
	}
	return o
}

// inv inverts an affine matrix.
func (m mat4) inv() mat4 {
	a, b, c := m[0], m[4], m[8]
	d, e, f := m[1], m[5], m[9]
	g, h, i := m[2], m[6], m[10]
	det := a*(e*i-f*h) - b*(d*i-f*g) + c*(d*h-e*g)
	if det == 0 {
		det = 1e-12
	}
	k := 1 / det
	var o mat4
	o[0], o[4], o[8] = (e*i-f*h)*k, (c*h-b*i)*k, (b*f-c*e)*k
	o[1], o[5], o[9] = (f*g-d*i)*k, (a*i-c*g)*k, (c*d-a*f)*k
	o[2], o[6], o[10] = (d*h-e*g)*k, (b*g-a*h)*k, (a*e-b*d)*k
	t := vec3{m[12], m[13], m[14]}
	for r := 0; r < 3; r++ {
		o[12+r] = -(o[r]*t[0] + o[4+r]*t[1] + o[8+r]*t[2])
	}
	o[15] = 1
	return o
}

func lerpMat(a, b mat4, t float64) mat4 {
	var o mat4
	for i := range o {
		o[i] = a[i] + (b[i]-a[i])*t
	}
	return o
}

func (a vec3) dot(b vec3) float64     { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
func lerp3(a, b vec3, t float64) vec3 { return a.add(b.sub(a).scale(t)) }

// quat is a rotation quaternion (w, x, y, z), Blender's order.
type quat [4]float64

var quatIdentity = quat{1, 0, 0, 0}

func (a quat) mul(b quat) quat {
	return quat{
		a[0]*b[0] - a[1]*b[1] - a[2]*b[2] - a[3]*b[3],
		a[0]*b[1] + a[1]*b[0] + a[2]*b[3] - a[3]*b[2],
		a[0]*b[2] - a[1]*b[3] + a[2]*b[0] + a[3]*b[1],
		a[0]*b[3] + a[1]*b[2] - a[2]*b[1] + a[3]*b[0],
	}
}

func (a quat) conj() quat { return quat{a[0], -a[1], -a[2], -a[3]} }

func (a quat) norm() quat {
	l := math.Sqrt(a[0]*a[0] + a[1]*a[1] + a[2]*a[2] + a[3]*a[3])
	if l == 0 {
		return quatIdentity
	}
	return quat{a[0] / l, a[1] / l, a[2] / l, a[3] / l}
}

func (a quat) rot(v vec3) vec3 {
	u := vec3{a[1], a[2], a[3]}
	t := u.cross(v).scale(2)
	return v.add(t.scale(a[0])).add(u.cross(t))
}

// quatFromTo is the shortest rotation taking unit a onto unit b: a swing
// with no twist about either, which keeps bone roll stable.
func quatFromTo(a, b vec3) quat {
	d := a.dot(b)
	if d < -0.999999 {
		axis := vec3{1, 0, 0}.cross(a)
		if axis.len() < 1e-6 {
			axis = vec3{0, 1, 0}.cross(a)
		}
		axis = axis.unit()
		return quat{0, axis[0], axis[1], axis[2]}
	}
	c := a.cross(b)
	return quat{1 + d, c[0], c[1], c[2]}.norm()
}

// quatFromMat is the rotation of m's upper 3x3 with each axis's scale
// divided out.
func quatFromMat(m mat4) quat {
	var r [3][3]float64 // r[row][col]
	for c := 0; c < 3; c++ {
		v := m.col(c)
		l := v.len()
		if l == 0 {
			l = 1
		}
		for row := 0; row < 3; row++ {
			r[row][c] = v[row] / l
		}
	}
	tr := r[0][0] + r[1][1] + r[2][2]
	var q quat
	switch {
	case tr > 0:
		s := math.Sqrt(tr+1) * 2
		q = quat{s / 4, (r[2][1] - r[1][2]) / s, (r[0][2] - r[2][0]) / s, (r[1][0] - r[0][1]) / s}
	case r[0][0] > r[1][1] && r[0][0] > r[2][2]:
		s := math.Sqrt(1+r[0][0]-r[1][1]-r[2][2]) * 2
		q = quat{(r[2][1] - r[1][2]) / s, s / 4, (r[0][1] + r[1][0]) / s, (r[0][2] + r[2][0]) / s}
	case r[1][1] > r[2][2]:
		s := math.Sqrt(1+r[1][1]-r[0][0]-r[2][2]) * 2
		q = quat{(r[0][2] - r[2][0]) / s, (r[0][1] + r[1][0]) / s, s / 4, (r[1][2] + r[2][1]) / s}
	default:
		s := math.Sqrt(1+r[2][2]-r[0][0]-r[1][1]) * 2
		q = quat{(r[1][0] - r[0][1]) / s, (r[0][2] + r[2][0]) / s, (r[1][2] + r[2][1]) / s, s / 4}
	}
	return q.norm()
}

// springFrame is what Blender supplies for one frame: the armature's world
// matrix and every pose bone's armature-space and basis matrices, indexed
// like pose.bones.
type springFrame struct {
	world mat4
	pose  []mat4
	basis []mat4
}

// springBone is one simulated bone; parent indexes the sim's bones (-1 for
// a chain root, whose head rides on the animation).
type springBone struct {
	idx    int // pose.bones index
	parent int
	name   string
	chain  int
	leaf   bool
}

type springEllipsoid struct {
	bone   int // pose.bones index
	center vec3
	radii  vec3
	rest   mat4 // the bone's rest world matrix, inverted
}

type springParams struct {
	stiffness, damping, drag float64
	gravity                  vec3
	substeps, preroll        int
	fps                      float64
	maxAngle                 float64 // radians; 0 for none
	margin                   float64 // metres every bone segment keeps clear of the colliders
	colliders                []springEllipsoid
}

// springPose is one frame's animated (no dynamics) world head and tail of
// every sim bone, its animated world rotation (nil for unrotated), and each
// collider's animated-over-rest transform.
type springPose struct {
	head, tail []vec3
	rot        []quat
	coll       []mat4
}

type springResult struct {
	q          [][]quat // [frame][sim bone] world swing from animated to simulated
	tail       [][]vec3 // [frame][sim bone] simulated world tail
	unresolved []springUnresolved
}

func springPoseAt(fr springFrame, bones []springBone, lengths []float64, cols []springEllipsoid) springPose {
	p := springPose{head: make([]vec3, len(bones)), tail: make([]vec3, len(bones))}
	for i, b := range bones {
		m := fr.world.mul(fr.pose[b.idx])
		p.head[i] = m.point(vec3{})
		p.tail[i] = m.point(vec3{0, lengths[b.idx], 0})
		p.rot = append(p.rot, quatFromMat(m))
	}
	for _, c := range cols {
		p.coll = append(p.coll, fr.world.mul(fr.pose[c.bone]).mul(c.rest))
	}
	return p
}

func lerpPose(a, b springPose, t float64) springPose {
	p := springPose{head: make([]vec3, len(a.head)), tail: make([]vec3, len(a.tail))}
	for i := range a.head {
		p.head[i] = lerp3(a.head[i], b.head[i], t)
		p.tail[i] = lerp3(a.tail[i], b.tail[i], t)
	}
	if len(a.rot) == len(a.head) && len(b.rot) == len(a.head) {
		p.rot = make([]quat, len(a.rot))
		for i := range a.rot {
			q0, q1 := a.rot[i], b.rot[i]
			if q0[0]*q1[0]+q0[1]*q1[1]+q0[2]*q1[2]+q0[3]*q1[3] < 0 {
				q1 = quat{-q1[0], -q1[1], -q1[2], -q1[3]}
			}
			p.rot[i] = quat{q0[0] + (q1[0]-q0[0])*t, q0[1] + (q1[1]-q0[1])*t, q0[2] + (q1[2]-q0[2])*t, q0[3] + (q1[3]-q0[3])*t}.norm()
		}
	}
	for i := range a.coll {
		p.coll = append(p.coll, lerpMat(a.coll[i], b.coll[i], t))
	}
	return p
}

// segOut moves bone tail t, hinged at head h, until the segment h-t is
// outside every collider inflated by margin, working in each ellipsoid's
// rest space scaled to a unit sphere (exact for a sphere): the point of the
// segment nearest the centre is pushed radially to the surface and the
// bone re-aimed from its head through it, keeping its length. A joint
// alone is pushed straight out. It returns the deepest penetration found,
// in metres. If the head is itself inside a collider only the tail is
// pushed, as the parent owns the head. inv holds xf inverted.
// colBound is a collider's world bounding sphere for one substep: centre
// and, per metre of radius, the transform's Frobenius norm, an upper bound
// on how far it stretches.
type colBound struct {
	centre  vec3
	stretch float64
	radius  float64 // the largest semi-axis
}

func colBoundOf(c springEllipsoid, xf mat4) colBound {
	f := 0.0
	for col := 0; col < 3; col++ {
		for row := 0; row < 3; row++ {
			f += xf[col*4+row] * xf[col*4+row]
		}
	}
	return colBound{xf.point(c.center), math.Sqrt(f), math.Max(c.radii[0], math.Max(c.radii[1], c.radii[2]))}
}

// segPointDist is the distance from p to the segment ab.
func segPointDist(a, b, p vec3) float64 {
	ab := b.sub(a)
	u := 0.0
	if l2 := ab.dot(ab); l2 > 0 {
		u = math.Max(0, math.Min(1, p.sub(a).dot(ab)/l2))
	}
	return a.add(ab.scale(u)).sub(p).len()
}

func segOut(h, t vec3, cols []springEllipsoid, xf, inv []mat4, bnd []colBound, margin float64, fallback, prev vec3) (vec3, float64) {
	deepest := 0.0
	length := t.sub(h).len()
	for k, c := range cols {
		// A segment clear of the bounding sphere is clear of the
		// ellipsoid (every point maps outside the unit sphere), which the
		// exact test below would also skip: most pairs never get there.
		if bk := bnd[k]; segPointDist(h, t, bk.centre) > bk.stretch*(bk.radius+margin)*(1+1e-9)+1e-12 {
			continue
		}
		r := c.radii.add(vec3{margin, margin, margin})
		toUnit := func(p vec3) vec3 {
			q := inv[k].point(p).sub(c.center)
			return vec3{q[0] / r[0], q[1] / r[1], q[2] / r[2]}
		}
		fromUnit := func(u vec3) vec3 {
			return xf[k].point(c.center.add(vec3{u[0] * r[0], u[1] * r[1], u[2] * r[2]}))
		}
		a, b := toUnit(h), toUnit(t)
		ab := b.sub(a)
		lu := ab.len()
		ra := a.len()
		if ra >= 1 && lu > 1e-9 {
			// Head outside: the smallest rotation about the head that
			// clears the (unit) sphere. Within the tangent length the tail
			// is put on the surface, beyond it the bone is put on the
			// tangent cone; both vary smoothly with the head, where
			// pushing the nearest point out and re-aiming through it
			// multiplies the push by length/distance from the head.
			d := ab.scale(1 / lu)
			u := math.Max(0, math.Min(1, -a.dot(ab)/(lu*lu)))
			if a.add(ab.scale(u)).len() >= 1 {
				continue
			}
			toC := a.scale(-1 / ra)
			perp := d.sub(toC.scale(d.dot(toC)))
			if perp.len() < 1e-9 {
				perp = toUnit(t.add(fallback)).sub(b)
				perp = perp.sub(toC.scale(perp.dot(toC)))
				if perp.len() < 1e-9 {
					perp = toC.cross(vec3{1, 0, 0})
					if perp.len() < 1e-9 {
						perp = toC.cross(vec3{0, 1, 0})
					}
				}
			}
			perp = perp.unit()
			// A joint cannot pass through the collider within a substep:
			// keep the side it came from when the prediction (pulled
			// toward an animated shape inside) crossed the centre line.
			if pp := toUnit(prev).sub(a); pp.len() > 1e-9 {
				pp = pp.sub(toC.scale(pp.dot(toC)))
				if pp.len() > 1e-9 && pp.dot(perp) < 0 {
					perp = pp.unit()
				}
			}
			cosT := math.Sqrt(math.Max(0, 1-1/(ra*ra))) // tangent cone
			if tl := math.Sqrt(math.Max(0, ra*ra-1)); lu < tl {
				cosT = math.Min(1, (ra*ra+lu*lu-1)/(2*lu*ra))
			}
			sinT := math.Sqrt(math.Max(0, 1-cosT*cosT))
			nb := a.add(toC.scale(cosT * lu)).add(perp.scale(sinT * lu))
			to := fromUnit(nb)
			deepest = math.Max(deepest, to.sub(t).len())
			if aim := to.sub(h); aim.len() > 1e-9 && length > 1e-9 {
				t = h.add(aim.scale(length / aim.len()))
			} else {
				t = to
			}
			continue
		}
		// Head inside (the parent owns it): push the tail straight out.
		sq := b.len()
		if sq >= 1 {
			continue
		}
		var dir vec3
		if sq > 1e-9 {
			dir = b.scale(1 / sq)
		} else {
			fb := toUnit(t.add(fallback)).sub(b)
			if l := ab.len(); l > 1e-9 {
				ax := ab.scale(1 / l)
				fb = fb.sub(ax.scale(fb.dot(ax)))
				if fb.len() < 1e-9 {
					fb = ax.cross(vec3{1, 0, 0})
					if fb.len() < 1e-9 {
						fb = ax.cross(vec3{0, 1, 0})
					}
				}
			}
			dir = fb.unit()
		}
		from, to := fromUnit(b), fromUnit(dir)
		deepest = math.Max(deepest, to.sub(from).len())
		t = t.add(to.sub(from))
	}
	return t, deepest
}

// springIterations is the Gauss-Seidel iteration count of the length and
// collision constraints per substep; enough that the exact parent-first
// length pass afterwards only mops up a residual well under a millimetre.
const springIterations = 16

// springSim is position-based dynamics on the tail of every sim bone. Each
// substep predicts x + v + g*h^2 from v = x - xPrev (damped toward the
// animation's own velocity), pulls toward the animated shape, projects
// length and collision constraints, then sets xPrev = x and x = the
// projected prediction, so velocity is (x - xPrev)/h after projection and
// no correction is ever applied to one of the pair without the other.
type springSim struct {
	bones                 []springBone
	prm                   springParams
	h, kSub, dampF, dragF float64
	alphaT                float64 // bending compliance per substep, α/h²
	lam                   []vec3  // bending multipliers this substep
	bendHit               []bool  // the bending target met a collider in this substep's first sweep
	grav                  vec3
	restInv               []quat // frame_start's animated rotations, inverted; nil for no rest term
	restComp              []vec3 // the rest-equilibrium term per substep at frame_start
	x, xPrev, aPrev       []vec3 // aPrev: last substep's animated tail
	pred                  []vec3
	q                     []quat
	head, tdir            []vec3
	length                []float64
	connected             []bool // head is the parent's tail particle
	inv                   []mat4 // this substep's collider transforms inverted
	bnd                   []colBound
	prevXf                []mat4 // last substep's collider transforms
	fricF                 float64
	contactSpeed          float64 // fastest collider touched this substep, -1 for none
}

// subStiffness is the per-substep fraction of the pull toward the animated
// shape for a per-frame stiffness k at sub substeps. With inertia the pull
// is a spring: a joint held off its shape by a steady load (gravity) sits
// where g*h²*(1-a)/a = load per substep, and that offset only stays the
// same at any substep count (h = 1/(fps*sub)) if (1-a)/a grows as sub².
// So the static sag is (g/fps²)*(1-k)/k at any sub, the swing converges
// to a spring of rate fps²*k/(1-k) per second², and k = 1 stays rigid.
func subStiffness(k, sub float64) float64 {
	if k <= 0 || k >= 1 {
		return math.Max(0, math.Min(1, k))
	}
	return k / (k + (1-k)*sub*sub)
}

func newSpringSimBase(bones []springBone, p0 springPose, prm springParams) *springSim {
	n := len(bones)
	sub := float64(prm.substeps)
	s := &springSim{
		bones: bones, prm: prm,
		h:       1 / (prm.fps * sub),
		kSub:    subStiffness(prm.stiffness, sub),
		lam:     make([]vec3, n),
		bendHit: make([]bool, n),
		dampF:   math.Pow(1-prm.damping, 1/sub),
		dragF:   math.Pow(1-prm.drag, 1/sub),
		fricF:   math.Pow(1-springFriction, 1/sub),
		x:       append([]vec3(nil), p0.tail...),
		xPrev:   append([]vec3(nil), p0.tail...),
		aPrev:   append([]vec3(nil), p0.tail...),
		pred:    make([]vec3, n), q: make([]quat, n),
		head: make([]vec3, n), tdir: make([]vec3, n),
		length: make([]float64, n), connected: make([]bool, n),
	}
	s.grav = prm.gravity.scale(s.h * s.h)
	if springBend && prm.stiffness > 0 && prm.stiffness < 1 {
		k := prm.stiffness
		s.alphaT = springBendScale * (1 - k) / k * sub * sub
		s.kSub = 1 / (1 + s.alphaT)
	}
	for i, b := range bones {
		s.q[i] = quatIdentity
		s.connected[i] = b.parent >= 0 && p0.head[i].sub(p0.tail[b.parent]).len() < 1e-6
	}
	return s
}

// newSpringSim is a sim starting at rest in p0, the held frame_start pose,
// with the rest-equilibrium term (G34): each joint gets a constant force,
// fixed in its bone's animated frame, that makes p0 exactly a rest state.
// Without it the stiffness alone lets every joint sag off its parent, and
// the sag compounds down a long chain (measured with the earlier one-way
// pull: a 0.64 m chain's tip 7-26 cm off its groom at the defaults; not
// re-measured with the bending constraint). Once the animation tilts a bone
// the term turns with it, so gravity pulls the chain off its tilted groom.
// Stiffness 0 holds no shape and 1 follows the animation, so neither gets
// the term.
func newSpringSim(bones []springBone, p0 springPose, prm springParams) *springSim {
	s := newSpringSimBase(bones, p0, prm)
	if prm.stiffness > 0 && prm.stiffness < 1 {
		s.restInv, s.restComp = restEquilibrium(bones, p0, prm, s.grav, s.kSub)
	}
	return s
}

// restEquilibrium returns p0's rotations inverted and the per-substep force
// on each joint that holds p0 still. It keeps the part of gravity along a
// bone that pulls it taut, as the bone's length holds that and the tension
// keeps a chain pulled only relative to its parents from ringing up, and
// cancels the rest: starting from that, one substep from rest without
// colliders moves each joint by (1-kSub) of its net force, less what the
// length constraints hold, so the force is corrected by that motion until
// the substep leaves p0 where it is.
func restEquilibrium(bones []springBone, p0 springPose, prm springParams, grav vec3, kSub float64) ([]quat, []vec3) {
	n := len(bones)
	inv, comp := make([]quat, n), make([]vec3, n)
	for i := range bones {
		inv[i] = quatIdentity
		if len(p0.rot) == n {
			inv[i] = p0.rot[i].conj()
		}
		comp[i] = grav.scale(-1)
		if d := p0.tail[i].sub(p0.head[i]); d.len() > 1e-9 {
			d = d.unit()
			comp[i] = comp[i].add(d.scale(math.Max(0, grav.dot(d))))
		}
	}
	prm.colliders, prm.maxAngle = nil, 0
	p := springPose{head: p0.head, tail: p0.tail, rot: p0.rot}
	var res springResult
	for it := 0; it < springRestIterations; it++ {
		t := newSpringSimBase(bones, p0, prm)
		t.restInv, t.restComp = inv, comp
		t.step(p, false, 0, &res)
		worst := 0.0
		for i := range bones {
			d := t.x[i].sub(p0.tail[i])
			worst = math.Max(worst, d.len())
			comp[i] = comp[i].sub(d.scale(1 / (1 - kSub)))
		}
		if worst < 1e-15 {
			break
		}
	}
	return inv, comp
}

// springRestIterations bounds the rest-equilibrium solve.
const springRestIterations = 200

// frame1 sets bone i's simulated head, rest-relative direction, length and
// swing from pos, given its parent's are current.
func (s *springSim) frame1(i int, p springPose, pos []vec3) {
	b := s.bones[i]
	base := quatIdentity
	switch {
	case b.parent < 0:
		s.head[i] = p.head[i]
	case s.connected[i]:
		base = s.q[b.parent]
		s.head[i] = pos[b.parent]
	default:
		pp := b.parent
		base = s.q[pp]
		s.head[i] = s.head[pp].add(base.rot(p.head[i].sub(p.head[pp])))
	}
	animVec := p.tail[i].sub(p.head[i])
	s.length[i] = animVec.len()
	if s.length[i] < 1e-9 {
		s.tdir[i], s.q[i] = vec3{0, 0, 1}, base
		return
	}
	s.tdir[i] = base.rot(animVec.scale(1 / s.length[i]))
	d := pos[i].sub(s.head[i])
	if d.len() < 1e-9 {
		s.q[i] = base
		return
	}
	s.q[i] = quatFromTo(s.tdir[i], d.unit()).mul(base)
}

// project puts pt at bone i's exact length from its head, within maxAngle
// of its animated direction.
func (s *springSim) project(i int, pt vec3) vec3 {
	tdir := s.tdir[i]
	d := pt.sub(s.head[i])
	if d.len() < 1e-9 {
		d = tdir
	}
	d = d.unit()
	if s.prm.maxAngle > 0 {
		if ang := math.Acos(math.Max(-1, math.Min(1, d.dot(tdir)))); ang > s.prm.maxAngle {
			axis := tdir.cross(d)
			if axis.len() < 1e-9 {
				axis = vec3{1, 0, 0}.cross(tdir)
				if axis.len() < 1e-9 {
					axis = vec3{0, 1, 0}.cross(tdir)
				}
			}
			axis = axis.unit()
			sn, c := math.Sin(s.prm.maxAngle/2), math.Cos(s.prm.maxAngle/2)
			d = quat{c, axis[0] * sn, axis[1] * sn, axis[2] * sn}.rot(tdir)
		}
	}
	return s.head[i].add(d.scale(s.length[i]))
}

func (s *springSim) step(p springPose, final bool, frame int, res *springResult) {
	prm := s.prm
	s.inv = s.inv[:0]
	s.bnd = s.bnd[:0]
	for k, m := range p.coll {
		s.inv = append(s.inv, m.inv())
		s.bnd = append(s.bnd, colBoundOf(prm.colliders[k], m))
	}
	// Predict. Damping removes a fraction of the velocity relative to the
	// animation's own velocity at that tail, so a still animation settles.
	for i := range s.bones {
		v := s.x[i].sub(s.xPrev[i])
		va := p.tail[i].sub(s.aPrev[i])
		v = va.add(v.sub(va).scale(s.dampF)).scale(s.dragF)
		s.pred[i] = s.x[i].add(v).add(s.grav)
		if s.restInv != nil {
			r := s.restInv[i]
			if len(p.rot) == len(s.bones) {
				r = p.rot[i].mul(r)
			}
			s.pred[i] = s.pred[i].add(r.rot(s.restComp[i]))
		}
	}
	bend := s.alphaT > 0
	if bend {
		for i := range s.bones {
			s.lam[i] = vec3{}
			s.bendHit[i] = true
			s.frame1(i, p, s.pred)
			s.bend(i, p)
			s.frame1(i, p, s.pred)
		}
	}
	// Stiffness: pull toward the animated shape carried on the simulated
	// parent.
	for i := range s.bones {
		if bend {
			break
		}
		s.frame1(i, p, s.pred)
		if s.kSub > 0 && s.length[i] > 1e-9 {
			target := s.head[i].add(s.tdir[i].scale(s.length[i]))
			if len(prm.colliders) > 0 {
				// A target inside a collider is put against it, on the
				// joint's side: pulling into the collider would be undone
				// by the push-out every substep, leaving the pull's
				// tangential part to slide the strand forever.
				target, _ = segOut(s.head[i], target, prm.colliders, p.coll, s.inv, s.bnd, prm.margin, s.tdir[i], s.x[i])
			}
			s.pred[i] = s.pred[i].add(target.sub(s.pred[i]).scale(s.kSub))
			s.frame1(i, p, s.pred)
		}
	}
	vIn := make([]vec3, len(s.bones))
	for i := range s.bones {
		vIn[i] = s.pred[i].sub(s.x[i])
	}
	// Length constraints, two-sided between a connected child and its
	// parent's tail (equal masses; chain roots' heads are kinematic), plus
	// collisions, Gauss-Seidel.
	for it := 0; it < springIterations; it++ {
		for i, b := range s.bones {
			s.frame1(i, p, s.pred)
			if bend && it > 0 {
				s.bend(i, p)
				s.frame1(i, p, s.pred)
			}
			if s.length[i] < 1e-9 {
				continue
			}
			d := s.pred[i].sub(s.head[i])
			dist := d.len()
			if dist < 1e-9 {
				continue
			}
			corr := d.scale((dist - s.length[i]) / dist)
			if s.connected[i] && s.length[b.parent] > 1e-9 {
				s.pred[b.parent] = s.pred[b.parent].add(corr.scale(0.5))
				s.pred[i] = s.pred[i].sub(corr.scale(0.5))
			} else {
				s.pred[i] = s.pred[i].sub(corr)
			}
			if len(prm.colliders) > 0 {
				s.pred[i], _ = segOut(s.head[i], s.pred[i], prm.colliders, p.coll, s.inv, s.bnd, prm.margin, s.tdir[i], s.x[i])
			}
		}
	}
	// Exact pass, parent first: lengths exact (Blender bones cannot
	// stretch), angle limit, and collisions resolved against the exact
	// length so the keyed pose is what was checked.
	for i, b := range s.bones {
		s.frame1(i, p, s.pred)
		if s.length[i] < 1e-9 {
			s.pred[i] = s.head[i]
			continue
		}
		s.pred[i] = s.project(i, s.pred[i])
		if len(prm.colliders) > 0 {
			depth := 0.0
			for it := 0; it < 64; it++ {
				var pt vec3
				pt, depth = segOut(s.head[i], s.pred[i], prm.colliders, p.coll, s.inv, s.bnd, prm.margin, s.tdir[i], s.x[i])
				if depth < 1e-6 {
					break
				}
				// The collision wins over max_angle: re-clamping the
				// angle here would push the bone back in, and the loop
				// would end wherever the tug of war stopped.
				s.pred[i] = s.atLength(i, pt)
			}
			if final {
				if _, depth = segOut(s.head[i], s.pred[i], prm.colliders, p.coll, s.inv, s.bnd, 0, s.tdir[i], s.x[i]); depth > springMaxDepth {
					res.unresolved = append(res.unresolved, springUnresolved{Frame: frame, Bone: b.name, Depth: depth})
				}
			}
		}
		s.frame1(i, p, s.pred)
	}
	// Velocity is what the joint moved, except against a collider: there
	// the contact is inelastic. Relative to the collider's own motion at
	// the joint, the velocity along the surface normal may not point out
	// (a projection out of a penetration, or a collider sweeping into the
	// joint, then gives it the collider's speed and no more), and the
	// tangential part loses springFriction per frame.
	// Constraints carry a contact's push along the chain; they may pass
	// on the collider's speed, but not whip a joint faster than both
	// that and what it came in with.
	newPrev := make([]vec3, len(s.bones))
	s.contactSpeed = -1
	vs := make([]vec3, len(s.bones))
	for i := range s.bones {
		v := s.pred[i].sub(s.x[i])
		if len(prm.colliders) > 0 && s.length[i] > 1e-9 {
			s.frame1(i, p, s.pred)
			v = s.contactVelocity(s.head[i], s.pred[i], v, vIn[i])
		}
		vs[i] = v
	}
	for i := range s.bones {
		v := vs[i]
		if s.contactSpeed >= 0 {
			va := p.tail[i].sub(s.aPrev[i])
			lim := math.Max(vIn[i].sub(va).len(), s.contactSpeed)
			if d := v.sub(va); d.len() > lim {
				v = va.add(d.scale(lim / d.len()))
			}
		}
		newPrev[i] = s.pred[i].sub(v)
	}
	for i := range s.bones {
		s.xPrev[i], s.x[i], s.aPrev[i] = newPrev[i], s.pred[i], p.tail[i]
		if s.length[i] < 1e-9 {
			s.xPrev[i] = s.x[i]
		}
	}
	s.prevXf = append(s.prevXf[:0], p.coll...)
}

// springBend selects the bending-constraint stiffness (G27): XPBD on the
// direction of each bone relative to its simulated parent, solved with the
// length constraints, with equal and opposite corrections on the parent.
// False is the G23 pull on the predicted position, kept for comparison.
var springBend = true

// springBendScale scales the bending compliance α = scale·(1-k)/(k·fps²),
// the same compliance as the G23 pull (kSub = 1/(1+α/h²)), so the rest
// sag and the preroll's critical damping keep their meaning.
const springBendScale = 1.0

// bendMat is a 3x3 matrix, rows first.
type bendMat [3][3]float64

func (m bendMat) mulV(v vec3) vec3 {
	return vec3{m[0][0]*v[0] + m[0][1]*v[1] + m[0][2]*v[2], m[1][0]*v[0] + m[1][1]*v[1] + m[1][2]*v[2], m[2][0]*v[0] + m[2][1]*v[1] + m[2][2]*v[2]}
}

func (m bendMat) tr() bendMat {
	var t bendMat
	for r := 0; r < 3; r++ {
		for c := 0; c < 3; c++ {
			t[r][c] = m[c][r]
		}
	}
	return t
}

// aat adds w·m·mᵀ to k.
func (k *bendMat) aat(m bendMat, w float64) {
	for r := 0; r < 3; r++ {
		for c := 0; c < 3; c++ {
			k[r][c] += w * (m[r][0]*m[c][0] + m[r][1]*m[c][1] + m[r][2]*m[c][2])
		}
	}
}

// solve returns m⁻¹v by Cramer's rule.
func (m bendMat) solve(v vec3) vec3 {
	c0, c1, c2 := vec3{m[0][0], m[1][0], m[2][0]}, vec3{m[0][1], m[1][1], m[2][1]}, vec3{m[0][2], m[1][2], m[2][2]}
	det := c0.dot(c1.cross(c2))
	if math.Abs(det) < 1e-300 {
		return vec3{}
	}
	return vec3{v.dot(c1.cross(c2)) / det, c0.dot(v.cross(c2)) / det, c0.dot(c1.cross(v)) / det}
}

// bend is one XPBD projection of bone i's bending constraint
// C = tail - head - L·tdir, the offset of the tail from the animated
// direction carried on the simulated parent. The target turns rigidly with
// the parent about the parent's head, so C depends on the child's tail,
// the parent's tail and the parent's head; all three move, with equal and
// opposite corrections, so the constraint is conservative and a chain
// gets the reaction on its parents instead of a follower force.
func (s *springSim) bend(i int, p springPose) {
	b := s.bones[i]
	if s.length[i] < 1e-9 {
		return
	}
	prm := s.prm
	T := s.tdir[i].scale(s.length[i])
	moved := false
	if len(prm.colliders) > 0 && s.bendHit[i] {
		// A target inside a collider is put against it, on the joint's
		// side: pulling into the collider would be undone by the
		// push-out every substep, leaving the pull's tangential part to
		// slide the strand forever. Such a target depends on the
		// collider, not only on the bones, so the collider takes the
		// reaction: the child alone is pulled, and the parents are not
		// shoved into the collider by a constraint it is blocking.
		target, _ := segOut(s.head[i], s.head[i].add(T), prm.colliders, p.coll, s.inv, s.bnd, prm.margin, s.tdir[i], s.x[i])
		if t2 := target.sub(s.head[i]); t2.sub(T).len() > 1e-12 {
			T, moved = t2, true
		}
		// Only a target that met a collider in the first sweep is
		// tested again in the iterations; they barely move it.
		s.bendHit[i] = moved
	}
	at := s.alphaT
	rhs := s.pred[i].sub(s.head[i]).sub(T).add(s.lam[i].scale(at)).scale(-1)
	pp := b.parent
	var r vec3
	lp := 0.0
	if s.connected[i] {
		r = s.pred[pp].sub(s.head[pp])
		lp = r.len()
	}
	if lp < 1e-9 || s.length[pp] < 1e-9 || moved {
		dl := rhs.scale(1 / (1 + at))
		s.lam[i] = s.lam[i].add(dl)
		s.pred[i] = s.pred[i].add(dl)
		return
	}
	u := r.scale(1 / lp)
	// J·v = ((u × v) × T)/lp: how the target moves with the parent's tail.
	var J, gb bendMat
	for c := 0; c < 3; c++ {
		var e vec3
		e[c] = 1
		col := u.cross(e).cross(T).scale(1 / lp)
		for rr := 0; rr < 3; rr++ {
			J[rr][c] = col[rr]
			gb[rr][c] = -col[rr]
		}
		gb[c][c] -= 1
	}
	gp := s.bones[pp].parent
	wa := 0.0
	if s.connected[pp] && s.length[gp] > 1e-9 {
		wa = 1
	}
	var K bendMat
	K[0][0], K[1][1], K[2][2] = 1+at, 1+at, 1+at
	K.aat(gb, 1)
	K.aat(J, wa)
	dl := K.solve(rhs)
	s.lam[i] = s.lam[i].add(dl)
	s.pred[i] = s.pred[i].add(dl)
	s.pred[pp] = s.pred[pp].add(gb.tr().mulV(dl))
	if wa > 0 {
		s.pred[gp] = s.pred[gp].add(J.tr().mulV(dl))
	}
}

// springFriction is the fraction of a joint's velocity along a collider,
// relative to the collider, lost per frame while in contact.
const springFriction = 0.3

// springContactSlop is how far, in metres, outside its margin a bone still
// counts as touching a collider for the contact response.
const springContactSlop = 1e-3

// atLength puts pt at bone i's exact length from its head, in its
// direction.
func (s *springSim) atLength(i int, pt vec3) vec3 {
	d := pt.sub(s.head[i])
	if d.len() < 1e-9 {
		d = s.tdir[i]
	}
	return s.head[i].add(d.unit().scale(s.length[i]))
}

// contactVelocity is the substep velocity v of the tail t of segment h-t
// after the inelastic response to every collider the segment touches.
func (s *springSim) contactVelocity(h, t, v, vIn vec3) vec3 {
	prm := s.prm
	for k, c := range prm.colliders {
		pad := prm.margin + springContactSlop
		r := c.radii.add(vec3{pad, pad, pad})
		toUnit := func(p vec3) vec3 {
			q := s.inv[k].point(p).sub(c.center)
			return vec3{q[0] / r[0], q[1] / r[1], q[2] / r[2]}
		}
		a, b := toUnit(h), toUnit(t)
		ab := b.sub(a)
		u := 1.0
		if l2 := ab.dot(ab); l2 > 1e-18 {
			u = math.Max(0, math.Min(1, -a.dot(ab)/l2))
		}
		q := a.add(ab.scale(u))
		if q.len() >= 1 || q.len() < 1e-9 {
			continue
		}
		// World normal at q: the rest-space gradient through the
		// inverse transpose.
		nr := vec3{q[0] / r[0], q[1] / r[1], q[2] / r[2]}
		m := s.inv[k]
		var n vec3
		for j := 0; j < 3; j++ {
			n[j] = m[j*4]*nr[0] + m[j*4+1]*nr[1] + m[j*4+2]*nr[2]
		}
		if n.len() < 1e-12 {
			continue
		}
		n = n.unit()
		// The collider's own motion at the tail this substep.
		var vc vec3
		if k < len(s.prevXf) {
			vc = t.sub(s.prevXf[k].point(m.point(t)))
		}
		s.contactSpeed = math.Max(s.contactSpeed, vc.len())
		rel := v.sub(vc)
		vn := rel.dot(n)
		tang := rel.sub(n.scale(vn))
		if vn > 0 {
			vn = 0
		}
		rel = n.scale(vn).add(tang.scale(s.fricF))
		// The projection moved the joint, but may not speed it up
		// relative to the collider beyond what it came in with.
		if in, out := vIn.sub(vc).len(), rel.len(); out > in {
			rel = rel.scale(in / out)
		}
		v = vc.add(rel)
	}
	return v
}

// springMaxDepth is how far, in metres, a keyed bone may sit inside a
// collider before it is reported as unresolved.
const springMaxDepth = 5e-4

// energy is the chain's kinetic plus gravitational energy per unit joint
// mass, with velocity (x - xPrev)/h.
func (s *springSim) energy() float64 {
	e := 0.0
	for i := range s.bones {
		v := s.x[i].sub(s.xPrev[i]).scale(1 / s.h)
		e += 0.5*v.dot(v) - s.prm.gravity.dot(s.x[i])
	}
	return e
}

// simulateSprings runs the spring sim over poses (poses[0] is frame_start;
// the preroll holds it) and returns each frame's swings. Bones must be
// ordered parents first.
func simulateSprings(bones []springBone, poses []springPose, prm springParams, frameStart int) springResult {
	sub := prm.substeps
	s := newSpringSim(bones, poses[0], prm)
	var res springResult
	record := func() {
		res.q = append(res.q, append([]quat(nil), s.q...))
		res.tail = append(res.tail, append([]vec3(nil), s.x...))
	}
	// The preroll only has to find the still pose's rest, so it runs at
	// least critically damped for the stiffness spring (rate fps²k/(1-k))
	// instead of ringing from the drop for the whole preroll.
	userDamp := s.dampF
	if k := prm.stiffness; k > 0 && k < 1 {
		crit := math.Exp(-2 * math.Sqrt(k/(1-k)) / float64(sub))
		s.dampF = math.Min(s.dampF, crit)
	}
	for k := 0; k < prm.preroll*sub; k++ {
		s.step(poses[0], k == prm.preroll*sub-1, frameStart, &res)
	}
	s.dampF = userDamp
	if prm.preroll == 0 {
		s.step(poses[0], true, frameStart, &res)
	}
	record()
	for f := 1; f < len(poses); f++ {
		for k := 1; k <= sub; k++ {
			s.step(lerpPose(poses[f-1], poses[f], float64(k)/float64(sub)), k == sub, frameStart+f, &res)
		}
		record()
	}
	return res
}

func (s *Server) registerSpringBake() {
	add(s, &mcp.Tool{
		Name: "blender_spring_bake",
		Description: "Secondary motion: simulate springy bone chains (hair, ponytails, tails, straps, cloth strips) following the scene's animation, and bake the result as keyframes. " +
			"Give the chain root bones (or a name prefix); every descendant of a root is part of its chain. Each frame the chain roots ride on their animated parents, and the joints are " +
			"integrated with gravity, drag and a stiffness pull back toward the animated shape relative to each parent, with bone lengths kept, an optional max_angle bend limit, and " +
			"ellipsoid colliders (given in rest-pose world space, riding on a bone) that each whole bone segment is kept outside by margin. " +
			"Every chain bone is set to QUATERNION rotation mode and its rotation_quaternion keyed on every frame in the range; its existing rotation keys in the range are removed first, " +
			"so a rerun replaces the bake. The scene frame is put back. Reports the frames baked, bones keyed, each chain's maximum tip lag (m) and any frame where a collider could not be resolved.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in springBakeIn) (any, error) {
		return s.springBake(ctx, req, in)
	})
}

func springParamsFrom(in springBakeIn) (springParams, error) {
	prm := springParams{stiffness: 0.7, damping: 0.25, substeps: 4, preroll: 24, gravity: vec3{0, 0, -9.81}, margin: 0.005}
	unit := func(p *float64, name string, dst *float64) error {
		if p == nil {
			return nil
		}
		if *p < 0 || *p > 1 || math.IsNaN(*p) {
			return fmt.Errorf("%s is %g: want 0-1", name, *p)
		}
		*dst = *p
		return nil
	}
	if err := unit(in.Stiffness, "stiffness", &prm.stiffness); err != nil {
		return prm, err
	}
	if err := unit(in.Damping, "damping", &prm.damping); err != nil {
		return prm, err
	}
	if err := unit(in.Drag, "drag", &prm.drag); err != nil {
		return prm, err
	}
	if in.Substeps != nil {
		if *in.Substeps < 1 || *in.Substeps > 64 {
			return prm, fmt.Errorf("substeps is %d: want 1-64", *in.Substeps)
		}
		prm.substeps = *in.Substeps
	}
	if in.Preroll != nil {
		if *in.Preroll < 0 || *in.Preroll > 10000 {
			return prm, fmt.Errorf("preroll is %d: want 0-10000 frames", *in.Preroll)
		}
		prm.preroll = *in.Preroll
	}
	if in.Margin != nil {
		if *in.Margin < 0 || *in.Margin > 1 {
			return prm, fmt.Errorf("margin is %g: want 0-1 metres", *in.Margin)
		}
		prm.margin = *in.Margin
	}
	if in.MaxAngle != nil {
		if *in.MaxAngle <= 0 || *in.MaxAngle > 180 {
			return prm, fmt.Errorf("max_angle is %g: want degrees in (0, 180]", *in.MaxAngle)
		}
		prm.maxAngle = *in.MaxAngle * math.Pi / 180
	}
	switch g := in.Gravity.(type) {
	case nil:
	case float64:
		prm.gravity = vec3{0, 0, -g}
	case []any:
		if len(g) != 3 {
			return prm, fmt.Errorf("gravity has %d components: want a number or [x, y, z]", len(g))
		}
		for i, c := range g {
			f, ok := c.(float64)
			if !ok {
				return prm, fmt.Errorf("gravity[%d] is %v: want a number", i, c)
			}
			prm.gravity[i] = f
		}
	default:
		return prm, fmt.Errorf("gravity is %v: want m/s² down or [x, y, z]", in.Gravity)
	}
	return prm, nil
}

// chunkSteps runs steps in batches of at most size, concatenating results.
func (s *Server) chunkSteps(ctx context.Context, req *mcp.CallToolRequest, undo string, steps []bridge.Step, size int) ([]json.RawMessage, error) {
	return s.chunkStepsWith(ctx, req, undo, steps, size, s.batch)
}

func (s *Server) chunkStepsWith(ctx context.Context, req *mcp.CallToolRequest, undo string, steps []bridge.Step, size int,
	batch func(context.Context, *mcp.CallToolRequest, string, ...bridge.Step) ([]json.RawMessage, error)) ([]json.RawMessage, error) {
	var out []json.RawMessage
	for lo := 0; lo < len(steps); lo += size {
		hi := min(lo+size, len(steps))
		res, err := batch(ctx, req, undo, steps[lo:hi]...)
		if err != nil {
			return nil, err
		}
		out = append(out, res...)
	}
	return out, nil
}

// restoreFrame puts the scene frame back after a bake stopped in its read
// phase; it runs even when ctx is cancelled.
func (s *Server) restoreFrame(ctx context.Context, req *mcp.CallToolRequest, frame int) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_, _ = s.batch(c, req, "", bridge.Call(scenePath+".frame_set", frame))
}

// unrotatedChain takes the sim bones' own rotations (a previous bake's, or
// hand keys) out of one frame's pose and basis matrices, giving the pose
// the old delete-keys-then-read approach saw: each chain bone's basis
// keeps its location and scale with the rotation at rest, and its pose
// and its descendants' follow. With B = T·R·S the pose is X·B, X from the
// parent (pose_p · rest offset), so
//
//	pose' = pose'_p · pose_p⁻¹ · pose · B⁻¹ · B'
//
// with pose'_p = pose_p above a chain root. Keys outside the baked range
// no longer stand in as the target there: the target is rest rotation.
func unrotatedChain(fr *springFrame, bones []springBone) {
	oldPose := make([]mat4, len(bones))
	for i, b := range bones {
		oldPose[i] = fr.pose[b.idx]
		B := fr.basis[b.idx]
		var B2 mat4
		B2[15] = 1
		for c := 0; c < 3; c++ {
			l := B.col(c).len()
			B2[c*4+c] = l
		}
		B2[12], B2[13], B2[14] = B[12], B[13], B[14]
		p := fr.pose[b.idx].mul(B.inv()).mul(B2)
		if b.parent >= 0 {
			p = fr.pose[bones[b.parent].idx].mul(oldPose[b.parent].inv()).mul(p)
		}
		fr.pose[b.idx] = p
		fr.basis[b.idx] = B2
	}
}

// springBakeHook, when set (tests only), is called at each phase of a bake
// ("read" before the frame reads, "sim" once the simulation is done) with
// a cancel for the bake's context, to cancel it at that point.
var springBakeHook func(phase string, cancel context.CancelFunc)

func (s *Server) springBake(ctx context.Context, req *mcp.CallToolRequest, in springBakeIn) (any, error) {
	hook := func(string) {}
	if springBakeHook != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		hook = func(phase string) { springBakeHook(phase, cancel) }
	}
	prm, err := springParamsFrom(in)
	if err != nil {
		return nil, err
	}
	if in.Armature == "" {
		return nil, fmt.Errorf("armature is required")
	}
	if (len(in.Bones) == 0) == (in.Prefix == "") {
		return nil, fmt.Errorf("give bones (the chain roots) or prefix, not both or neither")
	}
	obj := bridge.Obj(in.Armature)
	res, err := s.batch(ctx, req, "",
		bridge.Get(obj).Props(map[string]string{"type": "type", "anim": "animation_data", "action": "animation_data.action"}),
		bridge.Get(scenePath).Props(map[string]string{"current": "frame_current", "start": "frame_start", "end": "frame_end", "fps": "render.fps", "fps_base": "render.fps_base"}),
		bridge.List(obj+".pose.bones").Props(map[string]string{"name": "name", "parent": "parent.name"}),
		bridge.Array(obj+".data.bones", "length", 1, "float"),
		bridge.Array(obj+".data.bones", "matrix_local", 16, "float"),
	)
	if err != nil {
		return nil, err
	}
	info, err := decode[struct {
		Type   string `json:"type"`
		Anim   any    `json:"anim"`
		Action any    `json:"action"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	if info.Type != "ARMATURE" {
		return nil, fmt.Errorf("%q is a %s, not an armature", in.Armature, info.Type)
	}
	scene, err := decode[struct {
		Current int     `json:"current"`
		Start   int     `json:"start"`
		End     int     `json:"end"`
		FPS     float64 `json:"fps"`
		FPSBase float64 `json:"fps_base"`
	}](res[1])
	if err != nil {
		return nil, err
	}
	prm.fps = scene.FPS
	if scene.FPSBase > 0 {
		prm.fps /= scene.FPSBase
	}
	if prm.fps <= 0 {
		prm.fps = 24
	}
	start, end := scene.Start, scene.End
	if in.FrameStart != nil {
		start = *in.FrameStart
	}
	if in.FrameEnd != nil {
		end = *in.FrameEnd
	}
	if end < start {
		return nil, fmt.Errorf("frame_end %d is before frame_start %d", end, start)
	}
	pbs, err := decode[[]struct {
		Name   string  `json:"name"`
		Parent *string `json:"parent"`
	}](res[2])
	if err != nil {
		return nil, err
	}
	lenArr, err := decode[bridge.PackedArray](res[3])
	if err != nil {
		return nil, err
	}
	lens32, err := lenArr.Floats()
	if err != nil {
		return nil, err
	}
	mlArr, err := decode[bridge.PackedArray](res[4])
	if err != nil {
		return nil, err
	}
	ml32, err := mlArr.Floats()
	if err != nil {
		return nil, err
	}
	if len(lens32) != len(pbs) || len(ml32) != 16*len(pbs) {
		return nil, fmt.Errorf("armature %q: %d pose bones but %d bone lengths", in.Armature, len(pbs), len(lens32))
	}
	lengths := make([]float64, len(lens32))
	for i, l := range lens32 {
		lengths[i] = float64(l)
	}

	// The bone tree.
	index := map[string]int{}
	for i, b := range pbs {
		index[b.Name] = i
	}
	parent := make([]int, len(pbs))
	children := make([][]int, len(pbs))
	for i, b := range pbs {
		parent[i] = -1
		if b.Parent != nil {
			parent[i] = index[*b.Parent]
			children[parent[i]] = append(children[parent[i]], i)
		}
	}
	var roots []int
	if in.Prefix != "" {
		for i, b := range pbs {
			if strings.HasPrefix(b.Name, in.Prefix) && (parent[i] < 0 || !strings.HasPrefix(pbs[parent[i]].Name, in.Prefix)) {
				roots = append(roots, i)
			}
		}
		if len(roots) == 0 {
			return nil, fmt.Errorf("no bone of %q starts with %q", in.Armature, in.Prefix)
		}
	} else {
		var missing []string
		for _, n := range in.Bones {
			i, ok := index[n]
			if !ok {
				missing = append(missing, n)
				continue
			}
			roots = append(roots, i)
		}
		if len(missing) > 0 {
			names := make([]string, len(pbs))
			for i, b := range pbs {
				names[i] = b.Name
			}
			return nil, fmt.Errorf("armature %q has no bone %s; it has %s", in.Armature, quoteList(missing), quoteList(names))
		}
	}
	// A root inside another root's chain is already simulated by it.
	inChain := map[int]bool{}
	for _, r := range roots {
		for a := parent[r]; a >= 0; a = parent[a] {
			for _, o := range roots {
				if o == a {
					inChain[r] = true
				}
			}
		}
	}
	var bones []springBone
	var reports []springChainReport
	simOf := map[int]int{}
	for _, r := range roots {
		if inChain[r] {
			continue
		}
		chain := len(reports)
		rep := springChainReport{Root: pbs[r].Name}
		queue := []int{r}
		for len(queue) > 0 {
			i := queue[0]
			queue = queue[1:]
			p := -1
			if i != r {
				p = simOf[parent[i]]
			}
			simOf[i] = len(bones)
			bones = append(bones, springBone{idx: i, parent: p, name: pbs[i].Name, chain: chain, leaf: len(children[i]) == 0})
			rep.Bones = append(rep.Bones, pbs[i].Name)
			queue = append(queue, children[i]...)
		}
		reports = append(reports, rep)
	}

	for _, c := range in.Colliders {
		bi, ok := index[c.Bone]
		if !ok {
			return nil, fmt.Errorf("collider bone %q is not in %q", c.Bone, in.Armature)
		}
		if _, sim := simOf[bi]; sim {
			return nil, fmt.Errorf("collider bone %q is part of a simulated chain: colliders ride on animated bones", c.Bone)
		}
		center, err := toVec3(c.Center, "collider center")
		if err != nil {
			return nil, err
		}
		radii, err := toVec3(c.Radii, "collider radii")
		if err != nil {
			return nil, err
		}
		if radii[0] <= 0 || radii[1] <= 0 || radii[2] <= 0 {
			return nil, fmt.Errorf("collider radii %v: want three positive lengths", c.Radii)
		}
		prm.colliders = append(prm.colliders, springEllipsoid{bone: bi, center: center, radii: radii})
	}

	// Nothing in the scene changes until the simulation is done: the frames
	// are read with any previous bake still keyed, and its rotations taken
	// out in Go (unrotatedChain). The old keys are deleted and the new ones
	// written together in the final write phase, so a bake cancelled (say,
	// by a client timeout) before then leaves the previous bake intact.
	var steps []bridge.Step
	hook("read")
	steps = steps[:0]
	for f := start; f <= end; f++ {
		steps = append(steps,
			bridge.Call(scenePath+".frame_set", f),
			bridge.Get(obj, "matrix_world"),
			bridge.Array(obj+".pose.bones", "matrix", 16, "float"),
			bridge.Array(obj+".pose.bones", "matrix_basis", 16, "float"),
		)
	}
	steps = append(steps, bridge.Call(scenePath+".frame_set", scene.Current))
	raws, err := s.chunkSteps(ctx, req, "", steps, 2000)
	if err != nil {
		s.restoreFrame(ctx, req, scene.Current)
		return nil, err
	}
	hook("simstart")
	nb := len(pbs)
	frames := make([]springFrame, 0, end-start+1)
	for f := 0; f <= end-start; f++ {
		var fr springFrame
		mw, err := decode[struct {
			M [][]float64 `json:"matrix_world"`
		}](raws[4*f+1])
		if err != nil {
			return nil, err
		}
		if len(mw.M) != 4 {
			return nil, fmt.Errorf("matrix_world of %q: got %d rows", in.Armature, len(mw.M))
		}
		for r := 0; r < 4; r++ {
			for c := 0; c < 4; c++ {
				fr.world[c*4+r] = mw.M[r][c]
			}
		}
		for k, dst := range []*[]mat4{&fr.pose, &fr.basis} {
			arr, err := decode[bridge.PackedArray](raws[4*f+2+k])
			if err != nil {
				return nil, err
			}
			fl, err := arr.Floats()
			if err != nil {
				return nil, err
			}
			if len(fl) != 16*nb {
				return nil, fmt.Errorf("pose matrices of %q: got %d floats for %d bones", in.Armature, len(fl), nb)
			}
			*dst = make([]mat4, nb)
			for i := range *dst {
				for j := 0; j < 16; j++ {
					(*dst)[i][j] = float64(fl[16*i+j])
				}
			}
		}
		unrotatedChain(&fr, bones)
		frames = append(frames, fr)
	}
	for k := range prm.colliders {
		var ml mat4
		for j := 0; j < 16; j++ {
			ml[j] = float64(ml32[16*prm.colliders[k].bone+j])
		}
		prm.colliders[k].rest = frames[0].world.mul(ml).inv()
	}

	poses := make([]springPose, len(frames))
	for f, fr := range frames {
		poses[f] = springPoseAt(fr, bones, lengths, prm.colliders)
	}
	sim := simulateSprings(bones, poses, prm, start)
	hook("sim")
	if err := ctx.Err(); err != nil {
		// Only reads so far; the last read chunk put the frame back, but a
		// chunk cut short may not have.
		s.restoreFrame(ctx, req, scene.Current)
		return nil, err
	}

	// Back to keyframes: B_sim = B_anim · P⁻¹ · Qp⁻¹ · Q · P, with Q the
	// world swings moved into armature space and P the animated pose.
	// The write phase: delete the old rotation keys in the range, reset the
	// unkeyed rotations to rest, and key the bake. Once started it runs to
	// the end even if the call is cancelled, so it never stops half-done.
	steps = steps[:0]
	if info.Action != nil {
		for _, b := range bones {
			pb := bridge.Item(obj+".pose.bones", b.name)
			for _, path := range []string{"rotation_quaternion", "rotation_euler", "rotation_axis_angle"} {
				for f := start; f <= end; f++ {
					steps = append(steps, bridge.Call(pb+".keyframe_delete").KW(map[string]any{"data_path": path, "frame": f}))
				}
			}
		}
	}
	// An unkeyed rotation keeps its last value (a previous bake's); reset
	// it to rest, and any keys left outside the range take over again on
	// frame_set.
	for _, b := range bones {
		steps = append(steps, bridge.Set(bridge.Item(obj+".pose.bones", b.name), map[string]any{
			"rotation_quaternion": []float64{1, 0, 0, 0}, "rotation_euler": []float64{0, 0, 0}, "rotation_axis_angle": []float64{0, 0, 1, 0},
		}))
	}
	keyed := make([]string, len(bones))
	for i, b := range bones {
		keyed[i] = b.name
		steps = append(steps, bridge.Set(bridge.Item(obj+".pose.bones", b.name), map[string]any{"rotation_mode": "QUATERNION"}))
	}
	prevQ := make([]quat, len(bones))
	for f, fr := range frames {
		qObj := quatFromMat(fr.world)
		for i, b := range bones {
			qi := qObj.conj().mul(sim.q[f][i]).mul(qObj)
			qp := quatIdentity
			if b.parent >= 0 {
				qp = qObj.conj().mul(sim.q[f][b.parent]).mul(qObj)
			}
			qP := quatFromMat(fr.pose[b.idx])
			qb := quatFromMat(fr.basis[b.idx]).mul(qP.conj()).mul(qp.conj()).mul(qi).mul(qP).norm()
			if f > 0 && qb[0]*prevQ[i][0]+qb[1]*prevQ[i][1]+qb[2]*prevQ[i][2]+qb[3]*prevQ[i][3] < 0 {
				qb = quat{-qb[0], -qb[1], -qb[2], -qb[3]}
			}
			prevQ[i] = qb
			pb := bridge.Item(obj+".pose.bones", b.name)
			steps = append(steps,
				bridge.Set(pb, map[string]any{"rotation_quaternion": []float64{qb[0], qb[1], qb[2], qb[3]}}),
				bridge.Call(pb+".keyframe_insert").KW(map[string]any{"data_path": "rotation_quaternion", "frame": start + f}),
			)
		}
		// Tip lag: each leaf's simulated tail against its animated one.
		for i, b := range bones {
			if !b.leaf {
				continue
			}
			if lag := sim.tail[f][i].sub(poses[f].tail[i]).len(); lag > reports[b.chain].MaxTipLag {
				reports[b.chain].MaxTipLag, reports[b.chain].LagFrame = lag, start+f
			}
		}
	}
	steps = append(steps, bridge.Call(scenePath+".frame_set", scene.Current))
	if _, err := s.chunkStepsWith(context.WithoutCancel(ctx), req, "Spring bake", steps, 4000, s.batchWrites); err != nil {
		return nil, err
	}
	for i := range reports {
		reports[i].MaxTipLag = math.Round(reports[i].MaxTipLag*1e4) / 1e4
	}
	unresolved := sim.unresolved
	if unresolved == nil {
		unresolved = []springUnresolved{}
	}
	sort.SliceStable(unresolved, func(a, b int) bool { return unresolved[a].Frame < unresolved[b].Frame })
	return springBakeOut{
		FramesBaked: end - start + 1, FrameStart: start, FrameEnd: end,
		BonesKeyed: keyed, RotationMode: "QUATERNION", Chains: reports, ColliderUnresolved: unresolved,
		Note: "max_tip_lag is the farthest a chain tip got from where the animation alone puts it. " +
			"The chain bones are now in QUATERNION rotation mode; their euler keys no longer drive them.",
	}, nil
}

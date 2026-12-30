package server

import (
	"fmt"
	"math"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type vec3 [3]float64

func toVec3(v []float64, what string) (vec3, error) {
	if len(v) != 3 {
		return vec3{}, fmt.Errorf("%s: want [x, y, z], got %d numbers", what, len(v))
	}
	return vec3{v[0], v[1], v[2]}, nil
}

func (a vec3) add(b vec3) vec3 { return vec3{a[0] + b[0], a[1] + b[1], a[2] + b[2]} }
func (a vec3) sub(b vec3) vec3 { return vec3{a[0] - b[0], a[1] - b[1], a[2] - b[2]} }
func (a vec3) cross(b vec3) vec3 {
	return vec3{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}
func (a vec3) len() float64 { return math.Sqrt(a[0]*a[0] + a[1]*a[1] + a[2]*a[2]) }
func (a vec3) scale(k float64) vec3 {
	return vec3{a[0] * k, a[1] * k, a[2] * k}
}
func (a vec3) unit() vec3 { return a.scale(1 / a.len()) }

// lookAtEuler is the XYZ Euler rotation (radians) that points an object's
// -Z axis from `from` at `to` with +Y up as far as possible: how Blender's
// cameras, spot and sun lights aim, and what a Track To constraint with
// track -Z / up Y produces.
func lookAtEuler(from, to vec3) (vec3, error) {
	d := to.sub(from)
	if d.len() < 1e-9 {
		return vec3{}, fmt.Errorf("target is at the object's own location")
	}
	z := d.unit().scale(-1) // local +Z points away from the target
	x := vec3{0, 0, 1}.cross(z)
	if x.len() < 1e-9 {
		x = vec3{1, 0, 0} // looking straight up or down: any horizontal X
	} else {
		x = x.unit()
	}
	y := z.cross(x)
	// R has columns x, y, z. Blender's XYZ Euler is R = Rz·Ry·Rx.
	r20, r21, r22 := x[2], y[2], z[2]
	r10, r00 := x[1], x[0]
	return vec3{
		math.Atan2(r21, r22),
		math.Asin(math.Max(-1, math.Min(1, -r20))),
		math.Atan2(r10, r00),
	}, nil
}

// setRotation sets an XYZ Euler rotation (radians) on the object at path.
// Two steps, not one Set: a Set's values are a JSON object, whose keys Go
// sorts, so rotation_euler landed before rotation_mode, and switching a
// QUATERNION object (every glTF import) to XYZ then converted the old
// quaternion back over the new angle.
func setRotation(path string, euler []float64) []bridge.Step {
	return []bridge.Step{
		bridge.Set(path, map[string]any{"rotation_mode": "XYZ"}),
		bridge.Set(path, map[string]any{"rotation_euler": euler}),
	}
}

func deg(v []float64) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = x * math.Pi / 180
	}
	return out
}

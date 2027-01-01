package deform

import (
	"math"
	"strings"
	"testing"
)

// steppedTube is an open tube along z, seg vertices round each of rings
// rings spaced dz apart, radius r0 below z = 0 and r1 from z = 0 up: a
// hard step like a forearm meeting a hand. It returns the vertices and
// the topology: edges round each ring and along the tube, and vertex
// normals averaged from the quads' as Blender's are (so they tilt across
// the step rather than being ideally radial).
func steppedTube(seg, rings int, dz, r0, r1 float64) ([]float64, *Topology) {
	var co []float64
	var edges []int32
	z0 := -dz * float64(rings/2)
	for j := range rings {
		z := z0 + dz*float64(j)
		r := r0
		if z >= -1e-12 {
			r = r1
		}
		for i := range seg {
			a := 2 * math.Pi * float64(i) / float64(seg)
			co = append(co, r*math.Cos(a), r*math.Sin(a), z)
			v := int32(j*seg + i)
			edges = append(edges, v, int32(j*seg+(i+1)%seg))
			if j+1 < rings {
				edges = append(edges, v, v+int32(seg))
			}
		}
	}
	nrm := make([]float64, len(co))
	for j := 0; j+1 < rings; j++ {
		for i := range seg {
			q := [4]int{j*seg + i, j*seg + (i+1)%seg, (j+1)*seg + (i+1)%seg, (j+1)*seg + i}
			var a, b [3]float64
			for k := range 3 {
				a[k] = co[3*q[2]+k] - co[3*q[0]+k]
				b[k] = co[3*q[3]+k] - co[3*q[1]+k]
			}
			c := [3]float64{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
			for _, v := range q {
				for k := range 3 {
					nrm[3*v+k] += c[k]
				}
			}
		}
	}
	for i := 0; i < len(nrm); i += 3 {
		l := math.Sqrt(nrm[i]*nrm[i] + nrm[i+1]*nrm[i+1] + nrm[i+2]*nrm[i+2])
		for k := range 3 {
			nrm[i+k] /= l
		}
	}
	return co, &Topology{Edges: edges, Normals: nrm}
}

// ringRadii is each ring's mean distance from the z axis.
func ringRadii(co []float64, seg int) []float64 {
	n := len(co) / 3 / seg
	out := make([]float64, n)
	for j := range n {
		for i := range seg {
			p := co[3*(j*seg+i):]
			out[j] += math.Hypot(p[0], p[1]) / float64(seg)
		}
	}
	return out
}

func TestSmoothStep(t *testing.T) {
	const seg, rings, dz = 16, 41, 0.005 // 20 cm of tube, rings 5 mm apart
	const r0, r1 = 0.030, 0.036          // a 6 mm step at z = 0
	// The region: the whole girth, z within +-5 cm (rings 10..30).
	region := Op{Center: [3]float64{0, 0, 0}, Radii: [3]float64{0.1, 0.1, 0.05}}
	for _, method := range []string{"", "CURVATURE", "LAPLACIAN"} {
		t.Run("method="+method, func(t *testing.T) {
			co, topo := steppedTube(seg, rings, dz, r0, r1)
			orig := append([]float64(nil), co...)
			nEdges := len(topo.Edges)
			op := region
			// Plain Laplacian at 30 passes shrinks the tube so much that the
			// shrinking rings open new steps; 20 is its best.
			op.Smooth, op.Iterations, op.SmoothMethod = 0.5, 30, method
			if method == "LAPLACIAN" {
				op.Iterations = 20
			}
			moved, most, err := Apply(co, topo, []Op{op})
			if err != nil {
				t.Fatal(err)
			}
			if len(co) != len(orig) || len(topo.Edges) != nEdges {
				t.Fatalf("vertex or edge count changed: %d->%d, %d->%d", len(orig)/3, len(co)/3, nEdges/2, len(topo.Edges)/2)
			}
			if moved == 0 || most == 0 {
				t.Fatalf("moved %d, most %v: nothing smoothed", moved, most)
			}
			rad := ringRadii(co, seg)
			before := ringRadii(orig, seg)
			// Inside the region's inner half (|z| <= 2.5 cm, rings 15..25)
			// no step between neighbouring rings is left above 1.5 mm.
			var worst, was float64
			for j := 15; j < 25; j++ {
				worst = math.Max(worst, math.Abs(rad[j+1]-rad[j]))
				was = math.Max(was, math.Abs(before[j+1]-before[j]))
			}
			t.Logf("largest ring-to-ring step %.2f mm -> %.2f mm; ring radii at the step %.2f/%.2f mm", was*1e3, worst*1e3, rad[20]*1e3, rad[21]*1e3)
			if worst > 0.0015 {
				t.Errorf("largest ring-to-ring step after smoothing %.2f mm, want <= 1.5 mm (was %.2f)", worst*1e3, was*1e3)
			}
			// Outside the region every coordinate is bit-identical.
			for v := range len(co) / 3 {
				z := orig[3*v+2]
				if math.Abs(z) < 0.05 {
					continue
				}
				for k := range 3 {
					if co[3*v+k] != orig[3*v+k] {
						t.Fatalf("vertex %d at z %.3f (outside the region) moved: %v -> %v", v, z, orig[3*v:3*v+3], co[3*v:3*v+3])
					}
				}
			}
			// Girth: CURVATURE turns the step into a ramp, every ring
			// between the thin and the thick radius (to 1%) and in order;
			// plain Laplacian pulls the rings toward the axis.
			t.Logf("ring radii, rings 10..30: %.1f", scaled(rad[10:31], 1e3))
			for j := 10; j <= 30; j++ {
				in := rad[j] >= r0*0.99 && rad[j] <= r1*1.01 && (j == 10 || rad[j] >= rad[j-1]-r0*0.001)
				if method != "LAPLACIAN" && !in {
					t.Errorf("ring %d radius %.2f mm: want a ramp from %.0f to %.0f mm", j, rad[j]*1e3, r0*1e3, r1*1e3)
				}
			}
			if method == "LAPLACIAN" && rad[19] > r0*0.9 {
				t.Errorf("plain Laplacian left ring 19 at %.2f mm: expected visible shrink (is it really plain Laplacian?)", rad[19]*1e3)
			}
		})
	}
}

func scaled(v []float64, f float64) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = x * f
	}
	return out
}

func TestSmoothMirror(t *testing.T) {
	// Two tubes at x = +-0.2; a mirrored region on the right smooths both.
	right, topo := steppedTube(8, 21, 0.005, 0.03, 0.036)
	edges := topo.Edges
	n := int32(len(right) / 3)
	co := append([]float64(nil), right...)
	for i := 0; i < len(right); i += 3 {
		right[i] += 0.2
		co[i] = right[i]
		co = append(co, -right[i], right[i+1], right[i+2])
	}
	all := append([]int32(nil), edges...)
	for _, e := range edges {
		all = append(all, e+n)
	}
	nrm := append([]float64(nil), topo.Normals...)
	for i := 0; i < len(topo.Normals); i += 3 {
		nrm = append(nrm, -topo.Normals[i], topo.Normals[i+1], topo.Normals[i+2])
	}
	orig := append([]float64(nil), co...)
	if _, _, err := Apply(co, &Topology{Edges: all, Normals: nrm}, []Op{{Center: [3]float64{0.2, 0, 0}, Radii: [3]float64{0.1, 0.1, 0.04}, Smooth: 0.5, Iterations: 10, MirrorX: true}}); err != nil {
		t.Fatal(err)
	}
	for v := range int(n) {
		a, b := co[3*v:3*v+3], co[3*(v+int(n)):3*(v+int(n))+3]
		if math.Abs(a[0]+b[0]) > 1e-12 || math.Abs(a[1]-b[1]) > 1e-12 || math.Abs(a[2]-b[2]) > 1e-12 {
			t.Fatalf("vertex %d: right %v and mirrored left %v differ", v, a, b)
		}
	}
	if co[3*10*8] == orig[3*10*8] {
		t.Error("the step ring on the right did not move")
	}
}

func TestSmoothErrors(t *testing.T) {
	co, topo := steppedTube(8, 5, 0.01, 0.03, 0.036)
	c := [3]float64{}
	for _, tc := range []struct {
		op   Op
		topo *Topology
		want string
	}{
		{Op{Center: c, Radius: 1, Smooth: 1.5}, topo, "smooth"},
		{Op{Center: c, Radius: 1, Smooth: -0.1}, topo, "smooth"},
		{Op{Center: c, Radius: 1, Smooth: 0.5, Offset: [3]float64{0, 0, 1}}, topo, "offset"},
		{Op{Center: c, Radius: 1, Smooth: 0.5, SmoothMethod: "TAUBIN"}, topo, "CURVATURE"},
		{Op{Center: c, Radius: 1, Smooth: 0.5, Iterations: -1}, topo, "iterations"},
		{Op{Center: c, Radius: 1, Iterations: 5}, topo, "smooth"},
		{Op{Center: c, Radius: 1, Smooth: 0.5}, &Topology{Edges: []int32{0, 999}, Normals: topo.Normals}, "edge"},
		{Op{Center: c, Radius: 1, Smooth: 0.5}, nil, "edges"},
		{Op{Center: c, Radius: 1, Smooth: 0.5}, &Topology{Edges: topo.Edges}, "normal"},
	} {
		if _, _, err := Apply(append([]float64(nil), co...), tc.topo, []Op{tc.op}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: want an error mentioning %q, got %v", tc.op, tc.want, err)
		}
	}
}

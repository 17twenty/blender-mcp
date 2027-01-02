package server

import (
	"math"
	"strings"
	"testing"
)

// signedVolume is positive when a closed mesh's faces point outwards.
func signedVolume(v [][]float64, faces [][]int) float64 {
	var vol float64
	for _, f := range faces {
		for i := 1; i+1 < len(f); i++ {
			a, b, c := v[f[0]], v[f[i]], v[f[i+1]]
			vol += (a[0]*(b[1]*c[2]-b[2]*c[1]) - a[1]*(b[0]*c[2]-b[2]*c[0]) + a[2]*(b[0]*c[1]-b[1]*c[0])) / 6
		}
	}
	return vol
}

func extent(v [][]float64, k int) (lo, hi float64) {
	lo, hi = math.Inf(1), math.Inf(-1)
	for _, p := range v {
		lo, hi = math.Min(lo, p[k]), math.Max(hi, p[k])
	}
	return lo, hi
}

func ring(z, w, d float64) loftRing {
	return loftRing{Center: []float64{0, 0, z}, Width: w, Depth: d}
}

// square returns a 2x2 square ring at height z, clockwise seen from +Z if cw.
func square(z float64, cw bool) loftRing {
	p := [][]float64{{1, 1, z}, {-1, 1, z}, {-1, -1, z}, {1, -1, z}}
	if cw {
		p[1], p[3] = p[3], p[1]
	}
	return loftRing{Points: p}
}

// superellipseArea is the area inside |x|^n + |y|^n = 1.
func superellipseArea(n float64) float64 {
	g := math.Gamma(1 + 1/n)
	return 4 * g * g / math.Gamma(1+2/n)
}

func TestLoftMesh(t *testing.T) {
	cylinder := math.Pi * 1 * 1 * 2 // r=1, h=2
	for _, tc := range []struct {
		name          string
		in            loftIn
		verts, faces  int
		volume        float64 // 0: closed volume not checked
		tol           float64
		ext           [3][2]float64
		checkExtentOf []int
	}{
		{name: "capped cylinder, rings upwards", in: loftIn{Rings: []loftRing{ring(0, 2, 2), ring(1, 2, 2), ring(2, 2, 2)}, Segments: 256, CapStart: true, CapEnd: true},
			verts: 3*256 + 2, faces: 2*256 + 2*256, volume: cylinder, tol: 0.01,
			ext: [3][2]float64{{-1, 1}, {-1, 1}, {0, 2}}, checkExtentOf: []int{0, 1, 2}},
		{name: "rings listed downwards still face out", in: loftIn{Rings: []loftRing{ring(2, 2, 2), ring(0, 2, 2)}, Segments: 256, CapStart: true, CapEnd: true},
			verts: 2*256 + 2, faces: 256 + 2*256, volume: cylinder, tol: 0.01},
		{name: "clockwise point rings still face out", in: loftIn{Rings: []loftRing{square(0, true), square(3, true)}, CapStart: true, CapEnd: true},
			verts: 10, faces: 4 + 8, volume: 12, tol: 1e-9},
		{name: "mixed windings", in: loftIn{Rings: []loftRing{square(0, false), square(3, true)}, CapStart: true, CapEnd: true},
			verts: 10, faces: 12, volume: 12, tol: 1e-9},
		{name: "ellipse width and depth", in: loftIn{Rings: []loftRing{ring(0, 4, 2), ring(1, 4, 2)}, Segments: 64},
			verts: 128, faces: 64, ext: [3][2]float64{{-2, 2}, {-1, 1}, {0, 1}}, checkExtentOf: []int{0, 1, 2}},
		{name: "squareness 6 is boxy", in: loftIn{Rings: []loftRing{{Center: []float64{0, 0, 0}, Width: 2, Depth: 2, Squareness: 6}, {Center: []float64{0, 0, 1}, Width: 2, Depth: 2, Squareness: 6}}, Segments: 512, CapStart: true, CapEnd: true},
			verts: 1026, faces: 512 + 1024, volume: superellipseArea(6), tol: 0.01},
		{name: "axis X: width on Y, depth on Z", in: loftIn{Axis: "x", Rings: []loftRing{{Center: []float64{0, 0, 0}, Width: 2, Depth: 1}, {Center: []float64{5, 0, 0}, Width: 2, Depth: 1}}, Segments: 64},
			verts: 128, faces: 64, ext: [3][2]float64{{0, 5}, {-1, 1}, {-0.5, 0.5}}, checkExtentOf: []int{0, 1, 2}},
		{name: "axis Y: width on X, depth on Z", in: loftIn{Axis: "Y", Rings: []loftRing{{Center: []float64{0, 0, 0}, Width: 2, Depth: 1}, {Center: []float64{0, 3, 0}, Width: 2, Depth: 1}}, Segments: 64},
			verts: 128, faces: 64, ext: [3][2]float64{{-1, 1}, {0, 3}, {-0.5, 0.5}}, checkExtentOf: []int{0, 1, 2}},
		{name: "open sheet", in: loftIn{Open: true, Rings: []loftRing{
			{Points: [][]float64{{0, 0, 0}, {1, 0, 0}, {2, 0, 0}}}, {Points: [][]float64{{0, 0, 1}, {1, 0, 1}, {2, 0, 1}}}}},
			verts: 6, faces: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f, err := loftMesh(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if len(v) != tc.verts || len(f) != tc.faces {
				t.Errorf("got %d verts, %d faces; want %d, %d", len(v), len(f), tc.verts, tc.faces)
			}
			for _, face := range f {
				for _, i := range face {
					if i < 0 || i >= len(v) {
						t.Fatalf("face %v indexes past %d vertices", face, len(v))
					}
				}
			}
			if tc.volume != 0 {
				if got := signedVolume(v, f); math.Abs(got-tc.volume) > tc.tol*tc.volume {
					t.Errorf("signed volume %.4f, want %.4f (negative means faces point in)", got, tc.volume)
				}
			}
			for _, k := range tc.checkExtentOf {
				lo, hi := extent(v, k)
				if math.Abs(lo-tc.ext[k][0]) > 1e-9 || math.Abs(hi-tc.ext[k][1]) > 1e-9 {
					t.Errorf("axis %d spans [%g, %g], want %v", k, lo, hi, tc.ext[k])
				}
			}
		})
	}
}

func TestLoftMeshErrors(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		in         loftIn
	}{
		{"one ring", "at least 2 rings", loftIn{Rings: []loftRing{ring(0, 1, 1)}}},
		{"mismatched counts", "same count", loftIn{Rings: []loftRing{ring(0, 1, 1), square(1, false)}}},
		{"neither form", "give points, or center", loftIn{Rings: []loftRing{{}, ring(1, 1, 1)}}},
		{"both forms", "not both", loftIn{Rings: []loftRing{{Points: [][]float64{{0, 0, 0}}, Center: []float64{0, 0, 0}}, ring(1, 1, 1)}}},
		{"bad point", "want [x, y, z]", loftIn{Rings: []loftRing{{Points: [][]float64{{0, 0}}}, ring(1, 1, 1)}}},
		{"bad axis", "axis must be", loftIn{Axis: "W", Rings: []loftRing{ring(0, 1, 1), ring(1, 1, 1)}}},
		{"negative width", "not be negative", loftIn{Rings: []loftRing{ring(0, -1, 1), ring(1, 1, 1)}}},
		{"too few segments", "segments must be", loftIn{Segments: 2, Rings: []loftRing{ring(0, 1, 1), ring(1, 1, 1)}}},
		{"capped sheet", "no ends to cap", loftIn{Open: true, CapEnd: true, Rings: []loftRing{ring(0, 1, 1), ring(1, 1, 1)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := loftMesh(tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

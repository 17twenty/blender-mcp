package meshcheck

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

type realMesh struct {
	Co   []float32 `json:"co"`
	Tris []int32   `json:"tris"`
}

func bruteWinding(p [3]float64, pos [][3]float64, tris [][3]int32) float64 {
	var w float64
	for _, t := range tris {
		w += solidAngle(sub(pos[t[0]], p), sub(pos[t[1]], p), sub(pos[t[2]], p))
	}
	return w / (4 * math.Pi)
}

func solidAngle(a, b, c [3]float64) float64 {
	la, lb, lc := norm(a), norm(b), norm(c)
	num := dot(a, cross(b, c))
	den := la*lb*lc + dot(a, b)*lc + dot(b, c)*la + dot(c, a)*lb
	return 2 * math.Atan2(num, den)
}

func TestRealDump(t *testing.T) {
	path := os.Getenv("IXOPEN_DUMP")
	if path == "" {
		t.Skip("IXOPEN_DUMP")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]realMesh
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	h := m["Head"]
	top, s := solid(t, h.Co, h.Tris, ident)
	t.Logf("head: %d verts %d tris open %d nonmanif %d box %v", top.NVerts, top.Triangles(), top.Open, top.NonManif, s.Box)
	for _, o := range []string{"Hair Base", "Hair Top"} {
		pts := World(m[o].Co, ident, 20)
		out := make([]float64, len(pts))
		s.Depths(pts, out)
		var hist [4]int // >1 mm, >5 mm, >1 cm, >2 cm
		deep, di := 0.0, 0
		for i, d := range out {
			for k, lim := range []float64{0.001, 0.005, 0.01, 0.02} {
				if d > lim {
					hist[k]++
				}
			}
			if d > deep {
				deep, di = d, i
			}
		}
		t.Logf("%s: depth >1mm,>5mm,>1cm,>2cm: %v; deepest v%d at %.4f depth %.4f", o, hist, di*20, pts[di], deep)
		n, shown := 0, 0
		var wsum [5]int
		for i, d := range out {
			if d <= 0.001 {
				continue
			}
			n++
			w := bruteWinding(pts[i], s.p, top.tris)
			k := min(4, max(0, int(math.Floor(w*4+0.5))))
			wsum[k]++
			if shown < 8 {
				shown++
				t.Logf("  %s v%d at %.4f depth %.4f winding %.3f", o, i*20, pts[i], d, w)
			}
		}
		t.Logf("%s: %d reported; winding buckets (0,.25,.5,.75,1): %v", o, n, wsum)
	}
}

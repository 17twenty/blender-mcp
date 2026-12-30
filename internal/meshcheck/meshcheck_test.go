package meshcheck

import "testing"

// build makes a Mesh from vertices and faces; edges are derived from the
// faces, plus any extra (loose) edges.
func build(verts [][3]float32, faces [][]int32, extraEdges ...[2]int32) Mesh {
	var m Mesh
	for _, v := range verts {
		m.Co = append(m.Co, v[0], v[1], v[2])
	}
	seen := map[edgeKey]bool{}
	for _, f := range faces {
		m.PolyStart = append(m.PolyStart, int32(len(m.LoopVert)))
		m.PolyTotal = append(m.PolyTotal, int32(len(f)))
		m.LoopVert = append(m.LoopVert, f...)
		for i := range f {
			k := key(f[i], f[(i+1)%len(f)])
			if !seen[k] {
				seen[k] = true
				m.EdgeVerts = append(m.EdgeVerts, k.a, k.b)
			}
		}
	}
	for _, e := range extraEdges {
		m.EdgeVerts = append(m.EdgeVerts, e[0], e[1])
	}
	return m
}

var cubeVerts = [][3]float32{{0, 0, 0}, {1, 0, 0}, {1, 1, 0}, {0, 1, 0}, {0, 0, 1}, {1, 0, 1}, {1, 1, 1}, {0, 1, 1}}

// Counter-clockwise from outside: normals point out.
var cubeFaces = [][]int32{{0, 3, 2, 1}, {4, 5, 6, 7}, {0, 1, 5, 4}, {1, 2, 6, 5}, {2, 3, 7, 6}, {3, 0, 4, 7}}

func flip(faces [][]int32) [][]int32 {
	out := make([][]int32, len(faces))
	for i, f := range faces {
		g := make([]int32, len(f))
		for j := range f {
			g[j] = f[len(f)-1-j]
		}
		out[i] = g
	}
	return out
}

func TestCheck(t *testing.T) {
	// The interior-face case: a cube split by an internal wall (x = 0.5),
	// whose edges are then shared by three faces each.
	split := [][3]float32{
		{0, 0, 0}, {0.5, 0, 0}, {1, 0, 0}, {0, 1, 0}, {0.5, 1, 0}, {1, 1, 0},
		{0, 0, 1}, {0.5, 0, 1}, {1, 0, 1}, {0, 1, 1}, {0.5, 1, 1}, {1, 1, 1},
	}
	splitFaces := [][]int32{
		{0, 3, 4, 1}, {1, 4, 5, 2}, {6, 7, 10, 9}, {7, 8, 11, 10}, // bottom, top
		{0, 1, 7, 6}, {1, 2, 8, 7}, {3, 9, 10, 4}, {4, 10, 11, 5}, // front, back
		{0, 6, 9, 3}, {2, 5, 11, 8}, // left, right
		{1, 4, 10, 7}, // the wall
	}
	for _, tc := range []struct {
		name  string
		mesh  Mesh
		check func(Report) bool
	}{
		{"a closed cube is clean", build(cubeVerts, cubeFaces), func(r Report) bool {
			return r == Report{Vertices: 8, Faces: 6, Triangles: 12}
		}},
		{"an open box has boundary vertices", build(cubeVerts, cubeFaces[1:]), func(r Report) bool {
			return r.NonManifold == 4 && r.BoundaryEdges == 4 && r.Loose == 0
		}},
		{"a duplicated corner is a seam", build(append(append([][3]float32{}, cubeVerts...), cubeVerts[0]), [][]int32{{8, 3, 2, 1}, {4, 5, 6, 7}, {0, 1, 5, 4}, {1, 2, 6, 5}, {2, 3, 7, 6}, {3, 0, 4, 7}}), func(r Report) bool {
			return r.Duplicates == 1 && r.NonManifold > 0
		}},
		{"a stray vertex and a loose edge", build(append(append([][3]float32{}, cubeVerts...), [3]float32{5, 5, 5}, [3]float32{6, 6, 6}), cubeFaces, [2]int32{8, 9}), func(r Report) bool {
			return r.Loose == 2 && r.WireEdges == 1 && r.NonManifold == 2
		}},
		{"an inside-out cube", build(cubeVerts, flip(cubeFaces)), func(r Report) bool {
			return r.InwardFaces == 6 && r.NonManifold == 0
		}},
		{"an internal wall", build(split, splitFaces), func(r Report) bool {
			return r.InteriorVerts == 4 && r.MultiFaceEdges == 4 && r.NonManifold == 4
		}},
		{"a zero-area face and an n-gon", build([][3]float32{{0, 0, 0}, {1, 0, 0}, {2, 0, 0}, {0, 1, 0}, {1, 1, 0}, {2, 1, 0}, {3, 1, 0}}, [][]int32{{0, 1, 2}, {3, 4, 5, 6, 2}}), func(r Report) bool {
			return r.DegenerateFaces == 1 && r.NGons == 1
		}},
		{"an empty mesh", Mesh{}, func(r Report) bool { return r == Report{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if r := Check(tc.mesh); !tc.check(r) {
				t.Errorf("got %+v", r)
			}
		})
	}
}

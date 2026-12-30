// Package meshcheck finds defects in a polygon mesh. It works on the raw
// arrays Blender's foreach_get gives (vertex positions, loop vertex
// indices, polygon loop ranges, edges), so it needs neither edit mode nor
// the mesh's selection: a hidden object checks the same as a visible one.
// The definitions follow Blender's own select operators (Select All by
// Trait), which the 3D-Print Toolbox also uses.
package meshcheck

import (
	"math"
)

// Mesh is a mesh as flat arrays.
type Mesh struct {
	Co        []float32 // 3 per vertex
	LoopVert  []int32   // vertex index per loop
	PolyStart []int32   // first loop of each polygon
	PolyTotal []int32   // loop count of each polygon
	EdgeVerts []int32   // 2 per edge
}

// Report is what Check found. Counts are of vertices unless named otherwise.
type Report struct {
	Vertices        int `json:"vertices"`
	Faces           int `json:"faces"`
	Triangles       int `json:"triangles"`
	NGons           int `json:"ngons"`
	DegenerateFaces int `json:"degenerate_faces"`
	Duplicates      int `json:"duplicate_vertices"`
	NonManifold     int `json:"non_manifold_vertices"`
	Loose           int `json:"loose_vertices"`
	InteriorVerts   int `json:"interior_face_vertices"`
	InwardFaces     int `json:"inward_faces"`
	BoundaryEdges   int `json:"boundary_edges"`
	MultiFaceEdges  int `json:"multi_face_edges"`
	WireEdges       int `json:"wire_edges"`
}

type edgeKey struct{ a, b int32 }

func key(a, b int32) edgeKey {
	if a > b {
		a, b = b, a
	}
	return edgeKey{a, b}
}

type vec [3]float64

func (m Mesh) co(i int32) vec {
	return vec{float64(m.Co[3*i]), float64(m.Co[3*i+1]), float64(m.Co[3*i+2])}
}

func sub(a, b vec) vec     { return vec{a[0] - b[0], a[1] - b[1], a[2] - b[2]} }
func add(a, b vec) vec     { return vec{a[0] + b[0], a[1] + b[1], a[2] + b[2]} }
func dot(a, b vec) float64 { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
func cross(a, b vec) vec {
	return vec{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}

// Check finds the defects in m.
func Check(m Mesh) Report {
	nv := len(m.Co) / 3
	r := Report{Vertices: nv, Faces: len(m.PolyStart)}

	faceCount := map[edgeKey]int{}
	inFace := make([]bool, nv)
	var centroid vec
	for i := 0; i < nv; i++ {
		centroid = add(centroid, m.co(int32(i)))
	}
	if nv > 0 {
		centroid = vec{centroid[0] / float64(nv), centroid[1] / float64(nv), centroid[2] / float64(nv)}
	}

	for f := range m.PolyStart {
		start, n := int(m.PolyStart[f]), int(m.PolyTotal[f])
		r.Triangles += max(n-2, 0)
		if n > 4 {
			r.NGons++
		}
		// Newell's method: robust for non-planar and concave polygons.
		var normal, center vec
		for k := 0; k < n; k++ {
			a := m.LoopVert[start+k]
			b := m.LoopVert[start+(k+1)%n]
			inFace[a] = true
			faceCount[key(a, b)]++
			pa, pb := m.co(a), m.co(b)
			normal = add(normal, vec{(pa[1] - pb[1]) * (pa[2] + pb[2]), (pa[2] - pb[2]) * (pa[0] + pb[0]), (pa[0] - pb[0]) * (pa[1] + pb[1])})
			center = add(center, pa)
		}
		area := math.Sqrt(dot(normal, normal)) / 2
		if area < 1e-10 {
			r.DegenerateFaces++
		}
		center = vec{center[0] / float64(n), center[1] / float64(n), center[2] / float64(n)}
		if dot(sub(center, centroid), normal) < 0 {
			r.InwardFaces++
		}
	}

	// Edges with no face at all ("wire") come only from the edge list.
	bad := make([]bool, nv)
	for e := 0; e+1 < len(m.EdgeVerts); e += 2 {
		a, b := m.EdgeVerts[e], m.EdgeVerts[e+1]
		if faceCount[key(a, b)] == 0 {
			r.WireEdges++
			bad[a], bad[b] = true, true
		}
	}
	for k, c := range faceCount {
		switch {
		case c == 1:
			r.BoundaryEdges++
			bad[k.a], bad[k.b] = true, true
		case c > 2:
			r.MultiFaceEdges++
			bad[k.a], bad[k.b] = true, true
		}
	}

	// Interior faces: every edge shared by more than two faces, as
	// Blender's select_interior_faces defines them.
	interior := make([]bool, nv)
	for f := range m.PolyStart {
		start, n := int(m.PolyStart[f]), int(m.PolyTotal[f])
		all := n > 0
		for k := 0; k < n && all; k++ {
			if faceCount[key(m.LoopVert[start+k], m.LoopVert[start+(k+1)%n])] <= 2 {
				all = false
			}
		}
		if all {
			for k := 0; k < n; k++ {
				interior[m.LoopVert[start+k]] = true
			}
		}
	}

	for i := 0; i < nv; i++ {
		if bad[i] {
			r.NonManifold++
		}
		if !inFace[i] {
			r.Loose++ // no face: on loose edges only, or on nothing at all
		}
		if interior[i] {
			r.InteriorVerts++
		}
	}

	// Duplicates: vertices at the same position to 1e-5, the usual sign of
	// a mesh split along its UV or material seams.
	seen := make(map[[3]int64]bool, nv)
	for i := 0; i < nv; i++ {
		p := m.co(int32(i))
		k := [3]int64{int64(math.Round(p[0] * 1e5)), int64(math.Round(p[1] * 1e5)), int64(math.Round(p[2] * 1e5))}
		if seen[k] {
			r.Duplicates++
		}
		seen[k] = true
	}
	return r
}

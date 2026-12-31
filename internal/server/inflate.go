package server

import (
	"context"
	"fmt"
	"image"
	"math"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/imagecmp"
)

// inflate_silhouette is the T-pose build's hand maker (geo.py "inflate the
// silhouette"): an outline becomes a rounded solid whose thickness follows
// how far each point is from the edge, so a disc becomes a ball and a
// finger a tube.

type inflateIn struct {
	Name      string      `json:"name"`
	View      string      `json:"view,omitempty" jsonschema:"plane the outline is drawn in: FRONT (default), BACK, LEFT or RIGHT"`
	Outline   [][]float64 `json:"outline,omitempty" jsonschema:"polygon [[h, z], ...] in metres: h along the view's horizontal world axis, z up"`
	Image     string      `json:"image,omitempty" jsonschema:"or: take the outline from this image's subject inside region"`
	Region    []int       `json:"region,omitempty" jsonschema:"[x, y, w, h] pixels of image holding the outline"`
	Scale     float64     `json:"scale,omitempty" jsonschema:"metres per pixel, as blender_reference_image returns"`
	Origin    []float64   `json:"origin,omitempty" jsonschema:"[px, py]: the image pixel of the world origin, as blender_reference_image returns"`
	Depth     float64     `json:"depth,omitempty" jsonschema:"world position of the solid's middle plane along the view axis"`
	MaxRadius float64     `json:"max_radius,omitempty" jsonschema:"cap on the half-thickness in metres, e.g. to keep a hand flat"`
	Cell      float64     `json:"cell,omitempty" jsonschema:"grid size in metres (default: a third of a pixel, or the outline's size / 96)"`
}

const maxInflateCells = 400_000

// inflateGrid is the outline rasterised in the view plane: cell (i, j) has
// its centre at h0 + (j+0.5)*cell, z0 + (i+0.5)*cell.
type inflateGrid struct {
	nx, ny int
	h0, z0 float64
	cell   float64
	inside []bool
}

func (g *inflateGrid) at(i, j int) bool {
	return i >= 0 && j >= 0 && i < g.ny && j < g.nx && g.inside[i*g.nx+j]
}

// newGrid rasterises inside(h, z) over [h0, h1] x [z0, z1], with an empty
// border so every outline is closed.
func newGrid(h0, h1, z0, z1, cell float64, inside func(h, z float64) bool) (*inflateGrid, error) {
	nx := int(math.Ceil((h1-h0)/cell)) + 2
	ny := int(math.Ceil((z1-z0)/cell)) + 2
	if nx*ny > maxInflateCells {
		return nil, fmt.Errorf("the outline is %dx%d cells at cell %g m; at most %d: use a larger cell", nx, ny, cell, maxInflateCells)
	}
	g := &inflateGrid{nx: nx, ny: ny, h0: h0 - cell, z0: z0 - cell, cell: cell, inside: make([]bool, nx*ny)}
	n := 0
	for i := 1; i < ny-1; i++ {
		for j := 1; j < nx-1; j++ {
			if inside(g.h0+(float64(j)+0.5)*cell, g.z0+(float64(i)+0.5)*cell) {
				g.inside[i*nx+j] = true
				n++
			}
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("the outline covers no cells at cell %g m", cell)
	}
	return g, nil
}

// distance is each cell's Euclidean distance in metres to the nearest
// outside cell (Felzenszwalb and Huttenlocher's exact transform).
func (g *inflateGrid) distance() []float64 {
	inf := float64(g.nx*g.nx + g.ny*g.ny)
	f := make([]float64, g.nx*g.ny)
	for k, in := range g.inside {
		if in {
			f[k] = inf
		}
	}
	col := make([]float64, max(g.nx, g.ny))
	for j := 0; j < g.nx; j++ {
		for i := 0; i < g.ny; i++ {
			col[i] = f[i*g.nx+j]
		}
		d := edt1(col[:g.ny])
		for i := 0; i < g.ny; i++ {
			f[i*g.nx+j] = d[i]
		}
	}
	for i := 0; i < g.ny; i++ {
		copy(f[i*g.nx:(i+1)*g.nx], edt1(f[i*g.nx:(i+1)*g.nx]))
	}
	for k := range f {
		f[k] = math.Sqrt(f[k]) * g.cell
	}
	return f
}

// edt1 is the 1D squared distance transform of f.
func edt1(f []float64) []float64 {
	n := len(f)
	d := make([]float64, n)
	v := make([]int, n)
	z := make([]float64, n+1)
	k := 0
	z[0], z[1] = math.Inf(-1), math.Inf(1)
	for q := 1; q < n; q++ {
		s := ((f[q] + float64(q*q)) - (f[v[k]] + float64(v[k]*v[k]))) / float64(2*q-2*v[k])
		for s <= z[k] {
			k--
			s = ((f[q] + float64(q*q)) - (f[v[k]] + float64(v[k]*v[k]))) / float64(2*q-2*v[k])
		}
		k++
		v[k], z[k], z[k+1] = q, s, math.Inf(1)
	}
	k = 0
	for q := 0; q < n; q++ {
		for z[k+1] < float64(q) {
			k++
		}
		d[q] = float64((q-v[k])*(q-v[k])) + f[v[k]]
	}
	return d
}

// heights is the half-thickness per cell. A cell's radius Rm is the
// largest distance nearby (the "bone" it belongs to), smoothed and capped,
// and its height the circle h = sqrt(Rm^2 - (Rm-d)^2): round cross-sections
// whatever the width, as geo.py did with maximum_filter and gaussian_filter.
func (g *inflateGrid) heights(maxR float64) []float64 {
	d := g.distance()
	peak := 0.0
	for _, x := range d {
		peak = math.Max(peak, x)
	}
	if maxR <= 0 || maxR > peak {
		maxR = peak
	}
	w := max(1, int(math.Round(maxR/g.cell)))
	rm := boxMax(d, g.nx, g.ny, w)
	rm = boxBlur(rm, g.nx, g.ny, max(1, w/2))
	h := make([]float64, len(d))
	for k, x := range d {
		if !g.inside[k] {
			continue
		}
		r := math.Max(math.Min(rm[k], maxR), g.cell)
		x = math.Min(x, r)
		h[k] = math.Sqrt(math.Max(r*r-(r-x)*(r-x), 0))
	}
	return h
}

func boxMax(f []float64, nx, ny, r int) []float64 {
	tmp, out := make([]float64, len(f)), make([]float64, len(f))
	for i := 0; i < ny; i++ {
		for j := 0; j < nx; j++ {
			m := 0.0
			for k := max(0, j-r); k <= min(nx-1, j+r); k++ {
				m = math.Max(m, f[i*nx+k])
			}
			tmp[i*nx+j] = m
		}
	}
	for j := 0; j < nx; j++ {
		for i := 0; i < ny; i++ {
			m := 0.0
			for k := max(0, i-r); k <= min(ny-1, i+r); k++ {
				m = math.Max(m, tmp[k*nx+j])
			}
			out[i*nx+j] = m
		}
	}
	return out
}

func boxBlur(f []float64, nx, ny, r int) []float64 {
	tmp, out := make([]float64, len(f)), make([]float64, len(f))
	for i := 0; i < ny; i++ {
		for j := 0; j < nx; j++ {
			s, n := 0.0, 0
			for k := max(0, j-r); k <= min(nx-1, j+r); k++ {
				s, n = s+f[i*nx+k], n+1
			}
			tmp[i*nx+j] = s / float64(n)
		}
	}
	for j := 0; j < nx; j++ {
		for i := 0; i < ny; i++ {
			s, n := 0.0, 0
			for k := max(0, i-r); k <= min(ny-1, i+r); k++ {
				s, n = s+tmp[k*nx+j], n+1
			}
			out[i*nx+j] = s / float64(n)
		}
	}
	return out
}

// inflateMesh builds the solid: a vertex per cell centre, a quad per 2x2
// block of inside cells, front and back sheets sharing the rim (cells on
// fewer than four quads), so the result is closed.
func inflateMesh(g *inflateGrid, maxR float64, view string, depth float64) (verts [][]float64, faces [][]int, err error) {
	ax, ok := viewAxes[view]
	if !ok {
		return nil, nil, fmt.Errorf("view %q is not FRONT, BACK, LEFT or RIGHT", view)
	}
	h := g.heights(maxR)
	nx, ny := g.nx, g.ny
	var quads [][4]int
	for i := 0; i+1 < ny; i++ {
		for j := 0; j+1 < nx; j++ {
			if g.at(i, j) && g.at(i+1, j) && g.at(i, j+1) && g.at(i+1, j+1) {
				quads = append(quads, [4]int{i*nx + j, i*nx + j + 1, (i+1)*nx + j + 1, (i+1)*nx + j})
			}
		}
	}
	quads, rim := manifoldQuads(quads)
	if len(quads) == 0 {
		return nil, nil, fmt.Errorf("the outline is too thin for cell %g m: use a smaller cell", g.cell)
	}
	used := make([]int, nx*ny)
	for _, q := range quads {
		for _, c := range q {
			used[c]++
		}
	}
	// The world point for a cell at depth offset t towards the camera.
	toward := -1.0 // FRONT camera at -Y, LEFT at -X
	if view == "BACK" || view == "RIGHT" {
		toward = 1
	}
	point := func(c int, t float64) []float64 {
		hh := g.h0 + (float64(c%nx)+0.5)*g.cell
		z := g.z0 + (float64(c/nx)+0.5)*g.cell
		d := depth + toward*t
		if ax.axis == "X" {
			return []float64{hh, d, z}
		}
		return []float64{d, hh, z}
	}
	front := make([]int, nx*ny)
	back := make([]int, nx*ny)
	for c := range used {
		front[c], back[c] = -1, -1
		if used[c] == 0 {
			continue
		}
		isRim := rim[c]
		t := h[c]
		if isRim {
			t = 0
		}
		front[c] = len(verts)
		verts = append(verts, point(c, t))
		if isRim {
			back[c] = front[c]
		} else {
			back[c] = len(verts)
			verts = append(verts, point(c, -t))
		}
	}
	for _, q := range quads {
		faces = append(faces,
			[]int{front[q[0]], front[q[1]], front[q[2]], front[q[3]]},
			[]int{back[q[3]], back[q[2]], back[q[1]], back[q[0]]})
	}
	// Which winding faces out depends on the view's handedness; settle it
	// by the volume's sign rather than by a table that could be wrong.
	if meshVolume(verts, faces) < 0 {
		for _, f := range faces {
			for a, b := 0, len(f)-1; a < b; a, b = a+1, b-1 {
				f[a], f[b] = f[b], f[a]
			}
		}
	}
	return verts, faces, nil
}

// manifoldQuads drops quads until front and back sheets sharing a rim make
// a manifold solid, and returns the rim. The rim is every vertex on an
// edge only one quad uses; it gets zero thickness so the sheets meet.
// Two shapes break that, and both turned up on the T-pose hands:
//   - a strip one quad wide: its inner edges join two rim vertices, so
//     front and back coincide there and each edge is used four times;
//   - a pinch, where quads meet only at a corner: a rim vertex on more
//     than two boundary edges.
//
// Their quads go, and the check repeats, since removal makes new rims.
// Only features thinner than about a cell are lost.
func manifoldQuads(quads [][4]int) ([][4]int, map[int]bool) {
	type edge struct{ a, b int }
	key := func(a, b int) edge {
		if a > b {
			a, b = b, a
		}
		return edge{a, b}
	}
	for {
		uses := map[edge]int{}
		for _, q := range quads {
			for i := range q {
				uses[key(q[i], q[(i+1)%4])]++
			}
		}
		rim := map[int]bool{}
		boundary := map[int]int{}
		for e, n := range uses {
			if n == 1 {
				rim[e.a], rim[e.b] = true, true
				boundary[e.a]++
				boundary[e.b]++
			}
		}
		keep := quads[:0:0]
		for _, q := range quads {
			bad := false
			for i := range q {
				a, b := q[i], q[(i+1)%4]
				if (uses[key(a, b)] == 2 && rim[a] && rim[b]) || boundary[a] > 2 {
					bad = true
					break
				}
			}
			if !bad {
				keep = append(keep, q)
			}
		}
		if len(keep) == len(quads) {
			return quads, rim
		}
		quads = keep
	}
}

func meshVolume(v [][]float64, faces [][]int) float64 {
	var vol float64
	for _, f := range faces {
		for i := 1; i+1 < len(f); i++ {
			a, b, c := v[f[0]], v[f[i]], v[f[i+1]]
			vol += a[0]*(b[1]*c[2]-b[2]*c[1]) - a[1]*(b[0]*c[2]-b[2]*c[0]) + a[2]*(b[0]*c[1]-b[1]*c[0])
		}
	}
	return vol / 6
}

func pointInPolygon(poly [][]float64, h, z float64) bool {
	in := false
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		a, b := poly[i], poly[j]
		if (a[1] > z) != (b[1] > z) && h < (b[0]-a[0])*(z-a[1])/(b[1]-a[1])+a[0] {
			in = !in
		}
	}
	return in
}

// inflateGridFor rasterises either outline form.
func inflateGridFor(in inflateIn, view string, mask func() (*imagecmp.Mask, error)) (*inflateGrid, error) {
	if (in.Outline == nil) == (in.Image == "") {
		return nil, fmt.Errorf("give outline (a polygon in metres) or image with region, scale and origin")
	}
	if in.Outline != nil {
		if len(in.Outline) < 3 {
			return nil, fmt.Errorf("outline needs at least 3 points")
		}
		h0, h1, z0, z1 := math.Inf(1), math.Inf(-1), math.Inf(1), math.Inf(-1)
		for i, p := range in.Outline {
			if len(p) != 2 {
				return nil, fmt.Errorf("outline point %d: want [h, z], got %v", i, p)
			}
			h0, h1, z0, z1 = math.Min(h0, p[0]), math.Max(h1, p[0]), math.Min(z0, p[1]), math.Max(z1, p[1])
		}
		cell := in.Cell
		if cell <= 0 {
			cell = math.Max(h1-h0, z1-z0) / 96
		}
		return newGrid(h0, h1, z0, z1, cell, func(h, z float64) bool { return pointInPolygon(in.Outline, h, z) })
	}
	if in.Scale <= 0 || len(in.Origin) != 2 || len(in.Region) != 4 {
		return nil, fmt.Errorf("image needs region [x, y, w, h], scale (m/px) and origin [px, py], as reference_image returns")
	}
	m, err := mask()
	if err != nil {
		return nil, err
	}
	sub := m.Bounds(image.Rect(in.Region[0], in.Region[1], in.Region[0]+in.Region[2], in.Region[1]+in.Region[3]))
	if sub.Empty() {
		return nil, fmt.Errorf("no subject in region %v", in.Region)
	}
	s, sign := in.Scale, viewAxes[view].sign
	ox, oy := in.Origin[0], in.Origin[1]
	toH := func(px float64) float64 { return sign * (px - ox) * s }
	ha, hb := toH(float64(sub.Min.X)), toH(float64(sub.Max.X))
	cell := in.Cell
	if cell <= 0 {
		cell = s / 3
	}
	// Bilinear coverage, thresholded at half: upsampling a binary mask by
	// nearest pixel would keep its staircase in the solid's rim.
	cover := func(px, py float64) float64 {
		x0, y0 := math.Floor(px-0.5), math.Floor(py-0.5)
		fx, fy := px-0.5-x0, py-0.5-y0
		v := func(x, y float64) float64 {
			if sub.Inset(-1).Intersect(image.Rect(int(x), int(y), int(x)+1, int(y)+1)).Empty() || !m.At(int(x), int(y)) {
				return 0
			}
			return 1
		}
		return (1-fy)*((1-fx)*v(x0, y0)+fx*v(x0+1, y0)) + fy*((1-fx)*v(x0, y0+1)+fx*v(x0+1, y0+1))
	}
	return newGrid(math.Min(ha, hb), math.Max(ha, hb), (oy-float64(sub.Max.Y))*s, (oy-float64(sub.Min.Y))*s, cell, func(h, z float64) bool {
		px := ox + sign*h/s
		py := oy - z/s
		return image.Pt(int(math.Floor(px)), int(math.Floor(py))).In(sub.Inset(-1)) && cover(px, py) >= 0.5
	})
}

func (s *Server) registerInflate() {
	add(s, &mcp.Tool{
		Name: "blender_inflate_silhouette",
		Description: "Make a rounded, closed solid from an outline (hands, ears, leaves, flat props): thick where the outline is wide, round in section. " +
			"Give a polygon, or an image region with the scale and origin from blender_reference_image. Shaded smooth.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in inflateIn) (any, error) {
		if in.Name == "" {
			return nil, fmt.Errorf("name is required")
		}
		view := strings.ToUpper(or(in.View, "FRONT"))
		if _, ok := viewAxes[view]; !ok {
			return nil, fmt.Errorf("view %q is not FRONT, BACK, LEFT or RIGHT", in.View)
		}
		g, err := inflateGridFor(in, view, func() (*imagecmp.Mask, error) {
			img, err := loadImage(in.Image)
			if err != nil {
				return nil, err
			}
			r := image.Rect(in.Region[0], in.Region[1], in.Region[0]+in.Region[2], in.Region[1]+in.Region[3])
			crop, err := imagecmp.Crop(img, r)
			if err != nil {
				return nil, err
			}
			return imagecmp.Foreground(img, imagecmp.BorderColour(crop), 30), nil
		})
		if err != nil {
			return nil, err
		}
		verts, faces, err := inflateMesh(g, in.MaxRadius, view, in.Depth)
		if err != nil {
			return nil, err
		}
		// Always smooth: a rounded solid is never meant to be faceted.
		return s.buildMesh(ctx, req, "inflate silhouette", createMeshIn{Name: in.Name, Vertices: verts, Faces: faces, Smooth: true})
	})
}

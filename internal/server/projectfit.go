package server

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/imagecmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// blender_projection_fit measures how well one reference view lines up with
// the mesh, in the same frame blender_project_texture uses: a world point
// (h, z) lands on pixel (origin.x + sign*h/scale, origin.y - z/scale).
//
// The silhouette is not rendered. The evaluated mesh's triangles come back
// through the bridge and are rasterised here, in the image's own pixel
// grid, with the exact mapping project_texture applies: no camera, ortho
// scale or resolution to set up (and put back), no other objects to hide,
// nothing in the scene touched, any image size, and the same code can
// re-rasterise the mesh cheaply for each candidate frame while fitting.
// Projecting bare vertices would give points, not a filled outline.

type projectionFitIn struct {
	Image      string    `json:"image" jsonschema:"the reference image, e.g. a turnaround sheet"`
	View       string    `json:"view" jsonschema:"FRONT (camera at -Y), BACK (+Y), LEFT (-X) or RIGHT (+X), as in blender_project_texture"`
	Origin     []float64 `json:"origin" jsonschema:"[px, py]: pixel (y down) of the world origin in this view, as given to blender_project_texture"`
	Scale      float64   `json:"scale" jsonschema:"metres per pixel for this view"`
	Region     []int     `json:"region,omitempty" jsonschema:"[x, y, w, h] pixels: the part of the image holding this view's figure (default: the whole image). The fit and the region_* numbers use only this part"`
	Objects    []string  `json:"objects,omitempty" jsonschema:"meshes whose silhouette to compare (default: every mesh that renders)"`
	Background []int     `json:"background,omitempty" jsonschema:"[r, g, b] 0-255: the photo's backdrop (default: the region's border colour)"`
	Tolerance  float64   `json:"tolerance,omitempty" jsonschema:"how far (RGB distance, 0-441) a pixel must be from background to count as figure (default 30, as blender_project_texture)"`
	Diff       string    `json:"diff,omitempty" jsonschema:"write a PNG of the region here: mesh-only pixels red, image-only blue, both light grey, neither the photo dimmed"`
}

type fitFrame struct {
	Origin [2]float64
	Scale  float64
}

// pixMask is a silhouette over rectangle r of the image's pixel grid.
type pixMask struct {
	r  image.Rectangle
	on []bool
}

func (m *pixMask) at(x, y int) bool {
	return image.Pt(x, y).In(m.r) && m.on[(y-m.r.Min.Y)*m.r.Dx()+x-m.r.Min.X]
}

func (m *pixMask) count() int {
	n := 0
	for _, v := range m.on {
		if v {
			n++
		}
	}
	return n
}

func (m *pixMask) bounds() image.Rectangle {
	out, first := image.Rectangle{}, true
	for y := m.r.Min.Y; y < m.r.Max.Y; y++ {
		for x := m.r.Min.X; x < m.r.Max.X; x++ {
			if m.at(x, y) {
				p := image.Rect(x, y, x+1, y+1)
				if first {
					out, first = p, false
				} else {
					out = out.Union(p)
				}
			}
		}
	}
	return out
}

// viewPlane maps each triangle's corners (local co, xyz per vertex) to the
// view's plane: a across the image (sign included), z up. Six floats per
// triangle.
func viewPlane(co []float32, tris []int32, mw [4][4]float64, view string) []float64 {
	ax := viewAxes[view]
	col := 0
	if ax.axis == "Y" {
		col = 1
	}
	out := make([]float64, 0, len(tris)*2)
	for _, i := range tris {
		if int(i)*3+2 >= len(co) || i < 0 {
			continue
		}
		v := [3]float64{float64(co[i*3]), float64(co[i*3+1]), float64(co[i*3+2])}
		var w [3]float64
		for r := 0; r < 3; r++ {
			w[r] = mw[r][0]*v[0] + mw[r][1]*v[1] + mw[r][2]*v[2] + mw[r][3]
		}
		out = append(out, ax.sign*w[col], w[2])
	}
	return out[:len(out)/6*6]
}

// planeBounds is the pixel box the plane's triangles cover under f.
func planeBounds(plane []float64, f fitFrame) image.Rectangle {
	x0, y0, x1, y1 := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for k := 0; k+1 < len(plane); k += 2 {
		px, py := f.Origin[0]+plane[k]/f.Scale, f.Origin[1]-plane[k+1]/f.Scale
		x0, y0, x1, y1 = math.Min(x0, px), math.Min(y0, py), math.Max(x1, px), math.Max(y1, py)
	}
	if x0 > x1 {
		return image.Rectangle{}
	}
	return image.Rect(int(math.Floor(x0)), int(math.Floor(y0)), int(math.Ceil(x1))+1, int(math.Ceil(y1))+1)
}

// rasterPlane fills the pixels of r whose centres fall inside any triangle.
func rasterPlane(plane []float64, f fitFrame, r image.Rectangle) *pixMask {
	m := &pixMask{r: r, on: make([]bool, r.Dx()*r.Dy())}
	for t := 0; t+5 < len(plane); t += 6 {
		var p [3][2]float64
		for c := 0; c < 3; c++ {
			p[c] = [2]float64{f.Origin[0] + plane[t+2*c]/f.Scale, f.Origin[1] - plane[t+2*c+1]/f.Scale}
		}
		area := (p[1][0]-p[0][0])*(p[2][1]-p[0][1]) - (p[1][1]-p[0][1])*(p[2][0]-p[0][0])
		if math.Abs(area) < 1e-12 {
			continue // edge-on: no pixels
		}
		bx0 := max(r.Min.X, int(math.Floor(min(p[0][0], p[1][0], p[2][0]))))
		bx1 := min(r.Max.X, int(math.Ceil(max(p[0][0], p[1][0], p[2][0])))+1)
		by0 := max(r.Min.Y, int(math.Floor(min(p[0][1], p[1][1], p[2][1]))))
		by1 := min(r.Max.Y, int(math.Ceil(max(p[0][1], p[1][1], p[2][1])))+1)
		for y := by0; y < by1; y++ {
			cy := float64(y) + 0.5
			for x := bx0; x < bx1; x++ {
				cx := float64(x) + 0.5
				in := true
				for e := 0; e < 3 && in; e++ {
					a, b := p[e], p[(e+1)%3]
					if ((b[0]-a[0])*(cy-a[1])-(b[1]-a[1])*(cx-a[0]))*area < 0 {
						in = false
					}
				}
				if in {
					m.on[(y-r.Min.Y)*r.Dx()+x-r.Min.X] = true
				}
			}
		}
	}
	return m
}

// overlap counts mesh, image, both and either over r.
func overlap(mesh *pixMask, img *imagecmp.Mask, r image.Rectangle) (nm, ni, both, either int) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			a, b := mesh.at(x, y), img.At(x, y)
			if a {
				nm++
			}
			if b {
				ni++
			}
			if a && b {
				both++
			}
			if a || b {
				either++
			}
		}
	}
	return
}

func regionIoU(mesh *pixMask, img *imagecmp.Mask, r image.Rectangle) float64 {
	_, _, both, either := overlap(mesh, img, r)
	if either == 0 {
		return 0
	}
	return float64(both) / float64(either)
}

// pixCentroid is the centroid of the on pixels (their centres) in r, and how many.
func pixCentroid(at func(x, y int) bool, r image.Rectangle) (c [2]float64, n int) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if at(x, y) {
				c[0] += float64(x) + 0.5
				c[1] += float64(y) + 0.5
				n++
			}
		}
	}
	if n > 0 {
		c[0] /= float64(n)
		c[1] /= float64(n)
	}
	return
}

// fitFrameTo finds the origin and scale that best line the mesh up with
// the image's figure inside region: first from area and centroid (the
// mesh's whole silhouette against the region's figure), then by local
// search on IoU, so a figure that differs in places (arms, a prop) is
// matched where it agrees.
func fitFrameTo(plane []float64, img *imagecmp.Mask, region image.Rectangle, start fitFrame) (fitFrame, float64) {
	f := start
	whole := rasterPlane(plane, start, planeBounds(plane, start))
	cm, am := pixCentroid(whole.at, whole.r)
	ci, ai := pixCentroid(img.At, region)
	if am > 0 && ai > 0 {
		// The figure is k times the mesh's size: scale/k metres per pixel,
		// and the origin moves so the mesh's centroid lands on the figure's.
		k := math.Sqrt(float64(ai) / float64(am))
		f.Scale = start.Scale / k
		for i := 0; i < 2; i++ {
			f.Origin[i] = ci[i] - k*(cm[i]-start.Origin[i])
		}
	}
	best := regionIoU(rasterPlane(plane, f, region), img, region)
	if s := regionIoU(rasterPlane(plane, start, region), img, region); s > best {
		f, best = start, s
	}
	step, ds := 2.0, 0.01
	for iter := 0; iter < 300 && step >= 0.125; iter++ {
		improved := false
		for _, c := range []fitFrame{
			{[2]float64{f.Origin[0] + step, f.Origin[1]}, f.Scale},
			{[2]float64{f.Origin[0] - step, f.Origin[1]}, f.Scale},
			{[2]float64{f.Origin[0], f.Origin[1] + step}, f.Scale},
			{[2]float64{f.Origin[0], f.Origin[1] - step}, f.Scale},
			{f.Origin, f.Scale * (1 + ds)},
			{f.Origin, f.Scale / (1 + ds)},
		} {
			if v := regionIoU(rasterPlane(plane, c, region), img, region); v > best+1e-9 {
				f, best, improved = c, v, true
			}
		}
		if !improved {
			step, ds = step/2, ds/2
		}
	}
	return f, best
}

type fitCentroid struct {
	Mesh     [2]float64 `json:"mesh"`
	Image    [2]float64 `json:"image"`
	OffsetPx [2]float64 `json:"offset_px"`
	OffsetM  [2]float64 `json:"offset_m"`
}

type fitEdges struct {
	Left   int `json:"left"`
	Right  int `json:"right"`
	Top    int `json:"top"`
	Bottom int `json:"bottom"`
}

type fitBBox struct {
	Mesh      [4]int     `json:"mesh"`
	Image     [4]int     `json:"image"`
	EdgesPx   fitEdges   `json:"edges_px"`
	MeshSizeM [2]float64 `json:"mesh_size_m"`
	ImageSize [2]float64 `json:"image_size_m"`
}

type fitResult struct {
	Origin      [2]float64 `json:"origin"`
	Scale       float64    `json:"scale"`
	OffsetPx    [2]float64 `json:"offset_px"`
	ScaleFactor float64    `json:"scale_factor"`
	RegionIoU   float64    `json:"region_iou"`
}

type projectionFitOut struct {
	View        string       `json:"view"`
	Axis        string       `json:"axis"`
	ImageSize   [2]int       `json:"image_size"`
	Region      [4]int       `json:"region"`
	Background  [3]int       `json:"background"`
	Triangles   int          `json:"triangles"`
	IoU         float64      `json:"iou"`
	RegionIoU   float64      `json:"region_iou"`
	MeshPixels  int          `json:"mesh_pixels"`
	ImagePixels int          `json:"image_pixels"`
	Centroid    *fitCentroid `json:"centroid,omitempty"`
	BBox        *fitBBox     `json:"bbox,omitempty"`
	Fit         *fitResult   `json:"fit,omitempty"`
	Diff        string       `json:"diff,omitempty"`
	Note        string       `json:"note,omitempty"`
}

var (
	diffMeshOnly  = color.NRGBA{255, 40, 40, 255}
	diffImageOnly = color.NRGBA{40, 110, 255, 255}
	diffBoth      = color.NRGBA{210, 210, 210, 255}
)

func round2f(v float64) float64 { return math.Round(v*100) / 100 }

func rectXYWH(r image.Rectangle) [4]int { return [4]int{r.Min.X, r.Min.Y, r.Dx(), r.Dy()} }

// meshPlane reads the evaluated triangles of the named meshes (default:
// every mesh that renders) and maps them to the view's plane.
func (s *Server) meshPlane(ctx context.Context, req *mcp.CallToolRequest, names []string, view string) ([]float64, error) {
	if len(names) == 0 {
		res, err := s.batch(ctx, req, "", bridge.List(scenePath+".objects", "name", "type", "hide_render"))
		if err != nil {
			return nil, err
		}
		all, err := decode[[]struct {
			Name       string `json:"name"`
			Type       string `json:"type"`
			HideRender bool   `json:"hide_render"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		for _, o := range all {
			if o.Type == "MESH" && !o.HideRender {
				names = append(names, o.Name)
			}
		}
		if len(names) == 0 {
			return nil, fmt.Errorf("no rendered mesh objects in the scene")
		}
	}
	var plane []float64
	for _, name := range names {
		obj := bridge.Obj(name)
		res, err := s.batch(ctx, req, "", bridge.Get(obj, "type", "matrix_world").Depth(3))
		if err != nil {
			return nil, err
		}
		info, err := decode[struct {
			Type string      `json:"type"`
			MW   [][]float64 `json:"matrix_world"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		if info.Type != "MESH" {
			return nil, fmt.Errorf("%q is a %s, not a mesh", name, info.Type)
		}
		var mw [4][4]float64
		for i := 0; i < 4 && i < len(info.MW); i++ {
			copy(mw[i][:], info.MW[i])
		}
		me := obj + ".evaluated_get(bpy.context.evaluated_depsgraph_get()).data"
		res, err = s.batch(ctx, req, "",
			bridge.Array(me+".vertices", "co", 3, "float"),
			bridge.Array(me+".loop_triangles", "vertices", 3, "int"))
		if err != nil {
			return nil, err
		}
		co, err := decodeFloats(res[0])
		if err != nil {
			return nil, err
		}
		tris, err := decodeInts(res[1])
		if err != nil {
			return nil, err
		}
		plane = append(plane, viewPlane(co, tris, mw, view)...)
	}
	if len(plane) == 0 {
		return nil, fmt.Errorf("the objects have no faces")
	}
	return plane, nil
}

func (s *Server) registerProjectionFit() {
	add(s, &mcp.Tool{
		Name: "blender_projection_fit",
		Description: "Measure how well one reference view lines up with the mesh, in blender_project_texture's frame (same view, origin, scale and region): " +
			"the meshes' orthographic silhouette is drawn in the image's pixels and compared with the image's figure (pixels away from the background colour). " +
			"Reports IoU over the image and the region, centroid and bounding-box differences in pixels and metres, and a fitted origin and scale for the region " +
			"to pass back to blender_project_texture (or to read off how far the model is from the drawing). Optionally writes a red (mesh only) / blue (image only) difference PNG. " +
			"Use a region that holds just the parts that should agree, e.g. exclude the arms if the pose differs.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in projectionFitIn) (any, error) {
		ax, ok := viewAxes[in.View]
		if !ok {
			return nil, fmt.Errorf("view %q is not FRONT, BACK, LEFT or RIGHT", in.View)
		}
		if in.Scale <= 0 {
			return nil, fmt.Errorf("scale is metres per pixel and must be positive, got %g", in.Scale)
		}
		if len(in.Origin) != 2 {
			return nil, fmt.Errorf("origin must be [px, py], got %v", in.Origin)
		}
		if len(in.Background) != 0 && len(in.Background) != 3 {
			return nil, fmt.Errorf("background must be [r, g, b], got %v", in.Background)
		}
		img, err := loadImage(in.Image)
		if err != nil {
			return nil, err
		}
		b := img.Bounds()
		region := b
		if len(in.Region) != 0 {
			if len(in.Region) != 4 || in.Region[2] <= 0 || in.Region[3] <= 0 {
				return nil, fmt.Errorf("region must be [x, y, w, h] with a positive size, got %v", in.Region)
			}
			region = image.Rect(in.Region[0], in.Region[1], in.Region[0]+in.Region[2], in.Region[1]+in.Region[3]).Intersect(b)
			if region.Empty() {
				return nil, fmt.Errorf("region %v is outside the %dx%d image", in.Region, b.Dx(), b.Dy())
			}
		}
		var bg color.NRGBA
		if len(in.Background) == 3 {
			bg = color.NRGBA{uint8(in.Background[0]), uint8(in.Background[1]), uint8(in.Background[2]), 255}
		} else {
			crop, err := imagecmp.Crop(img, region)
			if err != nil {
				return nil, err
			}
			bg = imagecmp.BorderColour(crop)
		}
		tol := in.Tolerance
		if tol == 0 {
			tol = 30
		}
		fig := imagecmp.Foreground(img, bg, tol)

		plane, err := s.meshPlane(ctx, req, in.Objects, in.View)
		if err != nil {
			return nil, err
		}
		frame := fitFrame{Origin: [2]float64{in.Origin[0], in.Origin[1]}, Scale: in.Scale}
		mesh := rasterPlane(plane, frame, b)

		out := projectionFitOut{View: in.View, Axis: ax.axis, ImageSize: [2]int{b.Dx(), b.Dy()}, Region: rectXYWH(region),
			Background: [3]int{int(bg.R), int(bg.G), int(bg.B)}, Triangles: len(plane) / 6}
		out.IoU = round4(regionIoU(mesh, fig, b))
		nm, ni, _, _ := overlap(mesh, fig, region)
		out.RegionIoU = round4(regionIoU(mesh, fig, region))
		out.MeshPixels, out.ImagePixels = nm, ni
		// Pixel offsets (photo minus mesh) as world metres along the view's
		// horizontal axis and z.
		toM := func(d [2]float64) [2]float64 {
			return [2]float64{round4(d[0]*in.Scale*ax.sign) + 0, round4(-d[1]*in.Scale) + 0}
		}
		switch {
		case nm == 0 && ni == 0:
			out.Note = "neither the mesh nor the image's figure is in the region"
		case nm == 0:
			out.Note = "the mesh's silhouette misses the region: check the view, origin and scale"
		case ni == 0:
			out.Note = "no figure in the region: check the region, background and tolerance"
		default:
			cm, _ := pixCentroid(mesh.at, region)
			ci, _ := pixCentroid(fig.At, region)
			d := [2]float64{ci[0] - cm[0], ci[1] - cm[1]}
			out.Centroid = &fitCentroid{
				Mesh: [2]float64{round2f(cm[0]), round2f(cm[1])}, Image: [2]float64{round2f(ci[0]), round2f(ci[1])},
				OffsetPx: [2]float64{round2f(d[0]), round2f(d[1])}, OffsetM: toM(d),
			}
			mb := rasterPlane(plane, frame, region).bounds()
			ib := fig.Bounds(region)
			out.BBox = &fitBBox{
				Mesh: rectXYWH(mb), Image: rectXYWH(ib),
				EdgesPx:   fitEdges{Left: ib.Min.X - mb.Min.X, Right: ib.Max.X - mb.Max.X, Top: ib.Min.Y - mb.Min.Y, Bottom: ib.Max.Y - mb.Max.Y},
				MeshSizeM: [2]float64{round4(float64(mb.Dx()) * in.Scale), round4(float64(mb.Dy()) * in.Scale)},
				ImageSize: [2]float64{round4(float64(ib.Dx()) * in.Scale), round4(float64(ib.Dy()) * in.Scale)},
			}
		}
		if ni > 0 {
			f, iou := fitFrameTo(plane, fig, region, frame)
			out.Fit = &fitResult{
				Origin:      [2]float64{round2f(f.Origin[0]), round2f(f.Origin[1])},
				Scale:       math.Round(f.Scale*1e7) / 1e7,
				OffsetPx:    [2]float64{round2f(f.Origin[0] - frame.Origin[0]), round2f(f.Origin[1] - frame.Origin[1])},
				ScaleFactor: round4(frame.Scale / f.Scale),
				RegionIoU:   round4(iou),
			}
		}
		if in.Diff != "" {
			dimg := image.NewNRGBA(image.Rect(0, 0, region.Dx(), region.Dy()))
			for y := region.Min.Y; y < region.Max.Y; y++ {
				for x := region.Min.X; x < region.Max.X; x++ {
					a, f := mesh.at(x, y), fig.At(x, y)
					var c color.NRGBA
					switch {
					case a && f:
						c = diffBoth
					case a:
						c = diffMeshOnly
					case f:
						c = diffImageOnly
					default:
						p := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
						c = color.NRGBA{p.R / 3, p.G / 3, p.B / 3, 255}
					}
					dimg.SetNRGBA(x-region.Min.X, y-region.Min.Y, c)
				}
			}
			if err := os.MkdirAll(filepath.Dir(in.Diff), 0o755); err != nil {
				return nil, err
			}
			fh, err := os.Create(in.Diff)
			if err != nil {
				return nil, err
			}
			if err := png.Encode(fh, dimg); err != nil {
				fh.Close()
				return nil, err
			}
			if err := fh.Close(); err != nil {
				return nil, err
			}
			out.Diff = in.Diff
		}
		return out, nil
	})
}

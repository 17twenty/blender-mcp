package server

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"math"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/imagecmp"
)

// reference_image measures a turnaround sheet the way the T-pose build did
// by hand (geo.py: S, CX, CD, CB, Y0 and `ext`): the scale, each view's
// origin, matching cameras, and the outline's width at given heights.

type refIn struct {
	Image      string    `json:"image" jsonschema:"turnaround sheet (PNG or JPEG), views side by side"`
	Height     float64   `json:"height" jsonschema:"the subject's real height in metres"`
	Views      []string  `json:"views" jsonschema:"views left to right on the sheet: FRONT, BACK, LEFT (seen from -X) or RIGHT"`
	Regions    [][]int   `json:"regions,omitempty" jsonschema:"[x, y, w, h] per view, if the views are not split by blank columns"`
	Heights    []float64 `json:"heights,omitempty" jsonschema:"heights in metres to read the outline's left and right edges at, e.g. chest, waist, knee"`
	Background []int     `json:"background,omitempty" jsonschema:"[r, g, b] backdrop (default: the sheet's edge colour)"`
	Tolerance  float64   `json:"tolerance,omitempty" jsonschema:"RGB distance from the backdrop that counts as subject (default 30)"`
	Cameras    *bool     `json:"cameras,omitempty" jsonschema:"add an orthographic camera per view, \"Ref FRONT\" etc., framed on its region (default true)"`
}

type refEdge struct {
	Z    float64 `json:"z"`
	From float64 `json:"from"` // along the view's horizontal world axis, metres
	To   float64 `json:"to"`
}

type refView struct {
	View    string     `json:"view"`
	Axis    string     `json:"axis"` // world axis across the image
	Region  [4]int     `json:"region"`
	Subject [4]int     `json:"subject"`
	Origin  [2]float64 `json:"origin"` // pixel of the world origin: subject centre, at its feet
	Camera  string     `json:"camera,omitempty"`
	Edges   []refEdge  `json:"edges,omitempty"`

	centre   [3]float64 // camera location before stepping back
	ortho    float64
	rotation []float64
}

type refPlan struct {
	Scale float64   `json:"scale"` // metres per pixel
	Size  [2]int    `json:"image_size"`
	Views []refView `json:"views"`
}

// Rotations (degrees) aiming a camera along each view, with image right
// matching viewAxes.
var viewRotation = map[string][]float64{
	"FRONT": {90, 0, 0}, "BACK": {90, 0, 180}, "LEFT": {90, 0, -90}, "RIGHT": {90, 0, 90},
}

func planReference(m *imagecmp.Mask, in refIn) (refPlan, error) {
	if in.Height <= 0 {
		return refPlan{}, fmt.Errorf("height is the subject's real height in metres and must be positive")
	}
	if len(in.Views) == 0 {
		return refPlan{}, fmt.Errorf("list the sheet's views left to right, e.g. [\"FRONT\", \"LEFT\", \"BACK\"]")
	}
	if in.Regions != nil && len(in.Regions) != len(in.Views) {
		return refPlan{}, fmt.Errorf("%d regions for %d views: give one per view, or none", len(in.Regions), len(in.Views))
	}
	var figs []imagecmp.Figure
	if in.Regions == nil {
		var err error
		if figs, err = m.Columns(len(in.Views)); err != nil {
			return refPlan{}, err
		}
	} else {
		for i, r := range in.Regions {
			if len(r) != 4 || r[2] <= 0 || r[3] <= 0 {
				return refPlan{}, fmt.Errorf("region %d must be [x, y, w, h], got %v", i, r)
			}
			rect := image.Rect(r[0], r[1], r[0]+r[2], r[1]+r[3])
			figs = append(figs, imagecmp.Figure{Band: rect, Cols: rect})
		}
	}
	plan := refPlan{Size: [2]int{m.W, m.H}}
	seen := map[string]bool{}
	subjects := make([]image.Rectangle, len(figs))
	scaleFrom := -1
	for i, v := range in.Views {
		name := strings.ToUpper(v)
		if _, ok := viewAxes[name]; !ok {
			return refPlan{}, fmt.Errorf("view %q is not FRONT, BACK, LEFT or RIGHT", v)
		}
		if seen[name] {
			return refPlan{}, fmt.Errorf("view %s given twice", name)
		}
		seen[name] = true
		subjects[i] = m.Bounds(figs[i].Cols)
		if subjects[i].Empty() {
			return refPlan{}, fmt.Errorf("view %s: no subject found in %v; check background and tolerance", name, figs[i].Cols)
		}
		if scaleFrom < 0 || name == "FRONT" {
			scaleFrom = i
		}
	}
	// The sheet is drawn at one scale; the front view is the most likely
	// to show the full height (a side view can hide a raised arm).
	s := in.Height / float64(subjects[scaleFrom].Dy())
	plan.Scale = s
	for i, v := range in.Views {
		name := strings.ToUpper(v)
		ax := viewAxes[name]
		sub := subjects[i]
		// A float centre: integer division put an odd-width figure's origin
		// half a pixel off, so its edges read 0.13/0.12 m, not 0.125.
		ox, oy := float64(sub.Min.X+sub.Max.X)/2, float64(sub.Max.Y)
		// The compare region: the band's columns, the subject's rows plus
		// 5% of its height, so the outline never touches the edge.
		pad := sub.Dy() / 20
		reg := image.Rect(figs[i].Band.Min.X, sub.Min.Y-pad, figs[i].Band.Max.X, sub.Max.Y+pad).Intersect(image.Rect(0, 0, m.W, m.H))
		cx, cy := float64(reg.Min.X+reg.Max.X)/2, float64(reg.Min.Y+reg.Max.Y)/2
		h := ax.sign * (cx - ox) * s
		z := (oy - cy) * s
		var centre [3]float64
		if ax.axis == "X" {
			centre = [3]float64{h, 0, z}
		} else {
			centre = [3]float64{0, h, z}
		}
		rv := refView{
			View: name, Axis: ax.axis,
			Region:  [4]int{reg.Min.X, reg.Min.Y, reg.Dx(), reg.Dy()},
			Subject: [4]int{sub.Min.X, sub.Min.Y, sub.Dx(), sub.Dy()},
			Origin:  [2]float64{ox, oy},
			centre:  centre, ortho: float64(max(reg.Dx(), reg.Dy())) * s, rotation: viewRotation[name],
		}
		for _, zz := range in.Heights {
			row := int(math.Round(oy - zz/s))
			l, r, ok := m.Edges(figs[i].Cols, row)
			if !ok {
				continue
			}
			a, b := ax.sign*(float64(l)-ox)*s, ax.sign*(float64(r)-ox)*s
			rv.Edges = append(rv.Edges, refEdge{Z: zz, From: round4(math.Min(a, b)), To: round4(math.Max(a, b))})
		}
		plan.Views = append(plan.Views, rv)
	}
	return plan, nil
}

func round4(v float64) float64 { return math.Round(v*1e4) / 1e4 }

func (s *Server) registerReference() {
	add(s, &mcp.Tool{
		Name: "blender_reference_image",
		Description: "Measure a turnaround sheet: metres per pixel, each view's origin pixel (subject centre at its feet) and compare region, " +
			"ready for blender_project_texture and blender_compare_to_reference; matching orthographic cameras; " +
			"and the outline's extent in metres at given heights, for sizing lofted cross-sections.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in refIn) (any, error) {
		if in.Image == "" {
			return nil, fmt.Errorf("image is required")
		}
		img, err := loadImage(in.Image)
		if err != nil {
			return nil, err
		}
		bg := imagecmp.BorderColour(img)
		if in.Background != nil {
			if len(in.Background) != 3 {
				return nil, fmt.Errorf("background must be [r, g, b]")
			}
			bg = color.NRGBA{uint8(in.Background[0]), uint8(in.Background[1]), uint8(in.Background[2]), 255}
		}
		tol := in.Tolerance
		if tol == 0 {
			tol = 30
		}
		plan, err := planReference(imagecmp.Foreground(img, bg, tol), in)
		if err != nil {
			return nil, err
		}
		if in.Cameras == nil || *in.Cameras {
			// Far enough back that the whole subject is in front of the
			// near clip; ortho framing does not depend on distance.
			back := 10 + 2*in.Height
			res, err := s.batch(ctx, req, "", bridge.List("bpy.data.objects", "name"))
			if err != nil {
				return nil, err
			}
			existing, err := names(res[0])
			if err != nil {
				return nil, err
			}
			for i := range plan.Views {
				v := &plan.Views[i]
				name := "Ref " + v.View
				loc := v.centre
				switch v.View {
				case "FRONT":
					loc[1] = -back
				case "BACK":
					loc[1] = back
				case "LEFT":
					loc[0] = -back
				case "RIGHT":
					loc[0] = back
				}
				steps := placeNew(name, []bridge.Step{
					bridge.Call("bpy.data.cameras.new", name),
					bridge.Set("$0", map[string]any{"type": "ORTHO", "ortho_scale": v.ortho, "clip_end": 4 * back}),
				}, loc[:], deg(v.rotation))
				// A rerun replaces the camera, rather than adding "Ref FRONT.001"
				// beside a stale one.
				if slices.Contains(existing, name) {
					if _, err := s.batch(ctx, req, "", bridge.Call("bpy.data.objects.remove", bridge.Ref(bridge.Obj(name)))); err != nil {
						return nil, err
					}
				}
				res, err := s.batch(ctx, req, "reference camera", steps...)
				if err != nil {
					return nil, err
				}
				if v.Camera, err = nameOf(res[len(res)-1]); err != nil {
					return nil, err
				}
			}
		}
		return plan, nil
	})
}

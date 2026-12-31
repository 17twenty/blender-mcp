package server

import (
	"image"
	"image/color"
	"math"
	"strings"
	"testing"

	"github.com/17twenty/blender-mcp/internal/imagecmp"
)

// turnaround paints black rects on a white sheet.
func turnaround(w, h int, rects ...image.Rectangle) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{255, 255, 255, 255})
			for _, r := range rects {
				if image.Pt(x, y).In(r) {
					img.SetNRGBA(x, y, color.NRGBA{0, 0, 0, 255})
				}
			}
		}
	}
	return img
}

// A 1.6 m figure 160 px tall: 0.01 m/px. Front: a 40 px body with a bump
// on image right at the hips; side: 25 px deep; back: the same bump, which
// a camera behind sees on the figure's other side.
var (
	frontBody = image.Rect(40, 20, 80, 180)
	frontBump = image.Rect(80, 140, 100, 160)
	sideBody  = image.Rect(160, 20, 185, 180)
	backBody  = image.Rect(260, 20, 300, 180)
	backBump  = image.Rect(300, 140, 320, 160)
)

func testSheet() *imagecmp.Mask {
	img := turnaround(360, 200, frontBody, frontBump, sideBody, backBody, backBump)
	return imagecmp.Foreground(img, color.NRGBA{255, 255, 255, 255}, 30)
}

func TestPlanReference(t *testing.T) {
	plan, err := planReference(testSheet(), refIn{Height: 1.6, Views: []string{"front", "LEFT", "Back"}, Heights: []float64{0.3, 0.8, 5}})
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(plan.Scale-0.01) > 1e-12 {
		t.Fatalf("scale %g, want 0.01 m/px", plan.Scale)
	}
	for _, tc := range []struct {
		view   string
		origin [2]float64
		edges  []refEdge // z 5 is above the head: no edge
	}{
		// Front: subject 40..100, centre 70. At z 0.3 (row 150) 40..100 is
		// -0.3..+0.3; at z 0.8 (row 100) 40..80 is -0.3..+0.1.
		{"FRONT", [2]float64{70, 180}, []refEdge{{0.3, -0.3, 0.3}, {0.8, -0.3, 0.1}}},
		// Side: 160..185 is 25 px, so the centre is 172.5, not 172.
		{"LEFT", [2]float64{172.5, 180}, []refEdge{{0.3, -0.125, 0.125}, {0.8, -0.125, 0.125}}},
		// Back: image right is world -X, so the narrow side flips.
		{"BACK", [2]float64{290, 180}, []refEdge{{0.3, -0.3, 0.3}, {0.8, -0.1, 0.3}}},
	} {
		var v *refView
		for i := range plan.Views {
			if plan.Views[i].View == tc.view {
				v = &plan.Views[i]
			}
		}
		if v == nil {
			t.Fatalf("no %s view", tc.view)
		}
		if v.Origin != tc.origin {
			t.Errorf("%s origin %v, want %v", tc.view, v.Origin, tc.origin)
		}
		if len(v.Edges) != len(tc.edges) {
			t.Fatalf("%s edges %v, want %v", tc.view, v.Edges, tc.edges)
		}
		for i, e := range tc.edges {
			if g := v.Edges[i]; g.Z != e.Z || math.Abs(g.From-e.From) > 1e-9 || math.Abs(g.To-e.To) > 1e-9 {
				t.Errorf("%s edge %d = %+v, want %+v", tc.view, i, g, e)
			}
		}
		// The camera must look at the region's centre: map its centre back
		// to a pixel.
		ax := viewAxes[tc.view]
		h := v.centre[0]
		if ax.axis == "Y" {
			h = v.centre[1]
		}
		px := v.Origin[0] + ax.sign*h/plan.Scale
		py := v.Origin[1] - v.centre[2]/plan.Scale
		cx := float64(v.Region[0]) + float64(v.Region[2])/2
		cy := float64(v.Region[1]) + float64(v.Region[3])/2
		if math.Abs(px-cx) > 1e-9 || math.Abs(py-cy) > 1e-9 {
			t.Errorf("%s camera centre maps to (%g, %g), want the region centre (%g, %g)", tc.view, px, py, cx, cy)
		}
		if want := float64(max(v.Region[2], v.Region[3])) * plan.Scale; math.Abs(v.ortho-want) > 1e-9 {
			t.Errorf("%s ortho scale %g, want %g", tc.view, v.ortho, want)
		}
		if v.Region[1] >= 20 || v.Region[1]+v.Region[3] <= 180 {
			t.Errorf("%s region %v should pad the subject (rows 20-180)", tc.view, v.Region)
		}
	}
}

func TestPlanReferenceErrors(t *testing.T) {
	m := testSheet()
	for _, tc := range []struct {
		name, want string
		in         refIn
	}{
		{"no height", "real height", refIn{Views: []string{"FRONT"}}},
		{"no views", "list the sheet's views", refIn{Height: 1}},
		{"more views than figures", "found 3 separate figures", refIn{Height: 1, Views: []string{"FRONT", "LEFT", "BACK", "RIGHT"}}},
		{"bad view", "not FRONT, BACK, LEFT or RIGHT", refIn{Height: 1, Views: []string{"TOP"}, Regions: [][]int{{0, 0, 10, 10}}}},
		{"regions count", "2 regions for 1 views", refIn{Height: 1, Views: []string{"FRONT"}, Regions: [][]int{{0, 0, 1, 1}, {0, 0, 1, 1}}}},
		{"empty region", "no subject found", refIn{Height: 1, Views: []string{"FRONT"}, Regions: [][]int{{0, 0, 10, 10}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := planReference(m, tc.in); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

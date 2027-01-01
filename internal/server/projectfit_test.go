package server

import (
	"image"
	"image/color"
	"math"
	"testing"

	"github.com/17twenty/blender-mcp/internal/imagecmp"
)

// boxPlane is a 0.5 x 1.8 m rectangle in a view's plane (a across, z up)
// as two triangles, standing on the ground at a 0.05..0.55.
var boxPlane = []float64{
	0.05, 0, 0.55, 0, 0.55, 1.8,
	0.05, 0, 0.55, 1.8, 0.05, 1.8,
}

func boxSheet(w, h int, r image.Rectangle) *imagecmp.Mask {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBA{250, 250, 250, 255}
			if image.Pt(x, y).In(r) {
				c = color.NRGBA{60, 40, 30, 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return imagecmp.Foreground(img, color.NRGBA{250, 250, 250, 255}, 30)
}

func TestRasterPlaneCoversPixelCentres(t *testing.T) {
	// origin (140, 420), 0.005 m/px: x 150..250, y 60..420 exactly.
	m := rasterPlane(boxPlane, fitFrame{Origin: [2]float64{140, 420}, Scale: 0.005}, image.Rect(0, 0, 400, 500))
	want := image.Rect(150, 60, 250, 420)
	if m.count() != want.Dx()*want.Dy() || m.bounds() != want {
		t.Errorf("raster covers %d px in %v, want %d in %v", m.count(), m.bounds(), want.Dx()*want.Dy(), want)
	}
}

func TestFitFrameRecoversShiftAndScale(t *testing.T) {
	img := boxSheet(400, 500, image.Rect(150, 60, 250, 420))
	region := image.Rect(100, 20, 300, 480)
	start := fitFrame{Origin: [2]float64{128, 411}, Scale: 0.0055}
	if iou := regionIoU(rasterPlane(boxPlane, start, region), img, region); iou > 0.8 {
		t.Fatalf("start frame should be off, IoU %.3f", iou)
	}
	got, iou := fitFrameTo(boxPlane, img, region, start)
	if math.Abs(got.Origin[0]-140) > 1 || math.Abs(got.Origin[1]-420) > 1 {
		t.Errorf("origin %v, want (140, 420) within 1 px", got.Origin)
	}
	if math.Abs(got.Scale/0.005-1) > 0.02 {
		t.Errorf("scale %g, want 0.005 within 2%%", got.Scale)
	}
	if iou < 0.95 {
		t.Errorf("fitted IoU %.3f, want > 0.95", iou)
	}
}

func TestViewPlaneMirrorsBackAndSides(t *testing.T) {
	// One triangle with a vertex at world (1, 2, 3); identity matrix.
	co := []float32{1, 2, 3, 0, 0, 0, 0, 0, 1}
	tri := []int32{0, 1, 2}
	id := [4][4]float64{{1, 0, 0, 0}, {0, 1, 0, 0}, {0, 0, 1, 0}, {0, 0, 0, 1}}
	for view, want := range map[string][2]float64{"FRONT": {1, 3}, "BACK": {-1, 3}, "LEFT": {-2, 3}, "RIGHT": {2, 3}} {
		p := viewPlane(co, tri, id, view)
		if p[0] != want[0] || p[1] != want[1] {
			t.Errorf("%s: (%g, %g), want %v", view, p[0], p[1], want)
		}
	}
}

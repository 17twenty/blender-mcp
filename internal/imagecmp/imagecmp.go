// Package imagecmp scores a render against a reference image: how well the
// outlines overlap, how far the colours are off, and a picture of where.
// It is the scoring that made the T-pose build converge (hillclimb
// score.py), done in Go so the server keeps no Python logic.
package imagecmp

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"slices"
)

// Options says how to tell foreground from background.
type Options struct {
	// Background is the reference's backdrop; renders are composited over
	// it so colour errors compare like with like.
	Background color.NRGBA
	// Tolerance is the RGB distance (0-441) beyond which a reference pixel
	// counts as foreground. Ignored when Mask is set.
	Tolerance float64
	// Mask, when set, is the reference foreground: any pixel brighter than
	// mid-grey (and opaque) is in. The same size as the reference.
	Mask image.Image
	// AlphaCut is the render alpha above which a pixel is foreground.
	AlphaCut float64
}

// Box is a pixel bounding box, [x0, y0, x1, y1) with y down; empty is all 0.
type Box [4]int

// Result is a comparison. Counts are pixels.
type Result struct {
	IoU         float64    `json:"iou"`          // outline overlap, 0-1
	MAE         float64    `json:"mae"`          // mean absolute RGB error over either outline, 0-255
	Score       float64    `json:"score"`        // 0-100: 60% IoU, 40% colour (1 - MAE/64, floored at 0)
	Extra       int        `json:"extra_px"`     // rendered where the reference is background (red)
	Missing     int        `json:"missing_px"`   // reference foreground the render lacks (blue)
	Render      int        `json:"render_px"`    // render foreground
	Reference   int        `json:"reference_px"` // reference foreground
	RenderBox   Box        `json:"render_box"`
	RefBox      Box        `json:"reference_box"`
	CentreShift [2]float64 `json:"centre_shift_px"` // render centroid minus reference centroid, x right, y down

	Composite *image.NRGBA `json:"-"` // the render over the background
	Diff      *image.NRGBA `json:"-"` // match shaded by colour error; red extra; blue missing
}

// Compare scores render (with alpha) against ref; they must be the same size.
func Compare(render, ref image.Image, opt Options) (Result, error) {
	rb, fb := render.Bounds(), ref.Bounds()
	if rb.Dx() != fb.Dx() || rb.Dy() != fb.Dy() {
		return Result{}, fmt.Errorf("render is %dx%d but the reference region is %dx%d", rb.Dx(), rb.Dy(), fb.Dx(), fb.Dy())
	}
	if opt.Mask != nil {
		mb := opt.Mask.Bounds()
		if mb.Dx() != fb.Dx() || mb.Dy() != fb.Dy() {
			return Result{}, fmt.Errorf("mask is %dx%d but the reference region is %dx%d", mb.Dx(), mb.Dy(), fb.Dx(), fb.Dy())
		}
	}
	cut := opt.AlphaCut
	if cut == 0 {
		cut = 0.5
	}
	tol := opt.Tolerance
	if tol == 0 {
		tol = 30
	}
	rn, fn := toNRGBA(render), toNRGBA(ref)
	var mn *image.NRGBA
	if opt.Mask != nil {
		mn = toNRGBA(opt.Mask)
	}
	w, h := rb.Dx(), rb.Dy()
	res := Result{
		Composite: image.NewNRGBA(image.Rect(0, 0, w, h)),
		Diff:      image.NewNRGBA(image.Rect(0, 0, w, h)),
	}
	bg := [3]float64{float64(opt.Background.R), float64(opt.Background.G), float64(opt.Background.B)}
	var union, inter int
	var errSum float64
	var rc, fc [2]float64
	rBox, fBox := newBox(), newBox()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			rp, fp := rn.NRGBAAt(x, y), fn.NRGBAAt(x, y)
			a := float64(rp.A) / 255
			comp := [3]float64{
				float64(rp.R)*a + bg[0]*(1-a),
				float64(rp.G)*a + bg[1]*(1-a),
				float64(rp.B)*a + bg[2]*(1-a),
			}
			res.Composite.SetNRGBA(x, y, color.NRGBA{uint8(math.Round(comp[0])), uint8(math.Round(comp[1])), uint8(math.Round(comp[2])), 255})
			ref := [3]float64{float64(fp.R), float64(fp.G), float64(fp.B)}

			inR := a > cut
			var inF bool
			if mn != nil {
				mp := mn.NRGBAAt(x, y)
				inF = mp.A > 127 && (int(mp.R)+int(mp.G)+int(mp.B)) > 3*127
			} else {
				inF = dist(ref, bg) > tol
				// Judge the render by the reference's own test too: an
				// antialiased edge at alpha 0.4 reads as subject in the
				// reference, so alpha alone cost a render compared with
				// itself 7% IoU, all of it edge pixels.
				inR = inR || (a > 0 && dist(comp, bg) > tol)
			}
			if inR {
				res.Render++
				rc[0], rc[1] = rc[0]+float64(x), rc[1]+float64(y)
				rBox.add(x, y)
			}
			if inF {
				res.Reference++
				fc[0], fc[1] = fc[0]+float64(x), fc[1]+float64(y)
				fBox.add(x, y)
			}
			var d color.NRGBA
			switch {
			case inR && inF:
				inter++
				union++
				e := [3]float64{math.Abs(comp[0] - ref[0]), math.Abs(comp[1] - ref[1]), math.Abs(comp[2] - ref[2])}
				errSum += (e[0] + e[1] + e[2]) / 3
				d = color.NRGBA{shade(e[0]), shade(e[1]), shade(e[2]), 255}
			case inR:
				union++
				res.Extra++
				errSum += (math.Abs(comp[0]-ref[0]) + math.Abs(comp[1]-ref[1]) + math.Abs(comp[2]-ref[2])) / 3
				d = color.NRGBA{255, 0, 0, 255}
			case inF:
				union++
				res.Missing++
				errSum += (math.Abs(comp[0]-ref[0]) + math.Abs(comp[1]-ref[1]) + math.Abs(comp[2]-ref[2])) / 3
				d = color.NRGBA{0, 0, 255, 255}
			default:
				d = color.NRGBA{255, 255, 255, 255}
			}
			res.Diff.SetNRGBA(x, y, d)
		}
	}
	if union > 0 {
		res.IoU = float64(inter) / float64(union)
		res.MAE = errSum / float64(union)
	}
	res.Score = 100 * (0.6*res.IoU + 0.4*math.Max(0, 1-res.MAE/64))
	res.RenderBox, res.RefBox = rBox.box(), fBox.box()
	if res.Render > 0 && res.Reference > 0 {
		res.CentreShift = [2]float64{
			round1(rc[0]/float64(res.Render) - fc[0]/float64(res.Reference)),
			round1(rc[1]/float64(res.Render) - fc[1]/float64(res.Reference)),
		}
	}
	res.IoU, res.MAE, res.Score = round4(res.IoU), round2(res.MAE), round2(res.Score)
	return res, nil
}

// Crop returns the region r of img, re-based at 0,0.
func Crop(img image.Image, r image.Rectangle) (image.Image, error) {
	r = r.Add(img.Bounds().Min)
	if !r.In(img.Bounds()) || r.Empty() {
		return nil, fmt.Errorf("region %v is outside the %dx%d image", r.Sub(img.Bounds().Min), img.Bounds().Dx(), img.Bounds().Dy())
	}
	out := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(out, out.Bounds(), img, r.Min, draw.Src)
	return out, nil
}

// BorderColour is the per-channel median of img's edge pixels: a good guess
// at the backdrop of a reference sheet without asking for it.
func BorderColour(img image.Image) color.NRGBA {
	n := toNRGBA(img)
	b := n.Bounds()
	var rs, gs, bs []uint8
	add := func(x, y int) {
		p := n.NRGBAAt(x, y)
		rs, gs, bs = append(rs, p.R), append(gs, p.G), append(bs, p.B)
	}
	for x := b.Min.X; x < b.Max.X; x++ {
		add(x, b.Min.Y)
		add(x, b.Max.Y-1)
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		add(b.Min.X, y)
		add(b.Max.X-1, y)
	}
	med := func(v []uint8) uint8 { slices.Sort(v); return v[len(v)/2] }
	return color.NRGBA{med(rs), med(gs), med(bs), 255}
}

// Stack puts images one above the other, for a single image result.
func Stack(imgs ...*image.NRGBA) *image.NRGBA {
	w, h := 0, 0
	for _, im := range imgs {
		w = max(w, im.Bounds().Dx())
		h += im.Bounds().Dy()
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	y := 0
	for _, im := range imgs {
		draw.Draw(out, image.Rect(0, y, im.Bounds().Dx(), y+im.Bounds().Dy()), im, im.Bounds().Min, draw.Src)
		y += im.Bounds().Dy()
	}
	return out
}

func toNRGBA(img image.Image) *image.NRGBA {
	if n, ok := img.(*image.NRGBA); ok && n.Bounds().Min == (image.Point{}) {
		return n
	}
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
	return out
}

// shade maps a channel error to the diff picture as score.py did: white
// where it matches, darker by three times the error.
func shade(e float64) uint8 { return uint8(math.Max(0, 255-3*e)) }

func dist(a, b [3]float64) float64 {
	return math.Sqrt((a[0]-b[0])*(a[0]-b[0]) + (a[1]-b[1])*(a[1]-b[1]) + (a[2]-b[2])*(a[2]-b[2]))
}

type acc struct{ x0, y0, x1, y1 int }

func newBox() *acc { return &acc{math.MaxInt, math.MaxInt, -1, -1} }

func (a *acc) add(x, y int) {
	a.x0, a.y0, a.x1, a.y1 = min(a.x0, x), min(a.y0, y), max(a.x1, x+1), max(a.y1, y+1)
}

func (a *acc) box() Box {
	if a.x1 < 0 {
		return Box{}
	}
	return Box{a.x0, a.y0, a.x1, a.y1}
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round4(v float64) float64 { return math.Round(v*1e4) / 1e4 }

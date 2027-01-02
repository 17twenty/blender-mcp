package imagecmp

import (
	"fmt"
	"image"
	"image/color"
)

// Mask marks a sheet's subject pixels: those further than tol (RGB
// distance) from the backdrop bg.
type Mask struct {
	W, H int
	on   []bool
}

// Foreground is img's subject mask against backdrop bg.
func Foreground(img image.Image, bg color.NRGBA, tol float64) *Mask {
	n := toNRGBA(img)
	b := n.Bounds()
	m := &Mask{W: b.Dx(), H: b.Dy(), on: make([]bool, b.Dx()*b.Dy())}
	ref := [3]float64{float64(bg.R), float64(bg.G), float64(bg.B)}
	for y := 0; y < m.H; y++ {
		for x := 0; x < m.W; x++ {
			p := n.NRGBAAt(x, y)
			m.on[y*m.W+x] = p.A > 127 && dist([3]float64{float64(p.R), float64(p.G), float64(p.B)}, ref) > tol
		}
	}
	return m
}

// At reports whether (x, y) is subject; outside the image is not.
func (m *Mask) At(x, y int) bool {
	return x >= 0 && y >= 0 && x < m.W && y < m.H && m.on[y*m.W+x]
}

// Bounds is the subject's bounding box inside r, or empty.
func (m *Mask) Bounds(r image.Rectangle) image.Rectangle {
	r = r.Intersect(image.Rect(0, 0, m.W, m.H))
	out := image.Rectangle{}
	first := true
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if !m.on[y*m.W+x] {
				continue
			}
			p := image.Rect(x, y, x+1, y+1)
			if first {
				out, first = p, false
			} else {
				out = out.Union(p)
			}
		}
	}
	return out
}

// Figure is one view on a sheet: Band reaches halfway to its neighbours,
// for a compare region with backdrop to spare; Cols spans only the
// figure's own columns, so dirt in the gaps does not widen its box.
type Figure struct{ Band, Cols image.Rectangle }

// Columns splits the sheet into n side-by-side figures, left to right, by
// the empty columns between them. Specks narrower than 1% of the width
// are ignored, and the closest neighbours are merged until n are left,
// so a gap between an arm and the body does not count as a new figure.
func (m *Mask) Columns(n int) ([]Figure, error) {
	minRun := max(1, m.W/100)
	type run struct{ x0, x1 int }
	var runs []run
	inRun := false
	for x := 0; x <= m.W; x++ {
		filled := false
		if x < m.W {
			for y := 0; y < m.H; y++ {
				if m.on[y*m.W+x] {
					filled = true
					break
				}
			}
		}
		switch {
		case filled && !inRun:
			runs, inRun = append(runs, run{x, x + 1}), true
		case filled:
			runs[len(runs)-1].x1 = x + 1
		case inRun:
			inRun = false
			if r := runs[len(runs)-1]; r.x1-r.x0 < minRun {
				runs = runs[:len(runs)-1]
			}
		}
	}
	if len(runs) < n {
		return nil, fmt.Errorf("found %d separate figures but %d views were asked for: give each view a region", len(runs), n)
	}
	for len(runs) > n {
		best := 0
		for i := 1; i+1 < len(runs); i++ {
			if runs[i+1].x0-runs[i].x1 < runs[best+1].x0-runs[best].x1 {
				best = i
			}
		}
		runs[best].x1 = runs[best+1].x1
		runs = append(runs[:best+1], runs[best+2:]...)
	}
	out := make([]Figure, n)
	for i, r := range runs {
		x0, x1 := 0, m.W
		if i > 0 {
			x0 = (runs[i-1].x1 + r.x0) / 2
		}
		if i+1 < len(runs) {
			x1 = (r.x1 + runs[i+1].x0) / 2
		}
		out[i] = Figure{Band: image.Rect(x0, 0, x1, m.H), Cols: image.Rect(r.x0, 0, r.x1, m.H)}
	}
	return out, nil
}

// Edges is the leftmost and rightmost subject pixel of row y within r.
// An empty row borrows the nearest non-empty one within 3 rows, since
// antialiasing and thin parts leave single-row holes.
func (m *Mask) Edges(r image.Rectangle, y int) (left, right int, ok bool) {
	r = r.Intersect(image.Rect(0, 0, m.W, m.H))
	for _, d := range []int{0, -1, 1, -2, 2, -3, 3} {
		yy := y + d
		if yy < r.Min.Y || yy >= r.Max.Y {
			continue
		}
		left, right = -1, -1
		for x := r.Min.X; x < r.Max.X; x++ {
			if m.on[yy*m.W+x] {
				if left < 0 {
					left = x
				}
				right = x + 1
			}
		}
		if left >= 0 {
			return left, right, true
		}
	}
	return 0, 0, false
}

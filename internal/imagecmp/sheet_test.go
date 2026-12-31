package imagecmp

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

// sheetOf paints rects in black on a white w x h image.
func sheetOf(w, h int, rects ...image.Rectangle) *image.NRGBA {
	img := rect(w, h, white, white, image.Rectangle{})
	for _, r := range rects {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				img.SetNRGBA(x, y, color.NRGBA{0, 0, 0, 255})
			}
		}
	}
	return img
}

func TestColumns(t *testing.T) {
	front := image.Rect(40, 20, 80, 180)
	arm := image.Rect(84, 60, 92, 120) // detached by a 4 px gap: still the front figure
	side := image.Rect(160, 20, 185, 180)
	back := image.Rect(260, 20, 300, 180)
	speck := image.Rect(220, 5, 221, 6) // 1 px: dirt, not a figure
	m := Foreground(sheetOf(340, 200, front, arm, side, back, speck), white, 30)

	for _, tc := range []struct {
		name    string
		n       int
		want    []image.Rectangle // subject boxes per column band
		wantErr string
	}{
		{"three views", 3, []image.Rectangle{front.Union(arm), side, back}, ""},
		{"two views merge the closest", 2, []image.Rectangle{front.Union(arm).Union(side), back}, ""},
		{"more views than figures", 5, nil, "found 4 separate figures"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cols, err := m.Columns(tc.n)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for i, c := range cols {
				if got := m.Bounds(c.Cols); got != tc.want[i] {
					t.Errorf("view %d: subject %v, want %v (columns %v)", i, got, tc.want[i], c.Cols)
				}
				if !c.Cols.In(c.Band) {
					t.Errorf("view %d: columns %v outside band %v", i, c.Cols, c.Band)
				}
				if i > 0 && c.Band.Min.X != cols[i-1].Band.Max.X {
					t.Errorf("bands %v and %v should meet halfway", cols[i-1].Band, c.Band)
				}
			}
		})
	}
}

func TestEdges(t *testing.T) {
	body := image.Rect(40, 20, 80, 180)
	hole := image.Rect(40, 100, 80, 101) // one blank row, as antialiasing leaves
	img := sheetOf(200, 200, body)
	for x := hole.Min.X; x < hole.Max.X; x++ {
		img.SetNRGBA(x, 100, white)
	}
	m := Foreground(img, white, 30)
	all := image.Rect(0, 0, 200, 200)
	for _, tc := range []struct {
		name        string
		y           int
		left, right int
		ok          bool
	}{
		{"middle", 50, 40, 80, true},
		{"blank row borrows a neighbour", 100, 40, 80, true},
		{"above the subject", 5, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, r, ok := m.Edges(all, tc.y)
			if l != tc.left || r != tc.right || ok != tc.ok {
				t.Errorf("Edges(y=%d) = %d, %d, %v; want %d, %d, %v", tc.y, l, r, ok, tc.left, tc.right, tc.ok)
			}
		})
	}
	if got := m.Bounds(image.Rect(60, 0, 200, 200)); got != image.Rect(60, 20, 80, 180) {
		t.Errorf("bounds clipped to a region = %v", got)
	}
}

package server

import (
	"image"
	"math"
	"strings"
	"testing"
)

// pixelOf applies the planned Mapping node for view to a world point and
// returns the image pixel (y down) it samples.
func pixelOf(t *testing.T, nodes []projNode, title string, size image.Point, world [3]float64) (float64, float64) {
	t.Helper()
	for _, n := range nodes {
		if n.Name != projPrefix+title+" Map" {
			continue
		}
		sc := n.Values[`inputs["Scale"].default_value`].([]float64)
		loc := n.Values[`inputs["Location"].default_value`].([]float64)
		h := world[0]
		if ax := viewAxes[strings.ToUpper(title)].axis; ax == "Y" {
			h = world[1]
		}
		u := sc[0]*h + loc[0]
		v := sc[1]*world[2] + loc[1]
		return u * float64(size.X), (1 - v) * float64(size.Y)
	}
	t.Fatalf("no %s Map node", title)
	return 0, 0
}

func TestProjectGraphMapping(t *testing.T) {
	sheet := image.Pt(300, 100)
	in := projectIn{Image: "sheet.png", Scale: 0.04, Views: []projView{
		{View: "front", Origin: []float64{50, 50}},
		{View: "LEFT", Origin: []float64{150, 50}},
		{View: "Back", Origin: []float64{250, 50}},
		{View: "RIGHT", Origin: []float64{150, 50}},
	}}
	nodes, _, _, err := projectGraph(in, map[string]image.Point{"sheet.png": sheet})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		title  string
		world  [3]float64
		px, py float64
	}{
		{"Front", [3]float64{0, 0, 0}, 50, 50},
		{"Front", [3]float64{1, 0, 0}, 75, 50}, // +X is image right from a camera at -Y
		{"Front", [3]float64{0, 0, 1}, 50, 25}, // up is image up
		{"Back", [3]float64{1, 0, 0}, 225, 50}, // from +Y, +X is image left
		{"Left", [3]float64{0, 1, 0}, 125, 50}, // from -X, +Y is image left
		{"Right", [3]float64{0, 1, 0}, 175, 50},
	} {
		px, py := pixelOf(t, nodes, tc.title, sheet, tc.world)
		if math.Abs(px-tc.px) > 1e-9 || math.Abs(py-tc.py) > 1e-9 {
			t.Errorf("%s: world %v samples (%g, %g), want (%g, %g)", tc.title, tc.world, px, py, tc.px, tc.py)
		}
	}
}

func TestProjectGraphWiring(t *testing.T) {
	sizes := map[string]image.Point{"a.png": {10, 10}, "b.png": {20, 10}}
	for _, tc := range []struct {
		name   string
		views  []projView
		has    []string
		hasnt  []string
		images map[string]string // node -> image path
	}{
		{"all four", []projView{{View: "FRONT", Origin: []float64{0, 0}}, {View: "BACK", Origin: []float64{0, 0}}, {View: "LEFT", Origin: []float64{0, 0}}, {View: "RIGHT", Origin: []float64{0, 0}}},
			[]string{"Front Back", "Sides", "Side Weight", "Result"}, nil, nil},
		{"front, side and back (one side borrowed)", []projView{{View: "FRONT", Origin: []float64{0, 0}}, {View: "LEFT", Origin: []float64{0, 0}}, {View: "BACK", Origin: []float64{0, 0}, Image: "b.png"}},
			[]string{"Front Back", "Side Weight", "Result"}, []string{"Sides", "Right"}, map[string]string{"Back": "b.png", "Front": "a.png"}},
		{"front only", []projView{{View: "FRONT", Origin: []float64{0, 0}}},
			[]string{"Front", "Result"}, []string{"Front Back", "Side Weight"}, nil},
		{"side only", []projView{{View: "RIGHT", Origin: []float64{0, 0}}},
			[]string{"Right", "Result"}, []string{"Side Weight"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes, links, out, err := projectGraph(projectIn{Image: "a.png", Scale: 1, Views: tc.views}, sizes)
			if err != nil {
				t.Fatal(err)
			}
			byName := map[string]projNode{}
			for _, n := range nodes {
				if _, dup := byName[n.Name]; dup {
					t.Errorf("node %q planned twice", n.Name)
				}
				byName[n.Name] = n
			}
			if _, ok := byName[out]; !ok || out != projPrefix+"Result" {
				t.Errorf("output %q is not a planned node", out)
			}
			for _, l := range links {
				if _, ok := byName[l.From]; !ok {
					t.Errorf("link from unplanned %q", l.From)
				}
				if _, ok := byName[l.To]; !ok {
					t.Errorf("link to unplanned %q", l.To)
				}
			}
			for _, h := range tc.has {
				if _, ok := byName[projPrefix+h]; !ok {
					t.Errorf("missing node %q", h)
				}
			}
			for _, h := range tc.hasnt {
				if _, ok := byName[projPrefix+h]; ok {
					t.Errorf("unexpected node %q", h)
				}
			}
			for node, img := range tc.images {
				ref, _ := byName[projPrefix+node].Values["image"].(map[string]any)["$ref"].(string)
				if !strings.Contains(ref, img) {
					t.Errorf("%s loads %q, want %s", node, ref, img)
				}
			}
		})
	}
}

func TestProjectGraphErrors(t *testing.T) {
	sizes := map[string]image.Point{"a.png": {10, 10}}
	ok := []projView{{View: "FRONT", Origin: []float64{0, 0}}}
	for _, tc := range []struct {
		name, want string
		in         projectIn
	}{
		{"no scale", "scale is metres per pixel", projectIn{Image: "a.png", Views: ok}},
		{"no views", "at least one view", projectIn{Image: "a.png", Scale: 1}},
		{"bad view", "not FRONT, BACK, LEFT or RIGHT", projectIn{Image: "a.png", Scale: 1, Views: []projView{{View: "TOP", Origin: []float64{0, 0}}}}},
		{"twice", "given twice", projectIn{Image: "a.png", Scale: 1, Views: append(ok, ok...)}},
		{"no image", "no image", projectIn{Scale: 1, Views: ok}},
		{"bad origin", "origin must be", projectIn{Image: "a.png", Scale: 1, Views: []projView{{View: "FRONT"}}}},
		{"bad side blend", "side_blend", projectIn{Image: "a.png", Scale: 1, Views: ok, SideBlend: []float64{0.9, 0.6}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := projectGraph(tc.in, sizes)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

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
		{"no scale", "no scale", projectIn{Image: "a.png", Views: ok}},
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

// A view with its own scale (a face close-up) maps with it, not the shared one.
func TestProjectGraphPerViewScale(t *testing.T) {
	sizes := map[string]image.Point{"sheet.png": {300, 100}, "face.png": {100, 200}}
	in := projectIn{Image: "sheet.png", Scale: 0.04, Background: []int{240, 240, 240}, Views: []projView{
		{View: "FRONT", Image: "face.png", Scale: 0.001, Origin: []float64{50, 1500}},
		{View: "LEFT", Origin: []float64{150, 50}, Region: []int{100, 0, 100, 100}},
	}}
	nodes, links, _, err := projectGraph(in, sizes)
	if err != nil {
		t.Fatal(err)
	}
	if px, py := pixelOf(t, nodes, "Front", sizes["face.png"], [3]float64{0.01, 0, 1.49}); math.Abs(px-60) > 1e-9 || math.Abs(py-10) > 1e-9 {
		t.Errorf("face view samples (%g, %g), want (60, 10) at 1 mm/px", px, py)
	}
	if px, _ := pixelOf(t, nodes, "Left", sizes["sheet.png"], [3]float64{0, 0.4, 0}); math.Abs(px-140) > 1e-9 {
		t.Errorf("sheet view samples x %g, want 140 at the shared 4 cm/px", px)
	}
	has := map[string]bool{}
	for _, n := range nodes {
		has[strings.TrimPrefix(n.Name, projPrefix)] = true
	}
	for _, want := range []string{"Fallback", "Front Masked", "Front BG Dist", "Left In 0", "Left Cov 3", "Left Masked"} {
		if !has[want] {
			t.Errorf("missing node %q", want)
		}
	}
	if has["Front In 0"] {
		t.Error("a view without a region got region nodes")
	}
	for _, l := range links {
		if l.To == projPrefix+"Front Back" || l.To == projPrefix+"Result" {
			if !strings.HasSuffix(l.From, "Masked") && !strings.HasPrefix(l.From, projPrefix+"Side") && !strings.Contains(l.From, "Weight") {
				t.Errorf("blend reads %s, not a masked view", l.From)
			}
		}
	}
	if _, _, _, err := projectGraph(projectIn{Image: "sheet.png", Scale: 0.04, Views: []projView{{View: "FRONT", Origin: []float64{0, 0}, Region: []int{0, 0, 0, 10}}}}, sizes); err == nil {
		t.Error("an empty region should fail")
	}
}

// A feathered region fades over its edge instead of cutting: each edge is a
// ramp across `feather` pixels inside the region, not a compare.
func TestProjectGraphFeather(t *testing.T) {
	sizes := map[string]image.Point{"face.png": {1000, 2000}}
	in := projectIn{Image: "face.png", Scale: 0.001, Views: []projView{{View: "FRONT", Origin: []float64{500, 1000}, Region: []int{100, 200, 800, 1600}, Feather: 100}}}
	nodes, _, _, err := projectGraph(in, sizes)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, n := range nodes {
		got[strings.TrimPrefix(n.Name, projPrefix)] = n.Values
	}
	for name, want := range map[string][2]float64{
		"Front In 0": {0.1, 0.2},  // left edge: u 0.1 -> 0.2 ramps 0 -> 1
		"Front In 1": {0.8, 0.9},  // right edge: 0.8 -> 0.9 ramps 1 -> 0
		"Front In 2": {0.1, 0.15}, // bottom: v 0.1 -> 0.15
		"Front In 3": {0.85, 0.9}, // top
	} {
		v := got[name]
		lo, _ := v[`inputs["From Min"].default_value`].(float64)
		hi, _ := v[`inputs["From Max"].default_value`].(float64)
		if v == nil || math.Abs(lo-want[0]) > 1e-9 || math.Abs(hi-want[1]) > 1e-9 {
			t.Errorf("%s ramps %v..%v, want %v", name, lo, hi, want)
		}
	}
	in.Views[0].Feather = -1
	if _, _, _, err := projectGraph(in, sizes); err == nil {
		t.Error("a negative feather should fail")
	}
}

// A view's own match replaces the call's; [] turns matching off for it
// (a face close-up is lit differently from the turnaround the skin colours
// were sampled from, and matching it rejected most of the face).
func TestProjectGraphPerViewMatch(t *testing.T) {
	sizes := map[string]image.Point{"sheet.png": {300, 100}, "face.png": {100, 200}}
	none := [][]int{}
	in := projectIn{Image: "sheet.png", Scale: 0.01, Match: [][]int{{200, 160, 130}}, Views: []projView{
		{View: "FRONT", Image: "face.png", Origin: []float64{50, 100}, Match: &none},
		{View: "LEFT", Origin: []float64{150, 50}},
	}}
	nodes, _, _, err := projectGraph(in, sizes)
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, n := range nodes {
		has[strings.TrimPrefix(n.Name, projPrefix)] = true
	}
	if has["Front Match 0"] || !has["Left Match 0"] {
		t.Errorf("want matching on the side view only: front %v, left %v", has["Front Match 0"], has["Left Match 0"])
	}
}

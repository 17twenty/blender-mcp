package server

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// TestCreateObjectSizeDoc keeps the `size` schema honest about which types
// take a radius. It used to say "radius for round shapes", and an agent
// building the T-pose read a sphere's size as its diameter, making every
// ball twice the size it meant.
func TestCreateObjectSizeDoc(t *testing.T) {
	f, ok := reflect.TypeOf(createObjectIn{}).FieldByName("Size")
	if !ok {
		t.Fatal("createObjectIn has no Size field")
	}
	doc := f.Tag.Get("jsonschema")
	edge, radius, found := strings.Cut(doc, "RADIUS, not diameter, for")
	if !found {
		t.Fatalf("size doc should say plainly where it is a radius: %q", doc)
	}
	for typ, p := range primitives {
		isRadius := strings.Contains(p.size, "radius")
		word := regexp.MustCompile(`\b` + typ + `\b`)
		inEdge, inRadius := word.MatchString(edge), word.MatchString(radius)
		switch {
		case isRadius && !inRadius:
			t.Errorf("%s takes %s but the size doc does not list it as a radius", typ, p.size)
		case !isRadius && !inEdge:
			t.Errorf("%s takes %s but the size doc does not list it as an edge length", typ, p.size)
		case inEdge && inRadius:
			t.Errorf("%s is listed as both edge and radius", typ)
		}
	}
}

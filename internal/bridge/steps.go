package bridge

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Step is one step of a batch: the shim's generic vocabulary (get, list,
// set, call, op, exec). Tools are built from these in Go, so the add-on
// never learns what a tool is.
type Step map[string]any

// Get returns the value at path, or just props of it.
func Get(path string, props ...string) Step {
	s := Step{"get": path}
	if len(props) > 0 {
		s["props"] = props
	}
	return s
}

// List returns props (default "name") of every item in the collection at path.
func List(path string, props ...string) Step {
	s := Step{"list": path}
	if len(props) > 0 {
		s["props"] = props
	}
	return s
}

// Set assigns props on the struct at path.
func Set(path string, values map[string]any) Step {
	return Step{"set": path, "values": values}
}

// Call calls the function at path.
func Call(path string, args ...any) Step { return Step{"call": path, "args": args} }

// Op runs bpy.ops.<name>.
func Op(name string, kwargs map[string]any) Step { return Step{"op": name, "kwargs": kwargs} }

// Exec runs Python. Only the escape-hatch tool uses it.
func Exec(code string) Step { return Step{"exec": code} }

// Dir lists the public names on the object at path, sorted.
func Dir(path string) Step { return Step{"dir": path} }

// Array bulk-reads attr of every item in the collection at coll
// (foreach_get), width values per item, as typ "float", "int" or "bool".
// Decode the result with Floats or Ints.
func Array(coll, attr string, width int, typ string) Step {
	return Step{"array": coll, "attr": attr, "width": width, "type": typ}
}

// PackedArray is an Array step's result.
type PackedArray struct {
	Data  string `json:"$array"` // base64, little-endian
	Type  string `json:"type"`
	Width int    `json:"width"`
	Count int    `json:"count"`
}

func (p PackedArray) raw(size int) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(p.Data)
	if err != nil {
		return nil, err
	}
	if want := p.Count * max(p.Width, 1) * size; len(b) != want {
		return nil, fmt.Errorf("array: %d bytes, want %d", len(b), want)
	}
	return b, nil
}

// Floats decodes a float array.
func (p PackedArray) Floats() ([]float32, error) {
	if p.Type != "float" {
		return nil, fmt.Errorf("array is %s, not float", p.Type)
	}
	b, err := p.raw(4)
	if err != nil {
		return nil, err
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out, nil
}

// Ints decodes an int array.
func (p PackedArray) Ints() ([]int32, error) {
	if p.Type != "int" {
		return nil, fmt.Errorf("array is %s, not int", p.Type)
	}
	b, err := p.raw(4)
	if err != nil {
		return nil, err
	}
	out := make([]int32, len(b)/4)
	for i := range out {
		out[i] = int32(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out, nil
}

// With sets one more field and returns the step, for chaining.
func (s Step) With(key string, v any) Step { s[key] = v; return s }

// KW sets the keyword arguments of a Call.
func (s Step) KW(kwargs map[string]any) Step { return s.With("kwargs", kwargs) }

// Ctx sets an Op's context override (active_object, selected_objects, ...).
func (s Step) Ctx(override map[string]any) Step { return s.With("context", override) }

// Mode runs an Op in that object mode ("EDIT", "POSE", ...) and restores
// the previous mode after.
func (s Step) Mode(mode string) Step { return s.With("mode", mode) }

// Depth sets how deep a Get or List converts nested values.
func (s Step) Depth(n int) Step { return s.With("depth", n) }

// Props sets a Get or List's props as key → prop, so a result key can say
// what it is rather than repeat the expression that computed it.
func (s Step) Props(props map[string]string) Step { return s.With("props", props) }

// Ref passes the struct at path as an argument or a value.
func Ref(path string) map[string]any { return map[string]any{"$ref": path} }

// Py quotes s as a Python string literal. A JSON string is one, provided
// HTML escaping is off (Python reads \u003c, but there is no reason to make it).
// "$" is written \u0024: the shim reads $N anywhere in a path as a step
// reference, and an object called "Price$1" must stay a name.
func Py(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.ReplaceAll(strings.TrimSuffix(b.String(), "\n"), "$", `\u0024`)
}

// Obj is the path of an object by name.
func Obj(name string) string { return "bpy.data.objects[" + Py(name) + "]" }

// Item is coll[name] for a collection path.
func Item(coll, name string) string { return coll + "[" + Py(name) + "]" }

// Nested reads, for every item of the collection at coll, every element of
// its sub-collection sub (e.g. each vertex's "groups"), with attrs of each
// element. Attributes are floats unless named in ints. Decode the result
// with DecodeNested.
func Nested(coll, sub string, attrs []string, ints ...string) Step {
	types := map[string]string{}
	for _, a := range ints {
		types[a] = "int"
	}
	return Step{"nested": coll, "sub": sub, "attrs": attrs, "types": types}
}

// NestedResult is a Nested step's result: Parent[i] is the index of the
// item element i belongs to; Floats[a][i] or Ints[a][i] is its attribute a.
type NestedResult struct {
	Count  int
	Parent []int32
	Floats map[string][]float32
	Ints   map[string][]int32
}

// DecodeNested decodes a Nested step's result.
func DecodeNested(raw json.RawMessage) (NestedResult, error) {
	var w struct {
		Count  int                    `json:"count"`
		Parent PackedArray            `json:"parent"`
		Attrs  map[string]PackedArray `json:"attrs"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return NestedResult{}, err
	}
	out := NestedResult{Count: w.Count, Floats: map[string][]float32{}, Ints: map[string][]int32{}}
	var err error
	if out.Parent, err = w.Parent.Ints(); err != nil {
		return out, err
	}
	for a, p := range w.Attrs {
		if p.Type == "int" {
			if out.Ints[a], err = p.Ints(); err != nil {
				return out, err
			}
		} else if out.Floats[a], err = p.Floats(); err != nil {
			return out, err
		}
	}
	return out, nil
}

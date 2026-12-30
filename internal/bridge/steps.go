package bridge

import (
	"bytes"
	"encoding/json"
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

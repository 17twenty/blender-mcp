package server

import (
	"context"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// modInfo is one modifier of an object; Object is set only for Armature
// modifiers, the one kind these tools follow to an object.
type modInfo struct {
	Name, Type string
	Object     *struct{ Name string }
}

// modifiersOf lists obj's modifiers (obj a bpy path such as bridge.Obj(n))
// with the armature object of each Armature modifier. Listing "object" on
// every modifier fails as soon as the stack holds one without it
// (Subdivision, Bevel, ...), so it is read per Armature modifier instead.
func (s *Server) modifiersOf(ctx context.Context, req *mcp.CallToolRequest, obj string) ([]modInfo, error) {
	res, err := s.batch(ctx, req, "", bridge.List(obj+".modifiers", "name", "type"))
	if err != nil {
		return nil, err
	}
	mods, err := decode[[]modInfo](res[0])
	if err != nil {
		return nil, err
	}
	var steps []bridge.Step
	var arm []int
	for i, m := range mods {
		if m.Type == "ARMATURE" {
			steps = append(steps, bridge.Get(bridge.Item(obj+".modifiers", m.Name), "object"))
			arm = append(arm, i)
		}
	}
	if len(steps) == 0 {
		return mods, nil
	}
	if res, err = s.batch(ctx, req, "", steps...); err != nil {
		return nil, err
	}
	for k, i := range arm {
		got, err := decode[struct {
			Object *struct{ Name string } `json:"object"`
		}](res[k])
		if err != nil {
			return nil, err
		}
		mods[i].Object = got.Object
	}
	return mods, nil
}

package server

import (
	"context"
	"fmt"
	"path"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/polyhaven"
)

type phSearchIn struct {
	Type     string `json:"type" jsonschema:"hdri, texture or model"`
	Query    string `json:"query,omitempty" jsonschema:"words that must all appear in the name, tags or categories, e.g. \"studio\", \"brick wall\", \"chair\""`
	Category string `json:"category,omitempty" jsonschema:"one category, e.g. studio, outdoor, wood, furniture"`
	Limit    int    `json:"limit,omitempty" jsonschema:"default 8"`
}

type phImportIn struct {
	ID         string  `json:"id" jsonschema:"asset id from blender_polyhaven_search"`
	Resolution string  `json:"resolution,omitempty" jsonschema:"1k, 2k (default) or 4k"`
	ApplyTo    string  `json:"apply_to,omitempty" jsonschema:"textures: also put the material on this object (its other material slots are kept; it is UV-unwrapped if it has no UVs)"`
	Slot       int     `json:"slot,omitempty" jsonschema:"textures: the material slot apply_to replaces (default 0)"`
	TargetSize float64 `json:"target_size,omitempty" jsonschema:"models: scale the import so its largest dimension is this many metres"`
	Strength   float64 `json:"strength,omitempty" jsonschema:"HDRIs: world strength (default 1)"`
}

// Poly Haven's texture maps and the Principled input each drives. nor_gl,
// not nor_dx: Blender's normal maps are OpenGL-style.
var phMaps = []struct{ key, input string }{
	{"Diffuse", "Base Color"},
	{"Rough", "Roughness"},
	{"Metal", "Metallic"},
	{"nor_gl", "Normal"},
}

func (s *Server) registerAssets() {
	var once sync.Once
	var client *polyhaven.Client
	var cerr error
	ph := func() (*polyhaven.Client, error) {
		once.Do(func() {
			if s.opts.PolyHaven != nil {
				client = s.opts.PolyHaven
				return
			}
			client, cerr = polyhaven.New(s.version)
		})
		return client, cerr
	}

	add(s, &mcp.Tool{
		Name:        "blender_polyhaven_search",
		Description: "Search Poly Haven's free CC0 library: HDRIs (studio and outdoor lighting), PBR textures, and models. " + polyhaven.Credit + ".",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in phSearchIn) (any, error) {
		c, err := ph()
		if err != nil {
			return nil, err
		}
		kind, err := polyhaven.ParseKind(in.Type)
		if err != nil {
			return nil, err
		}
		limit := in.Limit
		if limit <= 0 {
			limit = 8
		}
		hits, total, err := c.Search(ctx, kind, in.Query, in.Category, min(limit, 40))
		if err != nil {
			return nil, err
		}
		results := make([]map[string]any, len(hits))
		for i, a := range hits {
			tags := a.Tags
			if len(tags) > 6 {
				tags = tags[:6]
			}
			results[i] = map[string]any{"id": a.ID, "name": a.Name, "categories": a.Categories, "tags": tags, "downloads": a.Downloads}
		}
		return map[string]any{"results": results, "total": total, "credit": polyhaven.Credit}, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_polyhaven_import",
		Description: "Download a Poly Haven asset and bring it in: an HDRI becomes the world lighting, a texture becomes a PBR material (colour, roughness, metal and normal maps), a model is imported. Records the source and CC0 licence on what it adds. " + polyhaven.Credit + ".",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in phImportIn) (any, error) {
		c, err := ph()
		if err != nil {
			return nil, err
		}
		res := or(in.Resolution, "2k")
		info, err := c.Info(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		files, err := c.Files(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		prog := func(done, total int, file string) {
			s.progress(ctx, req, float64(done), float64(total), "downloading "+file)
		}
		out := map[string]any{"id": in.ID, "name": info.Name, "type": info.Kind, "authors": info.Authors, "source": info.URL, "license": "CC0", "credit": polyhaven.Credit}
		provenance := map[string]any{
			`["polyhaven_id"]`: in.ID, `["source"]`: info.URL, `["license"]`: "CC0",
			`["authors"]`: strings.Join(info.Authors, ", "),
		}
		switch info.Kind {
		case polyhaven.HDRI:
			f, got, err := files.Pick("hdri", res, "hdr")
			if err != nil {
				return nil, err
			}
			p, err := c.Download(ctx, in.ID, got, in.ID+".hdr", f, prog)
			if err != nil {
				return nil, err
			}
			strength := in.Strength
			if strength == 0 {
				strength = 1
			}
			if _, err := s.setWorld(ctx, req, worldIn{HDRI: p, Strength: &strength}); err != nil {
				return nil, err
			}
			if _, err := s.batch(ctx, req, "", bridge.Set("bpy.context.scene.world", provenance)); err != nil {
				return nil, err
			}
			out["resolution"], out["applied"] = got, "world"
		case polyhaven.Texture:
			mres, err := s.batch(ctx, req, "polyhaven material", bridge.Call("bpy.data.materials.new", info.Name), bridge.Set("$0", provenance), bridge.Get("$0", "name"))
			if err != nil {
				return nil, err
			}
			mat, err := nameOf(mres[2])
			if err != nil {
				return nil, err
			}
			used := []string{}
			for _, m := range phMaps {
				f, got, err := files.Pick(m.key, res, "jpg")
				if err != nil {
					continue // not every texture has a metal map
				}
				name := in.ID + "_" + m.key + "_" + got + path.Ext(f.URL)
				p, err := c.Download(ctx, in.ID, got, name, f, prog)
				if err != nil {
					return nil, err
				}
				if _, err := s.addTexture(ctx, req, textureIn{Material: mat, Image: p, Input: m.input}); err != nil {
					return nil, fmt.Errorf("%s map: %w", m.key, err)
				}
				used = append(used, m.input)
				out["resolution"] = got
			}
			out["material"], out["maps"] = mat, used
			if in.ApplyTo != "" {
				// One slot, not all: clearing every slot (as ahujasid's
				// set_texture also does) wiped the object's other materials.
				if err := s.putInSlot(ctx, req, in.ApplyTo, in.Slot, mat); err != nil {
					return nil, err
				}
				if _, err := s.ensureUVs(ctx, req, []string{in.ApplyTo}); err != nil {
					return nil, err
				}
				out["applied_to"], out["slot"] = in.ApplyTo, in.Slot
			}
		case polyhaven.Model:
			f, got, err := files.Pick("gltf", res, "gltf")
			if err != nil {
				return nil, err
			}
			p, err := c.Download(ctx, in.ID, got, in.ID+".gltf", f, prog)
			if err != nil {
				return nil, err
			}
			added, err := s.importFile(ctx, req, p)
			if err != nil {
				return nil, err
			}
			var steps []bridge.Step
			for _, o := range added {
				steps = append(steps, bridge.Set(bridge.Obj(o), provenance))
			}
			if len(steps) > 0 {
				if _, err := s.batch(ctx, req, "", steps...); err != nil {
					return nil, err
				}
			}
			out["resolution"], out["objects"] = got, added
			if in.TargetSize != 0 {
				size, err := s.scaleTo(ctx, req, added, in.TargetSize)
				if err != nil {
					return nil, err
				}
				out["size"] = size
			}
		}
		return out, nil
	})
}

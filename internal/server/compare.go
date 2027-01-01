package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg" // references are often photos or JPEG sheets
	"image/png"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/imagecap"
	"github.com/17twenty/blender-mcp/internal/imagecmp"
)

type compareIn struct {
	Reference  string  `json:"reference" jsonschema:"path to the reference image (PNG or JPEG), e.g. a turnaround sheet"`
	Region     []int   `json:"region,omitempty" jsonschema:"[x, y, width, height] in reference pixels, y down: the part of the image this camera should match, e.g. the front view of a sheet (reference_image returns one per view). Default: the whole image"`
	Camera     string  `json:"camera,omitempty" jsonschema:"camera to render from (default: the scene camera); frame it to match the region, or use reference_image's Ref cameras"`
	Engine     string  `json:"engine,omitempty" jsonschema:"render engine for this comparison only (default: the scene's)"`
	Background []int   `json:"background,omitempty" jsonschema:"[r, g, b] 0-255: the reference backdrop. Default: the median colour of the region's edge"`
	Tolerance  float64 `json:"tolerance,omitempty" jsonschema:"how far (RGB distance, 0-441) a reference pixel must be from the backdrop to count as the subject (default 30)"`
	Mask       string  `json:"mask,omitempty" jsonschema:"optional PNG the size of the reference: white where the subject is. Use when the backdrop is not flat"`
	Path       string  `json:"path,omitempty" jsonschema:"also save the full-size render-over-difference image here"`
}

// maxCompareSide bounds the render: the region is rendered at its own size,
// so a huge sheet region would be a huge, slow render.
const maxCompareSide = 2048

func (s *Server) registerCompare() {
	mcp.AddTool(s.ms, &mcp.Tool{
		Name: "blender_compare_to_reference",
		Description: "Score how well a render matches a reference image, to iterate a model towards it. " +
			"Renders from a camera at the region's size with a transparent film, then compares with that region of the reference. " +
			"Returns outline overlap (iou), colour error over the outlines (mae, 0-255), a 0-100 score, pixel counts, " +
			"bounding boxes and the centre shift (centre_shift_px: which way to move), plus an image: the render over the backdrop above a " +
			"difference map that is white where both match (darker for colour error), red where the render has extra and blue where it is missing. " +
			"For a turnaround sheet, blender_reference_image gives each view's region and a matching orthographic camera. " +
			"Use the Standard view transform for faithful colour. The scene's resolution and film settings are put back afterwards.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in compareIn) (*mcp.CallToolResult, any, error) {
		res, err := s.compareToReference(ctx, req, in)
		return res, nil, explainDrop("blender_compare_to_reference", err)
	})
}

func (s *Server) compareToReference(ctx context.Context, req *mcp.CallToolRequest, in compareIn) (*mcp.CallToolResult, error) {
	if in.Reference == "" {
		return nil, fmt.Errorf("reference is required: the image to compare with")
	}
	ref, err := loadImage(in.Reference)
	if err != nil {
		return nil, fmt.Errorf("reference: %w", err)
	}
	region := ref.Bounds().Sub(ref.Bounds().Min)
	if in.Region != nil {
		if len(in.Region) != 4 {
			return nil, fmt.Errorf("region must be [x, y, width, height], got %v", in.Region)
		}
		region = image.Rect(in.Region[0], in.Region[1], in.Region[0]+in.Region[2], in.Region[1]+in.Region[3])
	}
	crop, err := imagecmp.Crop(ref, region)
	if err != nil {
		return nil, err
	}
	w, h := region.Dx(), region.Dy()
	if w > maxCompareSide || h > maxCompareSide {
		return nil, fmt.Errorf("region is %dx%d; at most %d on a side, because it is rendered at that size", w, h, maxCompareSide)
	}

	opt := imagecmp.Options{Tolerance: in.Tolerance, Background: imagecmp.BorderColour(crop)}
	if in.Background != nil {
		if len(in.Background) != 3 {
			return nil, fmt.Errorf("background must be [r, g, b], got %v", in.Background)
		}
		for _, c := range in.Background {
			if c < 0 || c > 255 {
				return nil, fmt.Errorf("background channels are 0-255, got %v", in.Background)
			}
		}
		opt.Background = color.NRGBA{uint8(in.Background[0]), uint8(in.Background[1]), uint8(in.Background[2]), 255}
	}
	if in.Tolerance < 0 || in.Tolerance > 441 {
		return nil, fmt.Errorf("tolerance is an RGB distance, 0-441, got %g", in.Tolerance)
	}
	if in.Mask != "" {
		m, err := loadImage(in.Mask)
		if err != nil {
			return nil, fmt.Errorf("mask: %w", err)
		}
		if m.Bounds().Size() != ref.Bounds().Size() {
			return nil, fmt.Errorf("mask is %v but the reference is %v: they must match", m.Bounds().Size(), ref.Bounds().Size())
		}
		if opt.Mask, err = imagecmp.Crop(m, region); err != nil {
			return nil, err
		}
	}

	pngData, err := s.renderAt(ctx, req, in.Camera, in.Engine, w, h)
	if err != nil {
		return nil, err
	}
	rendered, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		return nil, fmt.Errorf("decoding the render: %w", err)
	}
	r, err := imagecmp.Compare(rendered, crop, opt)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, imagecmp.Stack(r.Composite, r.Diff)); err != nil {
		return nil, err
	}
	if in.Path != "" {
		if err := os.WriteFile(in.Path, buf.Bytes(), 0o644); err != nil {
			return nil, fmt.Errorf("saving %s: %w", in.Path, err)
		}
	}
	img, err := imagecap.Fit(buf.Bytes())
	if err != nil {
		return nil, err
	}
	summary := struct {
		imagecmp.Result
		Size       [2]int `json:"size"`
		Background [3]int `json:"background"`
		Image      string `json:"image"`
		Saved      string `json:"saved,omitempty"`
	}{r, [2]int{w, h}, [3]int{int(opt.Background.R), int(opt.Background.G), int(opt.Background.B)},
		"top: render over the backdrop; bottom: white match, red extra, blue missing", in.Path}
	text, err := json.Marshal(summary)
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: string(text)},
		&mcp.ImageContent{Data: img.Data, MIMEType: img.MIMEType},
	}}, nil
}

// renderAt renders a w x h PNG with a transparent film, so the outline is
// the alpha, then puts the scene's settings back however it ends.
func (s *Server) renderAt(ctx context.Context, req *mcp.CallToolRequest, camera, engine string, w, h int) ([]byte, error) {
	engine, err := renderEngine(engine)
	if err != nil {
		return nil, err
	}
	res, err := s.batch(ctx, req, "", bridge.Get(scenePath).Props(map[string]string{
		"rx":          "render.resolution_x",
		"ry":          "render.resolution_y",
		"transparent": "render.film_transparent",
	}))
	if err != nil {
		return nil, err
	}
	saved, err := decode[struct {
		RX          int  `json:"rx"`
		RY          int  `json:"ry"`
		Transparent bool `json:"transparent"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = s.batch(context.WithoutCancel(ctx), req, "", bridge.Set(scenePath, map[string]any{
			"render.resolution_x": saved.RX, "render.resolution_y": saved.RY, "render.film_transparent": saved.Transparent,
		}))
	}()
	if _, err := s.batch(ctx, req, "", bridge.Set(scenePath, map[string]any{
		"render.resolution_x": w, "render.resolution_y": h, "render.film_transparent": true,
	})); err != nil {
		return nil, err
	}
	var out captureOut
	if err := s.call(ctx, req, "render", renderIn{Camera: camera, Engine: engine, ResolutionPercentage: 100}, &out); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(out.Path)
	os.Remove(out.Path)
	return data, err
}

func loadImage(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return img, nil
}

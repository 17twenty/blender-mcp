package deform

import (
	"fmt"
	"math"
	"strings"
)

// Region is one soft region of a paint mask: the same centre, radius or
// radii, falloff and mirror as a deform Op, with a peak strength instead of
// a move.
type Region struct {
	Center   [3]float64 `json:"center" jsonschema:"[x, y, z] centre of the region, in REST-pose world space"`
	Radius   float64    `json:"radius,omitempty" jsonschema:"region radius in metres; or give radii"`
	Radii    [3]float64 `json:"radii,omitempty" jsonschema:"[rx, ry, rz]: an ellipsoidal region (world axes) instead of a sphere"`
	Falloff  string     `json:"falloff,omitempty" jsonschema:"SMOOTH (default), SPHERE, LINEAR, SHARP or CONSTANT, as in blender_soft_deform"`
	MirrorX  bool       `json:"mirror_x,omitempty" jsonschema:"also paint the region mirrored across x = 0 (both cheeks)"`
	Strength *float64   `json:"strength,omitempty" jsonschema:"the mask's value at the centre, 0-1 (default 1)"`
}

// Mask is each vertex's mask value (0-1) from regions over co (x, y, z per
// vertex): each region's falloff weight times its strength, combined by MAX
// (default; overlapping regions keep the larger) or ADD (summed, clamped
// to 1).
func Mask(co []float64, regions []Region, combine string) ([]float64, error) {
	if len(regions) == 0 {
		return nil, fmt.Errorf("regions: give at least one region")
	}
	add := false
	switch strings.ToUpper(combine) {
	case "", "MAX":
	case "ADD":
		add = true
	default:
		return nil, fmt.Errorf("combine %q: want MAX or ADD", combine)
	}
	w := make([]float64, len(co)/3)
	for i, rg := range regions {
		op := Op{Center: rg.Center, Radius: rg.Radius, Radii: rg.Radii, Falloff: rg.Falloff, MirrorX: rg.MirrorX}
		r, err := op.radii()
		if err != nil {
			return nil, fmt.Errorf("region %d: %w", i, err)
		}
		if _, err := weight(rg.Falloff, 0); err != nil {
			return nil, fmt.Errorf("region %d: %w", i, err)
		}
		k := 1.0
		if rg.Strength != nil {
			k = *rg.Strength
		}
		if k < 0 || k > 1 {
			return nil, fmt.Errorf("region %d: strength %g: want 0-1", i, k)
		}
		for j, x := range regionWeights(co, op, r) {
			if add {
				w[j] = math.Min(1, w[j]+k*x)
			} else {
				w[j] = math.Max(w[j], k*x)
			}
		}
	}
	return w, nil
}

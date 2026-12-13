package store

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// ImageSpec is the binary-free description of a product or category image.
// internal/imgsvc (a later task) renders these deterministically to SVG;
// the store validates them so bad specs never reach the database.
type ImageSpec struct {
	// Palette holds 2-5 hex colours, e.g. "#0B0F1A".
	Palette []string `json:"palette"`
	// Glyph names the silhouette to draw: headphones, laptop, phone,
	// monitor, watch, cable, speaker, keyboard, drone, camera, gamepad,
	// charger, hub, bag, mouse.
	Glyph string `json:"glyph"`
	// GradientAngle is the SVG gradient direction in degrees [0, 360).
	GradientAngle int `json:"gradient_angle"`
	// Variant picks an alternative composition (optional).
	Variant string `json:"variant,omitempty"`
}

var (
	hexColorRE  = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	glyphNameRE = regexp.MustCompile(`^[a-z0-9-]{2,24}$`)
)

// ParseImageSpec decodes and validates a raw image_spec JSON document.
// An empty string is treated as an empty (but valid) spec object.
func ParseImageSpec(raw string) (*ImageSpec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return &ImageSpec{}, nil
	}
	var spec ImageSpec
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return nil, fmt.Errorf("image spec: %w", err)
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	return &spec, nil
}

// ValidateImageSpec returns nil when raw is a valid image_spec document.
func ValidateImageSpec(raw string) error {
	_, err := ParseImageSpec(raw)
	return err
}

// Validate checks semantic constraints of an already-decoded spec.
func (s *ImageSpec) Validate() error {
	if len(s.Palette) < 2 || len(s.Palette) > 5 {
		return fmt.Errorf("image spec: palette must contain 2-5 colours, got %d", len(s.Palette))
	}
	for _, c := range s.Palette {
		if !hexColorRE.MatchString(c) {
			return fmt.Errorf("image spec: palette colour %q is not #RRGGBB", c)
		}
	}
	if !glyphNameRE.MatchString(s.Glyph) {
		return fmt.Errorf("image spec: glyph %q must match %s", s.Glyph, glyphNameRE.String())
	}
	if s.GradientAngle < 0 || s.GradientAngle >= 360 {
		return fmt.Errorf("image spec: gradient_angle %d out of range [0,360)", s.GradientAngle)
	}
	return nil
}

// MarshalImageSpec serialises a spec for storage.
func MarshalImageSpec(s *ImageSpec) (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("image spec: marshal: %w", err)
	}
	return string(b), nil
}

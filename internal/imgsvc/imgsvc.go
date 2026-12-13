// Package imgsvc renders NEXUS artwork as deterministic SVG documents.
//
// The whole visual identity of the storefront is generated here: product and
// category artwork, homepage hero compositions and brand marks are drawn as
// vector paths from a small palette, so the binary ships no binary images and
// performs no network access. Given the same Options value the renderer always
// produces byte-identical output, which makes the artwork safely cacheable
// (strong ETag, one-hour public cache) and trivially testable.
//
// Determinism rules followed throughout this package:
//   - no wall-clock time, no goroutine order, no map iteration for output;
//   - all randomness is a pure function of the input spec (FNV-1a seed);
//   - coordinates are integers, gradient directions are rounded once.
package imgsvc

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"math"
	"strconv"
	"strings"
	"sync"

	"nexus/internal/store"
)

// Kind selects the composition used for one piece of artwork.
type Kind string

// The artwork kinds. They mirror the URL families served by Handler.
const (
	KindProduct  Kind = "product"
	KindCategory Kind = "category"
	KindHero     Kind = "hero"
	KindBrand    Kind = "brand"
)

// Valid reports whether k is a known artwork kind.
func (k Kind) Valid() bool {
	switch k {
	case KindProduct, KindCategory, KindHero, KindBrand:
		return true
	}
	return false
}

// Size is an artwork canvas size in pixels.
type Size struct{ Width, Height int }

// Sizes holds the default canvas for each artwork kind.
var Sizes = map[Kind]Size{
	KindProduct:  {Width: 1200, Height: 1200},
	KindCategory: {Width: 1600, Height: 900},
	KindHero:     {Width: 1920, Height: 1080},
	KindBrand:    {Width: 256, Height: 256},
}

// maxDimension bounds the canvas so a hostile size can never exhaust memory.
const maxDimension = 4096

// Options describes one artwork rendering.
type Options struct {
	// Kind selects the composition (product, category, hero, brand).
	Kind Kind
	// Size overrides Sizes[Kind]; the zero value uses the default.
	Size Size
	// Spec carries the palette, glyph, gradient angle and variant. An empty
	// spec is filled with the deterministic defaults for the kind.
	Spec store.ImageSpec
	// Label is the human readable subject, used for the accessible title.
	Label string
	// Variant selects an alternative composition (hero variants, glyph
	// variations). Free-form; unknown values fall back to the default.
	Variant string
}

// Options key used by the render cache.
func (o Options) cacheKey() string {
	size := o.Size
	if size == (Size{}) {
		size = Sizes[o.Kind]
	}
	var b strings.Builder
	b.WriteString(string(o.Kind))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(size.Width))
	b.WriteByte('x')
	b.WriteString(strconv.Itoa(size.Height))
	b.WriteByte('|')
	// The variant lives on the spec after normalisation, so keying on it covers
	// both the Options.Variant and Spec.Variant spellings.
	b.WriteString(o.Spec.Variant)
	b.WriteByte('|')
	b.WriteString(o.Label)
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(o.Spec.GradientAngle))
	b.WriteByte('|')
	b.WriteString(o.Spec.Glyph)
	b.WriteByte('|')
	b.WriteString(strings.Join(o.Spec.Palette, ","))
	return b.String()
}

// Render draws the artwork described by o and returns the SVG document.
func Render(o Options) ([]byte, error) {
	o = normalise(o)
	if err := o.Spec.Validate(); err != nil {
		return nil, fmt.Errorf("imgsvc: %w", err)
	}
	if o.Size == (Size{}) {
		o.Size = Sizes[o.Kind]
	}
	if err := validateSize(o.Size); err != nil {
		return nil, err
	}

	if cached, ok := cacheGet(o.cacheKey()); ok {
		return append([]byte(nil), cached...), nil
	}

	var doc document
	doc.init(o)
	doc.build()
	out := doc.bytes()

	cachePut(o.cacheKey(), out)
	return append([]byte(nil), out...), nil
}

// ETag returns the strong entity tag for a rendered document.
func ETag(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:10]) + `"`
}

// normalise fills in the defaults so every downstream stage sees a complete,
// validated description. It never mutates the caller's slice.
func normalise(o Options) Options {
	kind := o.Kind
	if !kind.Valid() {
		kind = KindProduct
	}
	o.Kind = kind

	palette := append([]string(nil), o.Spec.Palette...)
	palette = normalisePalette(palette)
	o.Spec.Palette = palette

	glyph := strings.ToLower(strings.TrimSpace(o.Spec.Glyph))
	if glyph == "" {
		glyph = defaultGlyphFor[kind]
	}
	o.Spec.Glyph = glyph

	if o.Spec.GradientAngle < 0 || o.Spec.GradientAngle >= 360 {
		o.Spec.GradientAngle = ((o.Spec.GradientAngle % 360) + 360) % 360
	}
	if o.Spec.Variant == "" {
		o.Spec.Variant = o.Variant
	}
	o.Variant = strings.ToLower(strings.TrimSpace(o.Variant))
	o.Label = strings.TrimSpace(o.Label)
	return o
}

// defaultPalette is the fallback palette per kind; index 0 is always the
// darkest shade so the vignette reads correctly.
var defaultPalette = map[Kind][]string{
	KindProduct:  {"#0B0F1A", "#16213E", "#7DD3FC", "#E8E8EE"},
	KindCategory: {"#0A0E14", "#1B2A4A", "#A78BFA", "#E8E8EE"},
	KindHero:     {"#07090F", "#121A2E", "#7DD3FC", "#F472B6"},
	KindBrand:    {"#0B0F1A", "#1F2937", "#7DD3FC", "#E8E8EE"},
}

// defaultGlyphFor is the fallback silhouette per kind.
var defaultGlyphFor = map[Kind]string{
	KindProduct:  "device",
	KindCategory: "device",
	KindHero:     "device",
	KindBrand:    "mark",
}

// normalisePalette guarantees 2-5 valid colours, darkest first.
func normalisePalette(in []string) []string {
	out := make([]string, 0, 4)
	for _, c := range in {
		c = strings.ToLower(strings.TrimSpace(c))
		if len(c) == 7 && c[0] == '#' && isHex(c[1:]) {
			out = append(out, c)
		}
	}
	for _, def := range defaultPalette[KindProduct] {
		if len(out) >= 2 {
			break
		}
		out = append(out, def)
	}
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return len(s) > 0
}

func validateSize(s Size) error {
	if s.Width < 1 || s.Height < 1 || s.Width > maxDimension || s.Height > maxDimension {
		return fmt.Errorf("imgsvc: canvas %dx%d out of range 1..%d", s.Width, s.Height, maxDimension)
	}
	return nil
}

// seed derives a stable pseudo-random seed from the spec so compositions can
// vary per product without ever varying between renders.
func seed(spec store.ImageSpec) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(spec.Glyph))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(spec.Variant))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strconv.Itoa(spec.GradientAngle)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.Join(spec.Palette, "|")))
	return h.Sum64()
}

// lcg is a tiny deterministic generator; used instead of math/rand so the
// output never depends on global state.
type lcg struct{ state uint64 }

func newLCG(s uint64) *lcg {
	if s == 0 {
		s = 0x9E3779B97F4A7C15
	}
	return &lcg{state: s}
}

// next returns a pseudo-random value in [0, n).
func (r *lcg) next(n int) int {
	if n <= 1 {
		return 0
	}
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return int((r.state >> 33) % uint64(n))
}

// between returns a pseudo-random float in [lo, hi).
func (r *lcg) between(lo, hi float64) float64 {
	r.state = r.state*6364136223846793005 + 1442695040888963407
	f := float64(r.state>>11) / float64(uint64(1)<<53)
	return lo + f*(hi-lo)
}

// gradientVector converts a gradient angle in degrees into user-space
// start/end points across the canvas diagonal. Angle 0 points right and the
// angle grows clockwise, matching CSS conventions closely enough.
func gradientVector(angle int, w, h int) (x1, y1, x2, y2 int) {
	rad := float64(angle) * math.Pi / 180
	cx, cy := float64(w)/2, float64(h)/2
	radius := math.Hypot(float64(w), float64(h)) / 2
	dx, dy := math.Cos(rad)*radius, math.Sin(rad)*radius
	return int(math.Round(cx - dx)), int(math.Round(cy - dy)),
		int(math.Round(cx + dx)), int(math.Round(cy + dy))
}

// ---------------------------------------------------------------------------
// Render cache
// ---------------------------------------------------------------------------

// renderCache keeps rendered documents in memory. Artwork is immutable for a
// given spec, so a plain key/value cache with FIFO eviction is enough; it
// removes the (small) cost of re-rendering popular cards on every request.
var renderCache = struct {
	sync.Mutex
	m    map[string][]byte
	fifo []string
}{m: map[string][]byte{}}

// cacheLimit bounds the number of cached documents.
const cacheLimit = 512

func cacheGet(key string) ([]byte, bool) {
	renderCache.Lock()
	defer renderCache.Unlock()
	v, ok := renderCache.m[key]
	return v, ok
}

func cachePut(key string, data []byte) {
	renderCache.Lock()
	defer renderCache.Unlock()
	if _, exists := renderCache.m[key]; !exists {
		renderCache.fifo = append(renderCache.fifo, key)
	}
	for len(renderCache.fifo) > cacheLimit {
		victim := renderCache.fifo[0]
		renderCache.fifo = renderCache.fifo[1:]
		delete(renderCache.m, victim)
	}
	renderCache.m[key] = append([]byte(nil), data...)
}

// CacheStats reports the render cache occupancy (diagnostics and tests).
func CacheStats() (entries, limit int) {
	renderCache.Lock()
	defer renderCache.Unlock()
	return len(renderCache.m), cacheLimit
}

// ClearCache empties the render cache (tests).
func ClearCache() {
	renderCache.Lock()
	defer renderCache.Unlock()
	renderCache.m = map[string][]byte{}
	renderCache.fifo = nil
}

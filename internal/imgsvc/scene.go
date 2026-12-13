package imgsvc

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// document accumulates one SVG rendering.
type document struct {
	o   Options
	w   int
	h   int
	pal palette
	rng *lcg
	b   bytes.Buffer
}

// palette is the resolved colour set: darkest first, accent colours last.
type palette struct {
	dark   string
	mid    string
	accent string
	light  string
}

func (d *document) init(o Options) {
	d.o = o
	d.w = o.Size.Width
	d.h = o.Size.Height
	d.pal = resolvePalette(o.Spec.Palette)
	d.rng = newLCG(seed(o.Spec))
}

func (d *document) bytes() []byte { return d.b.Bytes() }

func (d *document) line(f string, args ...any) { fmt.Fprintf(&d.b, f, args...) }

// resolvePalette maps the raw palette onto the named slots.
func resolvePalette(in []string) palette {
	p := normalisePalette(in)
	pal := palette{
		dark:   p[0],
		mid:    p[1],
		accent: p[len(p)-1],
		light:  p[len(p)-1],
	}
	switch len(p) {
	case 3:
		pal.accent = p[1]
		pal.light = p[2]
	case 4:
		pal.mid = p[1]
		pal.accent = p[2]
		pal.light = p[3]
	case 5:
		pal.mid = p[1]
		pal.accent = p[2]
		pal.light = p[4]
	}
	if pal.accent == pal.mid {
		pal.accent = pal.light
	}
	return pal
}

// build renders the full document for the configured kind.
func (d *document) build() {
	d.header()
	d.defs()
	d.background()
	d.overlays()

	switch d.o.Kind {
	case KindBrand:
		d.brandMark()
	case KindHero:
		d.heroComposition()
	default:
		d.productStage()
	}

	d.grain()
	d.vignette()
	d.frame()
	d.footer()
}

// header writes the XML prologue and the opening <svg> element.
func (d *document) header() {
	label := d.o.Label
	if label == "" {
		switch d.o.Kind {
		case KindCategory:
			label = "Category artwork"
		case KindHero:
			label = "NEXUS hero artwork"
		case KindBrand:
			label = "Brand mark"
		default:
			label = "Product artwork"
		}
	}
	d.line("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	d.line("<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"%d\" height=\"%d\" "+
		"viewBox=\"0 0 %d %d\" fill=\"none\" role=\"img\" aria-labelledby=\"nx-title\">\n",
		d.w, d.h, d.w, d.h)
	d.line("<title id=\"nx-title\">%s</title>\n", escapeXML(label))
	d.line("<desc>Deterministic NEXUS artwork, glyph %s.</desc>\n", escapeXML(d.o.Spec.Glyph))
}

func (d *document) footer() { d.line("</svg>\n") }

// defs writes the gradients, patterns and filters used by the composition.
func (d *document) defs() {
	d.line("<defs>\n")

	// Background gradient follows the spec angle.
	x1, y1, x2, y2 := gradientVector(d.o.Spec.GradientAngle, d.w, d.h)
	d.line("<linearGradient id=\"nx-bg\" gradientUnits=\"userSpaceOnUse\" x1=\"%d\" y1=\"%d\" x2=\"%d\" y2=\"%d\">\n",
		x1, y1, x2, y2)
	d.line("<stop offset=\"0\" stop-color=\"%s\"/>\n", d.pal.dark)
	d.line("<stop offset=\"0.55\" stop-color=\"%s\"/>\n", d.pal.mid)
	d.line("<stop offset=\"1\" stop-color=\"%s\"/>\n", d.pal.dark)
	d.line("</linearGradient>\n")

	// Accent glow behind the subject.
	gx, gy := d.w/2, int(float64(d.h)*0.46)
	d.line("<radialGradient id=\"nx-glow\" gradientUnits=\"userSpaceOnUse\" cx=\"%d\" cy=\"%d\" r=\"%d\">\n",
		gx, gy, int(float64(d.w)*0.62))
	d.line("<stop offset=\"0\" stop-color=\"%s\" stop-opacity=\"0.5\"/>\n", d.pal.accent)
	d.line("<stop offset=\"0.45\" stop-color=\"%s\" stop-opacity=\"0.16\"/>\n", d.pal.accent)
	d.line("<stop offset=\"1\" stop-color=\"%s\" stop-opacity=\"0\"/>\n", d.pal.dark)
	d.line("</radialGradient>\n")

	// Subject fill: a diagonal light-to-accent gradient with a metallic sheen.
	sx1, sy1, sx2, sy2 := gradientVector((d.o.Spec.GradientAngle+115)%360, d.w, d.h)
	d.line("<linearGradient id=\"nx-subject\" gradientUnits=\"userSpaceOnUse\" x1=\"%d\" y1=\"%d\" x2=\"%d\" y2=\"%d\">\n",
		sx1, sy1, sx2, sy2)
	d.line("<stop offset=\"0\" stop-color=\"%s\"/>\n", d.pal.light)
	d.line("<stop offset=\"0.38\" stop-color=\"%s\"/>\n", d.pal.accent)
	d.line("<stop offset=\"0.72\" stop-color=\"%s\"/>\n", d.pal.mid)
	d.line("<stop offset=\"1\" stop-color=\"%s\"/>\n", d.pal.light)
	d.line("</linearGradient>\n")

	// Reflection band under the subject.
	d.line("<linearGradient id=\"nx-reflect\" gradientUnits=\"userSpaceOnUse\" x1=\"0\" y1=\"%d\" x2=\"0\" y2=\"%d\">\n",
		int(float64(d.h)*0.86), d.h)
	d.line("<stop offset=\"0\" stop-color=\"%s\" stop-opacity=\"0.3\"/>\n", d.pal.accent)
	d.line("<stop offset=\"1\" stop-color=\"%s\" stop-opacity=\"0\"/>\n", d.pal.dark)
	d.line("</linearGradient>\n")

	// Vignette: transparent centre, dark corners.
	r := int(math.Hypot(float64(d.w), float64(d.h)) / 2)
	d.line("<radialGradient id=\"nx-vignette\" gradientUnits=\"userSpaceOnUse\" cx=\"%d\" cy=\"%d\" r=\"%d\">\n",
		d.w/2, d.h/2, r)
	d.line("<stop offset=\"0.55\" stop-color=\"#000000\" stop-opacity=\"0\"/>\n")
	d.line("<stop offset=\"1\" stop-color=\"#000000\" stop-opacity=\"0.62\"/>\n")
	d.line("</radialGradient>\n")

	// Fine grid: a signature of the NEXUS visual language.
	cell := gridCell(d.w)
	d.line("<pattern id=\"nx-grid\" width=\"%d\" height=\"%d\" patternUnits=\"userSpaceOnUse\">\n", cell, cell)
	d.line("<path d=\"M%d 0H0V%d\" fill=\"none\" stroke=\"%s\" stroke-opacity=\"0.16\" stroke-width=\"1\"/>\n",
		cell, cell, d.pal.light)
	d.line("</pattern>\n")

	// Coarse grid used for hero horizon planes.
	big := cell * 6
	d.line("<pattern id=\"nx-grid-wide\" width=\"%d\" height=\"%d\" patternUnits=\"userSpaceOnUse\">\n", big, big)
	d.line("<path d=\"M%d 0H0V%d\" fill=\"none\" stroke=\"%s\" stroke-opacity=\"0.12\" stroke-width=\"1\"/>\n",
		big, big, d.pal.light)
	d.line("</pattern>\n")

	// Film grain: a fixed seed keeps the noise identical between renders.
	d.line("<filter id=\"nx-grain\" x=\"0\" y=\"0\" width=\"100%%\" height=\"100%%\">\n")
	d.line("<feTurbulence type=\"fractalNoise\" baseFrequency=\"0.85\" numOctaves=\"2\" seed=\"%d\" stitchTiles=\"stitch\"/>\n",
		int(seed(d.o.Spec)%1000))
	d.line("<feColorMatrix type=\"saturate\" values=\"0\"/>\n")
	d.line("</filter>\n")

	// Soft blur used for glows and contact shadows.
	d.line("<filter id=\"nx-blur\" x=\"-30%%\" y=\"-30%%\" width=\"160%%\" height=\"160%%\">\n")
	d.line("<feGaussianBlur stdDeviation=\"%d\"/>\n", maxInt(4, d.w/120))
	d.line("</filter>\n")

	d.line("<filter id=\"nx-shadow\" x=\"-40%%\" y=\"-40%%\" width=\"180%%\" height=\"180%%\">\n")
	d.line("<feDropShadow dx=\"0\" dy=\"%d\" stdDeviation=\"%d\" flood-color=\"#000000\" flood-opacity=\"0.55\"/>\n",
		maxInt(6, d.h/90), maxInt(8, d.h/60))
	d.line("</filter>\n")

	d.line("</defs>\n")
}

// background paints the base colour, the diagonal gradient and the glow.
func (d *document) background() {
	d.line("<rect width=\"%d\" height=\"%d\" fill=\"%s\"/>\n", d.w, d.h, d.pal.dark)
	d.line("<rect width=\"%d\" height=\"%d\" fill=\"url(#nx-bg)\"/>\n", d.w, d.h)
	d.line("<rect width=\"%d\" height=\"%d\" fill=\"url(#nx-glow)\"/>\n", d.w, d.h)
}

// overlays paints the grid, the horizon and the accent light bars.
func (d *document) overlays() {
	d.line("<rect width=\"%d\" height=\"%d\" fill=\"url(#nx-grid)\" opacity=\"0.3\"/>\n", d.w, d.h)

	// Horizon glow: a wide, soft ellipse in the lower third.
	hz := int(float64(d.h) * 0.78)
	d.line("<ellipse cx=\"%d\" cy=\"%d\" rx=\"%d\" ry=\"%d\" fill=\"%s\" opacity=\"0.12\" filter=\"url(#nx-blur)\"/>\n",
		d.w/2, hz, int(float64(d.w)*0.44), maxInt(8, d.h/22), d.pal.accent)

	// Two thin light bars, deterministically placed, add depth.
	for i := 0; i < 2; i++ {
		y := d.rng.between(0.12, 0.7)
		x := d.rng.between(0.05, 0.75)
		wid := d.rng.between(0.12, 0.4)
		d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"2\" fill=\"%s\" opacity=\"0.26\"/>\n",
			int(float64(d.w)*x), int(float64(d.h)*y), int(float64(d.w)*wid), d.pal.light)
	}
}

// productStage composes product and category artwork: a centred subject on a
// lit plinth with a soft reflection.
func (d *document) productStage() {
	scale := float64(d.h) / 1200.0
	if d.o.Kind == KindCategory {
		scale *= 0.86
	}
	box := int(float64(d.h) * 0.62)
	cx, cy := d.w/2, int(float64(d.h)*0.47)

	// Plinth: an ellipse that grounds the subject.
	d.line("<ellipse cx=\"%d\" cy=\"%d\" rx=\"%d\" ry=\"%d\" fill=\"%s\" opacity=\"0.22\" filter=\"url(#nx-blur)\"/>\n",
		cx, cy+box/2+int(24*scale), int(float64(box)*0.42), maxInt(6, int(float64(box)*0.06)), d.pal.accent)

	// Orbit rings behind the subject; category art gets an extra ring.
	rings := 1
	if d.o.Kind == KindCategory {
		rings = 2
	}
	for i := 0; i < rings; i++ {
		r := box/2 + int(float64(box)*(0.22+0.16*float64(i)))
		d.line("<circle cx=\"%d\" cy=\"%d\" r=\"%d\" fill=\"none\" stroke=\"%s\" stroke-opacity=\"%s\" stroke-width=\"%d\"/>\n",
			cx, cy, r, d.pal.light, opacityFor(0.14-0.05*float64(i)), maxInt(1, int(2*scale)))
	}

	d.subject(cx, cy, box)

	// Reflection band along the bottom edge.
	top := int(float64(d.h) * 0.86)
	d.line("<rect x=\"0\" y=\"%d\" width=\"%d\" height=\"%d\" fill=\"url(#nx-reflect)\"/>\n", top, d.w, d.h-top)
}

// subject draws the glyph centred on (cx, cy) inside a box of the given size.
// Glyphs are authored on a 200x200 grid, so the transform maps that grid onto
// the box.
func (d *document) subject(cx, cy, box int) {
	g := lookupGlyph(d.o.Spec.Glyph)
	d.line("<g transform=\"translate(%d %d) scale(%s) translate(-100 -100)\" filter=\"url(#nx-shadow)\">\n",
		cx, cy, strconv.FormatFloat(float64(box)/200.0, 'f', 5, 64))
	g.draw(d)
	d.line("</g>\n")
}

// grain applies the film noise overlay.
func (d *document) grain() {
	d.line("<rect width=\"%d\" height=\"%d\" filter=\"url(#nx-grain)\" opacity=\"0.055\"/>\n", d.w, d.h)
}

// vignette darkens the corners.
func (d *document) vignette() {
	d.line("<rect width=\"%d\" height=\"%d\" fill=\"url(#nx-vignette)\"/>\n", d.w, d.h)
}

// frame draws the cinematic hairline border and corner ticks.
func (d *document) frame() {
	if d.o.Kind == KindBrand {
		return // the mark carries its own geometry
	}
	inset := maxInt(8, d.w/100)
	d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" fill=\"none\" stroke=\"%s\" stroke-opacity=\"0.14\" stroke-width=\"1\"/>\n",
		inset, inset, d.w-2*inset, d.h-2*inset, d.pal.light)
	tick := maxInt(12, d.w/40)
	stroke := maxInt(1, d.w/600)
	pts := [][4]int{
		{inset, inset, 1, 1},
		{d.w - inset, inset, -1, 1},
		{inset, d.h - inset, 1, -1},
		{d.w - inset, d.h - inset, -1, -1},
	}
	for _, p := range pts {
		d.line("<path d=\"M%d %d h%d M%d %d v%d\" stroke=\"%s\" stroke-opacity=\"0.35\" stroke-width=\"%d\" fill=\"none\"/>\n",
			p[0], p[1], p[2]*tick, p[0], p[1], p[3]*tick, d.pal.accent, stroke)
	}
}

// gridCell picks a grid pitch that scales with the canvas.
func gridCell(w int) int {
	cell := w / 30
	if cell < 12 {
		cell = 12
	}
	return cell
}

// opacityFor renders a small float as a fixed-precision SVG opacity.
func opacityFor(f float64) string {
	if f < 0 {
		f = 0
	}
	if f > 1 {
		f = 1
	}
	return strconv.FormatFloat(f, 'f', 3, 64)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// escapeXML escapes text for inclusion in an SVG document.
func escapeXML(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

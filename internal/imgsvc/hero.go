package imgsvc

import (
	"math"
	"strconv"
	"strings"
)

// HeroVariants lists the homepage hero compositions accepted by
// /img/hero/{variant}.svg.
var HeroVariants = []string{"primary", "aurora", "spotlight", "orbit", "showcase"}

// HeroVariant reports whether v is a supported hero composition.
func HeroVariant(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, name := range HeroVariants {
		if name == v {
			return true
		}
	}
	return false
}

// glyphAt draws a named glyph centred on (cx, cy) inside a box of size.
func (d *document) glyphAt(cx, cy, box int, name, opacity string) {
	g := lookupGlyph(name)
	d.line("<g transform=\"translate(%d %d) scale(%s) translate(-100 -100)\"%s%s>\n",
		cx, cy, strconv.FormatFloat(float64(box)/200.0, 'f', 5, 64),
		opacityAttr(opacity), ` filter="url(#nx-shadow)"`)
	g.draw(d)
	d.line("</g>\n")
}

// heroComposition dispatches on the variant.
func (d *document) heroComposition() {
	switch d.o.Variant {
	case "aurora":
		d.heroAurora()
	case "spotlight":
		d.heroSpotlight()
	case "orbit":
		d.heroOrbit()
	case "showcase":
		d.heroShowcase()
	default:
		d.heroPrimary()
	}
}

// heroPrimary is the default: a three-device arrangement over a lit stage.
func (d *document) heroPrimary() {
	base := int(float64(d.h) * 0.34)
	cx, cy := int(float64(d.w)*0.62), int(float64(d.h)*0.52)

	// Stage floor.
	d.line("<ellipse cx=\"%d\" cy=\"%d\" rx=\"%d\" ry=\"%d\" fill=\"%s\" opacity=\"0.2\" filter=\"url(#nx-blur)\"/>\n",
		cx, cy+base, int(float64(d.w)*0.24), maxInt(10, d.h/14), d.pal.accent)

	// Back devices, then the hero device on top.
	d.glyphAt(cx-int(float64(base)*0.78), cy-int(float64(base)*0.16), int(float64(base)*0.72), "laptop", "0.75")
	d.glyphAt(cx+int(float64(base)*0.82), cy-int(float64(base)*0.05), int(float64(base)*0.6), "phone", "0.8")
	d.glyphAt(cx, cy, base, "headphones", "")

	// Light sweep across the composition.
	d.line("<path d=\"M0 %d L%d 0 L%d 0 L0 %d Z\" fill=\"%s\" opacity=\"0.07\"/>\n",
		d.h, d.w/2, d.w, d.h/2, d.pal.light)
}

// heroAurora paints sweeping ribbons behind a single silhouette.
func (d *document) heroAurora() {
	for i := 0; i < 4; i++ {
		y := int(float64(d.h) * (0.2 + 0.16*float64(i)))
		amp := int(float64(d.h) * (0.12 + 0.05*float64(i)))
		d.line("<path d=\"M0 %d C %d %d, %d %d, %d %d S %d %d, %d %d\" fill=\"none\" stroke=\"%s\" "+
			"stroke-width=\"%d\" stroke-opacity=\"%s\" stroke-linecap=\"round\"/>\n",
			y, d.w/4, y-amp, d.w/2, y+amp, d.w*3/4, y-amp/2,
			d.w*9/10, y+amp/3, d.w, y,
			d.pal.accent, maxInt(6, d.h/60), opacityFor(0.34-0.07*float64(i)))
	}
	box := int(float64(d.h) * 0.5)
	d.glyphAt(int(float64(d.w)*0.5), int(float64(d.h)*0.55), box, "speaker", "")
}

// heroSpotlight drops a cone of light onto a product on a plinth.
func (d *document) heroSpotlight() {
	cx := int(float64(d.w) * 0.5)
	top, bottom := -int(float64(d.h)*0.1), int(float64(d.h)*0.82)
	d.line("<path d=\"M%d %d L%d %d L%d %d Z\" fill=\"%s\" opacity=\"0.16\"/>\n",
		cx, top, cx-int(float64(d.w)*0.22), bottom, cx+int(float64(d.w)*0.22), bottom, d.pal.light)
	d.line("<ellipse cx=\"%d\" cy=\"%d\" rx=\"%d\" ry=\"%d\" fill=\"%s\" opacity=\"0.28\" filter=\"url(#nx-blur)\"/>\n",
		cx, bottom, int(float64(d.w)*0.2), maxInt(10, d.h/18), d.pal.accent)
	box := int(float64(d.h) * 0.46)
	d.glyphAt(cx, int(float64(d.h)*0.56), box, "camera", "")
}

// heroOrbit rings the subject with orbital paths and satellites.
func (d *document) heroOrbit() {
	cx, cy := int(float64(d.w)*0.5), int(float64(d.h)*0.5)
	for i := 0; i < 3; i++ {
		rx := int(float64(d.w) * (0.16 + 0.09*float64(i)))
		ry := int(float64(d.h) * (0.1 + 0.06*float64(i)))
		d.line("<ellipse cx=\"%d\" cy=\"%d\" rx=\"%d\" ry=\"%d\" fill=\"none\" stroke=\"%s\" "+
			"stroke-opacity=\"%s\" stroke-width=\"%d\"/>\n",
			cx, cy, rx, ry, d.pal.light, opacityFor(0.22-0.05*float64(i)), maxInt(1, d.h/540))
		// Satellite on the ring, angle fixed by the index.
		ang := float64(i*137) * math.Pi / 180
		sx := cx + int(float64(rx)*math.Cos(ang))
		sy := cy + int(float64(ry)*math.Sin(ang))
		d.disc(sx, sy, maxInt(4, d.h/90), d.pal.accent, "0.9")
	}
	box := int(float64(d.h) * 0.4)
	d.glyphAt(cx, cy, box, "watch", "")
}

// heroShowcase lays out four product cards, as a storefront wall would.
func (d *document) heroShowcase() {
	names := []string{"headphones", "laptop", "phone", "monitor"}
	cards := 4
	gap := int(float64(d.w) * 0.02)
	cardW := (d.w - gap*(cards+1)) / cards
	cardH := int(float64(cardW) * 1.1)
	top := (d.h - cardH) / 2
	for i, name := range names {
		x := gap + i*(cardW+gap)
		d.panel(x, top, cardW, cardH, maxInt(8, cardW/14), d.pal.mid, "0.85")
		d.panel(x, top, cardW, cardH, maxInt(8, cardW/14), "none", "0")
		d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" rx=\"%d\" fill=\"none\" stroke=\"%s\" stroke-opacity=\"0.25\"/>\n",
			x, top, cardW, cardH, maxInt(8, cardW/14), d.pal.light)
		d.glyphAt(x+cardW/2, top+cardH/2, int(float64(cardW)*0.55), name, "")
		d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"4\" rx=\"2\" fill=\"%s\" opacity=\"0.4\"/>\n",
			x+cardW/8, top+cardH-maxInt(16, cardH/12), cardW/2, d.pal.accent)
	}
}

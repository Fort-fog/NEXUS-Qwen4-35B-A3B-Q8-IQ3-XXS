package imgsvc

import (
	"strconv"
	"strings"
)

// brandMark draws the deterministic logo mark used for brand chips and
// supplier rows. The geometry is a pure function of the brand name, so the
// same brand always renders the same mark.
func (d *document) brandMark() {
	name := strings.TrimSpace(d.o.Label)
	if name == "" {
		name = "NEXUS"
	}
	s := seed(d.o.Spec)
	initials := initialsOf(name)

	// Badge: rounded square with a gradient border.
	pad := d.w / 16
	size := d.w - 2*pad
	radius := size / 4
	d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" rx=\"%d\" fill=\"%s\"/>\n",
		pad, pad, size, size, radius, d.pal.mid)
	d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" rx=\"%d\" fill=\"%s\" opacity=\"0.6\"/>\n",
		pad, pad, size, size, radius, "url(#nx-bg)")
	d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" rx=\"%d\" fill=\"none\" stroke=\"url(#nx-subject)\" stroke-width=\"%d\"/>\n",
		pad, pad, size, size, radius, maxInt(2, d.w/64))

	// Geometric accent chosen from the brand hash.
	switch int(s % 3) {
	case 0:
		d.ring(d.w/2, int(float64(d.h)*0.36), d.w/7, maxInt(2, d.w/64), d.pal.accent, "0.75")
	case 1:
		c := d.w / 2
		y := int(float64(d.h) * 0.26)
		r := d.w / 9
		d.shape("M" + strconv.Itoa(c) + " " + strconv.Itoa(y-r) + " L" + strconv.Itoa(c+r) + " " + strconv.Itoa(y+r) +
			" L" + strconv.Itoa(c-r) + " " + strconv.Itoa(y+r) + " Z")
	default:
		x := d.w / 4
		y := int(float64(d.h) * 0.2)
		d.panel(x, y, d.w/2, maxInt(3, d.w/40), maxInt(2, d.w/64), d.pal.accent, "0.8")
	}

	// Monogram.
	fontSize := int(float64(d.h) * 0.3)
	d.line("<text x=\"%d\" y=\"%d\" text-anchor=\"middle\" font-family=\"Inter, Helvetica Neue, Arial, sans-serif\" "+
		"font-size=\"%d\" font-weight=\"700\" letter-spacing=\"%d\" fill=\"%s\">%s</text>\n",
		d.w/2, int(float64(d.h)*0.72), fontSize, maxInt(0, d.w/64), d.pal.light, escapeXML(initials))

	// Baseline rule under the monogram.
	d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" rx=\"%d\" fill=\"%s\" opacity=\"0.7\"/>\n",
		d.w/2-d.w/8, int(float64(d.h)*0.78), d.w/4, maxInt(2, d.w/64), maxInt(1, d.w/128), d.pal.accent)
}

// initialsOf derives a 1-2 character monogram from a brand name.
func initialsOf(name string) string {
	fields := strings.Fields(strings.TrimSpace(name))
	if len(fields) == 0 {
		return "?"
	}
	if len(fields) == 1 {
		runes := []rune(fields[0])
		if len(runes) >= 2 {
			return strings.ToUpper(string(runes[:2]))
		}
		return strings.ToUpper(string(runes))
	}
	var b strings.Builder
	for _, f := range fields[:2] {
		r := []rune(f)
		if len(r) > 0 {
			b.WriteRune([]rune(strings.ToUpper(string(r[0])))[0])
		}
	}
	out := b.String()
	if out == "" {
		return "?"
	}
	return out
}

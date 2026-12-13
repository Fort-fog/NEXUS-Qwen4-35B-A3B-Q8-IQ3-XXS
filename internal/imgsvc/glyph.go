package imgsvc

import (
	"strconv"
	"strings"
)

// glyph is one silhouette renderer. Every renderer draws inside a 200x200 box
// with (100, 100) at its centre; document.subject maps that box onto the
// canvas, so glyph authors never need to know the output size.
type glyph struct {
	name string
	draw func(*document)
}

// Glyphs lists the supported silhouette names (the aliases resolve to these).
var Glyphs = []string{
	"headphones", "laptop", "phone", "monitor", "watch", "speaker",
	"keyboard", "drone", "camera", "earbuds", "soundbar", "ring",
	"mouse", "cable", "charger", "hub", "bag", "gamepad", "device",
}

var glyphRegistry = map[string]glyph{}

// aliases map the extra names accepted by the seed catalogue onto a renderer.
var glyphAliases = map[string]string{
	"ultrawide":    "monitor",
	"band":         "watch",
	"smartwatch":   "watch",
	"headset":      "headphones",
	"buds":         "earbuds",
	"tv":           "monitor",
	"display":      "monitor",
	"tracker":      "watch",
	"wearable":     "watch",
	"speaker-mini": "speaker",
}

func register(name string, draw func(*document)) {
	glyphRegistry[name] = glyph{name: name, draw: draw}
}

func init() {
	register("headphones", drawHeadphones)
	register("laptop", drawLaptop)
	register("phone", drawPhone)
	register("monitor", drawMonitor)
	register("watch", drawWatch)
	register("speaker", drawSpeaker)
	register("keyboard", drawKeyboard)
	register("drone", drawDrone)
	register("camera", drawCamera)
	register("earbuds", drawEarbuds)
	register("soundbar", drawSoundbar)
	register("ring", drawRing)
	register("mouse", drawMouse)
	register("cable", drawCable)
	register("charger", drawCharger)
	register("hub", drawHub)
	register("bag", drawBag)
	register("gamepad", drawGamepad)
	register("device", drawDevice)
}

// lookupGlyph resolves a glyph name, falling back to the generic device.
func lookupGlyph(name string) glyph {
	name = strings.ToLower(strings.TrimSpace(name))
	if target, ok := glyphAliases[name]; ok {
		name = target
	}
	if g, ok := glyphRegistry[name]; ok {
		return g
	}
	return glyphRegistry["device"]
}

// ---------------------------------------------------------------------------
// drawing helpers
// ---------------------------------------------------------------------------

const (
	subjectFill   = "url(#nx-subject)"
	detailStroke  = "#05070C"
	highlightFill = "#FFFFFF"
)

// shape paints a filled vector path with the subject gradient.
func (d *document) shape(path string) {
	d.line("<path d=\"%s\" fill=\"%s\"/>\n", path, subjectFill)
}

// panel paints a filled rounded rectangle.
func (d *document) panel(x, y, w, h, r int, fill string, opacity string) {
	d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" rx=\"%d\" fill=\"%s\"%s/>\n",
		x, y, w, h, r, fill, opacityAttr(opacity))
}

// disc paints a filled circle.
func (d *document) disc(cx, cy, r int, fill string, opacity string) {
	d.line("<circle cx=\"%d\" cy=\"%d\" r=\"%d\" fill=\"%s\"%s/>\n",
		cx, cy, r, fill, opacityAttr(opacity))
}

// ring strokes a circle.
func (d *document) ring(cx, cy, r, width int, stroke string, opacity string) {
	d.line("<circle cx=\"%d\" cy=\"%d\" r=\"%d\" fill=\"none\" stroke=\"%s\" stroke-width=\"%d\"%s/>\n",
		cx, cy, r, stroke, width, opacityAttr(opacity))
}

// strokePath strokes an open vector path.
func (d *document) strokePath(path string, width int, stroke string, opacity string) {
	d.line("<path d=\"%s\" fill=\"none\" stroke=\"%s\" stroke-width=\"%d\" stroke-linecap=\"round\"%s/>\n",
		path, stroke, width, opacityAttr(opacity))
}

// sheen adds a soft highlight streak over a subject area.
func (d *document) sheen(x, y, w, h int) {
	d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" rx=\"%d\" fill=\"%s\" opacity=\"0.18\"/>\n",
		x, y, w, h, minInt(h/2, 12), highlightFill)
}

func opacityAttr(o string) string {
	if o == "" {
		return ""
	}
	return " opacity=\"" + o + "\""
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ---------------------------------------------------------------------------
// glyphs
// ---------------------------------------------------------------------------

func drawHeadphones(d *document) {
	// Headband.
	d.strokePath("M42 118 V96 A58 58 0 0 1 158 96 V118", 15, subjectFill, "")
	d.strokePath("M50 116 V98 A50 50 0 0 1 150 98", 4, highlightFill, "0.28")
	// Yokes.
	d.panel(38, 108, 10, 22, 5, subjectFill, "")
	d.panel(152, 108, 10, 22, 5, subjectFill, "")
	// Ear cups.
	d.panel(20, 112, 42, 66, 20, subjectFill, "")
	d.panel(138, 112, 42, 66, 20, subjectFill, "")
	d.disc(41, 145, 13, detailStroke, "0.55")
	d.disc(159, 145, 13, detailStroke, "0.55")
	d.ring(41, 145, 17, 2, highlightFill, "0.3")
	d.ring(159, 145, 17, 2, highlightFill, "0.3")
	d.sheen(26, 120, 14, 34)
}

func drawLaptop(d *document) {
	// Lid and screen.
	d.panel(44, 40, 112, 78, 8, subjectFill, "")
	d.panel(52, 48, 96, 62, 4, detailStroke, "0.72")
	d.line("<rect x=\"52\" y=\"48\" width=\"96\" height=\"22\" fill=\"%s\" opacity=\"0.14\"/>\n", highlightFill)
	// Deck.
	d.shape("M26 124 H174 L186 148 H14 Z")
	d.panel(14, 148, 172, 8, 4, subjectFill, "0.75")
	// Trackpad and keyboard hint.
	d.panel(84, 132, 32, 12, 3, detailStroke, "0.35")
	for i := 0; i < 5; i++ {
		d.line("<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"3\" rx=\"1\" fill=\"%s\" opacity=\"0.22\"/>\n",
			46, 128-i*0, 108, highlightFill)
		break
	}
	d.sheen(56, 52, 40, 12)
}

func drawPhone(d *document) {
	d.panel(66, 22, 68, 156, 18, subjectFill, "")
	d.panel(72, 30, 56, 140, 13, detailStroke, "0.78")
	d.panel(88, 34, 24, 6, 3, detailStroke, "0.9")
	d.disc(120, 37, 3, detailStroke, "0.85")
	// Screen content: two app rows and a glow.
	d.line("<rect x=\"72\" y=\"30\" width=\"56\" height=\"44\" fill=\"%s\" opacity=\"0.16\"/>\n", highlightFill)
	for i := 0; i < 3; i++ {
		d.panel(78, 96+i*18, 44, 10, 5, highlightFill, "0.16")
	}
	d.panel(134, 60, 3, 26, 2, subjectFill, "0.8")
	d.sheen(78, 36, 18, 40)
}

func drawMonitor(d *document) {
	d.panel(20, 34, 160, 100, 10, subjectFill, "")
	d.panel(28, 42, 144, 84, 6, detailStroke, "0.74")
	d.line("<rect x=\"28\" y=\"42\" width=\"144\" height=\"28\" fill=\"%s\" opacity=\"0.14\"/>\n", highlightFill)
	d.panel(90, 134, 20, 28, 4, subjectFill, "")
	d.panel(60, 160, 80, 12, 6, subjectFill, "")
	d.ring(100, 84, 24, 3, highlightFill, "0.22")
	d.sheen(36, 48, 44, 12)
}

func drawWatch(d *document) {
	// Straps.
	d.panel(78, 8, 44, 56, 14, subjectFill, "0.8")
	d.panel(78, 136, 44, 56, 14, subjectFill, "0.8")
	// Case and dial.
	d.panel(58, 50, 84, 100, 26, subjectFill, "")
	d.disc(100, 100, 30, detailStroke, "0.82")
	d.ring(100, 100, 30, 3, highlightFill, "0.28")
	// Hands.
	d.strokePath("M100 100 V82", 4, highlightFill, "0.85")
	d.strokePath("M100 100 L114 108", 3, highlightFill, "0.7")
	d.disc(100, 100, 3, highlightFill, "0.9")
	// Crown.
	d.panel(142, 88, 8, 18, 4, subjectFill, "")
	d.sheen(70, 60, 16, 30)
}

func drawSpeaker(d *document) {
	d.panel(60, 16, 80, 168, 18, subjectFill, "")
	d.panel(68, 24, 64, 152, 14, detailStroke, "0.4")
	d.disc(100, 126, 28, detailStroke, "0.75")
	d.ring(100, 126, 28, 3, highlightFill, "0.3")
	d.disc(100, 126, 10, highlightFill, "0.25")
	d.disc(100, 58, 15, detailStroke, "0.75")
	d.ring(100, 58, 15, 2, highlightFill, "0.25")
	d.panel(84, 164, 32, 5, 3, highlightFill, "0.25")
	d.sheen(70, 30, 12, 60)
}

func drawKeyboard(d *document) {
	d.panel(14, 62, 172, 76, 12, subjectFill, "")
	// Key matrix: deterministic rows with a space bar on the bottom row.
	rows := []int{12, 11, 10, 4}
	y := 72
	for r, count := range rows {
		x := 22
		keyW, gap := 11, 3
		if count == 4 {
			// Space bar row.
			d.panel(x, y, 96, 10, 3, detailStroke, "0.55")
			d.panel(x+102, y, 12, 10, 3, detailStroke, "0.55")
			d.panel(x+120, y, 12, 10, 3, detailStroke, "0.55")
			d.panel(x+138, y, 12, 10, 3, detailStroke, "0.55")
		} else {
			for i := 0; i < count; i++ {
				d.panel(x, y, keyW, 10, 3, detailStroke, "0.55")
				x += keyW + gap
			}
		}
		y += 15
		_ = r
	}
	d.strokePath("M30 138 H170", 2, highlightFill, "0.2")
	d.sheen(22, 66, 60, 10)
}

func drawDrone(d *document) {
	// Arms.
	for _, a := range [][4]int{{40, 62}, {160, 62}, {40, 146}, {160, 146}} {
		d.strokePath("M100 104 L"+strconv.Itoa(a[0])+" "+strconv.Itoa(a[1]), 7, subjectFill, "")
	}
	// Rotors.
	for _, a := range [][2]int{{40, 62}, {160, 62}, {40, 146}, {160, 146}} {
		d.line("<ellipse cx=\"%d\" cy=\"%d\" rx=\"34\" ry=\"7\" fill=\"%s\" opacity=\"0.35\"/>\n", a[0], a[1], subjectFill)
		d.disc(a[0], a[1], 7, detailStroke, "0.7")
	}
	// Body and gimbal camera.
	d.panel(74, 86, 52, 32, 12, subjectFill, "")
	d.disc(100, 122, 9, detailStroke, "0.75")
	d.ring(100, 122, 9, 2, highlightFill, "0.4")
	d.panel(84, 92, 32, 6, 3, highlightFill, "0.28")
}

func drawCamera(d *document) {
	d.panel(100, 40, 44, 22, 6, subjectFill, "")
	d.panel(20, 56, 160, 96, 16, subjectFill, "")
	d.panel(24, 96, 30, 56, 10, detailStroke, "0.35")
	d.disc(108, 104, 38, detailStroke, "0.72")
	d.ring(108, 104, 38, 4, highlightFill, "0.3")
	d.disc(108, 104, 24, detailStroke, "0.9")
	d.disc(96, 92, 8, highlightFill, "0.35")
	d.panel(146, 68, 22, 10, 4, highlightFill, "0.35")
	d.disc(48, 74, 6, highlightFill, "0.4")
	d.sheen(30, 62, 40, 10)
}

func drawEarbuds(d *document) {
	// Left bud.
	d.disc(70, 78, 28, subjectFill, "")
	d.panel(60, 96, 22, 66, 11, subjectFill, "")
	d.disc(70, 78, 15, detailStroke, "0.55")
	d.disc(70, 78, 6, highlightFill, "0.35")
	// Right bud, mirrored.
	d.disc(130, 78, 28, subjectFill, "")
	d.panel(118, 96, 22, 66, 11, subjectFill, "")
	d.disc(130, 78, 15, detailStroke, "0.55")
	d.disc(130, 78, 6, highlightFill, "0.35")
	// Charging contacts.
	d.panel(64, 150, 14, 4, 2, highlightFill, "0.4")
	d.panel(122, 150, 14, 4, 2, highlightFill, "0.4")
	d.sheen(56, 58, 14, 24)
}

func drawSoundbar(d *document) {
	d.panel(10, 84, 180, 40, 20, subjectFill, "")
	d.panel(18, 92, 164, 24, 12, detailStroke, "0.45")
	for i := 0; i < 6; i++ {
		d.disc(38+i*25, 104, 7, highlightFill, "0.2")
	}
	d.panel(70, 128, 60, 6, 3, highlightFill, "0.25")
	d.strokePath("M30 140 H170", 3, subjectFill, "0.35")
}

func drawRing(d *document) {
	d.ring(100, 108, 52, 18, subjectFill, "")
	d.ring(100, 108, 52, 3, highlightFill, "0.3")
	// Gem.
	d.shape("M100 34 L120 54 L100 74 L80 54 Z")
	d.disc(100, 54, 5, highlightFill, "0.45")
}

func drawMouse(d *document) {
	d.panel(62, 34, 76, 132, 38, subjectFill, "")
	d.panel(70, 42, 60, 54, 26, detailStroke, "0.4")
	d.panel(96, 52, 8, 24, 4, highlightFill, "0.5")
	d.strokePath("M100 96 V150", 2, highlightFill, "0.25")
	d.sheen(76, 46, 16, 30)
}

func drawCable(d *document) {
	d.strokePath("M40 40 C 130 60, 40 120, 140 150", 12, subjectFill, "")
	d.strokePath("M40 40 C 130 60, 40 120, 140 150", 3, highlightFill, "0.3")
	d.panel(24, 22, 34, 26, 6, subjectFill, "")
	d.panel(130, 148, 46, 22, 8, subjectFill, "")
	d.panel(140, 154, 26, 10, 4, detailStroke, "0.6")
}

func drawCharger(d *document) {
	// Brick.
	d.panel(52, 60, 96, 88, 18, subjectFill, "")
	d.panel(62, 72, 76, 40, 10, detailStroke, "0.45")
	// Prongs.
	d.panel(74, 34, 12, 26, 4, subjectFill, "")
	d.panel(114, 34, 12, 26, 4, subjectFill, "")
	// Cable.
	d.strokePath("M100 148 C 100 176, 160 172, 176 150", 9, subjectFill, "")
	d.disc(100, 84, 5, highlightFill, "0.5")
	d.sheen(64, 78, 14, 26)
}

func drawHub(d *document) {
	d.panel(24, 78, 152, 44, 14, subjectFill, "")
	for i := 0; i < 5; i++ {
		d.panel(40+i*26, 90, 16, 20, 4, detailStroke, "0.6")
	}
	d.strokePath("M176 100 H 196", 6, subjectFill, "")
	d.panel(88, 122, 24, 8, 4, highlightFill, "0.3")
	d.sheen(34, 84, 40, 10)
}

func drawBag(d *document) {
	// Handle.
	d.strokePath("M74 62 A26 26 0 0 1 126 62", 10, subjectFill, "")
	// Body.
	d.shape("M40 66 H160 L150 168 H50 Z")
	d.panel(78, 96, 44, 26, 6, detailStroke, "0.45")
	d.strokePath("M56 78 H144", 3, highlightFill, "0.25")
}

func drawGamepad(d *document) {
	d.panel(34, 74, 132, 60, 30, subjectFill, "")
	d.panel(24, 88, 46, 46, 23, subjectFill, "")
	d.panel(130, 88, 46, 46, 23, subjectFill, "")
	// D-pad and buttons.
	d.panel(52, 100, 8, 22, 2, detailStroke, "0.6")
	d.panel(45, 107, 22, 8, 2, detailStroke, "0.6")
	d.disc(148, 104, 6, detailStroke, "0.6")
	d.disc(160, 116, 6, detailStroke, "0.6")
	d.disc(136, 116, 6, detailStroke, "0.6")
	d.sheen(60, 80, 40, 10)
}

// drawDevice is the fallback silhouette: an abstract slab that reads as a
// premium gadget without claiming to be any specific product.
func drawDevice(d *document) {
	d.panel(46, 30, 108, 140, 22, subjectFill, "")
	d.panel(56, 42, 88, 104, 12, detailStroke, "0.6")
	d.disc(100, 158, 6, highlightFill, "0.4")
	d.ring(100, 94, 26, 3, highlightFill, "0.22")
	d.sheen(62, 50, 20, 34)
}

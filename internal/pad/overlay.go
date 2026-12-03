package pad

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"
)

// OverlayName is the picture's file name, next to the overlay config.
const OverlayName = "overlay.png"

// KeyboardOverlayName is the keyboard pad's picture (KeyboardLayout).
const KeyboardOverlayName = "overlay-keyboard.png"

// BlankOverlayName is the empty picture shown while the on-screen controls are hidden.
const BlankOverlayName = "overlay-blank.png"

// OverlayCfg is RetroArch's overlay config for the picture: display only (no descs), full screen.
// pngPath is the picture's path; RetroArch reads a relative one from the config's folder.
// The second overlay is the keyboard pad and the third an empty picture (the controls hidden):
// RetroArch's OVERLAY_NEXT steps round them. first turns the ring so that overlay comes first: RetroArch
// shows the first one each time it loads them (at its start and for every game), so the overlay that
// should show is up without a switch, however long a slow board takes to load it.
func OverlayCfg(pngPath, keyboardPNG, blankPNG string, first int) string {
	pics := []string{pngPath, keyboardPNG, blankPNG}
	var b strings.Builder
	b.WriteString("overlays = 3\n")
	for i := range pics {
		fmt.Fprintf(&b, "overlay%d_overlay = \"%s\"\noverlay%d_full_screen = true\noverlay%d_descs = 0\n",
			i, pics[((first%3+3)%3+i)%3], i, i)
	}
	return b.String()
}

// BlankPNG is a fully transparent picture, for the hidden controls.
func BlankPNG() ([]byte, error) {
	var b bytes.Buffer
	err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 8, 8)))
	return b.Bytes(), err
}

var (
	fill    = color.NRGBA{255, 255, 255, 40}
	outline = color.NRGBA{255, 255, 255, 220}
)

// PNG draws the layout on a transparent w x h picture: semi-transparent white fills, outlines and
// simple glyphs.
func PNG(w, h int) ([]byte, error) { return draw(Layout, w, h) }

// KeyboardPNG draws KeyboardLayout.
func KeyboardPNG(w, h int) ([]byte, error) { return draw(KeyboardLayout, w, h) }

func draw(layout []Control, w, h int) ([]byte, error) {
	if w < 64 || h < 64 || w > 4096 || h > 4096 {
		return nil, fmt.Errorf("pad: picture size %dx%d", w, h)
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	d := &canvas{img: img, t: math.Max(2, float64(h)/200)}
	fw, fh := float64(w), float64(h)
	for _, c := range layout {
		switch c.Shape {
		case Rect:
			x0, y0, x1, y1 := c.X*fw, c.Y*fh, (c.X+c.W)*fw, (c.Y+c.H)*fh
			d.roundRect(x0, y0, x1, y1, (y1-y0)/4)
			d.label(c.Button, (x0+x1)/2, (y0+y1)/2, (y1-y0)*0.55)
		case Circle:
			cx, cy, r := c.X*fw, c.Y*fh, c.R*fh
			d.disc(cx, cy, r)
			d.label(c.Button, cx, cy, r*0.9)
		case DPad:
			cx, cy, r := c.X*fw, c.Y*fh, c.R*fh
			d.disc(cx, cy, r)
			for _, v := range [][2]float64{{0, -1}, {0, 1}, {-1, 0}, {1, 0}} {
				d.arrow(cx+v[0]*r*0.62, cy+v[1]*r*0.62, v[0], v[1], r*0.22)
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type canvas struct {
	img *image.NRGBA
	t   float64 // line thickness
}

// shade draws col over the pixel if it is stronger (keeps antialiasing simple: no blending of fills
// over outlines).
func (c *canvas) set(x, y int, col color.NRGBA) {
	if !image.Pt(x, y).In(c.img.Rect) {
		return
	}
	if c.img.NRGBAAt(x, y).A < col.A {
		c.img.SetNRGBA(x, y, col)
	}
}

// each calls f for every pixel of the box around the shape.
func (c *canvas) each(x0, y0, x1, y1 float64, f func(x, y int, px, py float64)) {
	for y := int(y0) - 1; y <= int(y1)+1; y++ {
		for x := int(x0) - 1; x <= int(x1)+1; x++ {
			f(x, y, float64(x)+0.5, float64(y)+0.5)
		}
	}
}

func (c *canvas) disc(cx, cy, r float64) {
	c.each(cx-r, cy-r, cx+r, cy+r, func(x, y int, px, py float64) {
		d := math.Hypot(px-cx, py-cy)
		switch {
		case d > r:
		case d > r-c.t:
			c.set(x, y, outline)
		default:
			c.set(x, y, fill)
		}
	})
}

func (c *canvas) roundRect(x0, y0, x1, y1, rad float64) {
	c.each(x0, y0, x1, y1, func(x, y int, px, py float64) {
		if px < x0 || px > x1 || py < y0 || py > y1 {
			return
		}
		// Distance outside the inner rectangle, for rounded corners.
		dx := math.Max(math.Max(x0+rad-px, px-(x1-rad)), 0)
		dy := math.Max(math.Max(y0+rad-py, py-(y1-rad)), 0)
		d := math.Hypot(dx, dy)
		switch {
		case d > rad:
		case d > rad-c.t, px < x0+c.t, px > x1-c.t, py < y0+c.t, py > y1-c.t:
			c.set(x, y, outline)
		default:
			c.set(x, y, fill)
		}
	})
}

// line draws a thick segment.
func (c *canvas) line(x0, y0, x1, y1 float64) {
	hw := c.t / 2
	c.each(math.Min(x0, x1)-hw, math.Min(y0, y1)-hw, math.Max(x0, x1)+hw, math.Max(y0, y1)+hw, func(x, y int, px, py float64) {
		vx, vy := x1-x0, y1-y0
		l2 := vx*vx + vy*vy
		t := 0.0
		if l2 > 0 {
			t = math.Max(0, math.Min(1, ((px-x0)*vx+(py-y0)*vy)/l2))
		}
		if math.Hypot(px-(x0+t*vx), py-(y0+t*vy)) <= hw {
			c.set(x, y, outline)
		}
	})
}

// arrow draws a filled triangle at (cx, cy) pointing along (dx, dy) of size s.
func (c *canvas) arrow(cx, cy, dx, dy, s float64) {
	tip := [2]float64{cx + dx*s, cy + dy*s}
	bx, by := cx-dx*s*0.6, cy-dy*s*0.6
	px, py := -dy, dx // perpendicular
	p1 := [2]float64{bx + px*s, by + py*s}
	p2 := [2]float64{bx - px*s, by - py*s}
	c.each(cx-2*s, cy-2*s, cx+2*s, cy+2*s, func(x, y int, qx, qy float64) {
		if inTriangle(qx, qy, tip, p1, p2) {
			c.set(x, y, outline)
		}
	})
}

func inTriangle(x, y float64, a, b, c [2]float64) bool {
	s := func(p, q, r [2]float64) float64 { return (p[0]-r[0])*(q[1]-r[1]) - (q[0]-r[0])*(p[1]-r[1]) }
	p := [2]float64{x, y}
	d1, d2, d3 := s(p, a, b), s(p, b, c), s(p, c, a)
	neg := d1 < 0 || d2 < 0 || d3 < 0
	pos := d1 > 0 || d2 > 0 || d3 > 0
	return !(neg && pos)
}

// Strokes of the glyphs, on a 0..1 box (x right, y down); each is a polyline.
var glyphs = map[Button][][][2]float64{
	A: {{{0, 1}, {0.5, 0}, {1, 1}}, {{0.2, 0.65}, {0.8, 0.65}}},
	B: {{{0, 0}, {0, 1}, {0.7, 1}, {1, 0.8}, {1, 0.6}, {0.7, 0.5}, {0, 0.5}}, {{0.7, 0.5}, {0.9, 0.3}, {0.9, 0.15}, {0.7, 0}, {0, 0}}},
	X: {{{0, 0}, {1, 1}}, {{1, 0}, {0, 1}}},
	Y: {{{0, 0}, {0.5, 0.5}, {1, 0}}, {{0.5, 0.5}, {0.5, 1}}},
	L: {{{0, 0}, {0, 1}, {1, 1}}},
	R: {{{0, 1}, {0, 0}, {0.8, 0}, {1, 0.2}, {1, 0.35}, {0.8, 0.55}, {0, 0.55}}, {{0.5, 0.55}, {1, 1}}},
	// Start: a triangle; Select: two bars; Menu: three bars.
	Start:  {{{0.15, 0}, {0.15, 1}, {0.95, 0.5}, {0.15, 0}}},
	Select: {{{0, 0.25}, {1, 0.25}}, {{0, 0.75}, {1, 0.75}}},
	Menu:   {{{0, 0}, {1, 0}}, {{0, 0.5}, {1, 0.5}}, {{0, 1}, {1, 1}}},
}

// label draws the glyph of b centered at (cx, cy), about s tall.
func (c *canvas) label(b Button, cx, cy, s float64) {
	g := glyphs[b]
	wide := s * 0.6
	if b == Select || b == Menu || b == Start {
		wide = s * 0.8
	}
	for _, poly := range g {
		for i := 1; i < len(poly); i++ {
			c.line(cx+(poly[i-1][0]-0.5)*wide, cy+(poly[i-1][1]-0.5)*s, cx+(poly[i][0]-0.5)*wide, cy+(poly[i][1]-0.5)*s)
		}
	}
}

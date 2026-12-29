package screen

import "math"

type color uint32 // 0xRRGGBB

// mix blends b over a with the given share (0..1) of b.
func mix(a, b color, share float32) color {
	return blend(a, b, uint32(share*255+0.5))
}

func blend(a, b color, alpha uint32) color {
	alpha += alpha >> 7 // 0..256
	rb := (uint32(a)&0xFF00FF*(256-alpha) + uint32(b)&0xFF00FF*alpha) >> 8 & 0xFF00FF
	g := (uint32(a)&0x00FF00*(256-alpha) + uint32(b)&0x00FF00*alpha) >> 8 & 0x00FF00
	return color(rb | g)
}

type rect struct{ x, y, w, h int }

// canvas is the picture in normal memory. Finished parts are copied to the
// display, so a half-drawn screen is never visible.
type canvas struct {
	w, h int
	pix  []color
}

func newCanvas(w, h int) *canvas { return &canvas{w: w, h: h, pix: make([]color, w*h)} }

func (c *canvas) clip(r rect) rect {
	x2, y2 := min(r.x+r.w, c.w), min(r.y+r.h, c.h)
	r.x, r.y = max(r.x, 0), max(r.y, 0)
	r.w, r.h = max(x2-r.x, 0), max(y2-r.y, 0)
	return r
}

func (c *canvas) fill(r rect, col color) {
	r = c.clip(r)
	for y := r.y; y < r.y+r.h; y++ {
		row := c.pix[y*c.w+r.x : y*c.w+r.x+r.w]
		for i := range row {
			row[i] = col
		}
	}
}

// round fills a rectangle with rounded corners.
func (c *canvas) round(r rect, radius int, col color) {
	radius = min(radius, r.w/2, r.h/2)
	c.fill(rect{r.x + radius, r.y, r.w - 2*radius, r.h}, col)
	c.fill(rect{r.x, r.y + radius, radius, r.h - 2*radius}, col)
	c.fill(rect{r.x + r.w - radius, r.y + radius, radius, r.h - 2*radius}, col)
	for dy := 0; dy < radius; dy++ {
		for dx := 0; dx < radius; dx++ {
			fx, fy := float64(radius-dx)-0.5, float64(radius-dy)-0.5
			a := float64(radius) - math.Sqrt(fx*fx+fy*fy) + 0.5
			if a <= 0 {
				continue
			}
			alpha := uint32(min(a, 1) * 255)
			x2, y2 := r.x+r.w-1-dx, r.y+r.h-1-dy
			for _, p := range [4][2]int{{r.x + dx, r.y + dy}, {x2, r.y + dy}, {r.x + dx, y2}, {x2, y2}} {
				c.dot(p[0], p[1], col, alpha)
			}
		}
	}
}

// box is a rounded rectangle with a border.
func (c *canvas) box(r rect, radius, line int, fill, border color) {
	c.round(r, radius, border)
	c.round(rect{r.x + line, r.y + line, r.w - 2*line, r.h - 2*line}, radius-line, fill)
}

func (c *canvas) dot(x, y int, col color, alpha uint32) {
	if x >= 0 && y >= 0 && x < c.w && y < c.h {
		p := &c.pix[y*c.w+x]
		*p = blend(*p, col, alpha)
	}
}

func (c *canvas) mask(m []uint8, x, y, w, h int, col color) {
	for j := 0; j < h; j++ {
		for i := 0; i < w; i++ {
			if a := m[j*w+i]; a != 0 {
				c.dot(x+i, y+j, col, uint32(a))
			}
		}
	}
}

// text draws s with its baseline at y and returns the x position after it.
func (c *canvas) text(f *font, size, x, y int, s string, col color) int {
	pen := float32(x)
	for _, r := range s {
		g := f.glyph(r, size)
		c.mask(g.mask, int(pen+0.5)+g.x, y+g.y, g.w, g.h, col)
		pen += g.advance
	}
	return int(ceil(pen))
}

func (c *canvas) textRight(f *font, size, right, y int, s string, col color) {
	c.text(f, size, right-f.width(s, size), y, s, col)
}

// fit shortens s with an ellipsis so that it is at most width pixels wide.
func fit(f *font, size int, s string, width int) string {
	if f.width(s, size) <= width {
		return s
	}
	room := float32(width) - f.glyph('…', size).advance
	var w float32
	for i, r := range s {
		w += f.glyph(r, size).advance
		if w > room {
			if i == 0 {
				return ""
			}
			return s[:i] + "…"
		}
	}
	return s
}

// stroke draws connected line segments of the given width.
func (c *canvas) stroke(area rect, width float32, col color, lines ...[]point) {
	r := newRaster(area.w, area.h)
	for _, l := range lines {
		for i := 1; i < len(l); i++ {
			a, b := l[i-1], l[i]
			dx, dy := b.x-a.x, b.y-a.y
			n := float32(math.Hypot(float64(dx), float64(dy)))
			if n == 0 {
				continue
			}
			nx, ny := -dy/n*width/2, dx/n*width/2
			ex, ey := dx/n*width/4, dy/n*width/4 // overlap the joints a little
			r.contour([]point{
				{a.x + nx - ex, a.y + ny - ey, true}, {b.x + nx + ex, b.y + ny + ey, true},
				{b.x - nx + ex, b.y - ny + ey, true}, {a.x - nx - ex, a.y - ny - ey, true},
			}, 0, 0)
		}
	}
	c.mask(r.mask(), area.x, area.y, area.w, area.h, col)
}

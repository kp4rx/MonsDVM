package screen

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"math"
)

// Go fonts by Bigelow & Holmes, BSD-3-Clause (LICENSES/Go-Fonts-BSD-3-Clause.txt).
var (
	//go:embed fonts/Go-Regular.ttf
	regularTTF []byte
	//go:embed fonts/Go-Bold.ttf
	boldTTF []byte
	//go:embed fonts/Go-Mono-Bold.ttf
	monoTTF []byte
)

// font reads the outlines of a TrueType font. Only what the embedded fonts
// need is supported: glyf outlines and a format 4 character map.
type font struct {
	glyf, loca, hmtx, cmap []byte
	unitsPerEm             float32
	numHMetrics            int
	longLoca               bool
	cache                  map[glyphKey]*glyph
}

type glyphKey struct {
	size int
	r    rune
}

// glyph is an 8-bit coverage mask. x and y place its top left corner relative
// to the pen position on the baseline.
type glyph struct {
	x, y, w, h int
	mask       []uint8
	advance    float32
}

func u16(b []byte, i int) int { return int(binary.BigEndian.Uint16(b[i:])) }
func i16(b []byte, i int) int { return int(int16(binary.BigEndian.Uint16(b[i:]))) }
func u32(b []byte, i int) int { return int(binary.BigEndian.Uint32(b[i:])) }

func parseFont(d []byte) (*font, error) {
	tables := map[string][]byte{}
	for i := 0; i < u16(d, 4); i++ {
		rec := d[12+16*i:]
		off, n := u32(rec, 8), u32(rec, 12)
		tables[string(rec[:4])] = d[off : off+n]
	}
	f := &font{
		glyf: tables["glyf"], loca: tables["loca"], hmtx: tables["hmtx"],
		unitsPerEm:  float32(u16(tables["head"], 18)),
		longLoca:    i16(tables["head"], 50) != 0,
		numHMetrics: u16(tables["hhea"], 34),
		cache:       map[glyphKey]*glyph{},
	}
	cm := tables["cmap"]
	for i := 0; i < u16(cm, 2); i++ {
		if sub := cm[u32(cm, 4+8*i+4):]; u16(sub, 0) == 4 {
			f.cmap = sub
			return f, nil
		}
	}
	return nil, errors.New("font has no format 4 character map")
}

func mustFont(d []byte) *font {
	f, err := parseFont(d)
	if err != nil {
		panic(err)
	}
	return f
}

// index returns the glyph number of r, or 0 when the font lacks it.
func (f *font) index(r rune) int {
	if r > 0xFFFF {
		return 0
	}
	c, segX2 := int(r), u16(f.cmap, 6)
	for i := 0; i < segX2; i += 2 {
		if c > u16(f.cmap, 14+i) {
			continue
		}
		start := u16(f.cmap, 16+segX2+i)
		if c < start {
			return 0
		}
		delta := u16(f.cmap, 16+2*segX2+i)
		pos := 16 + 3*segX2 + i
		ro := u16(f.cmap, pos)
		if ro == 0 {
			return (c + delta) & 0xFFFF
		}
		if g := u16(f.cmap, pos+ro+2*(c-start)); g != 0 {
			return (g + delta) & 0xFFFF
		}
		return 0
	}
	return 0
}

func (f *font) glyphData(g int) []byte {
	if f.longLoca {
		return f.glyf[u32(f.loca, 4*g):u32(f.loca, 4*g+4)]
	}
	return f.glyf[2*u16(f.loca, 2*g) : 2*u16(f.loca, 2*g+2)]
}

type point struct {
	x, y float32
	on   bool
}

// contours returns the outline of glyph g in font units.
func (f *font) contours(g, depth int) [][]point {
	d := f.glyphData(g)
	if len(d) < 10 || depth > 5 {
		return nil
	}
	if n := i16(d, 0); n >= 0 {
		return simpleContours(d, n)
	}
	var out [][]point
	for p := 10; ; {
		flags, sub := u16(d, p), u16(d, p+2)
		p += 4
		var dx, dy float32
		if flags&1 != 0 {
			dx, dy = float32(i16(d, p)), float32(i16(d, p+2))
			p += 4
		} else {
			dx, dy = float32(int8(d[p])), float32(int8(d[p+1]))
			p += 2
		}
		a, b, c, e := float32(1), float32(0), float32(0), float32(1)
		f2 := func(i int) float32 { return float32(i16(d, i)) / 16384 }
		switch {
		case flags&0x08 != 0:
			a = f2(p)
			e = a
			p += 2
		case flags&0x40 != 0:
			a, e = f2(p), f2(p+2)
			p += 4
		case flags&0x80 != 0:
			a, b, c, e = f2(p), f2(p+2), f2(p+4), f2(p+6)
			p += 8
		}
		for _, ct := range f.contours(sub, depth+1) {
			moved := make([]point, len(ct))
			for i, q := range ct {
				moved[i] = point{a*q.x + c*q.y + dx, b*q.x + e*q.y + dy, q.on}
			}
			out = append(out, moved)
		}
		if flags&0x20 == 0 {
			return out
		}
	}
}

func simpleContours(d []byte, n int) [][]point {
	if n == 0 {
		return nil
	}
	ends := make([]int, n)
	for i := range ends {
		ends[i] = u16(d, 10+2*i)
	}
	total := ends[n-1] + 1
	p := 10 + 2*n
	p += 2 + u16(d, p) // skip hinting instructions
	flags := make([]byte, 0, total)
	for len(flags) < total {
		fl := d[p]
		p++
		flags = append(flags, fl)
		if fl&8 != 0 {
			for k := int(d[p]); k > 0; k-- {
				flags = append(flags, fl)
			}
			p++
		}
	}
	coords := func(short, same byte) []float32 {
		out := make([]float32, total)
		v := 0
		for i := range out {
			switch fl := flags[i]; {
			case fl&short != 0:
				if fl&same != 0 {
					v += int(d[p])
				} else {
					v -= int(d[p])
				}
				p++
			case fl&same == 0:
				v += i16(d, p)
				p += 2
			}
			out[i] = float32(v)
		}
		return out
	}
	xs := coords(2, 16)
	ys := coords(4, 32)
	out := make([][]point, 0, n)
	start := 0
	for _, e := range ends {
		c := make([]point, 0, e-start+1)
		for i := start; i <= e; i++ {
			c = append(c, point{xs[i], ys[i], flags[i]&1 != 0})
		}
		out = append(out, c)
		start = e + 1
	}
	return out
}

// glyph renders r at the given pixel size, once.
func (f *font) glyph(r rune, size int) *glyph {
	key := glyphKey{size, r}
	if g := f.cache[key]; g != nil {
		return g
	}
	idx := f.index(r)
	if idx == 0 && r != '?' {
		return f.glyph('?', size)
	}
	scale := float32(size) / f.unitsPerEm
	m := idx
	if m >= f.numHMetrics {
		m = f.numHMetrics - 1
	}
	g := &glyph{advance: float32(u16(f.hmtx, 4*m)) * scale}
	cts := f.contours(idx, 0)
	minX, minY := float32(math.MaxFloat32), float32(math.MaxFloat32)
	maxX, maxY := -minX, -minY
	for _, c := range cts {
		for i := range c {
			c[i].x *= scale
			c[i].y *= -scale
			minX, maxX = min(minX, c[i].x), max(maxX, c[i].x)
			minY, maxY = min(minY, c[i].y), max(maxY, c[i].y)
		}
	}
	if minX < maxX && minY < maxY {
		g.x, g.y = int(floor(minX)), int(floor(minY))
		ra := newRaster(int(ceil(maxX))-g.x, int(ceil(maxY))-g.y)
		for _, c := range cts {
			ra.contour(c, float32(-g.x), float32(-g.y))
		}
		g.w, g.h, g.mask = ra.w, ra.h, ra.mask()
	}
	f.cache[key] = g
	return g
}

func (f *font) width(s string, size int) int {
	var w float32
	for _, r := range s {
		w += f.glyph(r, size).advance
	}
	return int(ceil(w))
}

func floor(v float32) float32 { return float32(math.Floor(float64(v))) }
func ceil(v float32) float32  { return float32(math.Ceil(float64(v))) }

// raster turns closed outlines into anti-aliased coverage. Each cell holds the
// change in signed area from its left neighbour, so a running sum over a row
// gives the coverage.
type raster struct {
	w, h, stride int
	acc          []float32
}

func newRaster(w, h int) *raster {
	return &raster{w: w, h: h, stride: w + 2, acc: make([]float32, (w+2)*h)}
}

func (r *raster) contour(c []point, dx, dy float32) {
	n := len(c)
	if n < 2 {
		return
	}
	mid := func(a, b point) point { return point{(a.x + b.x) / 2, (a.y + b.y) / 2, true} }
	start, first := c[0], 1
	if !start.on {
		if c[n-1].on {
			start, first = c[n-1], 0
		} else {
			start, first = mid(c[0], c[n-1]), 0
		}
	}
	pen := start
	line := func(to point) {
		r.line(pen.x+dx, pen.y+dy, to.x+dx, to.y+dy)
		pen = to
	}
	quad := func(ctl, to point) {
		from := pen
		steps := 2 + int(math.Sqrt(math.Abs(float64(from.x-2*ctl.x+to.x))+math.Abs(float64(from.y-2*ctl.y+to.y))))
		for i := 1; i <= steps; i++ {
			t := float32(i) / float32(steps)
			u := 1 - t
			line(point{u*u*from.x + 2*u*t*ctl.x + t*t*to.x, u*u*from.y + 2*u*t*ctl.y + t*t*to.y, true})
		}
	}
	var ctl *point
	for i := first; i < n; i++ {
		p := c[i]
		switch {
		case p.on && ctl != nil:
			quad(*ctl, p)
			ctl = nil
		case p.on:
			line(p)
		case ctl != nil:
			quad(*ctl, mid(*ctl, p))
			ctl = &p
		default:
			ctl = &p
		}
	}
	if ctl != nil {
		quad(*ctl, start)
	} else {
		line(start)
	}
}

// line adds one edge. x must lie within 0..w; y is clipped.
func (r *raster) line(x0, y0, x1, y1 float32) {
	if y0 == y1 {
		return
	}
	dir := float32(1)
	if y0 > y1 {
		x0, y0, x1, y1, dir = x1, y1, x0, y0, -1
	}
	slope := (x1 - x0) / (y1 - y0)
	x := x0
	if y0 < 0 {
		x -= y0 * slope
	}
	limit := float32(r.w)
	for y := max(0, int(y0)); y < min(r.h, int(ceil(y1))); y++ {
		dy := min(float32(y+1), y1) - max(float32(y), y0)
		next := x + slope*dy
		d := dy * dir
		xa, xb := max(0, min(x, next)), min(limit, max(x, next))
		x = next
		xa, xb = min(xa, limit), max(xb, 0)
		row := r.acc[y*r.stride : (y+1)*r.stride]
		i, end := int(xa), int(ceil(xb))
		if end <= i+1 {
			m := (xa+xb)/2 - float32(i)
			row[i] += d * (1 - m)
			row[i+1] += d * m
			continue
		}
		// The edge crosses several cells: spread its area over them.
		s := d / (xb - xa)
		prev := float32(0)
		for k := i; k < end; k++ {
			l, rt := max(xa, float32(k)), min(xb, float32(k+1))
			// Covered area right of the edge within cell k.
			a := s * ((rt-l)*(float32(k+1)-(l+rt)/2) + (l - xa))
			row[k] += a - prev
			prev = a
		}
		row[end] += d - prev
	}
}

func (r *raster) mask() []uint8 {
	out := make([]uint8, r.w*r.h)
	for y := 0; y < r.h; y++ {
		var sum float32
		for x := 0; x < r.w; x++ {
			sum += r.acc[y*r.stride+x]
			v := sum
			if v < 0 {
				v = -v
			}
			out[y*r.w+x] = uint8(min(v, 1)*255 + 0.5)
		}
	}
	return out
}

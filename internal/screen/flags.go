package screen

import (
	"embed"
	"image"
	"image/png"
	"strings"
)

// Flags from flag-icons by Panayiotis Lipiridis, MIT (LICENSES/flag-icons-MIT.txt),
// converted to 64×48 PNG and named by ISO 3166-1 code.
//
//go:embed flags/*.png
var flagFiles embed.FS

// flag is a small picture, scaled once and then kept.
type flag struct {
	w, h int
	pix  []color
	a    []uint8
}

type flagKey struct {
	code string
	h    int
}

// flag returns the flag of a country at the given height, or nil if there is none.
func (p *page) flag(code string, h int) *flag {
	if len(code) != 2 || h < 1 {
		return nil
	}
	key := flagKey{strings.ToLower(code), h}
	f, known := p.flags[key]
	if !known {
		f = loadFlag(key.code, h)
		p.flags[key] = f
	}
	return f
}

func loadFlag(code string, h int) *flag {
	file, err := flagFiles.Open("flags/" + code + ".png")
	if err != nil {
		return nil
	}
	defer file.Close()
	img, err := png.Decode(file)
	if err != nil {
		return nil
	}
	return scaleFlag(img, h*4/3, h)
}

// scaleFlag averages all source pixels that fall on each target pixel.
func scaleFlag(img image.Image, w, h int) *flag {
	f := &flag{w: w, h: h, pix: make([]color, w*h), a: make([]uint8, w*h)}
	b := img.Bounds()
	for y := 0; y < h; y++ {
		y1 := y * b.Dy() / h
		y2 := max(((y+1)*b.Dy()+h-1)/h, y1+1)
		for x := 0; x < w; x++ {
			x1 := x * b.Dx() / w
			x2 := max(((x+1)*b.Dx()+w-1)/w, x1+1)
			var r, g, bl, a, n uint32
			for sy := y1; sy < y2; sy++ {
				for sx := x1; sx < x2; sx++ {
					cr, cg, cb, ca := img.At(b.Min.X+sx, b.Min.Y+sy).RGBA()
					r, g, bl, a, n = r+cr>>8, g+cg>>8, bl+cb>>8, a+ca>>8, n+1
				}
			}
			if a == 0 {
				continue
			}
			// RGBA() is premultiplied by alpha.
			at := func(v uint32) color { return color(min(v*255/a, 255)) }
			f.pix[y*w+x] = at(r)<<16 | at(g)<<8 | at(bl)
			f.a[y*w+x] = uint8(a / n)
		}
	}
	return f
}

// picture draws a flag with a faint outline, so flags in the
// background's color stand out too.
func (c *canvas) picture(f *flag, x, y int, outline color, faded bool) {
	share := uint32(255)
	if faded {
		share = 128
	}
	for j := 0; j < f.h; j++ {
		for i := 0; i < f.w; i++ {
			c.dot(x+i, y+j, f.pix[j*f.w+i], uint32(f.a[j*f.w+i])*share/255)
			if i == 0 || j == 0 || i == f.w-1 || j == f.h-1 {
				c.dot(x+i, y+j, outline, 50)
			}
		}
	}
}

// country draws a flag that stands on the baseline y, or the country code
// where there is no flag. It returns the x position after it.
func (p *page) country(code string, x, y, h, codeSize int, faded bool) int {
	if f := p.flag(code, h); f != nil {
		p.c.picture(f, x, y-h, p.t.text, faded)
		return x + f.w
	}
	return p.c.text(p.bold, codeSize, x, y, strings.ToUpper(code), p.t.dim)
}

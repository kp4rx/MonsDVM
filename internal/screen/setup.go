package screen

import (
	"fmt"
	"strings"

	"monsdvm/internal/qr"
)

// Setup is shown instead of the home page while the hotspot waits to be set up or offers
// its own Wi-Fi.
type Setup struct {
	Title string
	Intro string
	Steps []SetupStep
}

// SetupStep is one numbered instruction.
type SetupStep struct {
	Head  string
	Value string // to read or type, in large letters
	Text  string
	Code  string // text of a QR code beside the step, "" for none
	Label string // above the code
}

func (s *Setup) key() string { return fmt.Sprintf("%+v", *s) }

// setup draws the instructions. Nothing on it moves, so it is drawn only once.
func (p *page) setup(s *Setup, light bool) []rect {
	c := p.c
	key := fmt.Sprint(light, s.key())
	if p.drawn["setup"] == key {
		return nil
	}
	p.drawn = map[string]string{"setup": key} // the home page starts afresh
	all := rect{0, 0, c.w, c.h}
	c.fill(all, p.t.bg)

	left, right := p.px(28), c.w-p.px(28)
	icon := rect{left, p.px(16), p.px(52), p.px(52)}
	c.box(icon, p.px(10), max(1, p.px(1)), mix(p.t.bg, p.t.accent, 0.14), mix(p.t.bg, p.t.accent, 0.45))
	p.tower(icon)
	x := icon.x + icon.w + p.px(16)
	c.text(p.bold, p.px(30), x, p.px(40), fit(p.bold, p.px(30), s.Title, right-x), p.t.text)
	c.text(p.regular, p.px(17), x, p.px(66), fit(p.regular, p.px(17), s.Intro, right-x), p.t.muted)

	if c.w < 320 || c.h < 240 {
		return []rect{all} // no room for the steps
	}

	// Steps with a code get more room, and all of them share the height.
	top, gap := p.px(84), p.px(10)
	room := c.h - top - p.px(16) - gap*(len(s.Steps)-1)
	total := 0.0
	weight := func(st SetupStep) float64 {
		switch {
		case st.Code != "":
			return 2.6
		case st.Value != "":
			return 1.7
		}
		return 1
	}
	for _, st := range s.Steps {
		total += weight(st)
	}
	y := top
	for i, st := range s.Steps {
		h := int(float64(room) * weight(st) / total)
		p.step(rect{left, y, right - left, h}, i, len(s.Steps) > 1, st)
		y += h + gap
	}
	return []rect{all}
}

func (p *page) step(r rect, i int, numbered bool, s SetupStep) {
	c := p.c
	c.box(r, p.px(10), max(1, p.px(1)), p.t.card, p.t.border)
	x, right := r.x+p.px(18), r.x+r.w-p.px(18)

	// Codes are on different sides, so that a camera sees only one at a time.
	if s.Code != "" {
		if code, err := qr.Encode(s.Code, qr.M); err == nil {
			label := 0
			if s.Label != "" {
				label = p.px(24)
			}
			module := max(1, (r.h-p.px(16)-label)/(code.Size+2*qr.Quiet))
			size := module * (code.Size + 2*qr.Quiet)
			at := rect{right - size, r.y + (r.h-size-label)/2 + label, size, size}
			if i%2 == 0 {
				at.x = x
				x += size + p.px(24)
			} else {
				right -= size + p.px(24)
			}
			if label > 0 {
				l := fit(p.bold, p.px(15), s.Label, size)
				c.text(p.bold, p.px(15), at.x+(size-p.bold.width(l, p.px(15)))/2, at.y-p.px(8), l, p.t.accent)
			}
			c.drawCode(code, at, module)
		}
	}

	num, big := p.px(38), p.px(22)
	textX := x
	if numbered {
		textX += num + p.px(16)
	}
	lines := wrap(p.regular, p.px(17), s.Text, right-textX)
	height := big
	if s.Value != "" {
		height += p.px(42)
	}
	// On a small screen, the explanation is what can be missing.
	lines = lines[:min(len(lines), max(0, (r.h-height-p.px(16))/p.px(24)))]
	height += len(lines) * p.px(24)
	y := r.y + (r.h-height)/2
	if numbered {
		c.round(rect{x, y - p.px(6), num, num}, num/2, p.t.accent)
		n := fmt.Sprint(i + 1)
		c.text(p.bold, big, x+(num-p.bold.width(n, big))/2, y-p.px(6)+num/2+p.px(8), n, p.t.card)
	}
	x = textX
	base := y + p.px(18)
	c.text(p.bold, big, x, base, fit(p.bold, big, s.Head, right-x), p.t.text)
	if s.Value != "" {
		base += p.px(42)
		size := p.px(32)
		for size > p.px(16) && p.mono.width(s.Value, size) > right-x {
			size--
		}
		c.text(p.mono, size, x, base, fit(p.mono, size, s.Value, right-x), p.t.accent)
	}
	for j, l := range lines {
		c.text(p.regular, p.px(17), x, base+p.px(28)+j*p.px(24), l, p.t.muted)
	}
}

// drawCode draws a QR code with its margin, always black on white.
func (c *canvas) drawCode(code *qr.Code, at rect, module int) {
	c.fill(at, 0xffffff)
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Dark(x, y) {
				c.fill(rect{at.x + (x+qr.Quiet)*module, at.y + (y+qr.Quiet)*module, module, module}, 0)
			}
		}
	}
}

// wrap breaks s into lines of at most width pixels.
func wrap(f *font, size int, s string, width int) (lines []string) {
	line := ""
	for _, w := range strings.Fields(s) {
		next := strings.TrimSpace(line + " " + w)
		if line != "" && f.width(next, size) > width {
			lines = append(lines, line)
			next = w
		}
		line = next
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

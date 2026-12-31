// Package qr makes QR codes (ISO/IEC 18004) of short texts: byte mode, versions 1 to 9.
// Written from the published standard.
package qr

import (
	"errors"
	"strings"
)

// Level is the error correction level: about 7, 15 or 25 % of the code may be damaged.
type Level int

const (
	L Level = iota
	M
	Q
)

const maxVersion = 9

// ErrTooLong is returned for a text that does not fit.
var ErrTooLong = errors.New("the text is too long for a QR code")

// From the tables of the standard, for versions 1 to 9.
var (
	totalWords = [maxVersion]int{26, 44, 70, 100, 134, 172, 196, 242, 292}
	checkWords = [3][maxVersion]int{ // in each block
		{7, 10, 15, 20, 26, 18, 20, 24, 30},
		{10, 16, 26, 18, 24, 16, 18, 22, 22},
		{13, 22, 18, 26, 18, 24, 18, 22, 20},
	}
	blockCount = [3][maxVersion]int{
		{1, 1, 1, 1, 1, 2, 2, 2, 2},
		{1, 1, 1, 2, 2, 4, 4, 4, 5},
		{1, 1, 2, 2, 4, 4, 6, 6, 8},
	}
	alignAt   = [maxVersion][]int{nil, {6, 18}, {6, 22}, {6, 26}, {6, 30}, {6, 34}, {6, 22, 38}, {6, 24, 42}, {6, 26, 46}}
	levelBits = [3]int{1, 0, 3}
	masks     = [8]func(x, y int) bool{
		func(x, y int) bool { return (x+y)%2 == 0 },
		func(x, y int) bool { return y%2 == 0 },
		func(x, y int) bool { return x%3 == 0 },
		func(x, y int) bool { return (x+y)%3 == 0 },
		func(x, y int) bool { return (x/3+y/2)%2 == 0 },
		func(x, y int) bool { return x*y%2+x*y%3 == 0 },
		func(x, y int) bool { return (x*y%2+x*y%3)%2 == 0 },
		func(x, y int) bool { return ((x+y)%2+x*y%3)%2 == 0 },
	}
)

// Quiet is how many light modules must surround a code.
const Quiet = 4

// Code is a finished QR code without the light margin.
type Code struct {
	Size  int // modules per side
	dark  []bool
	fixed []bool // not data
}

// Dark reports whether a module is dark. Everything outside the code is light.
func (c *Code) Dark(x, y int) bool {
	return x >= 0 && y >= 0 && x < c.Size && y < c.Size && c.dark[y*c.Size+x]
}

// Encode makes the smallest code for text.
func Encode(text string, level Level) (*Code, error) {
	for v := 1; v <= maxVersion; v++ {
		if capacity := dataWords(v, level) - 2; len(text) <= capacity { // mode and length take 12 bits, the end 4
			return build(v, level, interleave(v, level, pack(text, dataWords(v, level)))), nil
		}
	}
	return nil, ErrTooLong
}

func dataWords(v int, l Level) int { return totalWords[v-1] - checkWords[l][v-1]*blockCount[l][v-1] }

// pack writes mode, length, text and padding.
func pack(text string, size int) []byte {
	out := make([]byte, 0, size)
	n := byte(len(text))
	out = append(out, 0x40|n>>4) // 0100 is the byte mode
	last := n << 4
	for i := 0; i < len(text); i++ {
		out = append(out, last|text[i]>>4)
		last = text[i] << 4
	}
	out = append(out, last) // with the end mark 0000
	for pad := byte(0xEC); len(out) < size; pad ^= 0xEC ^ 0x11 {
		out = append(out, pad)
	}
	return out
}

// interleave splits the data into blocks, adds the check words and mixes the blocks.
func interleave(v int, l Level, data []byte) []byte {
	n, check := blockCount[l][v-1], checkWords[l][v-1]
	short := len(data) / n
	long := len(data) % n // this many blocks at the end have one word more
	blocks, checks := make([][]byte, n), make([][]byte, n)
	for i := range blocks {
		size := short
		if i >= n-long {
			size++
		}
		blocks[i], data = data[:size], data[size:]
		checks[i] = reedSolomon(blocks[i], check)
	}
	var out []byte
	for i := 0; i <= short; i++ {
		for _, b := range blocks {
			if i < len(b) {
				out = append(out, b[i])
			}
		}
	}
	for i := 0; i < check; i++ {
		for _, c := range checks {
			out = append(out, c[i])
		}
	}
	return out
}

// mul multiplies in GF(256) with the polynomial x^8+x^4+x^3+x^2+1.
func mul(a, b byte) (p byte) {
	for ; b > 0; b >>= 1 {
		if b&1 != 0 {
			p ^= a
		}
		carry := a&0x80 != 0
		a <<= 1
		if carry {
			a ^= 0x1D
		}
	}
	return p
}

// reedSolomon returns the n check words of data.
func reedSolomon(data []byte, n int) []byte {
	gen := []byte{1} // the product of (x - 2^i), highest power first
	for i, root := 0, byte(1); i < n; i, root = i+1, mul(root, 2) {
		next := make([]byte, len(gen)+1)
		for j, g := range gen {
			next[j] ^= g
			next[j+1] ^= mul(g, root)
		}
		gen = next
	}
	rest := make([]byte, n)
	for _, d := range data {
		f := d ^ rest[0]
		copy(rest, rest[1:])
		rest[n-1] = 0
		for i := range rest {
			rest[i] ^= mul(gen[i+1], f)
		}
	}
	return rest
}

func (c *Code) set(x, y int, dark bool) {
	if x >= 0 && y >= 0 && x < c.Size && y < c.Size {
		c.dark[y*c.Size+x], c.fixed[y*c.Size+x] = dark, true
	}
}

func build(v int, l Level, words []byte) *Code {
	size := 17 + 4*v
	c := &Code{Size: size, dark: make([]bool, size*size), fixed: make([]bool, size*size)}

	for i := 0; i < size; i++ { // timing
		c.set(i, 6, i%2 == 0)
		c.set(6, i, i%2 == 0)
	}
	for _, at := range [3][2]int{{3, 3}, {size - 4, 3}, {3, size - 4}} { // finders and their border
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				r := max(dx, -dx, dy, -dy)
				c.set(at[0]+dx, at[1]+dy, r != 2 && r != 4)
			}
		}
	}
	pos := alignAt[v-1]
	for i, y := range pos {
		for j, x := range pos {
			if last := len(pos) - 1; i == 0 && j == 0 || i == 0 && j == last || i == last && j == 0 {
				continue // a finder is there
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					c.set(x+dx, y+dy, max(dx, -dx, dy, -dy) != 1)
				}
			}
		}
	}
	if v >= 7 { // version, with check bits
		bits := v<<12 | remainder(v<<12, 0x1F25, 12)
		for i := 0; i < 18; i++ {
			a, b := size-11+i%3, i/3
			c.set(a, b, bits>>i&1 != 0)
			c.set(b, a, bits>>i&1 != 0)
		}
	}
	c.format(l, 0) // keeps its place free

	// The data goes up and down in columns of two, from the right.
	n := 0
	for right := size - 1; right > 0; right -= 2 {
		if right == 6 {
			right-- // the vertical timing column does not count
		}
		up := (size-1-right)/2%2 == 0
		if right < 6 {
			up = (size-2-right)/2%2 == 0
		}
		for i := 0; i < size; i++ {
			y := i
			if up {
				y = size - 1 - i
			}
			for _, x := range [2]int{right, right - 1} {
				if c.fixed[y*size+x] {
					continue
				}
				if n < 8*len(words) {
					c.dark[y*size+x] = words[n/8]>>(7-n%8)&1 != 0
					n++
				}
			}
		}
	}

	best, lowest := 0, -1
	for m := range masks {
		c.mask(m)
		c.format(l, m)
		if p := c.penalty(); lowest < 0 || p < lowest {
			best, lowest = m, p
		}
		c.mask(m) // undo
	}
	c.mask(best)
	c.format(l, best)
	return c
}

func (c *Code) mask(m int) {
	for i := range c.dark {
		if !c.fixed[i] && masks[m](i%c.Size, i/c.Size) {
			c.dark[i] = !c.dark[i]
		}
	}
}

// remainder divides bits by poly, whose highest power is deg.
func remainder(bits, poly, deg int) int {
	for i := 17; i >= deg; i-- {
		if bits>>i&1 != 0 {
			bits ^= poly << (i - deg)
		}
	}
	return bits
}

// format writes level and mask, twice.
func (c *Code) format(l Level, mask int) {
	d := (levelBits[l]<<3 | mask) << 10
	bits := (d | remainder(d, 0x537, 10)) ^ 0x5412
	bit := func(i int) bool { return bits>>i&1 != 0 }
	n := c.Size
	for i := 0; i < 15; i++ {
		// Around the finder at the top left, past the timing lines.
		switch {
		case i < 6:
			c.set(8, i, bit(i))
		case i < 8:
			c.set(8, i+1, bit(i))
		case i == 8:
			c.set(7, 8, bit(i))
		default:
			c.set(14-i, 8, bit(i))
		}
		if i < 8 {
			c.set(n-1-i, 8, bit(i))
		} else {
			c.set(8, n-15+i, bit(i))
		}
	}
	c.set(8, n-8, true)
}

// penalty rates how hard the picture is to read, by the four rules of the standard.
func (c *Code) penalty() (p int) {
	n, dark := c.Size, 0
	line := make([]byte, n)
	for dir := 0; dir < 2; dir++ {
		for a := 0; a < n; a++ {
			run := 0
			for b := 0; b < n; b++ {
				x, y := b, a
				if dir == 1 {
					x, y = a, b
				}
				line[b] = '0'
				if c.dark[y*n+x] {
					line[b] = '1'
				}
				if b > 0 && line[b] == line[b-1] {
					run++
				} else {
					run = 1
				}
				if run == 5 {
					p += 3
				} else if run > 5 {
					p++
				}
			}
			for b := 0; b+11 <= n; b++ { // looks like a finder
				if s := string(line[b : b+11]); s == "10111010000" || s == "00001011101" {
					p += 40
				}
			}
		}
	}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			d := c.dark[y*n+x]
			if d {
				dark++
			}
			if x+1 < n && y+1 < n && d == c.dark[y*n+x+1] && d == c.dark[(y+1)*n+x] && d == c.dark[(y+1)*n+x+1] {
				p += 3
			}
		}
	}
	percent := dark * 100 / (n * n)
	return p + max(percent-50, 50-percent)/5*10
}

// WiFi is the text that makes the camera of a phone offer to join a network without a
// password.
func WiFi(ssid string) string {
	return "WIFI:T:nopass;S:" + strings.NewReplacer(`\`, `\\`, `;`, `\;`, `,`, `\,`, `"`, `\"`, `:`, `\:`).Replace(ssid) + ";;"
}

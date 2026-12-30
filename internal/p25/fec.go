// Reed-Solomon, BCH and Hamming codes of P25 (TIA-102.BAAA).
//
// The Reed-Solomon and BCH codes are written for MonsDVM from the definition of
// the codes, not ported: the BCH.cpp of MMDVMHost is for non-commercial use only,
// which the GPL does not allow. Tests compare the results with MMDVMHost's.
//
// The Hamming (10,6,3) code is a Go port of Hamming.cpp from MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//
// Copyright (C) 2015,2016,2025 Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or
// (at your option) any later version.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package p25

// GF(64) with the primitive polynomial x^6 + x + 1. gfExp is doubled so that the
// sum of two logarithms needs no modulo.
var gfExp, gfLog = func() (exp [126]byte, log [64]byte) {
	v := 1
	for i := 0; i < 63; i++ {
		exp[i], exp[i+63] = byte(v), byte(v)
		log[v] = byte(i)
		if v <<= 1; v&64 != 0 {
			v ^= 0x43
		}
	}
	return
}()

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

func gfDiv(a, b byte) byte { // b must not be 0
	if a == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+63-int(gfLog[b])]
}

// polyEval evaluates a polynomial, lowest power first.
func polyEval(p []byte, x byte) byte {
	var v byte
	for i := len(p) - 1; i >= 0; i-- {
		v = gfMul(v, x) ^ p[i]
	}
	return v
}

// polyFromRoots returns the product of (x + a^r), lowest power first.
func polyFromRoots(roots []int) []byte {
	p := []byte{1}
	for _, r := range roots {
		n := make([]byte, len(p)+1)
		for i, c := range p {
			n[i+1] ^= c
			n[i] ^= gfMul(c, gfExp[r%63])
		}
		p = n
	}
	return p
}

// rsCode is a shortened Reed-Solomon code over GF(64) whose generator has the
// roots a^1 to a^parity. The symbols are six bits each, packed.
type rsCode struct {
	n, parity int
	accept    int // the most corrections believed, one less than possible as upstream
	gen       []byte
}

func newRS(n, k, accept int) *rsCode {
	roots := make([]int, n-k)
	for i := range roots {
		roots[i] = i + 1
	}
	return &rsCode{n: n, parity: n - k, accept: accept, gen: polyFromRoots(roots)}
}

var (
	rs241213 = newRS(24, 12, 5)
	rs24169  = newRS(24, 16, 3)
	rs362017 = newRS(36, 20, 7)
)

// encode fills in the parity symbols behind the data.
func (c *rsCode) encode(data []byte) {
	var reg [16]byte // the remainder, highest power last
	p := c.parity
	for i := 0; i < c.n-p; i++ {
		fb := byte(getBits(data, i*6, 6)) ^ reg[p-1]
		for j := p - 1; j > 0; j-- {
			reg[j] = reg[j-1] ^ gfMul(fb, c.gen[j])
		}
		reg[0] = gfMul(fb, c.gen[0])
	}
	for i := 0; i < p; i++ {
		putBits(data, (c.n-1-i)*6, 6, uint32(reg[i]))
	}
}

// decode corrects data in place. It returns false, and leaves data as it is, if
// there are more errors than can be trusted.
func (c *rsCode) decode(data []byte) bool {
	var sym [36]byte
	for i := 0; i < c.n; i++ {
		sym[i] = byte(getBits(data, i*6, 6))
	}
	var synd [16]byte
	bad := byte(0)
	for j := 0; j < c.parity; j++ {
		var s byte
		for i := 0; i < c.n; i++ {
			s = gfMul(s, gfExp[j+1]) ^ sym[i]
		}
		synd[j] = s
		bad |= s
	}
	if bad == 0 {
		return true
	}

	// Berlekamp-Massey: the error locator from the syndromes.
	var lambda, prev [17]byte
	lambda[0], prev[0] = 1, 1
	l, shift, b := 0, 1, byte(1)
	for r := 0; r < c.parity; r++ {
		d := synd[r]
		for i := 1; i <= l; i++ {
			d ^= gfMul(lambda[i], synd[r-i])
		}
		if d == 0 {
			shift++
			continue
		}
		old := lambda
		f := gfDiv(d, b)
		for i := 0; i+shift < len(lambda); i++ {
			lambda[i+shift] ^= gfMul(f, prev[i])
		}
		if 2*l <= r {
			l, prev, b, shift = r+1-l, old, d, 1
		} else {
			shift++
		}
	}
	if l > c.accept {
		return false
	}

	// omega = synd * lambda mod x^parity, for the error values.
	var omega [16]byte
	for i := 0; i < c.parity; i++ {
		for j := 0; j <= l && j <= i; j++ {
			omega[i] ^= gfMul(lambda[j], synd[i-j])
		}
	}
	found := 0
	for i := 0; i < c.n; i++ {
		inv := gfExp[(63-(c.n-1-i))%63] // a^-power of this symbol
		if polyEval(lambda[:l+1], inv) != 0 {
			continue
		}
		// The derivative of lambda has only the odd powers.
		var dv byte
		for j := 1; j <= l; j += 2 {
			t := lambda[j]
			for k := 1; k < j; k++ {
				t = gfMul(t, inv)
			}
			dv ^= t
		}
		if dv == 0 {
			return false
		}
		sym[i] ^= gfDiv(polyEval(omega[:c.parity], inv), dv)
		found++
	}
	if found != l { // some errors would be outside of the shortened code
		return false
	}
	for i := 0; i < c.n; i++ {
		putBits(data, i*6, 6, uint32(sym[i]))
	}
	return true
}

// bchGen is the generator of the BCH (63,16,23) code of the NID, highest power
// first: the product of the minimal polynomials of a^1 to a^22.
var bchGen = func() uint64 {
	var seen [63]bool
	var roots []int
	for i := 1; i <= 22; i++ {
		for r := i; !seen[r]; r = r * 2 % 63 {
			seen[r] = true
			roots = append(roots, r)
		}
	}
	var g uint64
	for i, c := range polyFromRoots(roots) {
		g |= uint64(c) << i
	}
	return g
}()

// bchEncode returns the 63 bit codeword of the NAC and DUID.
func bchEncode(data uint16) uint64 {
	v := uint64(data) << 47
	rem := v
	for i := 62; i >= 47; i-- {
		if rem>>i&1 != 0 {
			rem ^= bchGen << (i - 47)
		}
	}
	return v | rem
}

func hamming1063(d uint32) uint32 { // the four check bits of six data bits
	b := func(i uint) uint32 { return d >> (5 - i) & 1 }
	c0 := b(0) ^ b(1) ^ b(2) ^ b(5)
	c1 := b(0) ^ b(1) ^ b(3) ^ b(5)
	c2 := b(0) ^ b(2) ^ b(3) ^ b(4)
	c3 := b(1) ^ b(2) ^ b(3) ^ b(4)
	return c0<<3 | c1<<2 | c2<<1 | c3
}

// hammingDecode1063 returns the six data bits of a ten bit codeword.
func hammingDecode1063(v uint32) uint32 {
	d := v >> 4
	switch hamming1063(d) ^ v&0xF {
	case 0xE:
		d ^= 0x20
	case 0xD:
		d ^= 0x10
	case 0xB:
		d ^= 0x08
	case 0x7:
		d ^= 0x04
	case 0x3:
		d ^= 0x02
	case 0xC:
		d ^= 0x01
	}
	return d
}

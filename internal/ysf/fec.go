// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   YSFConvolution.cpp, Golay24128.cpp, CRC.cpp, Hamming.cpp, AMBEFEC.cpp
//
// Copyright (C) 2009-2016,2018,2021,2023,2025 by Jonathan Naylor G4KLX
// Copyright (C) 2016 Mathias Weyland, HB9FRV
// Copyright (C) 2002 by Robert H. Morelos-Zaragoza. All rights reserved.
//
// The original is licensed under the GNU General Public License, version 2 or
// (at your option) any later version. Golay24128.cpp carries no licence
// statement of its own and is used under the licence of its repository.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package ysf

import "math/bits"

func getBit(p []byte, i int) byte { return p[i>>3] >> (7 - uint(i&7)) & 1 }

func setBit(p []byte, i int, b byte) {
	m := byte(0x80) >> uint(i&7)
	if b != 0 {
		p[i>>3] |= m
	} else {
		p[i>>3] &^= m
	}
}

// ---------------------------------------------------------------------------
// CRC
// ---------------------------------------------------------------------------

func crc16(in []byte) uint16 {
	var crc uint16
	for _, b := range in {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return ^crc
}

// addCRC16 fills the last two bytes of p with the CRC of the others.
func addCRC16(p []byte) {
	n := len(p) - 2
	crc := crc16(p[:n])
	p[n], p[n+1] = byte(crc>>8), byte(crc)
}

func checkCRC16(p []byte) bool {
	n := len(p) - 2
	crc := crc16(p[:n])
	return p[n] == byte(crc>>8) && p[n+1] == byte(crc)
}

// checksum is the check byte of Wires-X messages.
func checksum(p []byte) byte {
	var sum byte
	for _, b := range p {
		sum += b
	}
	return sum
}

// ---------------------------------------------------------------------------
// Convolutional code, rate 1/2, K=5
// ---------------------------------------------------------------------------

// maxSteps is the longest coded block: 180 dibits.
const maxSteps = 180

// interleave is the bit position of dibit i in a block of 20 rows and the given
// number of columns (5 or 9). It replaces upstream's tables.
func interleave(i, width int) int { return i%width*40 + i/width*2 }

// viterbi deinterleaves and decodes width*20 dibits of in to nBits bits of out.
func viterbi(in []byte, width int, out []byte, nBits int) {
	var (
		m         [2][16]uint16
		decisions [maxSteps]uint16
	)
	steps := width * 20
	prev, next := &m[0], &m[1]
	for step := range steps {
		n := interleave(step, width)
		s0, s1 := getBit(in, n), getBit(in, n+1)
		var d uint16
		for i := range 8 {
			b1 := byte(i >> 2)
			b2 := byte(i&1 ^ i>>1&1)
			metric := uint16(b1^s0) + uint16(b2^s1)

			m0, m1 := prev[i]+metric, prev[i+8]+2-metric
			if m0 >= m1 {
				d |= 1 << (2 * i)
				m0 = m1
			}
			next[2*i] = m0

			m0, m1 = prev[i]+2-metric, prev[i+8]+metric
			if m0 >= m1 {
				d |= 1 << (2*i + 1)
				m0 = m1
			}
			next[2*i+1] = m0
		}
		decisions[step] = d
		prev, next = next, prev
	}

	var state uint32
	for step := steps - 1; nBits > 0; step-- {
		nBits--
		bit := uint32(decisions[step]>>(state>>4)) & 1
		state = bit<<7 | state>>1
		setBit(out, nBits, byte(bit))
	}
}

// convolve encodes width*20 bits of in and interleaves them to out.
func convolve(in []byte, width int, out []byte) {
	var d1, d2, d3, d4 byte
	for i := range width * 20 {
		d := getBit(in, i)
		n := interleave(i, width)
		setBit(out, n, d^d3^d4)
		setBit(out, n+1, d^d1^d2^d4)
		d1, d2, d3, d4 = d, d1, d2, d3
	}
}

// ---------------------------------------------------------------------------
// Golay (23,12,7) and (24,12,8), Hamming (15,11,3)
// ---------------------------------------------------------------------------

func golaySyndrome(code uint32) uint32 {
	for i := 22; i >= 11; i-- {
		if code&(1<<uint(i)) != 0 {
			code ^= 0xC75 << uint(i-11)
		}
	}
	return code
}

// golayErrors is the error pattern of each syndrome. The code is perfect: each
// of the 2048 syndromes belongs to one pattern of at most three bits.
var golayErrors = func() (t [2048]uint32) {
	var s [23]uint32
	for i := range s {
		s[i] = golaySyndrome(1 << uint(i))
	}
	for i := range 23 {
		t[s[i]] = 1 << uint(i)
		for j := range i {
			t[s[i]^s[j]] = 1<<uint(i) | 1<<uint(j)
			for k := range j {
				t[s[i]^s[j]^s[k]] = 1<<uint(i) | 1<<uint(j) | 1<<uint(k)
			}
		}
	}
	return t
}()

func encode23127(data uint32) uint32 {
	code := data & 0xFFF << 11
	return code | golaySyndrome(code)
}

func encode24128(data uint32) uint32 {
	code := encode23127(data)
	return code<<1 | uint32(bits.OnesCount32(code)&1)
}

func decode23127(code uint32) uint32 {
	return (code ^ golayErrors[golaySyndrome(code)]) >> 11
}

func decode24128(code uint32) (uint32, bool) {
	syndrome := golaySyndrome(code >> 1)
	out := code ^ golayErrors[syndrome]<<1
	valid := bits.OnesCount32(syndrome) < 3 || bits.OnesCount32(out)&1 == 0
	return out >> 12, valid
}

func decodeHamming15113(d []byte) {
	n := d[0] ^ d[1] ^ d[2] ^ d[3] ^ d[4] ^ d[5] ^ d[6] ^ d[11]
	n |= (d[0] ^ d[1] ^ d[2] ^ d[3] ^ d[7] ^ d[8] ^ d[9] ^ d[12]) << 1
	n |= (d[0] ^ d[1] ^ d[4] ^ d[5] ^ d[7] ^ d[8] ^ d[10] ^ d[13]) << 2
	n |= (d[0] ^ d[2] ^ d[4] ^ d[6] ^ d[7] ^ d[9] ^ d[10] ^ d[14]) << 3
	if n != 0 {
		d[[16]byte{0, 11, 12, 3, 13, 5, 8, 1, 14, 6, 9, 2, 10, 4, 7, 0}[n]] ^= 1
	}
}

// ---------------------------------------------------------------------------
// Voice
// ---------------------------------------------------------------------------

// scramble steps the generator that whitens AMBE and IMBE frames.
func scramble(p uint32) uint32 { return (173*p + 13849) & 0xFFFF }

// ambeBit is the position of bit i in the interleaved 72 bit AMBE frame.
func ambeBit(i int) int {
	if i < 72-18 {
		if i < 18 {
			return i * 4
		} else if i < 36 {
			return (i-18)*4 + 1
		}
		return (i-36)*4 + 2
	}
	return (i-54)*4 + 3
}

// regenerateAMBE corrects a 9 byte AMBE+2 frame of V/D mode 1 and returns the
// number of bit errors.
func regenerateAMBE(p []byte) int {
	var a, b, c uint32
	for i := range 24 {
		a = a<<1 | uint32(getBit(p, ambeBit(i)))
	}
	for i := range 23 {
		b = b<<1 | uint32(getBit(p, ambeBit(24+i)))
	}
	for i := range 25 {
		c = c<<1 | uint32(getBit(p, ambeBit(47+i)))
	}
	origA, origB := a, b

	data, valid := decode24128(a)
	a = encode24128(data)

	var prn uint32
	for i, s := 0, 16*data; i < 23; i++ {
		s = scramble(s)
		prn = prn<<1 | s>>15
	}
	b = encode23127(decode23127(b^prn)) ^ prn

	errsA, errsB := bits.OnesCount32(a^origA), bits.OnesCount32(b^origB)
	errs := errsA + errsB
	if !valid {
		errs = 10
	}
	if !valid || errsA >= 4 || errs >= 6 && errsA >= 2 {
		a, b, c = 0xF00292, 0x0E0B20, 0 // silence
	}

	for i := range 24 {
		setBit(p, ambeBit(i), byte(a>>uint(23-i))&1)
	}
	for i := range 23 {
		setBit(p, ambeBit(24+i), byte(b>>uint(22-i))&1)
	}
	for i := range 25 {
		setBit(p, ambeBit(47+i), byte(c>>uint(24-i))&1)
	}
	return errs
}

// imbeBit is the position of bit i in the interleaved 144 bit IMBE frame.
func imbeBit(i int) int {
	col := i % 24
	return col*6 + [2][6]int{{0, 1, 2, 3, 4, 5}, {1, 0, 3, 2, 5, 4}}[col&1][i/24]
}

// regenerateIMBE corrects an 18 byte IMBE frame of voice FR mode and returns the
// number of bit errors.
//
// Upstream clears the first bit of the block after each Golay block, which uses
// up one of the errors that block can correct. This port does not.
func regenerateIMBE(p []byte) int {
	var orig, t [144]byte
	for i := range t {
		t[i] = getBit(p, imbeBit(i))
	}
	orig = t

	golay := func(b []byte) uint32 {
		var code uint32
		for i := range 23 {
			code = code<<1 | uint32(b[i])
		}
		data := decode23127(code)
		code = encode23127(data)
		for i := range 23 {
			b[i] = byte(code>>uint(22-i)) & 1
		}
		return data
	}

	// The first block is not whitened, it seeds the whitening of the others.
	seed := 16 * golay(t[:])
	whiten := func() {
		for i, s := 0, seed; i < 114; i++ {
			s = scramble(s)
			t[23+i] ^= byte(s >> 15)
		}
	}
	whiten()
	golay(t[23:])
	golay(t[46:])
	golay(t[69:])
	decodeHamming15113(t[92:107])
	decodeHamming15113(t[107:122])
	decodeHamming15113(t[122:137])
	whiten()

	errs := 0
	for i := range t {
		if t[i] != orig[i] {
			errs++
		}
		setBit(p, imbeBit(i), t[i])
	}
	return errs
}

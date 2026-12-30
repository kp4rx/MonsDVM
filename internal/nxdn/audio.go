// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   NXDNAudio.cpp, AMBEFEC.cpp
//
// Copyright (C) 2010,2014,2016,2018,2021,2023,2025 Jonathan Naylor G4KLX
// Copyright (C) 2016 Mathias Weyland HB9FRV
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package nxdn

import (
	"math/bits"

	"monsdvm/internal/dmr"
)

// An AMBE frame has 72 bits on the air: a (Golay 24,12), b (Golay 23,12, whitened
// depending on a) and c (25 bits, not protected). The bits are interleaved: bit
// i of a, b and c in a row is at position i*4 modulo 71, except for the last one.
func ambePos(i int) int {
	if i == 71 {
		return 71
	}
	return i * 4 % 71
}

func readAMBE(p []byte) (a, b, c uint32) {
	for i := 0; i < 24; i++ {
		a = a<<1 | uint32(getBit(p, ambePos(i)))
	}
	for i := 24; i < 47; i++ {
		b = b<<1 | uint32(getBit(p, ambePos(i)))
	}
	for i := 47; i < 72; i++ {
		c = c<<1 | uint32(getBit(p, ambePos(i)))
	}
	return
}

func writeAMBE(p []byte, a, b, c uint32) {
	for i := 0; i < 24; i++ {
		setBit(p, ambePos(i), byte(a>>(23-i))&1)
	}
	for i := 0; i < 23; i++ {
		setBit(p, ambePos(24+i), byte(b>>(22-i))&1)
	}
	for i := 0; i < 25; i++ {
		setBit(p, ambePos(47+i), byte(c>>(24-i))&1)
	}
}

// whitening returns the 23 bits that b is XORed with.
func whitening(a uint32) uint32 {
	p := 16 * a
	var w uint32
	for i := 0; i < 23; i++ {
		p = (173*p + 13849) & 0xFFFF
		w = w<<1 | p>>15
	}
	return w
}

// regenerateAMBE corrects a 9 byte AMBE frame and returns the number of bit
// errors. A frame that is beyond repair is replaced by silence.
func regenerateAMBE(p []byte) int {
	origA, origB, c := readAMBE(p)

	data, valid := dmr.Golay24128Decode(origA)
	a := dmr.Golay24128Encode(data)
	w := whitening(data)
	b := dmr.Golay23127Encode(dmr.Golay23127Decode(origB^w))>>1 ^ w

	errsA := bits.OnesCount32(a ^ origA)
	errs := errsA + bits.OnesCount32(b^origB)
	if !valid {
		errs = 10
	}
	if !valid || errsA >= 4 || errs >= 6 && errsA >= 2 {
		a, b, c = 0xF00292, 0x0E0B20, 0
	}
	writeAMBE(p, a, b, c)
	return errs
}

// audioToNet takes the 49 voice bits out of each of two AMBE frames (18 bytes).
func audioToNet(in, out []byte) {
	for f := 0; f < 2; f++ {
		a, b, c := readAMBE(in[9*f:])
		a >>= 12
		b = (b ^ whitening(a)) >> 11
		v := uint64(a)<<37 | uint64(b)<<25 | uint64(c)
		for i := 0; i < 49; i++ {
			setBit(out, 49*f+i, byte(v>>(48-i))&1)
		}
	}
}

// audioFromNet makes two AMBE frames from 98 voice bits.
func audioFromNet(in, out []byte) {
	for f := 0; f < 2; f++ {
		var v uint64
		for i := 0; i < 49; i++ {
			v = v<<1 | uint64(getBit(in, 49*f+i))
		}
		a, b, c := uint32(v>>37), uint32(v>>25)&0xFFF, uint32(v)&0x1FFFFFF
		writeAMBE(out[9*f:], dmr.Golay24128Encode(a), dmr.Golay23127Encode(b)>>1^whitening(a), c)
	}
}

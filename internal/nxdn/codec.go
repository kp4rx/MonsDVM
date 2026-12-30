// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   NXDNDefines.h, NXDNCRC.cpp, NXDNConvolution.cpp, NXDNLICH.cpp, NXDNSACCH.cpp,
//   NXDNFACCH1.cpp, NXDNUDCH.cpp, NXDNLayer3.cpp, Sync.cpp and the scrambler of
//   NXDNControl.cpp
//
// Copyright (C) 2009-2016,2018,2020,2021,2023,2025 Jonathan Naylor G4KLX (all but the scrambler)
// Copyright (C) 2015-2021,2023,2025,2026 Jonathan Naylor G4KLX (NXDNControl.cpp)
//
// The original is licensed under the GNU General Public License, version 2 or later,
// except for NXDNControl.cpp, which is version 2 only.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package nxdn

const (
	frameBytes = 48 // 80 ms at 4800 bit/s
	frameLen   = frameBytes + 2

	// Bit positions in a frame.
	lichStart   = 20
	sacchStart  = lichStart + 16
	facch1Start = sacchStart + 60
	facch2Start = facch1Start + 144

	audioStart = facch1Start / 8 // bytes; four AMBE frames of 9 bytes each

	uscSACCHNS = 0 // LICH functional channel
	uscUDCH    = 1
	uscSACCHSS = 2

	stealFACCH   = 0 // LICH option: which half of the audio is replaced by a FACCH1
	stealFACCH11 = 1
	stealFACCH12 = 2
	stealNone    = 3

	dirInbound  = 0
	dirOutbound = 1

	rfctRDCH = 2

	msgVCall    = 0x01
	msgTXRel    = 0x08
	msgDCallHdr = 0x09
	msgDCall    = 0x0B
	msgIdle     = 0x10
)

var scramble = [frameBytes]byte{
	0x00, 0x00, 0x00, 0x82, 0xA0, 0x88, 0x8A, 0x00, 0xA2, 0xA8, 0x82, 0x8A, 0x82, 0x02,
	0x20, 0x08, 0x8A, 0x20, 0xAA, 0xA2, 0x82, 0x08, 0x22, 0x8A, 0xAA, 0x08, 0x28, 0x88,
	0x28, 0x28, 0x00, 0x0A, 0x02, 0x82, 0x20, 0x28, 0x82, 0x2A, 0xAA, 0x20, 0x22, 0x80,
	0xA8, 0x8A, 0x08, 0xA0, 0xAA, 0x02,
}

// scrambler scrambles and descrambles; it leaves the sync alone.
func scrambler(p []byte) {
	for i := range scramble {
		p[i] ^= scramble[i]
	}
}

func addSync(p []byte) {
	p[0], p[1], p[2] = 0xCD, 0xF5, p[2]&0x0F|0x90
}

func getBit(p []byte, i int) byte { return p[i>>3] >> (7 - i&7) & 1 }

func setBit(p []byte, i int, b byte) {
	m := byte(0x80) >> (i & 7)
	if b != 0 {
		p[i>>3] |= m
	} else {
		p[i>>3] &^= m
	}
}

// channel describes the coding of SACCH, FACCH1 and UDCH: a CRC and four tail
// bits, a rate 1/2 convolutional code with K=5, puncturing, a block interleaver.
type channel struct {
	info       int // bits before the CRC
	crcLen     int
	crcPoly    uint16
	rows, cols int // of the interleaver
	punctured  func(n int) bool
}

var (
	sacchCh  = channel{26, 6, 0x27, 5, 12, func(n int) bool { return n%6 == 5 }}
	facch1Ch = channel{80, 12, 0x80F, 9, 16, func(n int) bool { return n%4 == 1 }}
	udchCh   = channel{184, 15, 0x4CC5, 29, 12, func(n int) bool { n %= 14; return n == 3 || n == 11 }}
)

func (c *channel) bits() int { return c.info + c.crcLen + 4 } // with the tail

func (c *channel) crc(p []byte) uint16 {
	top := uint16(1) << (c.crcLen - 1)
	crc := top<<1 - 1
	for i := 0; i < c.info; i++ {
		inv := crc&top != 0
		crc <<= 1
		if inv != (getBit(p, i) != 0) {
			crc ^= c.crcPoly
		}
	}
	return crc & (top<<1 - 1)
}

func (c *channel) addCRC(p []byte) {
	crc := c.crc(p)
	for i := 0; i < c.crcLen; i++ {
		setBit(p, c.info+i, byte(crc>>(c.crcLen-1-i))&1)
	}
}

func (c *channel) checkCRC(p []byte) bool {
	var got uint16
	for i := 0; i < c.crcLen; i++ {
		got = got<<1 | uint16(getBit(p, c.info+i))
	}
	return got == c.crc(p)
}

// encode writes the information bits of in to the frame at a bit offset.
func (c *channel) encode(in, frame []byte, offset int) {
	var tmp [26]byte
	copy(tmp[:], in[:(c.info+7)/8])
	for i := c.info; i < c.bits(); i++ {
		setBit(tmp[:], i, 0)
	}
	c.addCRC(tmp[:])

	var d1, d2, d3, d4 byte
	n, k := 0, 0
	put := func(b byte) {
		if !c.punctured(n) {
			setBit(frame, offset+k%c.cols*c.rows+k/c.cols, b&1)
			k++
		}
		n++
	}
	for i := 0; i < c.bits(); i++ {
		d := getBit(tmp[:], i)
		put(d + d3 + d4)
		put(d + d1 + d2 + d4)
		d1, d2, d3, d4 = d, d1, d2, d3
	}
}

// decode reads the channel at a bit offset of the frame. out gets all bits
// including the CRC and the tail; it is filled even if the CRC is wrong.
func (c *channel) decode(frame []byte, offset int, out []byte) bool {
	const erased = 1 // halfway between the 0 for a zero and the 2 for a one
	// Four more steps of zeros at the end, as upstream has them. Upstream reads
	// one value too many for the SACCH, because the last bit there is punctured.
	var sym [414]byte
	n, k := 0, 0
	for end := 2 * c.bits(); n < end; n++ {
		if c.punctured(n) {
			sym[n] = erased
			continue
		}
		sym[n] = getBit(frame, offset+k%c.cols*c.rows+k/c.cols) << 1
		k++
	}

	branch1 := [8]int{0, 0, 0, 0, 2, 2, 2, 2}
	branch2 := [8]int{0, 2, 2, 0, 0, 2, 2, 0}
	const m = 4
	abs := func(v int) int { return max(v, -v) }

	var a, b [16]int
	old, next := &a, &b
	var decisions [207]uint16
	steps := c.bits() + 4
	for s := 0; s < steps; s++ {
		s0, s1 := int(sym[2*s]), int(sym[2*s+1])
		var dec uint16
		for i := 0; i < 8; i++ {
			metric := abs(branch1[i]-s0) + abs(branch2[i]-s1)
			m0, m1 := old[i]+metric, old[i+8]+m-metric
			if m0 >= m1 {
				m0 = m1
				dec |= 1 << (2 * i)
			}
			next[2*i] = m0
			m0, m1 = old[i]+m-metric, old[i+8]+metric
			if m0 >= m1 {
				m0 = m1
				dec |= 2 << (2 * i)
			}
			next[2*i+1] = m0
		}
		decisions[s] = dec
		old, next = next, old
	}

	var state uint32
	for i := c.bits() - 1; i >= 0; i-- {
		steps--
		bit := uint32(decisions[steps]>>(state>>4)) & 1
		state = bit<<7 | state>>1
		setBit(out, i, byte(bit))
	}
	return c.checkCRC(out)
}

// lich is the link information channel, the kind of a frame.
type lich byte

func newLICH(usc, option, direction byte) lich {
	return lich(rfctRDCH<<6 | usc<<4 | option<<2 | direction<<1).fix()
}

// fix sets the parity bit.
func (l lich) fix() lich {
	l &^= 1
	if l&0xF0 == 0x80 || l&0xF0 == 0xB0 {
		l |= 1
	}
	return l
}

func (l lich) usc() byte       { return byte(l>>4) & 3 }
func (l lich) option() byte    { return byte(l>>2) & 3 }
func (l lich) direction() byte { return byte(l>>1) & 1 }

func (l lich) withDirection(d byte) lich { return (l&^2 | lich(d<<1)).fix() }

func decodeLICH(frame []byte) (lich, bool) {
	var l lich
	for i := 0; i < 8; i++ {
		l = l<<1 | lich(getBit(frame, lichStart+2*i))
	}
	return l, l == l.fix()
}

func (l lich) encode(frame []byte) {
	l = l.fix()
	for i := 0; i < 8; i++ {
		setBit(frame, lichStart+2*i, byte(l>>(7-i))&1)
		setBit(frame, lichStart+2*i+1, 1)
	}
}

// sacch is the slow channel: structure (2 bits), RAN (6 bits), 18 bits of data.
type sacch [5]byte

func idleSACCH(ran byte) sacch { return sacch{ran & 0x3F, msgIdle} }

func (s *sacch) decode(frame []byte) bool { return sacchCh.decode(frame, sacchStart, s[:]) }
func (s *sacch) encode(frame []byte)      { sacchCh.encode(s[:], frame, sacchStart) }
func (s *sacch) ran() byte                { return s[0] & 0x3F }
func (s *sacch) setRAN(ran byte)          { s[0] = s[0]&0xC0 | ran&0x3F }

// raw writes the 4 bytes used on the network, with a fresh CRC.
func (s *sacch) raw(out []byte) {
	copy(out[:4], s[:4])
	sacchCh.addCRC(out[:4])
}

// facch1 is a fast channel that takes the place of two AMBE frames: 10 bytes of
// data and the CRC.
type facch1 [12]byte

func (f *facch1) decode(frame []byte, offset int) bool {
	return facch1Ch.decode(frame, offset, f[:])
}
func (f *facch1) encode(frame []byte, offset int) { facch1Ch.encode(f[:10], frame, offset) }

// raw writes the 12 bytes used on the network, with a fresh CRC.
func (f *facch1) raw(out []byte) {
	copy(out[:10], f[:10])
	out[10], out[11] = 0, 0
	facch1Ch.addCRC(out[:12])
}

// udch is the data channel: the RAN, 22 bytes of data, the CRC and the tail.
type udch [26]byte

func (u *udch) decode(frame []byte) bool { return udchCh.decode(frame, sacchStart, u[:]) }
func (u *udch) encode(frame []byte)      { udchCh.encode(u[:23], frame, sacchStart) }

// layer3 is a message, collected from a FACCH1, a UDCH or four SACCHs.
type layer3 [23]byte

func (l *layer3) typ() byte     { return l[0] & 0x3F }
func (l *layer3) src() uint16   { return uint16(l[3])<<8 | uint16(l[4]) }
func (l *layer3) dst() uint16   { return uint16(l[5])<<8 | uint16(l[6]) }
func (l *layer3) private() bool { return l[2]&0x80 != 0 }

// addSACCH puts in the 18 bits of a SACCH, which carries a quarter of a VCALL
// message. mask records which quarters there are; it returns true when the
// message is complete.
func (l *layer3) addSACCH(s []byte, mask *byte) bool {
	part := 3 - int(s[0]>>6)
	for i := 0; i < 18; i++ {
		setBit(l[:], part*18+i, getBit(s, 8+i))
	}
	if part == 0 {
		*mask = 0
		if l.typ() == msgVCall {
			*mask = 1
		}
	} else {
		*mask |= 1 << part
	}
	return *mask == 0x0F && l.typ() == msgVCall
}

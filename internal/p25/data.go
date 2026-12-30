// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   P25Data.cpp, P25LowSpeedData.cpp, P25NID.cpp
//
// Copyright (C) 2016,2017,2018,2023,2024,2025 Jonathan Naylor G4KLX
// Copyright (C) 2018 Bryan Biedenkapp N2PLL
//
// The original is licensed under the GNU General Public License, version 2 or
// (at your option) any later version.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package p25

import "monsdvm/internal/dmr"

const (
	maxNIDErrors = 4 // of 64 bits
	maxLSDErrors = 3 // of 16 bits
)

// lduParts is where the six pieces of the link control (LDU1) or the encryption
// data (LDU2) are. Each holds 24 bits as four Hamming (10,6) words.
var lduParts = [6][2]int{{410, 452}, {600, 640}, {788, 830}, {978, 1020}, {1168, 1208}, {1356, 1398}}

// linkControl says who calls whom. The message indicator, algorithm and key are
// not kept: as upstream, everything is sent on as not encrypted.
type linkControl struct {
	lcf       byte
	mfID      byte
	emergency bool
	service   byte
	src, dst  uint32
}

func readParts(ldu []byte) (rs [18]byte) {
	var raw [6]byte
	for i, p := range lduParts {
		extract(ldu, raw[:], p[0], p[1])
		for j := 0; j < 4; j++ {
			putBits(rs[:], i*24+j*6, 6, hammingDecode1063(getBits(raw[:], j*10, 10)))
		}
	}
	return
}

func writeParts(ldu []byte, rs *[18]byte) {
	var raw [6]byte
	for i, p := range lduParts {
		for j := 0; j < 4; j++ {
			d := getBits(rs[:], i*24+j*6, 6)
			putBits(raw[:], j*10, 10, d<<4|hamming1063(d))
		}
		insert(raw[:], ldu, p[0], p[1])
	}
}

// decodeLDU1 returns false if the link control cannot be read, or if it does not
// say who is calling.
func decodeLDU1(ldu []byte) (linkControl, bool) {
	rs := readParts(ldu)
	if !rs241213.decode(rs[:]) {
		return linkControl{}, false
	}
	lc := linkControl{lcf: rs[0], mfID: rs[1], src: be24(rs[6:])}
	switch lc.lcf {
	case lcfGroup:
		lc.emergency = rs[2]&0x80 != 0
		lc.dst = uint32(rs[4])<<8 | uint32(rs[5])
	case lcfPrivate:
		lc.dst = be24(rs[3:])
	default:
		return linkControl{}, false
	}
	return lc, true
}

func (lc *linkControl) encodeLDU1(ldu []byte) {
	var rs [18]byte
	rs[0], rs[1] = lc.lcf, lc.mfID
	if lc.lcf == lcfPrivate {
		putBE24(rs[3:], lc.dst)
	} else {
		if lc.emergency {
			rs[2] = 0x80
		}
		rs[4], rs[5] = byte(lc.dst>>8), byte(lc.dst)
	}
	putBE24(rs[6:], lc.src)
	rs241213.encode(rs[:])
	writeParts(ldu, &rs)
}

func encodeLDU2(ldu []byte) {
	var rs [18]byte
	rs[9] = algoClear
	rs24169.encode(rs[:])
	writeParts(ldu, &rs)
}

// headerValid reports whether a header can be read. What it says comes again in
// the first LDU1.
func headerValid(frame []byte) bool {
	var raw [84]byte
	var rs [27]byte
	extract(frame, raw[:], nidStop, 780)
	for i := 0; i < 36; i++ {
		d, _ := dmr.Golay24128Decode(getBits(raw[:], i*18, 18))
		putBits(rs[:], i*6, 6, d&0x3F)
	}
	return rs362017.decode(rs[:])
}

func (lc *linkControl) encodeHeader(frame []byte) {
	var rs [27]byte
	rs[9], rs[10] = lc.mfID, algoClear
	rs[13], rs[14] = byte(lc.dst>>8), byte(lc.dst)
	rs362017.encode(rs[:])
	var raw [84]byte
	for i := 0; i < 36; i++ {
		putBits(raw[:], i*18, 18, dmr.Golay24128Encode(getBits(rs[:], i*6, 6)))
	}
	insert(raw[:], frame, nidStop, 780)
}

// decodeTSDU reads a trunking message. Radios also send some of them, such as a
// call alert, on conventional channels.
func decodeTSDU(frame []byte) (linkControl, bool) {
	var raw [25]byte
	var b [12]byte
	extract(frame, raw[:], nidStop, 318)
	if !trellisDecode12(raw[:], b[:]) || !dmr.CheckCCITT162(b[:]) {
		return linkControl{}, false
	}
	lc := linkControl{lcf: b[0] & 0x3F, mfID: b[1]}
	switch lc.lcf {
	case lcfGroup:
		lc.emergency = b[2]&0x80 != 0
		lc.dst = uint32(b[5])<<8 | uint32(b[6])
		lc.src = be24(b[7:])
	case lcfCallAlert, lcfAckRspFNE:
		lc.service = b[2]
		lc.dst = be24(b[4:])
		lc.src = be24(b[7:])
	}
	return lc, true
}

func (lc *linkControl) encodeTSDU(frame []byte) {
	var b [12]byte
	b[0], b[1] = lc.lcf|0x80, lc.mfID
	switch lc.lcf {
	case lcfGrant: // the channel in b[3] and b[4] is 0 without trunking
		b[2] = lc.service
		b[5], b[6] = byte(lc.dst>>8), byte(lc.dst)
		putBE24(b[7:], lc.src)
	case lcfCallAlert:
		putBE24(b[4:], lc.dst)
		putBE24(b[7:], lc.src)
	case lcfAckRspFNE:
		b[2] = lc.service
		putBE24(b[4:], lc.dst)
		putBE24(b[7:], lc.src)
	}
	dmr.AddCCITT162(b[:])
	var raw [25]byte
	trellisEncode12(b[:], raw[:])
	insert(raw[:], frame, nidStop, 318)
}

func be24(b []byte) uint32 { return uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2]) }

func putBE24(b []byte, v uint32) { b[0], b[1], b[2] = byte(v>>16), byte(v>>8), byte(v) }

// lsdParity is the check byte of each low speed data byte. The code is linear, so
// the values for the eight single bits give the rest.
var lsdParity = func() (t [256]byte) {
	for i, p := range [8]byte{0x39, 0x72, 0xE4, 0xF1, 0xDB, 0x8F, 0x27, 0x4E} {
		for v := range t {
			if v>>i&1 != 0 {
				t[v] ^= p
			}
		}
	}
	return
}()

// lowSpeedData is the two bytes of slow data in each LDU.
type lowSpeedData [2]byte

// regenerateLSD corrects the low speed data in an LDU and returns it.
func regenerateLSD(ldu []byte) (lsd lowSpeedData) {
	var raw [4]byte
	extract(ldu, raw[:], 1546, 1578)
	for i := range lsd {
		w := raw[i*2 : i*2+2]
		for a := 0; a < 256; a++ {
			if bitErrors([]byte{byte(a), lsdParity[a]}, w) <= maxLSDErrors {
				w[0], w[1] = byte(a), lsdParity[a]
				break
			}
		}
		lsd[i] = w[0]
	}
	insert(raw[:], ldu, 1546, 1578)
	return
}

func (lsd lowSpeedData) encode(ldu []byte) {
	raw := [4]byte{lsd[0], lsdParity[lsd[0]], lsd[1], lsdParity[lsd[1]]}
	insert(raw[:], ldu, 1546, 1578)
}

// nidCodec knows the network identifier of each kind of frame for one NAC.
type nidCodec map[byte][nidBytes]byte

// nidDUIDs is in the order in which upstream tries them.
var nidDUIDs = [7]byte{duidLDU1, duidLDU2, duidTerm, duidTermLC, duidHeader, duidTSDU, duidPDU}

func newNIDCodec(nac uint16) nidCodec {
	c := make(nidCodec, len(nidDUIDs))
	for _, d := range nidDUIDs {
		v := bchEncode(nac<<4|uint16(d)) << 1
		if d == duidLDU1 || d == duidLDU2 {
			v |= 1 // parity
		}
		var b [nidBytes]byte
		for i := range b {
			b[i] = byte(v >> (56 - 8*i))
		}
		c[d] = b
	}
	return c
}

// decode returns the kind of a frame. A frame with another NAC is not valid.
func (c nidCodec) decode(frame []byte) (byte, bool) {
	var raw [nidBytes]byte
	extract(frame, raw[:], nidStart, nidStop)
	for _, d := range nidDUIDs {
		want := c[d]
		if bitErrors(raw[:], want[:]) <= maxNIDErrors {
			return d, true
		}
	}
	return 0, false
}

func (c nidCodec) encode(frame []byte, duid byte) {
	b := c[duid]
	insert(b[:], frame, nidStart, nidStop)
}

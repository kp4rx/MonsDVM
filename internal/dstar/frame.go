// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   DStarDefines.h, DStarHeader.cpp, DStarSlowData.cpp, CRC.cpp, AMBEFEC.cpp
// and DStarGateway (https://github.com/F4FXL/DStarGateway):
//   Common/TextCollector.cpp
//
// Copyright (C) 2010-2011,2014-2016,2018-2019,2021,2023,2025 Jonathan Naylor G4KLX
// Copyright (C) 2016 Mathias Weyland HB9FRV
// Copyright (C) 2017 Thomas A. Early N7TAE
// Copyright (C) 2021 Geoffrey Merck F4FXL / KC3FRA
//
// The originals are licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package dstar

import (
	"bytes"
	"math/bits"
	"strings"

	"monsdvm/internal/dmr"
)

const (
	headerLen = 41
	frameLen  = 12 // 9 bytes of voice, 3 of slow data
	voiceLen  = 9
	frameMs   = 20
	syncEvery = 21 // frames
)

const (
	flagRepeater    = 0x40
	flagInterrupted = 0x20
	flagUrgent      = 0x08
	flagUnavailable = 0x01
)

const (
	slowText     = 0x40
	slowHeader   = 0x50
	slowFast     = 0x80
	slowTypeMask = 0xF0
	slowFastMask = 0xE0
	slowFastMax  = 0x9C // a block of fast data holds up to 28 bytes
)

var (
	syncBytes   = []byte{0x55, 0x2D, 0x16}
	nullSlow    = []byte{0x16, 0x29, 0xF5} // "fff", scrambled
	nullVoice   = []byte{0x9E, 0x8D, 0x32, 0x88, 0x26, 0x1A, 0x3F, 0x61, 0xE8}
	nullVoiceSc = []byte{0xEE, 0xC2, 0xA1, 0xC8, 0x42, 0x6E, 0x52, 0x51, 0xC3} // nullVoice as sent with fast data
	endPattern  = []byte{0x55, 0x55, 0x55, 0x55, 0xC8, 0x7A}
	scrambler   = [3]byte{0x70, 0x4F, 0x93}

	dtmfMask = [voiceLen]byte{0x82, 0x08, 0x20, 0x82, 0x00, 0x00, 0x82, 0x00, 0x00}
	dtmfSig  = [voiceLen]byte{0x82, 0x08, 0x20, 0x82, 0x00, 0x00, 0x00, 0x00, 0x00}
)

// voice is a voice frame with its slow data.
type voice [frameLen]byte

func (v *voice) isSync() bool { return bytes.Equal(v[voiceLen:], syncBytes) }

func (v *voice) setSlow(b []byte) { copy(v[voiceLen:], b) }

// blankDTMF replaces a DTMF tone with silence.
func (v *voice) blankDTMF() {
	for i, m := range dtmfMask {
		if v[i]&m != dtmfSig[i] {
			return
		}
	}
	copy(v[:], nullVoice)
}

// nullFrame is a frame of silence, with the sync if n is 0.
func nullFrame(n byte) voice {
	var v voice
	copy(v[:], nullVoice)
	if n == 0 {
		v.setSlow(syncBytes)
	} else {
		v.setSlow(nullSlow)
	}
	return v
}

// endFrame is the end of a transmission as the reflectors expect it.
func endFrame() voice {
	var v voice
	copy(v[:], endPattern)
	return v
}

// regenerate corrects the voice bits in place and returns the number of errors.
func (v *voice) regenerate() uint {
	// Bit i of the codewords A and B is spread over the frame every 6 bits.
	word := func(first uint) (w uint32) {
		for i := uint(0); i < 24; i++ {
			p := codeBit(first, i)
			w = w<<1 | uint32(v[p>>3]>>(7-p&7)&1)
		}
		return w
	}
	put := func(first uint, w uint32) {
		for i := uint(0); i < 24; i++ {
			p := codeBit(first, i)
			m := byte(0x80) >> (p & 7)
			if w&(0x800000>>i) != 0 {
				v[p>>3] |= m
			} else {
				v[p>>3] &^= m
			}
		}
	}

	origA, origB := word(0), word(2)
	dataA, ok1 := dmr.Golay24128Decode(origA)
	p := prng(dataA)
	dataB, ok2 := dmr.Golay24128Decode(origB ^ p)

	a := dmr.Golay24128Encode(dataA)
	b := dmr.Golay24128Encode(dataB) ^ p
	put(0, a)
	put(2, b)
	if !ok1 || !ok2 {
		return 10
	}
	return uint(bits.OnesCount32(a^origA) + bits.OnesCount32(b^origB))
}

func codeBit(first, i uint) uint {
	if i >= 12 {
		first++
		i -= 12
	}
	return first + 6*i
}

// prng returns the whitening bits of codeword B, which depend on the data in A.
func prng(data uint32) uint32 {
	p := 16 * data & 0xFFFF
	var w uint32
	for i := 0; i < 24; i++ {
		p = (173*p + 13849) & 0xFFFF
		w = w<<1 | p>>15
	}
	return w
}

// crc16 is the CCITT checksum of a radio header, low byte first on air.
func crc16(in []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range in {
		crc ^= uint16(b)
		for i := 0; i < 8; i++ {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0x8408
			} else {
				crc >>= 1
			}
		}
	}
	return ^crc
}

// header is a radio header: 3 flags, RPT2, RPT1, UR, MY, MY2, checksum.
type header [headerLen]byte

func newHeader(rpt1, rpt2, your, my1, my2 string) header {
	var h header
	h.setRepeaters(rpt1, rpt2)
	pad(h[19:27], your)
	pad(h[27:35], my1)
	pad(h[35:39], my2)
	return h
}

// pad fills dst with s and spaces.
func pad(dst []byte, s string) {
	for i := copy(dst, s); i < len(dst); i++ {
		dst[i] = ' '
	}
}

func (h *header) rpt2() string { return string(h[3:11]) }
func (h *header) rpt1() string { return string(h[11:19]) }
func (h *header) your() string { return string(h[19:27]) }
func (h *header) my1() string  { return string(h[27:35]) }
func (h *header) my2() string  { return string(h[35:39]) }

func (h *header) setRepeaters(rpt1, rpt2 string) {
	pad(h[3:11], rpt2)
	pad(h[11:19], rpt1)
}

func (h *header) setCQ()           { pad(h[19:27], "CQCQCQ") }
func (h *header) isRepeater() bool { return h[0]&flagRepeater != 0 }
func (h *header) clearFlags()      { h[0], h[1], h[2] = 0, 0, 0 }

func (h *header) seal() {
	crc := crc16(h[:headerLen-2])
	h[headerLen-2], h[headerLen-1] = byte(crc), byte(crc>>8)
}

func (h *header) valid() bool {
	crc := crc16(h[:headerLen-2])
	return h[headerLen-2] == byte(crc) && h[headerLen-1] == byte(crc>>8)
}

// slowData collects the header and the text sent in the slow data.
type slowData struct {
	buf      [6]byte
	second   bool
	complete bool

	header    [45]byte
	headerLen int
	text      [20]byte
	textBits  byte
}

// sync starts a new group of 20 slow data frames. The text goes on, because it
// can be spread over more than one group when position data is sent as well.
func (s *slowData) sync() {
	s.headerLen = 0
	s.second = false
	s.complete = false
}

func (s *slowData) add(v *voice) {
	o := 0
	if s.second {
		o = 3
	}
	for i, m := range scrambler {
		s.buf[o+i] = v[voiceLen+i] ^ m
	}
	s.complete = s.second
	s.second = !s.second
	if !s.complete {
		return
	}

	if s.buf[0]&slowTypeMask == slowHeader && s.headerLen < len(s.header) {
		s.headerLen += copy(s.header[s.headerLen:], s.buf[1:])
	}
	if n := s.buf[0] - slowText; n < 4 {
		for i, c := range s.buf[1:] {
			s.text[int(n)*5+i] = c & 0x7F
		}
		s.textBits |= 1 << n
	}
}

// takeText returns the text once after it is complete.
func (s *slowData) takeText() (string, bool) {
	if s.textBits != 0x0F {
		return "", false
	}
	s.textBits = 0
	return string(s.text[:]), true
}

// getHeader returns the header if a whole and valid one has been received.
func (s *slowData) getHeader() (header, bool) {
	var h header
	if s.headerLen < len(s.header) {
		return h, false
	}
	copy(h[:], s.header[:])
	h[0] &= flagInterrupted | flagUrgent | flagRepeater
	h[1], h[2] = 0, 0
	for i := 3; i < 39; i++ {
		h[i] &= 0x7F
	}
	return h, h.valid()
}

func (s *slowData) isFast() bool { return s.buf[0]&slowFastMask == slowFast }

// textFrames encodes a text as the slow data of 8 frames.
func textFrames(text string) [8][3]byte {
	var t [20]byte
	pad(t[:], text)
	var out [8][3]byte
	for n := 0; n < 4; n++ {
		b := [6]byte{slowText | byte(n)}
		copy(b[1:], t[n*5:n*5+5])
		for i := range b {
			out[n*2+i/3][i%3] = b[i] ^ scrambler[i%3]
		}
	}
	return out
}

// printable makes something received fit for display.
func printable(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return ' '
		}
		return r
	}, s))
}

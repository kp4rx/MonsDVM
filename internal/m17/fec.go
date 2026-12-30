// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   M17Convolution.cpp, M17CRC.cpp, M17Utils.cpp, M17LSF.cpp, M17Defines.h
//
// Copyright (C) 2020,2021,2023-2025 Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package m17

import (
	"bytes"
	"encoding/binary"
	"strings"

	"monsdvm/internal/dmr"
)

const (
	frameBytes   = 48
	syncBytes    = 2
	lsfBytes     = 30
	metaBytes    = 14
	fragBytes    = lsfBytes / 6
	lichFECBytes = 12
	payloadBytes = 16
	dataBytes    = 2 + payloadBytes // frame number and payload

	packetType = 0 // the other value is a stream

	typeData      = 1
	typeVoice     = 2
	typeVoiceData = 3

	encryptionNone   = 0
	subTypeText      = 0
	subTypeCallsigns = 2
)

func bit(p []byte, i int) byte { return p[i>>3] >> (7 - i&7) & 1 }

func setBit(p []byte, i int, b byte) {
	mask := byte(0x80) >> (i & 7)
	if b != 0 {
		p[i>>3] |= mask
	} else {
		p[i>>3] &^= mask
	}
}

// ---- Convolutional code, rate 1/2, K=5, punctured ----

// The bits that are not sent: 120 of the 488 of a link setup frame, 24 of the 296
// of a stream frame.
func puncturedLSF(i int) bool  { i %= 61; return i&3 == 2 }
func puncturedData(i int) bool { return i%12 == 11 }

func encodeConv(in, out []byte, bits int, punctured func(int) bool) {
	var d1, d2, d3, d4 byte
	n := 0
	put := func(k int, b byte) {
		if !punctured(k) {
			setBit(out, n, b)
			n++
		}
	}
	for i := 0; i < bits+4; i++ { // four zeros at the end flush the encoder
		var d byte
		if i < bits {
			d = bit(in, i)
		}
		put(2*i, d^d3^d4)
		put(2*i+1, d^d1^d2^d4)
		d1, d2, d3, d4 = d, d1, d2, d3
	}
}

var (
	branch1 = [8]int{0, 0, 0, 0, 2, 2, 2, 2}
	branch2 = [8]int{0, 2, 2, 0, 0, 2, 2, 0}
)

// decodeConv is a Viterbi decoder. It returns the number of corrected bits.
func decodeConv(in, out []byte, bits int, punctured func(int) bool) int {
	var (
		metrics   [2][16]int
		decisions [lsfBytes*8 + 4]uint16
		erased    int
	)
	n := 0
	get := func(k int) int {
		if punctured(k) {
			erased++
			return 1
		}
		b := bit(in, n)
		n++
		return int(b) * 2
	}
	old, next := &metrics[0], &metrics[1]
	for i := 0; i < bits+4; i++ {
		s0, s1 := get(2*i), get(2*i+1)
		var dec uint16
		for j := 0; j < 8; j++ {
			metric := abs(branch1[j]-s0) + abs(branch2[j]-s1)
			m0, m1 := old[j]+metric, old[j+8]+4-metric
			if m0 >= m1 {
				m0 = m1
				dec |= 1 << (2 * j)
			}
			next[2*j] = m0
			m0, m1 = old[j]+4-metric, old[j+8]+metric
			if m0 >= m1 {
				m0 = m1
				dec |= 2 << (2 * j)
			}
			next[2*j+1] = m0
		}
		decisions[i] = dec
		old, next = next, old
	}

	state := uint32(0)
	for i := bits - 1; i >= 0; i-- {
		b := byte(decisions[i+4] >> (state >> 4) & 1)
		state = uint32(b)<<7 | state>>1
		setBit(out, i, b)
	}
	cost := old[0]
	for _, m := range old {
		cost = min(cost, m)
	}
	return cost/2 - erased/2
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// ---- CRC ----

var crcTable = func() (t [256]uint16) {
	for i := range t {
		c := uint16(i) << 8
		for j := 0; j < 8; j++ {
			if c&0x8000 != 0 {
				c = c<<1 ^ 0x5935
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return t
}()

func crc16(p []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range p {
		crc = crc<<8 ^ crcTable[byte(crc>>8)^b]
	}
	return crc
}

// ---- Callsigns ----

const (
	callsignChars = " ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-/."

	callHash      = 262144000000000 // 40^9: a callsign with "#" in front
	callInvalid   = 268697600000000
	callBroadcast = 1<<48 - 1
)

func encodeCallsign(callsign string, out []byte) {
	var enc uint64
	if strings.TrimRight(callsign, " ") == "ALL" {
		enc = callBroadcast
	} else {
		for i := min(len(callsign), 9) - 1; i >= 0; i-- {
			if i == 0 && callsign[0] == '#' {
				enc += callHash
			} else {
				enc = enc*40 + uint64(max(strings.IndexByte(callsignChars, callsign[i]), 0))
			}
		}
	}
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], enc)
	copy(out[:6], b[2:])
}

func decodeCallsign(in []byte) string {
	var b [8]byte
	copy(b[2:], in[:6])
	enc := binary.BigEndian.Uint64(b[:])
	switch {
	case enc == callBroadcast:
		return "ALL"
	case enc >= callInvalid:
		return "Invalid"
	}
	call := make([]byte, 0, 10)
	if enc >= callHash {
		call = append(call, '#')
		enc -= callHash
	}
	for ; enc > 0; enc /= 40 {
		call = append(call, callsignChars[enc%40])
	}
	return string(call)
}

// ---- Link setup frame ----

// lsf holds destination, source, type and META field. The CRC in the last two
// bytes is only right after seal or valid.
type lsf [lsfBytes]byte

func (l *lsf) source() string { return decodeCallsign(l[6:]) }
func (l *lsf) dest() string   { return decodeCallsign(l[0:]) }
func (l *lsf) meta() []byte   { return l[14 : 14+metaBytes] }

func (l *lsf) stream() byte     { return l[13] & 1 }
func (l *lsf) dataType() byte   { return l[13] >> 1 & 3 }
func (l *lsf) encryption() byte { return l[13] >> 3 & 3 }
func (l *lsf) subType() byte    { return l[13] >> 5 & 3 }
func (l *lsf) can() byte        { return l[12]<<1&0x0E | l[13]>>7 }

func (l *lsf) setCAN(can byte) {
	l[13] = l[13]&0x7F | can<<7
	l[12] = l[12]&0xF8 | can>>1&7
}

// setCallsigns puts callsigns into the META field.
func (l *lsf) setCallsigns(first, second string) {
	l[13] = l[13]&^0x78 | subTypeCallsigns<<5
	clear(l.meta())
	encodeCallsign(first, l[14:])
	if second != "" {
		encodeCallsign(second, l[20:])
	}
}

func (l *lsf) seal() {
	binary.BigEndian.PutUint16(l[lsfBytes-2:], crc16(l[:lsfBytes-2]))
}

func (l *lsf) valid() bool {
	return *l != lsf{} && crc16(l[:lsfBytes-2]) == binary.BigEndian.Uint16(l[lsfBytes-2:])
}

// ---- LICH: a sixth of the link setup frame in each stream frame ----

func encodeLICH(l *lsf, n int, out []byte) {
	var frag [6]byte
	copy(frag[:], l[n*fragBytes:(n+1)*fragBytes])
	frag[5] = byte(n) << 5
	for i := 0; i < 2; i++ {
		p, q := frag[3*i:], out[6*i:]
		a := dmr.Golay24128Encode(uint32(p[0])<<4 | uint32(p[1])>>4)
		b := dmr.Golay24128Encode(uint32(p[1]&0x0F)<<8 | uint32(p[2]))
		q[0], q[1], q[2] = byte(a>>16), byte(a>>8), byte(a)
		q[3], q[4], q[5] = byte(b>>16), byte(b>>8), byte(b)
	}
}

func decodeLICH(in []byte) (frag [fragBytes]byte, n int, ok bool) {
	var v [4]uint32
	for i := range v {
		if v[i], ok = dmr.Golay24128DecodeBytes(in[3*i:]); !ok {
			return frag, 0, false
		}
	}
	frag = [fragBytes]byte{byte(v[0] >> 4), byte(v[0]<<4 | v[1]>>8), byte(v[1]), byte(v[2] >> 4), byte(v[2]<<4 | v[3]>>8)}
	n = int(v[3] >> 5 & 7)
	return frag, n, n < lsfBytes/fragBytes
}

func (l *lsf) setFragment(frag [fragBytes]byte, n int) { copy(l[n*fragBytes:], frag[:]) }

// ---- Text in the META field ----

// textCollector joins the up to four parts of a text.
type textCollector struct {
	parts [4][metaBytes - 1]byte
	seen  byte
}

// add takes a META field and returns the text once it is complete.
func (t *textCollector) add(l *lsf) (string, bool) {
	if l.encryption() != encryptionNone || l.subType() != subTypeText {
		return "", false
	}
	// The high half of the first byte tells which parts there are, the low half
	// which one this is.
	meta := l.meta()
	for i := range t.parts {
		if meta[0]&0x0F == 1<<i {
			copy(t.parts[i][:], meta[1:])
		}
	}
	t.seen |= meta[0]
	n := map[byte]int{0x11: 1, 0x33: 2, 0x77: 3, 0xFF: 4}[t.seen]
	if n == 0 {
		return "", false
	}
	t.seen = 0
	text := bytes.Join([][]byte{t.parts[0][:], t.parts[1][:], t.parts[2][:], t.parts[3][:]}[:n], nil)
	return cleanText(text), true
}

func cleanText(p []byte) string {
	s := strings.ToValidUTF8(string(bytes.TrimRight(p, "\x00 ")), "?")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7F {
			return ' '
		}
		return r
	}, s))
}

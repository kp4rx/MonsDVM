// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   DMRSlotType.cpp, DMRLC.cpp, DMRFullLC.cpp, DMRShortLC.cpp, DMREMB.cpp,
//   DMREmbeddedData.cpp, DMRTA.cpp, DMRCSBK.cpp, DMRDataHeader.cpp, Sync.cpp
//
// Copyright (C) 2015-2023,2025 Jonathan Naylor G4KLX
// Copyright (C) 2012 Ian Wraith
// Copyright (C) 2018 Shawn Chain BG5HHP
// Copyright (C) 2019 Patrick Maier DK5MP
// Copyright (C) 2026 Adrian Musceac YO8RZZ
//
// The original is licensed under the GNU General Public License, version 2 or later
// (DMRTA.cpp: version 2 only).
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package dmr

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"monsdvm/internal/model"
)

// ---------------------------------------------------------------------------
// SlotType (exact port of DMRSlotType.cpp)
// ---------------------------------------------------------------------------

// SlotType encodes/decodes the 4-bit ColorCode and 4-bit DataType protected by Golay(20,8,7).
type SlotType struct {
	ColorCode uint8
	DataType  uint8
}

// Decode extracts ColorCode and DataType from a 33-byte DMR frame.
func (st *SlotType) Decode(data []byte) {
	if len(data) < FrameLengthBytes {
		return
	}
	var buf [3]byte
	buf[0] = ((data[12] << 2) & 0xFC) | ((data[13] >> 6) & 0x03)
	buf[1] = ((data[13] << 2) & 0xC0) | ((data[19] << 2) & 0x3C) | ((data[20] >> 6) & 0x03)
	buf[2] = (data[20] << 2) & 0xF0

	code := Golay2087Decode(buf[:])
	st.ColorCode = (code >> 4) & 0x0F
	st.DataType = code & 0x0F
}

// Encode writes ColorCode and DataType into a 33-byte DMR frame.
func (st *SlotType) Encode(data []byte) {
	if len(data) < FrameLengthBytes {
		return
	}
	var buf [3]byte
	buf[0] = ((st.ColorCode << 4) & 0xF0) | (st.DataType & 0x0F)
	Golay2087Encode(buf[:])

	data[12] = (data[12] & 0xC0) | ((buf[0] >> 2) & 0x3F)
	data[13] = (data[13] & 0x0F) | ((buf[0] << 6) & 0xC0) | ((buf[1] >> 2) & 0x30)
	data[19] = (data[19] & 0xF0) | ((buf[1] >> 2) & 0x0F)
	data[20] = (data[20] & 0x03) | ((buf[1] << 6) & 0xC0) | ((buf[2] >> 2) & 0x3C)
}

// ---------------------------------------------------------------------------
// LC (Link Control, exact port of DMRLC.cpp)
// ---------------------------------------------------------------------------

// LC represents a 9-byte (72-bit) DMR Link Control payload.
type LC struct {
	PF      bool
	R       bool
	FLCO    model.FLCO
	FID     uint8
	Options uint8
	SrcID   uint32
	DstID   uint32
}

// NewLC creates a new Link Control struct with the given FLCO, SrcID, and DstID.
func NewLC(flco model.FLCO, srcID, dstID uint32) *LC {
	return &LC{
		FLCO:  flco,
		SrcID: srcID & 0xFFFFFF,
		DstID: dstID & 0xFFFFFF,
	}
}

// LCFromBytes decodes a 9-byte LC payload.
func LCFromBytes(b []byte) *LC {
	if len(b) < 9 {
		return &LC{}
	}
	return &LC{
		PF:      (b[0] & 0x80) != 0,
		R:       (b[0] & 0x40) != 0,
		FLCO:    model.FLCO(b[0] & 0x3F),
		FID:     b[1],
		Options: b[2],
		DstID:   uint32(b[3])<<16 | uint32(b[4])<<8 | uint32(b[5]),
		SrcID:   uint32(b[6])<<16 | uint32(b[7])<<8 | uint32(b[8]),
	}
}

// LCFromBits decodes a 72-bit LC payload.
func LCFromBits(bits []bool) *LC {
	if len(bits) < 72 {
		return &LC{}
	}
	var raw [9]byte
	for i := 0; i < 9; i++ {
		raw[i] = bitsToByteBE(bits[i*8 : i*8+8])
	}
	return LCFromBytes(raw[:])
}

// Bytes serializes LC into 9 bytes.
func (lc *LC) Bytes() [9]byte {
	var b [9]byte
	b[0] = byte(lc.FLCO) & 0x3F
	if lc.PF {
		b[0] |= 0x80
	}
	if lc.R {
		b[0] |= 0x40
	}
	b[1] = lc.FID
	b[2] = lc.Options
	b[3] = byte(lc.DstID >> 16)
	b[4] = byte(lc.DstID >> 8)
	b[5] = byte(lc.DstID)
	b[6] = byte(lc.SrcID >> 16)
	b[7] = byte(lc.SrcID >> 8)
	b[8] = byte(lc.SrcID)
	return b
}

// WriteBits writes the 72-bit representation of LC into bits[:72].
func (lc *LC) WriteBits(bits []bool) {
	raw := lc.Bytes()
	for i := 0; i < 9; i++ {
		byteToBitsBE(raw[i], bits[i*8:])
	}
}

// OVCM reports whether the Open Voice Call Mode bit is set.
func (lc *LC) OVCM() bool {
	return (lc.Options & 0x04) != 0
}

// SetOVCM sets or clears the Open Voice Call Mode bit.
func (lc *LC) SetOVCM(on bool) {
	if on {
		lc.Options |= 0x04
	} else {
		lc.Options &^= 0x04
	}
}

// ---------------------------------------------------------------------------
// FullLC (exact port of DMRFullLC.cpp)
// ---------------------------------------------------------------------------

// DecodeFullLC decodes a Voice LC Header or Terminator with LC from a 33-byte DMR frame.
func DecodeFullLC(data []byte, dataType model.DataType) (*LC, bool) {
	if len(data) < FrameLengthBytes {
		return nil, false
	}
	var bptc BPTC19696
	var lcData [12]byte
	bptc.Decode(data, lcData[:])

	switch dataType {
	case model.DTVoiceLCHeader:
		lcData[9] ^= VoiceLCHeaderCRCMask[0]
		lcData[10] ^= VoiceLCHeaderCRCMask[1]
		lcData[11] ^= VoiceLCHeaderCRCMask[2]
	case model.DTTerminatorWithLC:
		lcData[9] ^= TerminatorWithLCCRCMask[0]
		lcData[10] ^= TerminatorWithLCCRCMask[1]
		lcData[11] ^= TerminatorWithLCCRCMask[2]
	default:
		return nil, false
	}

	if !RS129Check(lcData[:]) {
		return nil, false
	}
	return LCFromBytes(lcData[:9]), true
}

// EncodeFullLC encodes a Full LC into a 33-byte DMR Voice LC Header or Terminator frame.
func EncodeFullLC(lc *LC, data []byte, dataType model.DataType) bool {
	if lc == nil || len(data) < FrameLengthBytes {
		return false
	}
	var lcData [12]byte
	raw := lc.Bytes()
	copy(lcData[:9], raw[:])
	parity := RS129Encode(lcData[:9])

	switch dataType {
	case model.DTVoiceLCHeader:
		lcData[9] = parity[2] ^ VoiceLCHeaderCRCMask[0]
		lcData[10] = parity[1] ^ VoiceLCHeaderCRCMask[1]
		lcData[11] = parity[0] ^ VoiceLCHeaderCRCMask[2]
	case model.DTTerminatorWithLC:
		lcData[9] = parity[2] ^ TerminatorWithLCCRCMask[0]
		lcData[10] = parity[1] ^ TerminatorWithLCCRCMask[1]
		lcData[11] = parity[0] ^ TerminatorWithLCCRCMask[2]
	default:
		return false
	}

	var bptc BPTC19696
	bptc.Encode(lcData[:], data)
	return true
}

// ---------------------------------------------------------------------------
// ShortLC (exact port of DMRShortLC.cpp for Duplex CACH)
// ---------------------------------------------------------------------------

// EncodeShortLC encodes 5 bytes (36 bits in bits 4..39) into a 9-byte CACH Short LC.
func EncodeShortLC(in, out []byte) {
	if len(in) < 5 || len(out) < 9 {
		return
	}
	var bData [40]bool
	for i := 0; i < 5; i++ {
		byteToBitsBE(in[i], bData[i*8:])
	}

	var deInter [68]bool
	pos := 4
	for a := 0; a < 12; a++ {
		deInter[a] = bData[pos]
		pos++
	}
	for a := 17; a < 29; a++ {
		deInter[a] = bData[pos]
		pos++
	}
	for a := 34; a < 46; a++ {
		deInter[a] = bData[pos]
		pos++
	}

	HammingEncode17123(deInter[0:17])
	HammingEncode17123(deInter[17:34])
	HammingEncode17123(deInter[34:51])

	for c := 0; c < 17; c++ {
		deInter[c+51] = xorB(deInter[c], deInter[c+17], deInter[c+34])
	}

	var raw [72]bool
	for a := 0; a < 67; a++ {
		interleaveSeq := (a * 4) % 67
		raw[interleaveSeq] = deInter[a]
	}
	raw[67] = deInter[67]

	for i := 0; i < 9; i++ {
		out[i] = bitsToByteBE(raw[i*8 : i*8+8])
	}
}

// DecodeShortLC decodes a 9-byte CACH Short LC into 5 bytes (36 bits in bits 4..39).
func DecodeShortLC(in, out []byte) bool {
	if len(in) < 9 || len(out) < 5 {
		return false
	}
	var raw [72]bool
	for i := 0; i < 9; i++ {
		byteToBitsBE(in[i], raw[i*8:])
	}

	var deInter [68]bool
	for a := 0; a < 67; a++ {
		interleaveSeq := (a * 4) % 67
		deInter[a] = raw[interleaveSeq]
	}
	deInter[67] = raw[67]

	HammingDecode17123(deInter[0:17])
	HammingDecode17123(deInter[17:34])
	HammingDecode17123(deInter[34:51])

	for c := 0; c < 17; c++ {
		bit := xorB(deInter[c], deInter[c+17], deInter[c+34])
		if bit != deInter[c+51] {
			return false
		}
	}

	var bData [40]bool
	pos := 4
	for a := 0; a < 12; a++ {
		bData[pos] = deInter[a]
		pos++
	}
	for a := 17; a < 29; a++ {
		bData[pos] = deInter[a]
		pos++
	}
	for a := 34; a < 46; a++ {
		bData[pos] = deInter[a]
		pos++
	}
	for i := 0; i < 5; i++ {
		out[i] = bitsToByteBE(bData[i*8 : i*8+8])
	}
	return true
}

// ---------------------------------------------------------------------------
// EMB (Embedded Signalling, exact port of DMREMB.cpp)
// ---------------------------------------------------------------------------

// EMB represents the 16-bit QR(16,7,6)-protected EMB field in DMR voice bursts B..F.
type EMB struct {
	ColorCode uint8
	PI        bool
	LCSS      uint8
}

// Decode extracts ColorCode, PI, and LCSS from a 33-byte DMR voice frame.
func (e *EMB) Decode(data []byte) {
	if len(data) < FrameLengthBytes {
		return
	}
	var buf [2]byte
	buf[0] = ((data[13] << 4) & 0xF0) | ((data[14] >> 4) & 0x0F)
	buf[1] = ((data[18] << 4) & 0xF0) | ((data[19] >> 4) & 0x0F)

	code := QR1676Decode(buf[:])
	e.ColorCode = (code >> 4) & 0x0F
	e.PI = (code & 0x08) != 0
	e.LCSS = (code >> 1) & 0x03
}

// Encode writes ColorCode, PI, and LCSS into a 33-byte DMR voice frame.
func (e *EMB) Encode(data []byte) {
	if len(data) < FrameLengthBytes {
		return
	}
	var buf [2]byte
	buf[0] = ((e.ColorCode << 4) & 0xF0) | ((e.LCSS << 1) & 0x06)
	if e.PI {
		buf[0] |= 0x08
	}
	QR1676Encode(buf[:])

	data[13] = (data[13] & 0xF0) | ((buf[0] >> 4) & 0x0F)
	data[14] = (data[14] & 0x0F) | ((buf[0] << 4) & 0xF0)
	data[18] = (data[18] & 0xF0) | ((buf[1] >> 4) & 0x0F)
	data[19] = (data[19] & 0x0F) | ((buf[1] << 4) & 0xF0)
}

// ---------------------------------------------------------------------------
// EmbeddedData (exact port of DMREmbeddedData.cpp)
// ---------------------------------------------------------------------------

type embLCState uint8

const (
	embStateNone embLCState = iota
	embStateFirst
	embStateSecond
	embStateThird
)

// EmbeddedData assembles and encodes 4-fragment embedded LC / Talker Alias / GPS
// payloads carried across DMR voice bursts B..E (n = 1..4).
type EmbeddedData struct {
	raw   [128]bool
	state embLCState
	data  [72]bool
	flco  model.FLCO
	valid bool
}

// Reset clears the embedded data accumulator.
func (ed *EmbeddedData) Reset() {
	ed.state = embStateNone
	ed.valid = false
}

// IsValid reports whether a valid embedded payload is currently stored.
func (ed *EmbeddedData) IsValid() bool {
	return ed.valid
}

// FLCO returns the Full Link Control Opcode of the decoded/stored payload.
func (ed *EmbeddedData) FLCO() model.FLCO {
	return ed.flco
}

// SetLC loads a Link Control struct and encodes it into the 4 embedded fragments.
func (ed *EmbeddedData) SetLC(lc *LC) {
	if lc == nil {
		ed.Reset()
		return
	}
	lc.WriteBits(ed.data[:])
	ed.flco = lc.FLCO
	ed.valid = true
	ed.encodeEmbeddedData()
}

// AddData extracts a 32-bit embedded fragment from a 33-byte DMR voice burst.
// Returns true once all 4 fragments (LCSS 1, 3, 3, 2) have been received and pass FEC+CRC.
func (ed *EmbeddedData) AddData(frame []byte, lcss uint8) bool {
	if len(frame) < FrameLengthBytes {
		return false
	}
	var rawData [40]bool
	byteToBitsBE(frame[14], rawData[0:])
	byteToBitsBE(frame[15], rawData[8:])
	byteToBitsBE(frame[16], rawData[16:])
	byteToBitsBE(frame[17], rawData[24:])
	byteToBitsBE(frame[18], rawData[32:])

	switch {
	case lcss == 1:
		copy(ed.raw[0:32], rawData[4:36])
		ed.state = embStateFirst
		ed.valid = false
		return false
	case lcss == 3 && ed.state == embStateFirst:
		copy(ed.raw[32:64], rawData[4:36])
		ed.state = embStateSecond
		return false
	case lcss == 3 && ed.state == embStateSecond:
		copy(ed.raw[64:96], rawData[4:36])
		ed.state = embStateThird
		return false
	case lcss == 2 && ed.state == embStateThird:
		copy(ed.raw[96:128], rawData[4:36])
		ed.state = embStateNone
		ed.decodeEmbeddedData()
		if ed.valid {
			ed.encodeEmbeddedData()
		}
		return ed.valid
	default:
		return false
	}
}

// GetData inserts the embedded fragment for voice burst n (1..4 = B..E, 5 = F/null)
// into a 33-byte DMR voice frame and returns the corresponding LCSS value.
func (ed *EmbeddedData) GetData(frame []byte, n uint8) uint8 {
	if len(frame) < FrameLengthBytes {
		return 0
	}
	if n >= 1 && n < 5 {
		idx := int(n - 1)
		var bits [40]bool
		copy(bits[4:36], ed.raw[idx*32:idx*32+32])

		b0 := bitsToByteBE(bits[0:8])
		b1 := bitsToByteBE(bits[8:16])
		b2 := bitsToByteBE(bits[16:24])
		b3 := bitsToByteBE(bits[24:32])
		b4 := bitsToByteBE(bits[32:40])

		frame[14] = (frame[14] & 0xF0) | (b0 & 0x0F)
		frame[15] = b1
		frame[16] = b2
		frame[17] = b3
		frame[18] = (frame[18] & 0x0F) | (b4 & 0xF0)

		switch idx {
		case 0:
			return 1
		case 3:
			return 2
		default:
			return 3
		}
	}

	frame[14] &= 0xF0
	frame[15] = 0x00
	frame[16] = 0x00
	frame[17] = 0x00
	frame[18] &= 0x0F
	return 0
}

// GetLC returns the decoded LC if valid and FLCO is Group or User-to-User.
func (ed *EmbeddedData) GetLC() (*LC, bool) {
	if !ed.valid {
		return nil, false
	}
	if ed.flco != model.FLCOGroup && ed.flco != model.FLCOUserUser {
		return nil, false
	}
	return LCFromBits(ed.data[:]), true
}

// RawData returns the raw 9-byte embedded payload if valid.
func (ed *EmbeddedData) RawData() ([9]byte, bool) {
	var out [9]byte
	if !ed.valid {
		return out, false
	}
	for i := 0; i < 9; i++ {
		out[i] = bitsToByteBE(ed.data[i*8 : i*8+8])
	}
	return out, true
}

func (ed *EmbeddedData) encodeEmbeddedData() {
	crc := EncodeFiveBit(ed.data[:])

	var data [128]bool
	data[106] = (crc & 0x01) != 0
	data[90] = (crc & 0x02) != 0
	data[74] = (crc & 0x04) != 0
	data[58] = (crc & 0x08) != 0
	data[42] = (crc & 0x10) != 0

	b := 0
	for a := 0; a < 11; a++ {
		data[a] = ed.data[b]
		b++
	}
	for a := 16; a < 27; a++ {
		data[a] = ed.data[b]
		b++
	}
	for row := 2; row < 7; row++ {
		start := row * 16
		for a := start; a < start+10; a++ {
			data[a] = ed.data[b]
			b++
		}
	}

	for a := 0; a < 112; a += 16 {
		HammingEncode16114(data[a : a+16])
	}

	for a := 0; a < 16; a++ {
		data[a+112] = xorB(data[a], data[a+16], data[a+32], data[a+48], data[a+64], data[a+80], data[a+96])
	}

	col := 0
	for a := 0; a < 128; a++ {
		ed.raw[a] = data[col]
		col += 16
		if col > 127 {
			col -= 127
		}
	}
}

func (ed *EmbeddedData) decodeEmbeddedData() {
	var data [128]bool
	col := 0
	for a := 0; a < 128; a++ {
		data[col] = ed.raw[a]
		col += 16
		if col > 127 {
			col -= 127
		}
	}

	for a := 0; a < 112; a += 16 {
		if !HammingDecode16114(data[a : a+16]) {
			return
		}
	}

	for a := 0; a < 16; a++ {
		parity := xorB(data[a], data[a+16], data[a+32], data[a+48], data[a+64], data[a+80], data[a+96], data[a+112])
		if parity {
			return
		}
	}

	b := 0
	for a := 0; a < 11; a++ {
		ed.data[b] = data[a]
		b++
	}
	for a := 16; a < 27; a++ {
		ed.data[b] = data[a]
		b++
	}
	for row := 2; row < 7; row++ {
		start := row * 16
		for a := start; a < start+10; a++ {
			ed.data[b] = data[a]
			b++
		}
	}

	var crc uint
	if data[42] {
		crc += 16
	}
	if data[58] {
		crc += 8
	}
	if data[74] {
		crc += 4
	}
	if data[90] {
		crc += 2
	}
	if data[106] {
		crc += 1
	}

	if !CheckFiveBit(ed.data[:], crc) {
		return
	}

	ed.valid = true
	ed.flco = model.FLCO(bitsToByteBE(ed.data[0:8]) & 0x3F)
}

// ---------------------------------------------------------------------------
// TalkerAlias (ETSI TS 102 361-2 / DMRTA.cpp)
// ---------------------------------------------------------------------------

// TalkerAlias decodes embedded Talker Alias blocks (header + blocks 1..3) into UTF-8.
type TalkerAlias struct {
	buf       [32]byte
	blockMask uint8
	text      string
}

// Reset clears accumulated Talker Alias blocks.
func (ta *TalkerAlias) Reset() {
	ta.buf = [32]byte{}
	ta.blockMask = 0
	ta.text = ""
}

// Get returns the most recently decoded Talker Alias string.
func (ta *TalkerAlias) Get() string {
	return ta.text
}

// Add stores a 7-byte Talker Alias block (blockID 0=header, 1..3=blocks 1..3)
// and attempts decoding. Returns true when all expected characters have arrived.
func (ta *TalkerAlias) Add(blockID uint, data []byte) bool {
	if blockID > 3 || len(data) == 0 {
		ta.Reset()
		return false
	}
	offset := int(blockID) * 7
	if offset+len(data) > len(ta.buf) {
		ta.Reset()
		return false
	}
	copy(ta.buf[offset:], data)
	ta.blockMask |= 1 << blockID
	return ta.decode()
}

func (ta *TalkerAlias) decode() bool {
	if (ta.blockMask & 0x01) == 0 {
		return false
	}
	format := (ta.buf[0] >> 6) & 0x03
	size := int((ta.buf[0] >> 1) & 0x1F)
	if size == 0 {
		ta.text = ""
		return false
	}

	var neededBlocks int
	switch format {
	case 0: // 7-bit packed (starts at bit 7 of byte 0)
		totalBits := 7 + size*7
		neededBlocks = (totalBits + 55) / 56
	case 1, 2: // ISO 8859-1 / UTF-8 (starts at byte 1)
		neededBlocks = (1 + size + 6) / 7
	case 3: // UTF-16 (2 bytes per code unit, starts at byte 1)
		neededBlocks = (1 + size*2 + 6) / 7
	}
	if neededBlocks > 4 {
		neededBlocks = 4
	}
	var wantMask uint8 = (1 << uint(neededBlocks)) - 1
	complete := (ta.blockMask & wantMask) == wantMask

	switch format {
	case 0: // 7-bit ASCII
		var out []byte
		var t1 uint
		var c byte
		for i := 0; i < len(ta.buf) && len(out) < size; i++ {
			for j := 7; j >= 0 && len(out) < size; j-- {
				c = (c << 1) | ((ta.buf[i] >> uint(j)) & 1)
				t1++
				if t1 == 7 {
					if i > 0 {
						ch := c & 0x7F
						if ch != 0 {
							out = append(out, ch)
						}
					}
					t1 = 0
					c = 0
				}
			}
		}
		ta.text = strings.TrimRight(string(out), "\x00")
		return complete && len(ta.text) > 0

	case 1: // ISO 8859-1 (8-bit Latin-1 -> UTF-8)
		end := 1 + size
		if end > len(ta.buf) {
			end = len(ta.buf)
		}
		var sb strings.Builder
		for _, b := range ta.buf[1:end] {
			if b == 0 {
				break
			}
			sb.WriteRune(rune(b))
		}
		ta.text = sb.String()
		return complete && len(ta.text) > 0

	case 2: // UTF-8
		end := 1 + size
		if end > len(ta.buf) {
			end = len(ta.buf)
		}
		raw := ta.buf[1:end]
		if nul := indexZero(raw); nul >= 0 {
			raw = raw[:nul]
		}
		if utf8.Valid(raw) {
			ta.text = string(raw)
		} else {
			ta.text = strings.ToValidUTF8(string(raw), "?")
		}
		return complete && len(ta.text) > 0

	case 3: // UTF-16 (supports both ETSI UTF-16BE and UTF-16LE)
		maxUnits := (len(ta.buf) - 1) / 2
		n := size
		if n > maxUnits {
			n = maxUnits
		}
		// Detect UTF-16LE ASCII pattern (e.g. 'A', 0x00) vs ETSI UTF-16BE (0x00, 'A').
		isLE := n > 0
		for i := 0; i < n; i++ {
			b0 := ta.buf[1+2*i]
			b1 := ta.buf[1+2*i+1]
			if b0 == 0 && b1 == 0 {
				break
			}
			if !(b1 == 0 && b0 >= 0x20 && b0 < 0x7F) {
				isLE = false
				break
			}
		}
		units := make([]uint16, 0, n)
		for i := 0; i < n; i++ {
			b0 := ta.buf[1+2*i]
			b1 := ta.buf[1+2*i+1]
			var u uint16
			if isLE {
				u = uint16(b0) | (uint16(b1) << 8)
			} else {
				u = (uint16(b0) << 8) | uint16(b1)
			}
			if u == 0 {
				break
			}
			units = append(units, u)
		}
		ta.text = string(utf16.Decode(units))
		return complete && len(ta.text) > 0
	}
	return false
}

func indexZero(b []byte) int {
	for i, c := range b {
		if c == 0 {
			return i
		}
	}
	return -1
}

// EncodeTalkerAlias encodes text into up to 4 7-byte Talker Alias blocks (28 bytes),
// matching MMDVMHost CDMRTA::encode. Returns the 28-byte buffer and the block count (0 on error).
func EncodeTalkerAlias(text string) ([28]byte, int) {
	var blocks [28]byte
	var chars []byte
	sevenBit := true

	for _, r := range text {
		if r >= 0x20 && r < 0x7F {
			chars = append(chars, byte(r))
		} else if r >= 0xA0 && r <= 0xFF {
			chars = append(chars, byte(r))
			sevenBit = false
		} else {
			return blocks, 0
		}
	}

	maxLen := 31
	if !sevenBit {
		maxLen = 27
	}
	if len(chars) == 0 || len(chars) > maxLen {
		return blocks, 0
	}

	putBits := func(pos *int, val uint, count int) {
		for count > 0 {
			count--
			if (val>>uint(count))&1 != 0 {
				blocks[*pos/8] |= 0x80 >> uint(*pos%8)
			}
			*pos++
		}
	}

	pos := 0
	if sevenBit {
		putBits(&pos, 0, 2)
		putBits(&pos, uint(len(chars)), 5)
		for _, c := range chars {
			putBits(&pos, uint(c), 7)
		}
	} else {
		putBits(&pos, 1, 2)
		putBits(&pos, uint(len(chars)), 5)
		pos = 8
		for _, c := range chars {
			putBits(&pos, uint(c), 8)
		}
	}

	return blocks, (pos + 55) / 56
}

// ---------------------------------------------------------------------------
// CSBK (Control Signalling Block, exact port of DMRCSBK.cpp)
// ---------------------------------------------------------------------------

// CSBKO identifies the CSBK opcode.
type CSBKO uint8

const (
	CSBKONone          CSBKO = 0x00
	CSBKOUUVReq        CSBKO = 0x04
	CSBKOUUAnsRsp      CSBKO = 0x05
	CSBKOCTCSBK        CSBKO = 0x07
	CSBKOCallAlert     CSBKO = 0x1F
	CSBKOCallAlertAck  CSBKO = 0x20
	CSBKOAcku          CSBKO = 0x21
	CSBKORadioCheck    CSBKO = 0x24
	CSBKONackRsp       CSBKO = 0x26
	CSBKOCallEmergency CSBKO = 0x27
	CSBKOMaint         CSBKO = 0x2A
	CSBKOBSDwnAct      CSBKO = 0x38
	CSBKOPrecCSBK      CSBKO = 0x3D
)

// CSBK encodes and decodes DMR Control Signalling Blocks (including BS Outbound Activation & Preambles).
type CSBK struct {
	Data        [12]byte
	CSBKO       CSBKO
	FID         uint8
	GI          bool
	BSID        uint32
	SrcID       uint32
	DstID       uint32
	DataContent bool
	CBF         uint8
	OVCM        bool
	DataType    uint8
}

// NewCSBK creates a CSBK initialized with DT_CSBK.
func NewCSBK() *CSBK {
	return &CSBK{DataType: uint8(model.DTCSBK)}
}

// SetCSBKData copies the 10 payload bytes (without CRC) into Data[0..9].
func (c *CSBK) SetCSBKData(bytes []byte) {
	copy(c.Data[:10], bytes)
}

// Decode extracts and verifies a CSBK from a 33-byte DMR frame.
func (c *CSBK) Decode(frame []byte) bool {
	if len(frame) < FrameLengthBytes {
		return false
	}
	if c.DataType == 0 {
		c.DataType = uint8(model.DTCSBK)
	}

	var bptc BPTC19696
	bptc.Decode(frame, c.Data[:])

	switch c.DataType {
	case uint8(model.DTCSBK):
		c.Data[10] ^= CSBKCRCMask[0]
		c.Data[11] ^= CSBKCRCMask[1]
	case dtMBCHeader:
		c.Data[10] ^= MBCCRCMask[0]
		c.Data[11] ^= MBCCRCMask[1]
	case dtMBCContinuation:
	default:
		return false
	}

	if !CheckCCITT162(c.Data[:]) {
		return false
	}

	// Restore masked CRC bytes
	switch c.DataType {
	case uint8(model.DTCSBK):
		c.Data[10] ^= CSBKCRCMask[0]
		c.Data[11] ^= CSBKCRCMask[1]
	case dtMBCHeader:
		c.Data[10] ^= MBCCRCMask[0]
		c.Data[11] ^= MBCCRCMask[1]
	}

	c.CSBKO = CSBKO(c.Data[0] & 0x3F)
	c.FID = c.Data[1]
	c.GI = false
	c.DataContent = false
	c.CBF = 0
	c.OVCM = false

	id1 := uint32(c.Data[4])<<16 | uint32(c.Data[5])<<8 | uint32(c.Data[6])
	id2 := uint32(c.Data[7])<<16 | uint32(c.Data[8])<<8 | uint32(c.Data[9])

	switch c.CSBKO {
	case CSBKOBSDwnAct:
		c.BSID = id1
		c.SrcID = id2
	case CSBKOUUVReq, CSBKOUUAnsRsp:
		c.DstID = id1
		c.SrcID = id2
		c.OVCM = (c.Data[2] & 0x04) != 0
	case CSBKOPrecCSBK:
		c.GI = (c.Data[2] & 0x40) != 0
		c.DataContent = (c.Data[2] & 0x80) != 0
		c.CBF = c.Data[3]
		c.DstID = id1
		c.SrcID = id2
	case CSBKONackRsp:
		c.SrcID = id1
		c.DstID = id2
	case CSBKOCallAlert, CSBKOCallAlertAck:
		c.DstID = id1
		c.SrcID = id2
	case CSBKORadioCheck:
		if c.Data[3] == 0x80 {
			c.DstID = id1
			c.SrcID = id2
		} else {
			c.SrcID = id1
			c.DstID = id2
		}
	case CSBKOAcku, CSBKOMaint:
		c.DstID = id1
		c.SrcID = id2
		c.CBF = c.Data[3]
	case CSBKOCallEmergency:
		c.GI = true
		c.DstID = id1
		c.SrcID = id2
	default:
		c.SrcID = 0
		c.DstID = 0
	}

	return true
}

// Encode computes the masked CCITT-16 CRC and BPTC-encodes the CSBK into a 33-byte DMR frame.
func (c *CSBK) Encode(frame []byte) {
	if len(frame) < FrameLengthBytes {
		return
	}
	dt := c.DataType
	if dt == 0 {
		dt = uint8(model.DTCSBK)
	}
	tmp := c.Data
	AddCCITT162(tmp[:])

	switch dt {
	case uint8(model.DTCSBK):
		tmp[10] ^= CSBKCRCMask[0]
		tmp[11] ^= CSBKCRCMask[1]
	case dtMBCHeader:
		tmp[10] ^= MBCCRCMask[0]
		tmp[11] ^= MBCCRCMask[1]
	case dtMBCContinuation:
	default:
		return
	}

	var bptc BPTC19696
	bptc.Encode(tmp[:], frame)
}

// SetOVCM sets or clears the OVCM bit for supported CSBK types.
func (c *CSBK) SetOVCM(on bool) {
	if c.CSBKO == CSBKOUUVReq || c.CSBKO == CSBKOUUAnsRsp {
		c.OVCM = on
		if on {
			c.Data[2] |= 0x04
		} else {
			c.Data[2] &^= 0x04
		}
	}
}

// SetCBF updates the Blocks-To-Follow field in the CSBK payload.
func (c *CSBK) SetCBF(cbf uint8) {
	c.CBF = cbf
	c.Data[3] = cbf
}

// ---------------------------------------------------------------------------
// DataHeader (exact port of DMRDataHeader.cpp)
// ---------------------------------------------------------------------------

// DataHeader decodes and regenerates DMR Data Header bursts.
type DataHeader struct {
	Data   [12]byte
	GI     bool
	A      bool
	SrcID  uint32
	DstID  uint32
	Blocks uint32
	F      bool
	S      bool
	Ns     uint8
	UDT    bool
}

// Decode extracts and verifies a DMR Data Header from a 33-byte DMR frame.
func (dh *DataHeader) Decode(frame []byte) bool {
	if len(frame) < FrameLengthBytes {
		return false
	}
	var bptc BPTC19696
	bptc.Decode(frame, dh.Data[:])

	dh.Data[10] ^= DataHeaderCRCMask[0]
	dh.Data[11] ^= DataHeaderCRCMask[1]

	if !CheckCCITT162(dh.Data[:]) {
		return false
	}

	dh.Data[10] ^= DataHeaderCRCMask[0]
	dh.Data[11] ^= DataHeaderCRCMask[1]

	dh.GI = (dh.Data[0] & 0x80) != 0
	dh.A = (dh.Data[0] & 0x40) != 0
	dpf := dh.Data[0] & 0x0F
	if dpf == DPFProprietary {
		return true
	}

	dh.DstID = uint32(dh.Data[2])<<16 | uint32(dh.Data[3])<<8 | uint32(dh.Data[4])
	dh.SrcID = uint32(dh.Data[5])<<16 | uint32(dh.Data[6])<<8 | uint32(dh.Data[7])
	dh.UDT = false
	dh.Blocks = 0

	switch dpf {
	case DPFUnconfirmedData:
		dh.F = (dh.Data[8] & 0x80) != 0
		dh.Blocks = uint32(dh.Data[8] & 0x7F)
	case DPFConfirmedData:
		dh.F = (dh.Data[8] & 0x80) != 0
		dh.Blocks = uint32(dh.Data[8] & 0x7F)
		dh.S = (dh.Data[9] & 0x80) != 0
		dh.Ns = (dh.Data[9] >> 4) & 0x07
	case DPFResponse:
		dh.Blocks = uint32(dh.Data[8] & 0x7F)
	case DPFDefinedRaw, DPFDefinedShort:
		dh.Blocks = uint32(dh.Data[0]&0x30) + uint32(dh.Data[1]&0x0F)
		dh.F = (dh.Data[8] & 0x01) != 0
		dh.S = (dh.Data[8] & 0x02) != 0
	case DPFUDT:
		dh.Blocks = uint32(dh.Data[8]&0x03) + 1
		dh.UDT = true
	}

	return true
}

// Encode regenerates the CRC and BPTC-encodes the Data Header into a 33-byte DMR frame.
func (dh *DataHeader) Encode(frame []byte) {
	if len(frame) < FrameLengthBytes {
		return
	}
	tmp := dh.Data
	if dh.UDT {
		tmp[9] &^= 0x01
	}
	AddCCITT162(tmp[:])
	tmp[10] ^= DataHeaderCRCMask[0]
	tmp[11] ^= DataHeaderCRCMask[1]

	var bptc BPTC19696
	bptc.Encode(tmp[:], frame)
}

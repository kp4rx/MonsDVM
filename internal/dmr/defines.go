// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   DMRDefines.h, Defines.h
//
// Copyright (C) 2015-2018,2020-2021,2023,2025-2026 Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package dmr

import "math/bits"

// DMR burst and timing constants (ETSI TS 102 361 / MMDVMHost).
const (
	FrameLengthBits  = 264
	FrameLengthBytes = 33

	SyncLengthBits  = 48
	SyncLengthBytes = 6

	EMBLengthBits  = 8
	EMBLengthBytes = 1

	SlotTypeLengthBits  = 8
	SlotTypeLengthBytes = 1

	EmbeddedSignallingLengthBits  = 32
	EmbeddedSignallingLengthBytes = 4

	AMBELengthBits  = 108 * 2
	AMBELengthBytes = 27

	SlotTimeMs  = 60
	AMBEPerSlot = 3
)

// Modem frame tags (byte 0 of frames exchanged with ModemIO, matching MMDVMHost Defines.h).
const (
	TagHeader byte = 0x00
	TagData   byte = 0x01
	TagLost   byte = 0x02
	TagEOT    byte = 0x03
	TagRSSI   byte = 0x04
)

// Modem DMR control byte flags (byte 1 of RX frames from ModemIO, matching MMDVMHost DMRDefines.h).
const (
	DMRIdleRX    byte = 0x80
	DMRSyncData  byte = 0x40
	DMRSyncAudio byte = 0x20
	DTMask       byte = 0x0F

	DMRSlot1 byte = 0x00
	DMRSlot2 byte = 0x80
)

// Data Packet Format (DPF) values for DMR Data Headers.
const (
	DPFUDT             byte = 0x00
	DPFResponse        byte = 0x01
	DPFUnconfirmedData byte = 0x02
	DPFConfirmedData   byte = 0x03
	DPFDefinedShort    byte = 0x0D
	DPFDefinedRaw      byte = 0x0E
	DPFProprietary     byte = 0x0F
)

// Feature Set IDs (FID).
const (
	FIDETSI byte = 0
	FIDDMRA byte = 16
)

// MBC DataType values not defined as constants in internal/model.
const (
	dtMBCHeader       = 0x04
	dtMBCContinuation = 0x05
)

// RFState represents the live operational state of a DMR timeslot.
type RFState uint8

const (
	RFSListening RFState = iota
	RFSLateEntry
	RFSRelayingRFAudio
	RFSRelayingRFData
	RFSRelayingNetAudio
	RFSRelayingNetData
)

func (s RFState) String() string {
	switch s {
	case RFSListening:
		return "LISTENING"
	case RFSLateEntry:
		return "LATE_ENTRY"
	case RFSRelayingRFAudio:
		return "RELAYING_RF_AUDIO"
	case RFSRelayingRFData:
		return "RELAYING_RF_DATA"
	case RFSRelayingNetAudio:
		return "RELAYING_NET_AUDIO"
	case RFSRelayingNetData:
		return "RELAYING_NET_DATA"
	default:
		return "UNKNOWN"
	}
}

// ActivityType represents the Short LC activity type for a slot.
type ActivityType uint8

const (
	ActivityNone ActivityType = iota
	ActivityVoice
	ActivityData
	ActivityCSBK
	ActivityEmerg
)

// 48-bit DMR sync patterns aligned to bytes [13..19] of a 33-byte DMR frame.
var (
	BSSourcedAudioSync   = [7]byte{0x07, 0x55, 0xFD, 0x7D, 0xF7, 0x5F, 0x70}
	BSSourcedDataSync    = [7]byte{0x0D, 0xFF, 0x57, 0xD7, 0x5D, 0xF5, 0xD0}
	MSSourcedAudioSync   = [7]byte{0x07, 0xF7, 0xD5, 0xDD, 0x57, 0xDF, 0xD0}
	MSSourcedDataSync    = [7]byte{0x0D, 0x5D, 0x7F, 0x77, 0xFD, 0x75, 0x70}
	DirectSlot1AudioSync = [7]byte{0x05, 0xD5, 0x77, 0xF7, 0x75, 0x7F, 0xF0}
	DirectSlot1DataSync  = [7]byte{0x0F, 0x7F, 0xDD, 0x5D, 0xDF, 0xD5, 0x50}
	DirectSlot2AudioSync = [7]byte{0x07, 0xDF, 0xFD, 0x5F, 0x55, 0xD5, 0xF0}
	DirectSlot2DataSync  = [7]byte{0x0D, 0x75, 0x57, 0xF5, 0xFF, 0x7F, 0x50}
	SyncMask             = [7]byte{0x0F, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xF0}
)

// CRC / RS parity XOR masks per ETSI TS 102 361-1.
var (
	VoiceLCHeaderCRCMask    = [3]byte{0x96, 0x96, 0x96}
	TerminatorWithLCCRCMask = [3]byte{0x99, 0x99, 0x99}
	PIHeaderCRCMask         = [2]byte{0x69, 0x69}
	DataHeaderCRCMask       = [2]byte{0xCC, 0xCC}
	CSBKCRCMask             = [2]byte{0xA5, 0xA5}
	MBCCRCMask              = [2]byte{0xAA, 0xAA}
)

// DMRIdleData is a 35-byte modem frame ([TagData, 0x00, 33-byte PR FILL + BS Data Sync]).
var DMRIdleData = [FrameLengthBytes + 2]byte{
	TagData, 0x00,
	0x53, 0xC2, 0x5E, 0xAB, 0xA8, 0x67, 0x1D, 0xC7, 0x38, 0x3B, 0xD9,
	0x36, 0x00, 0x0D, 0xFF, 0x57, 0xD7, 0x5D, 0xF5, 0xD0, 0x03, 0xF6,
	0xE4, 0x65, 0x17, 0x1B, 0x48, 0xCA, 0x6D, 0x4F, 0xC6, 0x10, 0xB4,
}

// DMRSilenceData is a 35-byte modem frame containing AMBE+2 silence.
var DMRSilenceData = [FrameLengthBytes + 2]byte{
	TagData, 0x00,
	0xB9, 0xE8, 0x81, 0x52, 0x61, 0x73, 0x00, 0x2A, 0x6B, 0xB9, 0xE8,
	0x81, 0x52, 0x60, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x73, 0x00,
	0x2A, 0x6B, 0xB9, 0xE8, 0x81, 0x52, 0x61, 0x73, 0x00, 0x2A, 0x6B,
}

// AddDMRDataSync writes the BS (duplex) or MS (simplex) 48-bit DMR Data Sync
// pattern into bytes [13..19] of a 33-byte DMR frame.
func AddDMRDataSync(data []byte, duplex bool) {
	if len(data) < FrameLengthBytes {
		return
	}
	pat := &MSSourcedDataSync
	if duplex {
		pat = &BSSourcedDataSync
	}
	for i := 0; i < 7; i++ {
		data[i+13] = (data[i+13] &^ SyncMask[i]) | pat[i]
	}
}

// AddDMRAudioSync writes the BS (duplex) or MS (simplex) 48-bit DMR Audio Sync
// pattern into bytes [13..19] of a 33-byte DMR frame.
func AddDMRAudioSync(data []byte, duplex bool) {
	if len(data) < FrameLengthBytes {
		return
	}
	pat := &MSSourcedAudioSync
	if duplex {
		pat = &BSSourcedAudioSync
	}
	for i := 0; i < 7; i++ {
		data[i+13] = (data[i+13] &^ SyncMask[i]) | pat[i]
	}
}

// AddDMRVoiceSync is an alias for AddDMRAudioSync.
func AddDMRVoiceSync(data []byte, duplex bool) {
	AddDMRAudioSync(data, duplex)
}

func byteToBitsBE(b byte, dst []bool) {
	dst[0] = (b & 0x80) != 0
	dst[1] = (b & 0x40) != 0
	dst[2] = (b & 0x20) != 0
	dst[3] = (b & 0x10) != 0
	dst[4] = (b & 0x08) != 0
	dst[5] = (b & 0x04) != 0
	dst[6] = (b & 0x02) != 0
	dst[7] = (b & 0x01) != 0
}

func bitsToByteBE(src []bool) byte {
	var b byte
	if src[0] {
		b |= 0x80
	}
	if src[1] {
		b |= 0x40
	}
	if src[2] {
		b |= 0x20
	}
	if src[3] {
		b |= 0x10
	}
	if src[4] {
		b |= 0x08
	}
	if src[5] {
		b |= 0x04
	}
	if src[6] {
		b |= 0x02
	}
	if src[7] {
		b |= 0x01
	}
	return b
}

func countBits32(v uint32) uint {
	return uint(bits.OnesCount32(v))
}

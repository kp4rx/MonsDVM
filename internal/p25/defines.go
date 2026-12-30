// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   P25Defines.h, P25Utils.cpp, Sync.cpp
//
// Copyright (C) 2015,2016,2018,2020,2021,2023,2025 Jonathan Naylor G4KLX
// Copyright (C) 2018 Bryan Biedenkapp N2PLL
//
// The original is licensed under the GNU General Public License, version 2 or
// (at your option) any later version.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package p25

import "math/bits"

const (
	hdrBytes  = 99
	lduBytes  = 216
	termBytes = 18
	tsduBytes = 45

	nidStart = 48 // the NID follows the sync, up to bit nidStop
	nidStop  = 114
	nidBytes = 8

	// Every 72 bits there are two status symbols, which are not data.
	ss0Start    = 70
	ssIncrement = 72

	algoClear = 0x80 // algorithm ID of an unencrypted call

	lcfGroup      = 0x00
	lcfGrant      = 0x02
	lcfPrivate    = 0x03
	lcfCallAlert  = 0x1F
	lcfAckRspFNE  = 0x20
	duidHeader    = 0x00
	duidTerm      = 0x03
	duidLDU1      = 0x05
	duidTSDU      = 0x07
	duidLDU2      = 0x0A
	duidPDU       = 0x0C
	duidTermLC    = 0x0F
	imbeBytes     = 11
	voicePerLDU   = 9
	lduVoiceBits  = 1233 // what the bit error rate is counted over
	lduMillis     = 180
	voiceMillis   = 20
	ldusPerReport = 6 // LDUs between two reports of a call, about a second
	watchdogMs    = 1500
	maxQueuedTX   = 8
	netDrainLimit = 16
)

var (
	syncBytes = [6]byte{0x55, 0x75, 0xF5, 0xFF, 0x77, 0xFF}
	nullIMBE  = [imbeBytes]byte{0x04, 0x0C, 0xFD, 0x7B, 0xFB, 0x7D, 0xF2, 0x7B, 0x3D, 0x9E, 0x45}
)

func getBit(p []byte, i int) bool { return p[i>>3]&(0x80>>(i&7)) != 0 }

func setBit(p []byte, i int, b bool) {
	if b {
		p[i>>3] |= 0x80 >> (i & 7)
	} else {
		p[i>>3] &^= 0x80 >> (i & 7)
	}
}

func getBits(p []byte, pos, n int) uint32 {
	var v uint32
	for i := pos; i < pos+n; i++ {
		v <<= 1
		if getBit(p, i) {
			v |= 1
		}
	}
	return v
}

func putBits(p []byte, pos, n int, v uint32) {
	for i := n - 1; i >= 0; i-- {
		setBit(p, pos+i, v&1 != 0)
		v >>= 1
	}
}

func isStatus(i int) bool {
	r := i % ssIncrement
	return r == ss0Start || r == ss0Start+1
}

// extract copies the bits start to stop of a frame without the status symbols.
func extract(frame, out []byte, start, stop int) {
	n := 0
	for i := start; i < stop; i++ {
		if !isStatus(i) {
			setBit(out, n, getBit(frame, i))
			n++
		}
	}
}

// insert is the reverse of extract and leaves the status symbols as they are.
func insert(in, frame []byte, start, stop int) {
	n := 0
	for i := start; i < stop; i++ {
		if !isStatus(i) {
			setBit(frame, i, getBit(in, n))
			n++
		}
	}
}

// addStatus sets all status symbols of a frame.
func addStatus(frame []byte, b1, b2 bool) {
	for i := ss0Start; i < len(frame)*8; i += ssIncrement {
		setBit(frame, i, b1)
		setBit(frame, i+1, b2)
	}
}

func addSync(frame []byte) { copy(frame, syncBytes[:]) }

func bitErrors(a, b []byte) int {
	n := 0
	for i := range a {
		n += bits.OnesCount8(a[i] ^ b[i])
	}
	return n
}

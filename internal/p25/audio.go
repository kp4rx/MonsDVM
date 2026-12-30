// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   P25Audio.cpp, AMBEFEC.cpp (regenerateIMBE)
//
// Copyright (C) 2010,2014,2016,2018,2021,2023,2025 Jonathan Naylor G4KLX
// Copyright (C) 2016 Mathias Weyland HB9FRV
//
// The original is licensed under the GNU General Public License, version 2 or
// (at your option) any later version.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package p25

import "monsdvm/internal/dmr"

// voicePos is where the nine voice frames of an LDU are.
var voicePos = [voicePerLDU][2]int{
	{114, 262}, {262, 410}, {452, 600}, {640, 788}, {830, 978},
	{1020, 1168}, {1208, 1356}, {1398, 1546}, {1578, 1726},
}

var imbeInterleave = [144]int{
	0, 7, 12, 19, 24, 31, 36, 43, 48, 55, 60, 67, 72, 79, 84, 91, 96, 103, 108, 115, 120, 127, 132, 139,
	1, 6, 13, 18, 25, 30, 37, 42, 49, 54, 61, 66, 73, 78, 85, 90, 97, 102, 109, 114, 121, 126, 133, 138,
	2, 9, 14, 21, 26, 33, 38, 45, 50, 57, 62, 69, 74, 81, 86, 93, 98, 105, 110, 117, 122, 129, 134, 141,
	3, 8, 15, 20, 27, 32, 39, 44, 51, 56, 63, 68, 75, 80, 87, 92, 99, 104, 111, 116, 123, 128, 135, 140,
	4, 11, 16, 23, 28, 35, 40, 47, 52, 59, 64, 71, 76, 83, 88, 95, 100, 107, 112, 119, 124, 131, 136, 143,
	5, 10, 17, 22, 29, 34, 41, 46, 53, 58, 65, 70, 77, 82, 89, 94, 101, 106, 113, 118, 125, 130, 137, 142,
}

// A voice frame is 144 bits: four Golay (23,12) words, three Hamming (15,11)
// words and seven unprotected bits. Everything after the first word is whitened
// with a sequence that depends on the first word.
type imbeFrame [144]bool

func (f *imbeFrame) word(pos, n int) uint32 {
	var v uint32
	for _, b := range f[pos : pos+n] {
		v <<= 1
		if b {
			v |= 1
		}
	}
	return v
}

func (f *imbeFrame) setWord(pos, n int, v uint32) {
	for i := n - 1; i >= 0; i-- {
		f[pos+i] = v&1 != 0
		v >>= 1
	}
}

func (f *imbeFrame) whiten(seed uint32) {
	p := 16 * seed
	for i := 23; i < 137; i++ {
		p = (173*p + 13849) & 0xFFFF
		f[i] = f[i] != (p >= 0x8000)
	}
}

func (f *imbeFrame) load(ldu []byte, n int) {
	var raw [18]byte
	extract(ldu, raw[:], voicePos[n][0], voicePos[n][1])
	for i, k := range imbeInterleave {
		f[i] = getBit(raw[:], k)
	}
}

func (f *imbeFrame) store(ldu []byte, n int) {
	var raw [18]byte
	for i, k := range imbeInterleave {
		setBit(raw[:], k, f[i])
	}
	insert(raw[:], ldu, voicePos[n][0], voicePos[n][1])
}

// regenerate corrects the frame and returns the number of bits changed.
//
// Upstream writes 24 bits for each 23 bit Golay word and so clears the first bit
// of the word that follows, which costs that word one of the errors it can
// correct. That is not repeated here.
func (f *imbeFrame) regenerate() int {
	orig := *f
	c0 := dmr.Golay23127Decode(f.word(0, 23))
	f.setWord(0, 23, dmr.Golay23127Encode(c0)>>1)
	f.whiten(c0)
	for pos := 23; pos < 92; pos += 23 {
		f.setWord(pos, 23, dmr.Golay23127Encode(dmr.Golay23127Decode(f.word(pos, 23)))>>1)
	}
	for pos := 92; pos < 137; pos += 15 {
		dmr.HammingDecode15113_1(f[pos : pos+15])
	}
	f.whiten(c0)
	errs := 0
	for i := range f {
		if f[i] != orig[i] {
			errs++
		}
	}
	return errs
}

// regenerateAudio corrects all voice frames of an LDU and returns the number of
// bit errors, of lduVoiceBits.
func regenerateAudio(ldu []byte) int {
	errs := 0
	var f imbeFrame
	for n := range voicePos {
		f.load(ldu, n)
		errs += f.regenerate()
		f.store(ldu, n)
	}
	return errs
}

// imbeFields is where the 88 voice bits are in a frame.
var imbeFields = [8][2]int{{0, 12}, {23, 12}, {46, 12}, {69, 12}, {92, 11}, {107, 11}, {122, 11}, {137, 7}}

// decodeAudio takes the 11 bytes of voice frame n out of a regenerated LDU.
func decodeAudio(ldu, imbe []byte, n int) {
	var f imbeFrame
	f.load(ldu, n)
	f.whiten(f.word(0, 12))
	pos := 0
	for _, w := range imbeFields {
		putBits(imbe, pos, w[1], f.word(w[0], w[1]))
		pos += w[1]
	}
}

// encodeAudio puts the 11 bytes of voice frame n into an LDU.
func encodeAudio(ldu, imbe []byte, n int) {
	var f imbeFrame
	pos := 0
	for i, w := range imbeFields {
		v := getBits(imbe, pos, w[1])
		pos += w[1]
		if i < 4 {
			f.setWord(w[0], 23, dmr.Golay23127Encode(v)>>1)
			continue
		}
		f.setWord(w[0], w[1], v)
		if i < 7 {
			dmr.HammingEncode15113_1(f[w[0] : w[0]+15])
		}
	}
	f.whiten(getBits(imbe, 0, 12))
	f.store(ldu, n)
}

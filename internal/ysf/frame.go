// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost) and YSFClients
// (https://github.com/g4klx/YSFClients):
//   YSFPayload.cpp, YSFFICH.cpp, YSFDefines.h, Sync.cpp
//
// Copyright (C) 2015-2017,2019-2021,2023,2025 Jonathan Naylor, G4KLX
// Copyright (C) 2016 Mathias Weyland, HB9FRV
//
// YSFPayload.cpp is licensed under the GNU General Public License, version 2
// only; the others under version 2 or (at your option) any later version.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package ysf

const (
	frameLen    = 120 // sync, FICH, payload
	syncLen     = 5
	fichLen     = 25
	payloadOff  = syncLen + fichLen
	callsignLen = 10

	fiHeader         = 0
	fiCommunications = 1
	fiTerminator     = 2

	dtVDMode1 = 0
	dtDataFR  = 1
	dtVDMode2 = 2
	dtVoiceFR = 3

	cmGroup1     = 0
	cmGroup2     = 1
	cmIndividual = 3

	mrBusy = 2
)

var (
	syncBytes = [syncLen]byte{0xD4, 0x71, 0xC9, 0x63, 0x4D}

	whitening = [20]byte{0x93, 0xD7, 0x51, 0x21, 0x9C, 0x2F, 0x6C, 0xD0, 0xEF, 0x0F,
		0xF8, 0x3D, 0xF1, 0x73, 0x20, 0x94, 0xED, 0x1E, 0x7C, 0xD8}
)

func addSync(frame []byte) { copy(frame, syncBytes[:]) }

// fich is the Frame Information Channel: 4 bytes and their CRC.
type fich [6]byte

// decode reads the FICH of a frame. f is unspecified if it returns false.
func (f *fich) decode(frame []byte) bool {
	var out [12]byte
	viterbi(frame[syncLen:payloadOff], 5, out[:], 96)
	var b [4]uint32
	for i := range b {
		p := out[i*3:]
		v, ok := decode24128(uint32(p[0])<<16 | uint32(p[1])<<8 | uint32(p[2]))
		if !ok {
			return false
		}
		b[i] = v
	}
	for i := range 2 {
		v := b[i*2]<<12 | b[i*2+1]
		f[i*3], f[i*3+1], f[i*3+2] = byte(v>>16), byte(v>>8), byte(v)
	}
	return checkCRC16(f[:])
}

func (f *fich) encode(frame []byte) {
	addCRC16(f[:])
	var coded [13]byte // one more for the tail bits
	for i := range 2 {
		v := uint32(f[i*3])<<16 | uint32(f[i*3+1])<<8 | uint32(f[i*3+2])
		for j, c := range [2]uint32{encode24128(v >> 12), encode24128(v)} {
			p := coded[i*6+j*3:]
			p[0], p[1], p[2] = byte(c>>16), byte(c>>8), byte(c)
		}
	}
	convolve(coded[:], 5, frame[syncLen:payloadOff])
}

func (f *fich) fi() byte   { return f[0] >> 6 }
func (f *fich) cm() byte   { return f[0] >> 2 & 3 }
func (f *fich) bn() byte   { return f[0] & 3 }
func (f *fich) bt() byte   { return f[1] >> 6 }
func (f *fich) fn() byte   { return f[1] >> 3 & 7 }
func (f *fich) ft() byte   { return f[1] & 7 }
func (f *fich) dt() byte   { return f[2] & 3 }
func (f *fich) dgID() byte { return f[3] & 0x7F }

func (f *fich) group() bool { return f.cm() == cmGroup1 || f.cm() == cmGroup2 }

func (f *fich) setFI(v byte) { f[0] = f[0]&0x3F | v<<6 }
func (f *fich) setBN(v byte) { f[0] = f[0]&0xFC | v&3 }
func (f *fich) setBT(v byte) { f[1] = f[1]&0x3F | v<<6 }
func (f *fich) setFN(v byte) { f[1] = f[1]&0xC7 | v&7<<3 }
func (f *fich) setFT(v byte) { f[1] = f[1]&0xF8 | v&7 }
func (f *fich) setMR(v byte) { f[2] = f[2]&0xC7 | v&7<<3 }

func (f *fich) setVoIP() { f[2] |= 0x04 }

func (f *fich) setDev(low bool) {
	f[2] &= 0xBF
	if low {
		f[2] |= 0x40
	}
}

// Each of the five sections of the payload has 18 bytes. Data is in both halves
// (FR modes, header), in the first half (V/D 1) or in the first 5 bytes (V/D 2).
const (
	section = 18
	half1   = payloadOff
	half2   = payloadOff + 9
)

// readBlock decodes the data block at off: 20 bytes from five parts of 9 bytes,
// or 10 bytes from five parts of 5 bytes.
func readBlock(frame []byte, off, width int) ([20]byte, bool) {
	var coded [45]byte
	for i := range 5 {
		copy(coded[i*width:(i+1)*width], frame[off+i*section:])
	}
	var buf [22]byte
	var out [20]byte
	n := blockSize(width)
	viterbi(coded[:], width, buf[:], (n+2)*8)
	if !checkCRC16(buf[:n+2]) {
		return out, false
	}
	for i := range n {
		out[i] = buf[i] ^ whitening[i]
	}
	return out, true
}

func writeBlock(frame []byte, off, width int, data []byte) {
	var buf [23]byte // one more for the tail bits
	n := blockSize(width)
	for i := range n {
		buf[i] = data[i] ^ whitening[i]
	}
	addCRC16(buf[:n+2])
	var coded [45]byte
	convolve(buf[:], width, coded[:])
	for i := range 5 {
		copy(frame[off+i*section:][:width], coded[i*width:])
	}
}

func blockSize(width int) int {
	if width == 9 {
		return 20
	}
	return 10
}

// payload corrects the payload of the frames of a transmission and collects the
// callsigns in it.
type payload struct {
	uplink, downlink string // written over those in the frames, "" to keep them
	source, dest     string // 10 characters, "" if not received yet
}

func (p *payload) reset() { p.source, p.dest = "", "" }

func (p *payload) setCallsigns(b *[20]byte) {
	if p.dest == "" {
		p.dest = string(b[:10])
	}
	if p.source == "" {
		p.source = string(b[10:])
	}
}

func (p *payload) stamp(b *[20]byte) {
	copy(b[:10], p.downlink)
	copy(b[10:], p.uplink)
}

// header handles header and terminator frames.
func (p *payload) header(frame []byte) bool {
	b1, ok1 := readBlock(frame, half1, 9)
	if ok1 {
		p.setCallsigns(&b1)
		writeBlock(frame, half1, 9, b1[:])
	}
	if b2, ok := readBlock(frame, half2, 9); ok {
		p.stamp(&b2)
		writeBlock(frame, half2, 9, b2[:])
	}
	return ok1
}

// The data functions return true if the frame may have brought a callsign. With
// keep, the frame is from our own gateway and its callsigns stay.

func (p *payload) vd1Data(frame []byte, fn byte, keep bool) bool {
	b, ok := readBlock(frame, half1, 9)
	if !ok {
		return false
	}
	switch {
	case fn == 0:
		p.setCallsigns(&b)
	case fn == 1 && !keep:
		p.stamp(&b)
	}
	writeBlock(frame, half1, 9, b[:])
	return fn == 0
}

func (p *payload) vd2Data(frame []byte, fn byte, keep bool) bool {
	b, ok := readBlock(frame, half1, 5)
	if !ok {
		return false
	}
	switch {
	case fn == 0 && p.dest == "":
		p.dest = string(b[:10])
	case fn == 1 && p.source == "":
		p.source = string(b[:10])
	case fn == 2 && !keep:
		copy(b[:10], p.downlink)
	case fn == 3 && !keep:
		copy(b[:10], p.uplink)
	}
	writeBlock(frame, half1, 5, b[:])
	return fn <= 1
}

func (p *payload) dataFR(frame []byte, fn byte, keep bool) bool {
	b1, ok1 := readBlock(frame, half1, 9)
	if ok1 {
		if fn == 0 {
			p.setCallsigns(&b1)
		}
		writeBlock(frame, half1, 9, b1[:])
	}
	if b2, ok := readBlock(frame, half2, 9); ok {
		if fn == 0 && !keep {
			p.stamp(&b2)
		}
		writeBlock(frame, half2, 9, b2[:])
	}
	return ok1 && fn == 0
}

// voiceFRData corrects the data half of the first voice FR frame after the
// header. Its 45 bytes are in one piece.
func voiceFRData(frame []byte) {
	dch := frame[payloadOff : payloadOff+45]
	var buf [23]byte
	viterbi(dch, 9, buf[:], 176)
	if checkCRC16(buf[:22]) {
		convolve(buf[:], 9, dch)
	}
}

// The audio functions correct the voice and return the number of errors.

func vd1Audio(frame []byte) int {
	errs := 0
	for i := range 5 {
		errs += regenerateAMBE(frame[half2+i*section:][:9])
	}
	return errs
}

// vd2Audio corrects the three-fold repetition of the first 27 voice bits. It
// counts corrected triplets.
func vd2Audio(frame []byte) int {
	errs := 0
	for i := range 5 {
		vch := frame[payloadOff+5+i*section:][:13]
		var b [13]byte
		for j := range 104 {
			setBit(b[:], j, getBit(vch, j%26*4+j/26))
		}
		for j := range b {
			b[j] ^= whitening[j]
		}
		before := errs
		for j := 0; j < 81; j += 3 {
			sum := getBit(b[:], j) + getBit(b[:], j+1) + getBit(b[:], j+2)
			if sum == 1 || sum == 2 {
				for k := range 3 {
					setBit(b[:], j+k, sum>>1)
				}
				errs++
			}
		}
		if errs == before {
			continue
		}
		for j := range b {
			b[j] ^= whitening[j]
		}
		for j := range 104 {
			setBit(vch, j%26*4+j/26, getBit(b[:], j))
		}
	}
	return errs
}

// voiceFRAudio corrects the IMBE frames from section first on.
func voiceFRAudio(frame []byte, first int) int {
	errs := 0
	for i := first; i < 5; i++ {
		errs += regenerateIMBE(frame[payloadOff+i*section:][:section])
	}
	return errs
}

// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   P25Trellis.cpp (the rate 1/2 code)
//
// Copyright (C) 2016,2018,2023,2024,2025 Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 only.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package p25

const trellisOK = -1

var trellis12 = [16]byte{0, 15, 12, 3, 4, 11, 8, 7, 13, 2, 1, 14, 9, 6, 5, 10}

// trellisPoints holds the two dibits of each constellation point.
var trellisPoints = [16]byte{
	0b0010, 0b1010, 0b0111, 0b1111, 0b1110, 0b0110, 0b1011, 0b0011,
	0b1101, 0b0101, 0b1000, 0b0000, 0b0001, 0b1001, 0b0100, 0b1100,
}

var trellisPointOf = func() (t [16]byte) {
	for p, d := range trellisPoints {
		t[d] = byte(p)
	}
	return
}()

// trellisInterleave is where the i-th dibit sent belongs.
var trellisInterleave = func() (t [98]int) {
	n := 0
	for start := 0; start < 8; start += 2 {
		for i := start; i < 98; i += 8 {
			t[n], t[n+1] = i, i+1
			n += 2
		}
	}
	return
}()

// trellisEncode12 encodes 12 bytes to 196 bits.
func trellisEncode12(payload, data []byte) {
	var dibits [98]byte
	state := byte(0)
	for i := 0; i < 49; i++ {
		b := byte(0) // the last one flushes the state
		if i < 48 {
			b = byte(getBits(payload, i*2, 2))
		}
		p := trellisPoints[trellis12[state*4+b]]
		dibits[i*2], dibits[i*2+1] = p>>2, p&3
		state = b
	}
	for i, n := range trellisInterleave {
		putBits(data, i*2, 2, uint32(dibits[n]))
	}
}

// trellisDecode12 decodes 196 bits to 12 bytes.
func trellisDecode12(data, payload []byte) bool {
	var dibits [98]byte
	for i, n := range trellisInterleave {
		dibits[n] = byte(getBits(data, i*2, 2))
	}
	var points [49]byte
	for i := range points {
		points[i] = trellisPointOf[dibits[i*2]<<2|dibits[i*2+1]]
	}
	fail := trellisCheck12(&points, payload)
	if fail == trellisOK {
		return true
	}
	saved := points
	if trellisFix12(&points, fail, payload) {
		return true
	}
	// Backtrack one place for a last go.
	return fail > 0 && trellisFix12(&saved, fail-1, payload)
}

func trellisFix12(points *[49]byte, fail int, payload []byte) bool {
	for j := 0; j < 20; j++ {
		best, val := 0, byte(0)
		for i := byte(0); i < 16; i++ {
			points[fail] = i
			pos := trellisCheck12(points, payload)
			if pos == trellisOK {
				return true
			}
			if pos > best {
				best, val = pos, i
			}
		}
		points[fail] = val
		fail = best
	}
	return false
}

// trellisCheck12 returns the first place where the points are no valid path. The
// payload is complete only if there is none.
func trellisCheck12(points *[49]byte, payload []byte) int {
	state := 0
	for i, p := range points {
		next := -1
		for j := 0; j < 4; j++ {
			if trellis12[state*4+j] == p {
				next = j
				break
			}
		}
		if next < 0 || i == 48 && next != 0 {
			return i
		}
		if i < 48 {
			putBits(payload, i*2, 2, uint32(next))
		}
		state = next
	}
	return trellisOK
}

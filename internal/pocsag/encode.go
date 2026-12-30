// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   POCSAGControl.cpp, POCSAGControl.h, POCSAGDefines.h
//
// Copyright (C) 2018-2020,2023,2025 Jonathan Naylor G4KLX
//
// POCSAGControl.cpp is licensed under the GNU General Public License, version 2
// only; the two headers under version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package pocsag

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"strings"
)

const (
	frameWords     = 17 // a batch: the sync word and eight frames of two words
	frameBytes     = frameWords * 4
	frameAddresses = 8

	syncWord uint32 = 0x7CD215D8
	idleWord uint32 = 0x7A89C197

	maxRIC = 1<<21 - 1
)

// The function bits of an address word.
const (
	funcNumeric      = 0
	funcAlert1       = 1 // tone only
	funcAlert2       = 2
	funcAlphanumeric = 3
)

// The position of a character is its value, sent with the lowest bit first.
const bcdChars = "0123456789*U -)("

// addBCHAndParity completes a word: 21 bits of data, 10 of BCH(31,21), 1 of parity.
func addBCHAndParity(word uint32) uint32 {
	rem := word
	for i := 0; i < 21; i++ {
		if rem&0x80000000 != 0 {
			rem ^= 0xED200000
		}
		rem <<= 1
	}
	word |= rem >> 21
	return word | uint32(bits.OnesCount32(word)&1)
}

func addressWord(function uint8, ric uint32) uint32 {
	return addBCHAndParity(ric/frameAddresses<<13 | uint32(function&3)<<11)
}

func packASCII(words []uint32, text string) []uint32 {
	word, n := uint32(0x80000000), 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		for j := 0; j < 7; j++ {
			word |= uint32(c>>j&1) << (30 - n)
			if n++; n == 20 {
				words = append(words, addBCHAndParity(word))
				word, n = 0x80000000, 0
			}
		}
	}
	if n > 0 {
		words = append(words, addBCHAndParity(word))
	}
	return words
}

func packNumeric(words []uint32, text string) []uint32 {
	word, n := uint32(0x80000000), 0
	put := func(v int) {
		word |= uint32(bits.Reverse8(uint8(v))>>4) << (27 - 4*n)
		n++
	}
	for i := 0; i < len(text); i++ {
		v := strings.IndexByte(bcdChars, text[i])
		if v < 0 || text[i] == '*' { // "*" only fills the unused value
			continue
		}
		if put(v); n == 5 {
			words = append(words, addBCHAndParity(word))
			word, n = 0x80000000, 0
		}
	}
	if n > 0 {
		for n < 5 {
			put(strings.IndexByte(bcdChars, ' '))
		}
		words = append(words, addBCHAndParity(word))
	}
	return words
}

// encode returns the code words of a page, always an even number.
func encode(m *message) []uint32 {
	words := []uint32{addressWord(m.function, m.ric)}
	switch m.function {
	case funcNumeric:
		words = packNumeric(words, m.text)
	case funcAlphanumeric, funcAlert2:
		words = packASCII(words, m.text)
	}
	if len(words)%2 == 1 {
		words = append(words, idleWord)
	}
	return words
}

// page is a message on its way to the modem.
type page struct {
	words   []uint32
	address int // the frame its address word must be in
	started bool
}

// next returns the next batch, and whether it is the last one. As upstream, an
// idle frame must follow the message, so one that fills its batch gets another.
func (p *page) next() (batch []byte, last bool) {
	batch = binary.BigEndian.AppendUint32(make([]byte, 0, frameBytes), syncWord)
	for i := 0; i < frameAddresses; i++ {
		w1, w2 := idleWord, idleWord
		if !p.started {
			p.started = i == p.address
		}
		if p.started && !last {
			if len(p.words) >= 2 {
				w1, w2 = p.words[0], p.words[1]
				p.words = p.words[2:]
			} else {
				last = true
			}
		}
		batch = binary.BigEndian.AppendUint32(batch, w1)
		batch = binary.BigEndian.AppendUint32(batch, w2)
	}
	return batch, last
}

// display returns the text of a message as people read it. Two pagers' addresses
// carry the news and the names of the Skyper categories, with every character
// shifted by one.
func display(m *message) string {
	text := m.text
	if m.function == funcAlphanumeric {
		switch {
		case m.ric == 4512 && len(text) >= 3:
			text = fmt.Sprintf("(%d) \"%s\"", int(text[1])-0x1F, rot1(text[3:]))
		case m.ric == 4520 && len(text) >= 2:
			text = fmt.Sprintf("(%d-%d) \"%s\"", int(text[0])-0x1F, int(text[1])-0x20, rot1(text[2:]))
		}
	}
	return printable(text)
}

func rot1(s string) string {
	b := []byte(s)
	for i := range b {
		b[i]--
	}
	return string(b)
}

func printable(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c < 0x20 || c > 0x7E {
			b[i] = '?'
		}
	}
	return string(b)
}

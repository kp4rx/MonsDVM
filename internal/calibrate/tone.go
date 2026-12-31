// Portions of this file are a Go port of, or are derived from, MMDVM_HS
// (https://github.com/juribeparada/MMDVM_HS):
//   CalDMR.cpp (the voice data of the 1031 Hz test tone)
//
// Copyright (C) 2009-2015 by Jonathan Naylor G4KLX
// Copyright (C) 2016 by Colin Durbridge G4EML
// Copyright (C) 2018,2019 by Andy Uribe CA6JAU
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package calibrate

import "monsdvm/internal/model"

// tone is a DMR voice burst with a 1031 Hz tone. The controller fills in the
// sync, the color code and the call data.
var tone = [33]byte{
	0xCE, 0xA8, 0xFE, 0x83, 0xAC, 0xC4, 0x58, 0x20, 0x0A, 0xCE, 0xA8,
	0xFE, 0x83, 0xA0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x0C, 0xC4, 0x58,
	0x20, 0x0A, 0xCE, 0xA8, 0xFE, 0x83, 0xAC, 0xC4, 0x58, 0x20, 0x0A,
}

// toneFrame returns burst i of a call with the test tone; 0 is the header.
func toneFrame(c Call, stream uint32, i int) *model.DMRFrame {
	f := &model.DMRFrame{
		SlotNo: c.Slot, SrcID: c.SrcID, DstID: c.DstID, FLCO: c.FLCO,
		StreamID: stream, SeqNo: uint8(i),
	}
	switch n := uint8((i - 1) % 6); {
	case i == 0:
		f.DataType = model.DTVoiceLCHeader
	case n == 0:
		f.DataType, f.Data = model.DTVoiceSync, tone
	default:
		f.DataType, f.N, f.Data = model.DTVoice, n, tone
	}
	return f
}

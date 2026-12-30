// Portions of this file are a Go port of, or are derived from, DStarGateway
// (https://github.com/F4FXL/DStarGateway):
//   DStarBase/HeaderData.cpp, DStarBase/AMBEData.cpp, Common/ConnectData.cpp,
//   Common/PollData.cpp, Common/DPlusProtocolHandler.cpp,
//   Common/DExtraProtocolHandler.cpp, Common/DCSProtocolHandler.cpp
//
// Copyright (C) 2010-2015,2026 Jonathan Naylor G4KLX
// Copyright (C) 2017 Thomas A. Early N7TAE
// Copyright (C) 2021 Geoffrey Merck F4FXL / KC3FRA
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package dstar

import (
	"bytes"
	"strings"
	"time"

	"monsdvm/internal/mode"
)

// netFrame is a frame on its way from or to the reflector.
type netFrame struct {
	tag  byte // mode.TagHeader, TagData or TagEOT
	id   uint16
	seq  byte // 0 to 20
	hdr  header
	data voice
	text string // what has been received of the slow data text, for DCS
}

type event int

const (
	evNone     event = iota
	evAlive          // a poll, nothing else to do
	evReply          // send reply
	evLinked         // the reflector accepted the link
	evRefused        // the reflector refused the link
	evUnlinked       // the reflector ended the link
	evHeader         // frame.hdr, frame.id
	evData           // frame; DCS fills in hdr too
)

type packet struct {
	ev    event
	reply []byte
	why   string
	frame netFrame
}

// protocol builds and reads the packets of one link. It is used by one goroutine.
type protocol interface {
	port() int
	poll() (packet []byte, every time.Duration) // nil if the reflector polls
	silence() time.Duration                     // a link silent for this long is dead
	connect() []byte                            // repeated until linked
	disconnect() []byte
	header(h header, id uint16) []byte // nil if there is no separate header
	voice(f *netFrame) []byte
	parse(b []byte) packet
	// mine reports whether a stream belongs to the module we are linked to.
	mine(h *header) bool
}

// station is who we are, padded to 8 characters.
type station struct {
	login   string // callsign
	repeat  string // callsign and module
	gateway string // callsign and G
}

func newProtocol(t target, s station) protocol {
	switch t.kind {
	case mode.KindREF:
		return &dplus{t: t, s: s}
	case mode.KindXRF:
		return &dextra{t: t, s: s}
	}
	return &dcs{t: t, s: s}
}

// dsvt fills in the part that DPlus and DExtra have in common: a header if h is
// set, or else a frame.
func dsvt(b []byte, h *header, f *netFrame, id uint16) []byte {
	kind, seq := byte(0x20), byte(0x80)
	if h != nil {
		kind = 0x10
	} else {
		seq = f.seqByte()
	}
	b = append(b, 'D', 'S', 'V', 'T', kind, 0, 0, 0, 0x20, 0x00, 0x02, 0x01, byte(id), byte(id>>8), seq)
	if h != nil {
		c := *h
		c.clearFlags()
		c.seal()
		return append(b, c[:]...)
	}
	return append(b, f.data[:]...)
}

func (f *netFrame) seqByte() byte {
	if f.tag == mode.TagEOT {
		return f.seq | 0x40
	}
	return f.seq
}

// parseDSVT reads a packet that starts with DSVT.
func parseDSVT(b []byte) packet {
	if len(b) < 15+frameLen {
		return packet{}
	}
	f := netFrame{id: uint16(b[12])<<8 | uint16(b[13])}
	if b[14] == 0x80 {
		if len(b) < 15+headerLen {
			return packet{}
		}
		f.tag = mode.TagHeader
		copy(f.hdr[:], b[15:])
		return packet{ev: evHeader, frame: f}
	}
	if !f.setSeq(b[14]) {
		return packet{}
	}
	copy(f.data[:], b[15:])
	return packet{ev: evData, frame: f}
}

func (f *netFrame) setSeq(b byte) bool {
	f.tag = mode.TagData
	if b&0x40 != 0 {
		f.tag = mode.TagEOT
	}
	f.seq = b & 0x1F
	return f.seq < syncEvery
}

// ---------------------------------------------------------------------------
// DPlus, the REF reflectors
// ---------------------------------------------------------------------------

type dplus struct {
	t     target
	s     station
	login bool // the reflector answered, now it wants the login
}

func (p *dplus) port() int                     { return 20001 }
func (p *dplus) poll() ([]byte, time.Duration) { return []byte{0x03, 0x60, 0x00}, time.Second }
func (p *dplus) silence() time.Duration        { return 30 * time.Second }
func (p *dplus) disconnect() []byte            { return []byte{0x05, 0x00, 0x18, 0x00, 0x00} }

func (p *dplus) connect() []byte {
	if !p.login {
		return []byte{0x05, 0x00, 0x18, 0x00, 0x01}
	}
	b := make([]byte, 28)
	copy(b, []byte{0x1C, 0xC0, 0x04, 0x00})
	copy(b[4:12], strings.TrimSpace(p.s.login))
	copy(b[20:], "DV019999")
	return b
}

func (p *dplus) header(h header, id uint16) []byte {
	h.setRepeaters(p.s.login, p.t.call())
	return dsvt([]byte{0x3A, 0x80}, &h, nil, id)
}

func (p *dplus) voice(f *netFrame) []byte {
	if f.tag != mode.TagEOT {
		return dsvt([]byte{0x1D, 0x80}, nil, f, f.id)
	}
	b := dsvt([]byte{0x20, 0x80}, nil, f, f.id)[:17]
	b = append(b, nullVoice...)
	return append(b, endPattern...)
}

func (p *dplus) mine(h *header) bool {
	return h.rpt1() == p.t.call() || h.rpt2() == p.t.call()
}

func (p *dplus) parse(b []byte) packet {
	if len(b) >= 6 && string(b[2:6]) == "DSVT" {
		if b[1] != 0x80 || (b[0] != 0x3A && b[0] != 0x1D && b[0] != 0x20) {
			return packet{}
		}
		pk := parseDSVT(b[2:])
		if (pk.ev == evHeader) != (b[0] == 0x3A) {
			return packet{}
		}
		return pk
	}
	switch len(b) {
	case 3:
		return packet{ev: evAlive}
	case 5:
		if b[4] == 0x00 {
			return packet{ev: evUnlinked}
		}
		if b[4] == 0x01 {
			p.login = true
			return packet{ev: evReply, reply: p.connect()}
		}
	case 8:
		if string(b[4:]) == "OKRW" {
			return packet{ev: evLinked}
		}
		return packet{ev: evRefused, why: printable(string(b[4:]))}
	}
	return packet{}
}

// ---------------------------------------------------------------------------
// DExtra, the XRF reflectors
// ---------------------------------------------------------------------------

type dextra struct {
	t target
	s station
}

func (p *dextra) port() int              { return 30001 }
func (p *dextra) silence() time.Duration { return 60 * time.Second }

func (p *dextra) poll() ([]byte, time.Duration) {
	b := make([]byte, 9)
	copy(b, p.s.login)
	return b, 10 * time.Second
}

func (p *dextra) link(module byte) []byte {
	b := make([]byte, 11)
	copy(b, p.s.login)
	b[8] = p.s.repeat[7]
	b[9] = module
	return b
}

func (p *dextra) connect() []byte    { return p.link(p.t.module) }
func (p *dextra) disconnect() []byte { return p.link(' ') }

func (p *dextra) header(h header, id uint16) []byte {
	h.setRepeaters(p.t.name+" G", p.t.call())
	return dsvt(nil, &h, nil, id)
}

func (p *dextra) voice(f *netFrame) []byte { return dsvt(nil, nil, f, f.id) }

func (p *dextra) mine(h *header) bool {
	return h.rpt1() == p.t.call() || h.rpt2() == p.t.call()
}

func (p *dextra) parse(b []byte) packet {
	if len(b) >= 4 && string(b[:4]) == "DSVT" {
		return parseDSVT(b)
	}
	switch len(b) {
	case 9:
		return packet{ev: evAlive}
	case 11:
		if b[9] == ' ' {
			return packet{ev: evUnlinked}
		}
	case 14:
		return parseAck(b, p.s)
	}
	return packet{}
}

// parseAck reads the answer of a DExtra or DCS reflector to a link request.
func parseAck(b []byte, s station) packet {
	if string(b[:7]) != s.repeat[:7] || b[8] != s.repeat[7] {
		return packet{}
	}
	switch string(b[10:13]) {
	case "ACK":
		return packet{ev: evLinked}
	case "NAK":
		return packet{ev: evRefused}
	}
	return packet{}
}

// ---------------------------------------------------------------------------
// DCS, the DCS and XLX reflectors
// ---------------------------------------------------------------------------

type dcs struct {
	t   target
	s   station
	hdr header
	n   uint32 // frames sent
}

func (p *dcs) port() int                     { return 30051 }
func (p *dcs) poll() ([]byte, time.Duration) { return nil, 0 }
func (p *dcs) silence() time.Duration        { return 60 * time.Second }

// call is what the reflector calls itself on DCS: XLX001 is DCS001 there.
func (p *dcs) call() string {
	return "DCS" + p.t.call()[3:]
}

const dcsHTML = `<table border="0" width="95%"><tr><td width="4%"><img border="0" src=hotspot.jpg></td>` +
	`<td width="96%"><font size="2"><b>HOTSPOT</b> MonsDVM</font></td></tr></table>`

func (p *dcs) link(size int, module byte) []byte {
	b := make([]byte, size)
	copy(b, p.s.login)
	b[8] = p.s.repeat[7]
	b[9] = module
	copy(b[11:19], p.call()[:7]+" ")
	return b
}

func (p *dcs) connect() []byte {
	b := p.link(519, p.t.module)
	copy(b[19:], dcsHTML)
	return b
}

func (p *dcs) disconnect() []byte { return p.link(19, ' ') }

func (p *dcs) header(h header, _ uint16) []byte {
	h.clearFlags()
	h.setRepeaters(p.s.repeat, p.t.call())
	p.hdr = h
	p.n = 0
	return nil
}

func (p *dcs) voice(f *netFrame) []byte {
	b := make([]byte, 100)
	copy(b, "0001")
	copy(b[4:43], p.hdr[:39])
	b[43], b[44], b[45] = byte(f.id), byte(f.id>>8), f.seqByte()
	copy(b[46:], f.data[:])
	if f.tag == mode.TagEOT {
		copy(b[55:], []byte{0x55, 0x55, 0x55})
	}
	b[58], b[59], b[60] = byte(p.n), byte(p.n>>8), byte(p.n>>16)
	p.n++
	b[61], b[63] = 0x01, 0x21
	copy(b[64:84], f.text)
	return b
}

func (p *dcs) mine(h *header) bool {
	return h.rpt2() == p.call() || h.rpt2() == p.t.call()
}

func (p *dcs) parse(b []byte) packet {
	switch {
	case len(b) == 100 && string(b[:4]) == "0001":
		f := netFrame{id: uint16(b[44])<<8 | uint16(b[43])}
		if !f.setSeq(b[45]) {
			return packet{}
		}
		copy(f.hdr[:39], b[4:])
		copy(f.data[:], b[46:])
		return packet{ev: evData, frame: f}
	case bytes.HasPrefix(b, []byte("EEEE")):
		return packet{}
	}
	switch len(b) {
	case 22:
		r := make([]byte, 17)
		copy(r, p.s.repeat)
		copy(r[9:], p.call())
		return packet{ev: evReply, reply: r}
	case 14:
		return parseAck(b, p.s)
	case 19:
		return packet{ev: evUnlinked}
	}
	return packet{}
}

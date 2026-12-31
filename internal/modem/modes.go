// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   Modem.cpp (its M17 part as of commit 9720c7a^, the last one with M17)
//
// Copyright (C) 2011-2018,2020-2026 by Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package modem

import (
	"fmt"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

// Commands of the modes other than DMR.
const (
	CmdDStarHeader uint8 = 0x10
	CmdDStarData   uint8 = 0x11
	CmdDStarLost   uint8 = 0x12
	CmdDStarEOT    uint8 = 0x13

	CmdYSFData uint8 = 0x20
	CmdYSFLost uint8 = 0x21

	CmdP25Header uint8 = 0x30
	CmdP25LDU    uint8 = 0x31
	CmdP25Lost   uint8 = 0x32

	CmdNXDNData uint8 = 0x40
	CmdNXDNLost uint8 = 0x41

	CmdM17LinkSetup uint8 = 0x45
	CmdM17Stream    uint8 = 0x46
	CmdM17Lost      uint8 = 0x48
	CmdM17EOT       uint8 = 0x49

	CmdPOCSAGData uint8 = 0x50
)

const modeCount = 8 // mode.Idle to mode.M17

// modeQueue holds the frames of one mode other than DMR.
type modeQueue struct {
	rx    [][]byte // tagged
	tx    [][]byte // as sent on the wire
	space uint8    // room in the modem, in frames
}

// receivedFrame returns the mode and the tag of a received command.
func receivedFrame(cmd uint8) (id mode.ID, tag byte, ok bool) {
	switch cmd {
	case CmdDStarHeader:
		return mode.DStar, mode.TagHeader, true
	case CmdDStarData:
		return mode.DStar, mode.TagData, true
	case CmdDStarLost:
		return mode.DStar, mode.TagLost, true
	case CmdDStarEOT:
		return mode.DStar, mode.TagEOT, true
	case CmdYSFData:
		return mode.YSF, mode.TagData, true
	case CmdYSFLost:
		return mode.YSF, mode.TagLost, true
	case CmdP25Header:
		return mode.P25, mode.TagHeader, true
	case CmdP25LDU:
		return mode.P25, mode.TagData, true
	case CmdP25Lost:
		return mode.P25, mode.TagLost, true
	case CmdNXDNData:
		return mode.NXDN, mode.TagData, true
	case CmdNXDNLost:
		return mode.NXDN, mode.TagLost, true
	case CmdM17LinkSetup:
		return mode.M17, mode.TagHeader, true
	case CmdM17Stream:
		return mode.M17, mode.TagData, true
	case CmdM17Lost:
		return mode.M17, mode.TagLost, true
	case CmdM17EOT:
		return mode.M17, mode.TagEOT, true
	}
	return 0, 0, false
}

// BuildModeFrame wraps a frame of a mode other than DMR for the modem.
func BuildModeFrame(id mode.ID, data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("%s: empty frame", id)
	}
	tag, payload := data[0], data[1:]
	var cmd uint8
	switch {
	case id == mode.DStar && tag == mode.TagHeader:
		cmd = CmdDStarHeader
	case id == mode.DStar && tag == mode.TagData:
		cmd = CmdDStarData
	case id == mode.DStar && tag == mode.TagEOT:
		cmd = CmdDStarEOT
	case id == mode.YSF && (tag == mode.TagData || tag == mode.TagEOT):
		cmd = CmdYSFData
	case id == mode.P25 && tag == mode.TagHeader:
		cmd = CmdP25Header
	case id == mode.P25 && (tag == mode.TagData || tag == mode.TagEOT):
		cmd = CmdP25LDU
	case id == mode.NXDN && (tag == mode.TagData || tag == mode.TagEOT):
		cmd = CmdNXDNData
	case id == mode.M17 && tag == mode.TagHeader:
		cmd = CmdM17LinkSetup
	case id == mode.M17 && tag == mode.TagData:
		cmd = CmdM17Stream
	case id == mode.M17 && tag == mode.TagEOT:
		cmd = CmdM17EOT
	case id == mode.POCSAG:
		cmd, payload = CmdPOCSAGData, data // no tag
	default:
		return nil, fmt.Errorf("%s: unknown frame tag 0x%02X", id, tag)
	}
	n := 3 + len(payload)
	if n > 255 {
		return nil, fmt.Errorf("%s: frame of %d bytes is too long", id, n)
	}
	return append([]byte{FrameStart, uint8(n), cmd}, payload...), nil
}

// ReadMode returns the next received frame of a mode other than DMR, tagged as
// described at mode.Handler.
func (m *Modem) ReadMode(id mode.ID) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q := &m.modes[id%modeCount]
	if len(q.rx) == 0 {
		return nil, false
	}
	f := q.rx[0]
	q.rx = q.rx[1:]
	return f, true
}

// WriteMode queues a frame of a mode other than DMR for transmission.
func (m *Modem) WriteMode(id mode.ID, data []byte) error {
	f, err := BuildModeFrame(id, data)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.txInhibit {
		return nil
	}
	q := &m.modes[id%modeCount]
	if len(q.tx) >= modeTXQueueCap {
		return fmt.Errorf("%s: transmit queue is full", id)
	}
	q.tx = append(q.tx, f)
	return nil
}

// Frames wait here only while the modem has no room, which it reports 4 times a second.
const modeTXQueueCap = 32

// HasModeSpace reports whether a frame of this mode can be queued.
func (m *Modem) HasModeSpace(id mode.ID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.modes[id%modeCount].tx) < modeTXQueueCap-2
}

// Waiting returns how many frames of this mode the modem has not taken yet.
func (m *Modem) Waiting(id mode.ID) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.modes[id%modeCount].tx)
}

// Drained reports that nothing of this mode waits here and the transmitter is off.
func (m *Modem) Drained(id mode.ID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.modes[id%modeCount].tx) == 0 && !m.tx
}

// ClearMode drops the queued frames of a mode.
func (m *Modem) ClearMode(id mode.ID) {
	m.mu.Lock()
	q := &m.modes[id%modeCount]
	q.rx, q.tx = nil, nil
	m.mu.Unlock()
}

// sendModesLocked sends at most one waiting frame per mode.
func (m *Modem) sendModesLocked() (sent bool, err error) {
	for i := range m.modes {
		q := &m.modes[i]
		if len(q.tx) == 0 {
			continue
		}
		need := uint8(1)
		if q.tx[0][2] == CmdDStarHeader {
			need = 4
		}
		if q.space <= need {
			continue
		}
		if err := m.writeAllLocked(q.tx[0]); err != nil {
			return sent, fmt.Errorf("write %s: %w", mode.ID(i), err)
		}
		q.tx = q.tx[1:]
		q.space -= need
		sent = true
	}
	return sent, nil
}

// receiveModeLocked queues a received frame of a mode other than DMR.
func (m *Modem) receiveModeLocked(payload []byte) bool {
	id, tag, ok := receivedFrame(m.rxType)
	if !ok {
		return false
	}
	f := []byte{tag}
	if tag != mode.TagLost && tag != mode.TagEOT {
		f = append(f, payload...)
	}
	m.enqueueRXFrameLocked(&m.modes[id].rx, f)
	return true
}

// Unsupported lists the enabled modes that the modem's firmware lacks. It is
// empty until the modem has reported its status.
func (m *Modem) Unsupported() []mode.ID {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.modesKnown {
		return nil
	}
	var out []mode.ID
	for _, id := range EnabledModes(m.cfg) {
		if !m.modesActive[id] {
			out = append(out, id)
		}
	}
	return out
}

// noteModesLocked records which modes the modem has turned on.
func (m *Modem) noteModesLocked(st StatusInfo) {
	bits1, bits2 := st.EnabledModes, uint8(0)
	if m.protocolVersion == 1 {
		if bits1&0x20 != 0 {
			bits2 = Cap2POCSAG
		}
	} else {
		bits1, bits2 = m.capabilities1, m.capabilities2
	}
	m.modesActive[mode.DStar] = bits1&Cap1DStar != 0
	m.modesActive[mode.DMR] = bits1&Cap1DMR != 0
	m.modesActive[mode.YSF] = bits1&Cap1YSF != 0
	m.modesActive[mode.P25] = bits1&Cap1P25 != 0
	m.modesActive[mode.NXDN] = bits1&Cap1NXDN != 0
	m.modesActive[mode.POCSAG] = bits2&Cap2POCSAG != 0
	m.modesActive[mode.M17] = m.protocolVersion == 1 && bits1&0x80 != 0 || m.protocolVersion == 2 && bits1&0x20 != 0
	m.modesKnown = true
}

// EnabledModes lists the modes that are on in the settings, including DMR.
func EnabledModes(cfg *config.Config) []mode.ID {
	var out []mode.ID
	for _, e := range []struct {
		on bool
		id mode.ID
	}{
		{cfg.DMR.Enable, mode.DMR}, {cfg.Modes.DStar.Enable, mode.DStar}, {cfg.Modes.YSF.Enable, mode.YSF},
		{cfg.Modes.P25.Enable, mode.P25}, {cfg.Modes.NXDN.Enable, mode.NXDN}, {cfg.Modes.M17.Enable, mode.M17},
		{cfg.Modes.POCSAG.Enable, mode.POCSAG},
	} {
		if e.on {
			out = append(out, e.id)
		}
	}
	return out
}

// modeFlags returns the mode bits of SET_CONFIG, the same for both protocols
// except for M17 and POCSAG.
func modeFlags(cfg *config.Config) uint8 {
	var f uint8
	for _, id := range EnabledModes(cfg) {
		switch id {
		case mode.DStar:
			f |= Cap1DStar
		case mode.DMR:
			f |= Cap1DMR
		case mode.YSF:
			f |= Cap1YSF
		case mode.P25:
			f |= Cap1P25
		case mode.NXDN:
			f |= Cap1NXDN
		}
	}
	return f
}

// txLevel returns the level byte of a mode, 0 while the mode is off.
func txLevel(on bool, pct float64) uint8 {
	if !on {
		return 0
	}
	return LevelToByte(pct)
}

func txHang(on bool, seconds int) uint8 {
	if !on {
		return 0
	}
	return uint8(min(max(seconds, 0), 255))
}

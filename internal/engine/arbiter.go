// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   MMDVM-Host.cpp (how the modes share the modem)
//
// Copyright (C) 2015-2026 by Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package engine

import (
	"sync/atomic"
	"time"

	"monsdvm/internal/mode"
	"monsdvm/internal/modem"
)

// modeModem is what the arbiter needs from the modem.
type modeModem interface {
	ReadMode(mode.ID) ([]byte, bool)
	WriteMode(mode.ID, []byte) error
	HasModeSpace(mode.ID) bool
	ClearMode(mode.ID)
	Drained(mode.ID) bool
	SetMode(uint8) error
}

// dmrSide is what the arbiter needs from the DMR controller.
type dmrSide interface {
	Clock()
	IsBusy() bool
	IsTX() bool
}

// arbiter shares the modem between the modes. A mode takes it when it receives
// or wants to send while the modem is idle, and gives it back after the hang
// time. While idle, the modem listens for all modes in turn.
//
// It is used only if a mode other than DMR is on. With DMR alone the modem stays
// in DMR mode all the time.
type arbiter struct {
	m        modeModem
	dmr      dmrSide  // nil if DMR is off
	gate     *dmrGate // closed while another mode has the modem
	handlers []mode.Handler
	rfHang   time.Duration
	netHang  time.Duration
	logf     func(level, source, format string, args ...any)
	onTake   func() // called when a mode takes the modem, before its first frame; may be nil

	owner atomic.Uint32
	until time.Time // when the owner's hang time ends
	// missing are modes the firmware lacks. They must not take the modem, since
	// their frames would never be sent.
	missing map[mode.ID]bool
}

// pagingHang is short, since the modem hears nothing while it is in this mode.
const pagingHang = 3 * time.Second

// stuckAfter ends a mode whose frames the modem does not take.
const stuckAfter = 30 * time.Second

func (a *arbiter) current() mode.ID { return mode.ID(a.owner.Load()) }

// reset puts the modem in idle mode, at the start and after it was reconnected.
func (a *arbiter) reset() error {
	a.owner.Store(uint32(mode.Idle))
	a.gate.closed.Store(a.dmr == nil)
	for _, h := range a.handlers {
		a.m.ClearMode(h.ID())
		h.Enable(true)
	}
	return a.m.SetMode(uint8(mode.Idle))
}

// take gives the modem to a mode, or extends its hang time.
func (a *arbiter) take(id mode.ID, now time.Time, hang time.Duration) {
	if id == mode.POCSAG {
		hang = pagingHang
	}
	if t := now.Add(hang); t.After(a.until) || a.current() != id {
		a.until = t
	}
	if a.current() == id {
		return
	}
	if a.onTake != nil {
		a.onTake()
	}
	a.owner.Store(uint32(id))
	a.gate.closed.Store(a.dmr == nil || id != mode.DMR)
	for _, h := range a.handlers {
		if h.ID() != id {
			h.Enable(false)
		}
	}
	if err := a.m.SetMode(uint8(id)); err != nil {
		a.logf("WARN", "modem", "Could not switch to %s: %v", id, err)
	}
}

func (a *arbiter) release() {
	for _, h := range a.handlers {
		if h.ID() == a.current() {
			a.m.ClearMode(h.ID())
		}
	}
	if err := a.reset(); err != nil {
		a.logf("WARN", "modem", "Could not switch to idle: %v", err)
	}
}

// tick runs all modes for ms milliseconds.
func (a *arbiter) tick(now time.Time, ms uint32) {
	if a.dmr != nil {
		a.dmr.Clock()
		if cur := a.current(); (cur == mode.Idle || cur == mode.DMR) && a.dmr.IsBusy() {
			a.take(mode.DMR, now, a.rfHang)
		} else if cur == mode.Idle && a.dmr.IsTX() {
			a.take(mode.DMR, now, 0) // woken up by a radio
		}
	}

	busy := false
	for _, h := range a.handlers {
		id := h.ID()
		if a.missing[id] {
			continue
		}
		for range 4 {
			f, ok := a.m.ReadMode(id)
			if !ok {
				break
			}
			if cur := a.current(); (cur == mode.Idle || cur == id) && h.WriteModem(f) {
				a.take(id, now, a.rfHang)
			}
		}
		h.Clock(ms)
		if cur := a.current(); (cur == mode.Idle || cur == id) && a.m.HasModeSpace(id) {
			if f := h.ReadModem(); len(f) > 0 {
				a.take(id, now, a.netHang)
				if err := a.m.WriteMode(id, f); err != nil {
					a.logf("DEBUG", "modem", "%v", err)
				}
			}
		}
		if a.current() == id {
			busy = h.Busy() || !a.m.Drained(id) && now.Before(a.until.Add(stuckAfter))
		}
	}

	switch a.current() {
	case mode.Idle:
		return
	case mode.DMR:
		busy = a.dmr.IsBusy() || a.dmr.IsTX()
	}
	if !busy && now.After(a.until) {
		a.release()
	}
}

// dmrGate is the DMR controller's view of the modem. While it is closed the
// controller hears nothing and what it sends is dropped.
type dmrGate struct {
	*modem.Modem
	closed atomic.Bool
}

func (g *dmrGate) ReadDMRData1() ([]byte, bool) {
	f, ok := g.Modem.ReadDMRData1()
	return f, ok && !g.closed.Load()
}

func (g *dmrGate) ReadDMRData2() ([]byte, bool) {
	f, ok := g.Modem.ReadDMRData2()
	return f, ok && !g.closed.Load()
}

func (g *dmrGate) WriteDMRData1(b []byte) bool { return g.closed.Load() || g.Modem.WriteDMRData1(b) }
func (g *dmrGate) WriteDMRData2(b []byte) bool { return g.closed.Load() || g.Modem.WriteDMRData2(b) }

func (g *dmrGate) HasDMRSpace1(n uint8) bool { return g.closed.Load() || g.Modem.HasDMRSpace1(n) }
func (g *dmrGate) HasDMRSpace2(n uint8) bool { return g.closed.Load() || g.Modem.HasDMRSpace2(n) }

func (g *dmrGate) WriteDMRShortLC(lc []byte) error {
	if g.closed.Load() {
		return nil
	}
	return g.Modem.WriteDMRShortLC(lc)
}

func (g *dmrGate) WriteDMRStart(tx bool) error {
	if g.closed.Load() {
		return nil
	}
	return g.Modem.WriteDMRStart(tx)
}

func (g *dmrGate) WriteDMRAbort(slot uint8) error {
	if g.closed.Load() {
		return nil
	}
	return g.Modem.WriteDMRAbort(slot)
}

package engine

import (
	"strings"
	"time"

	"monsdvm/internal/dmr"
	"monsdvm/internal/mode"
	"monsdvm/internal/modem"
)

// morse sends the station's callsign in Morse code at intervals, when no call is
// on. The modem firmware makes the tones, but only in idle mode. A call that
// starts meanwhile takes the modem and ends the beacon.
type morse struct {
	m     morseModem
	text  string
	every time.Duration
	busy  func() bool // a call is on, or another mode has the modem
	back  func() error
	logf  func(level, source, format string, args ...any)
	last  *time.Time // kept while the engine restarts

	first   time.Time // not before
	started time.Time // zero while not sending
	onAir   bool
	warned  bool
}

type morseModem interface {
	SetMode(uint8) error
	SendCWID(string) error
	HasTX() bool
}

const (
	morseDelay   = time.Minute // after a start
	morseSilence = 3 * time.Second
	morseLongest = 30 * time.Second
)

// morseText leaves only what the firmware can send. Its buffer holds 295 dots,
// about 16 characters.
func morseText(callsign string) string {
	t := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '/' || r == '-' {
			return r
		}
		return -1
	}, strings.ToUpper(callsign))
	return t[:min(len(t), 12)]
}

// newMorse returns nil if the beacon is off.
func (e *Engine) newMorse(m *modem.Modem, ctrl *dmr.Controller, modes *modeSet) *morse {
	cfg := e.Config()
	b := &morse{
		m: m, text: morseText(cfg.General.Callsign), every: time.Duration(cfg.Beacon.Minutes) * time.Minute,
		logf: e.logf, last: &e.lastMorse, first: time.Now().Add(morseDelay),
	}
	if !cfg.Beacon.Enable || b.text == "" {
		return nil
	}
	inCall := func() bool { return ctrl.IsBusy() || ctrl.IsTX() }
	if modes == nil {
		b.busy, b.back = inCall, func() error { return m.SetMode(modem.ModeDMR) }
	} else {
		b.busy = func() bool { return modes.arb.current() != mode.Idle || inCall() }
	}
	return b
}

func (b *morse) tick(now time.Time) {
	if b == nil {
		return
	}
	if b.started.IsZero() {
		if now.Before(b.first) || now.Sub(*b.last) < b.every || b.busy() {
			return
		}
		*b.last = now
		err := b.m.SetMode(modem.ModeIdle)
		if err == nil {
			err = b.m.SendCWID(b.text)
		}
		if err != nil {
			b.logf("WARN", "modem", "Could not send the Morse beacon: %v", err)
		}
		b.started, b.onAir = now, false
		return
	}
	tx, call, since := b.m.HasTX(), b.busy(), now.Sub(b.started)
	b.onAir = b.onAir || tx
	if !call && (tx || !b.onAir && since < morseSilence) && since < morseLongest {
		return
	}
	b.started = time.Time{}
	switch {
	case call:
		b.logf("DEBUG", "modem", "A call ended the Morse beacon")
		return // it has set the mode that it needs
	case b.onAir:
		b.logf("INFO", "modem", "Sent the callsign in Morse code")
	case !b.warned:
		b.warned = true
		b.logf("WARN", "modem", "The modem did not send the Morse beacon")
	}
	if b.back != nil {
		if err := b.back(); err != nil {
			b.logf("WARN", "modem", "SetMode(DMR) failed: %v", err)
		}
	}
}

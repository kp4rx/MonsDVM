package engine

import (
	"slices"
	"strings"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/dmr"
	"monsdvm/internal/mode"
	"monsdvm/internal/modem"
)

// morse sends the station's callsign in Morse code at intervals, when no call is
// on.
//
// The modem firmware has a Morse sender, but only for 24 words per minute. So the
// tone is made here, as symbols that the modem sends in P25 mode: of all modes,
// that one sends any data without a gap and has the shortest noise in front. The
// mode is turned on in the modem only for the beacon. Firmware without P25 uses
// its own sender. A call that starts meanwhile takes the modem and ends the beacon.
type morse struct {
	m      morseModem
	text   string
	normal *config.Config
	every  time.Duration
	busy   func() bool // a call is on, or another mode has the modem
	back   func() error
	logf   func(level, source, format string, args ...any)
	last   *time.Time // kept while the engine restarts

	first   time.Time // not before
	step    morseStep
	started time.Time // of the step
	data    []byte    // still to send
	onAir   bool
	dirty   bool // the modem still has the beacon's configuration
	warned  bool
}

type morseStep int

const (
	morseWaits   morseStep = iota
	morseTurnsOn           // until the modem has reported its modes
	morseSends
)

type morseModem interface {
	Retune(*config.Config) error
	Unsupported() []mode.ID
	SetMode(uint8) error
	WriteMode(mode.ID, []byte) error
	HasModeSpace(mode.ID) bool
	ClearMode(mode.ID)
	Drained(mode.ID) bool
	SendCWID(string) error
	HasTX() bool
}

const (
	morseWPM = 18

	morseDelay   = time.Minute // after a start
	morseReport  = 700 * time.Millisecond
	morseSilence = 3 * time.Second
	morseLongest = 45 * time.Second

	morseDot   = 1200 / 8 * 9600 / 1000 / morseWPM // bytes at 9600 bit/s; "PARIS" has 50 dots
	morseFrame = 216                               // bytes, a P25 LDU
)

var morseCode = map[rune]string{
	'A': ".-", 'B': "-...", 'C': "-.-.", 'D': "-..", 'E': ".", 'F': "..-.", 'G': "--.", 'H': "....", 'I': "..",
	'J': ".---", 'K': "-.-", 'L': ".-..", 'M': "--", 'N': "-.", 'O': "---", 'P': ".--.", 'Q': "--.-", 'R': ".-.",
	'S': "...", 'T': "-", 'U': "..-", 'V': "...-", 'W': ".--", 'X': "-..-", 'Y': "-.--", 'Z': "--..",
	'0': "-----", '1': ".----", '2': "..---", '3': "...--", '4': "....-", '5': ".....", '6': "-....", '7': "--...",
	'8': "---..", '9': "----.", '/': "-..-.", '-': "-....-",
}

// morseTone is two periods of 800 Hz: the symbols +1 +3 +1 -1 -3 -1 at 4800 baud.
var morseTone = [3]byte{0x12, 0xE1, 0x2E}

// morseData returns the text as symbols, two bits each. Zeros are silence.
func morseData(text string) []byte {
	var out []byte
	add := func(on bool, dots int) {
		for i := range dots * morseDot {
			if on {
				out = append(out, morseTone[i%len(morseTone)])
			} else {
				out = append(out, 0)
			}
		}
	}
	add(false, 3)
	for _, c := range text {
		for _, e := range morseCode[c] {
			if e == '-' {
				add(true, 3)
			} else {
				add(true, 1)
			}
			add(false, 1)
		}
		add(false, 2)
	}
	for len(out)%morseFrame != 0 {
		out = append(out, 0)
	}
	return out
}

// morseConfig is the configuration of the modem for the beacon.
func morseConfig(cfg *config.Config) *config.Config {
	c := *cfg
	c.Modes.P25.Enable = true
	c.Modes.P25.TXLevel = min(cfg.Modem.TXLevel*1.45, 100) // as loud as the firmware's own Morse code
	c.Modem.TXDelay = 0                                    // it is filled with a 2400 Hz tone
	return &c
}

// morseText leaves only what can be sent. The firmware's own sender takes about
// 16 characters.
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
		m: m, text: morseText(cfg.General.Callsign), normal: cfg, every: time.Duration(cfg.Beacon.Minutes) * time.Minute,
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
		b.back = func() error { return m.SetMode(modem.ModeIdle) }
	}
	return b
}

func (b *morse) tick(now time.Time) {
	if b == nil {
		return
	}
	call, since := b.busy(), now.Sub(b.started)
	if call && b.step != morseWaits {
		b.logf("DEBUG", "modem", "A call ended the Morse beacon")
		b.m.ClearMode(mode.P25)
		b.step, b.data = morseWaits, nil // the call has set the mode that it needs
	}
	switch b.step {
	case morseWaits:
		if call || b.m.HasTX() {
			return
		}
		if b.dirty { // after a call that ended the beacon
			if since > morseSilence {
				b.restore(now)
			}
			return
		}
		if now.Before(b.first) || now.Sub(*b.last) < b.every {
			return
		}
		*b.last, b.dirty, b.onAir = now, true, false
		if err := b.m.Retune(morseConfig(b.normal)); err != nil {
			b.logf("WARN", "modem", "Could not prepare the Morse beacon: %v", err)
			b.restore(now)
			return
		}
		b.step, b.started = morseTurnsOn, now

	case morseTurnsOn:
		if since < morseReport {
			return
		}
		var err error
		if slices.Contains(b.m.Unsupported(), mode.P25) {
			b.restore(now)
			if err = b.m.SetMode(modem.ModeIdle); err == nil { // the only mode in which it does this
				err = b.m.SendCWID(b.text)
			}
		} else {
			b.data = morseData(b.text)
			err = b.m.SetMode(uint8(mode.P25))
		}
		if err != nil {
			b.logf("WARN", "modem", "Could not send the Morse beacon: %v", err)
		}
		b.step, b.started = morseSends, now

	case morseSends:
		for len(b.data) > 0 && b.m.HasModeSpace(mode.P25) {
			_ = b.m.WriteMode(mode.P25, append([]byte{mode.TagData, 0}, b.data[:morseFrame]...))
			b.data = b.data[morseFrame:]
		}
		tx := b.m.HasTX()
		b.onAir = b.onAir || tx
		ended := b.onAir && !tx && len(b.data) == 0 && b.m.Drained(mode.P25)
		if !ended && since < morseLongest && (b.onAir || since < morseSilence) {
			return
		}
		switch {
		case b.onAir:
			b.logf("INFO", "modem", "Sent the callsign in Morse code")
		case !b.warned:
			b.warned = true
			b.logf("WARN", "modem", "The modem did not send the Morse beacon")
		}
		b.m.ClearMode(mode.P25)
		b.step, b.data = morseWaits, nil
		b.restore(now)
	}
}

// restore gives the modem its normal configuration and mode again.
func (b *morse) restore(now time.Time) {
	b.dirty, b.started = false, now
	err := b.m.Retune(b.normal)
	if err == nil {
		err = b.back()
	}
	if err != nil {
		b.dirty = true // try again
		b.logf("WARN", "modem", "Could not go back from the Morse beacon: %v", err)
	}
}

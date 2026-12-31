package engine

import (
	"strings"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
	"monsdvm/internal/modem"
)

// fakeMorse is a modem that sends for as long as the data lasts.
type fakeMorse struct {
	now    func() time.Time
	cfg    *config.Config
	mode   uint8
	no25   bool
	cwid   []string
	sent   []byte
	queued int
	until  time.Time
	mute   bool
}

func (f *fakeMorse) Retune(c *config.Config) error { f.cfg, f.mode = c, modem.ModeIdle; return nil }
func (f *fakeMorse) SetMode(m uint8) error         { f.mode = m; return nil }
func (f *fakeMorse) SendCWID(s string) error {
	f.cwid = append(f.cwid, s)
	f.until = f.now().Add(4 * time.Second)
	return nil
}
func (f *fakeMorse) Unsupported() []mode.ID {
	if f.no25 && f.cfg.Modes.P25.Enable {
		return []mode.ID{mode.P25}
	}
	return nil
}
func (f *fakeMorse) HasModeSpace(mode.ID) bool { return f.until.Sub(f.now()) < time.Second }
func (f *fakeMorse) WriteMode(id mode.ID, d []byte) error {
	if id != mode.P25 || f.mode != uint8(mode.P25) || !f.cfg.Modes.P25.Enable || len(d) != 2+morseFrame {
		panic("wrong frame or mode")
	}
	f.sent = append(f.sent, d[2:]...)
	if f.until.Before(f.now()) {
		f.until = f.now()
	}
	f.until = f.until.Add(180 * time.Millisecond)
	return nil
}
func (f *fakeMorse) ClearMode(mode.ID)    {}
func (f *fakeMorse) HasTX() bool          { return !f.mute && f.now().Before(f.until) }
func (f *fakeMorse) Drained(mode.ID) bool { return !f.HasTX() }

func TestMorse(t *testing.T) {
	now := time.Unix(1e9, 0)
	var last time.Time
	busy := false
	cfg := config.DefaultConfig()
	f := &fakeMorse{mode: modem.ModeDMR, cfg: cfg, now: func() time.Time { return now }}
	b := &morse{
		m: f, text: morseText("kp4rx/p"), normal: cfg, every: 10 * time.Minute, last: &last, first: now.Add(morseDelay),
		busy: func() bool { return busy }, back: func() error { return f.SetMode(modem.ModeDMR) },
		logf: func(string, string, string, ...any) {},
	}
	pass := func(d time.Duration) {
		for end := now.Add(d); now.Before(end); now = now.Add(5 * time.Millisecond) {
			b.tick(now)
		}
	}
	normal := func(when string) {
		t.Helper()
		if f.mode != modem.ModeDMR || f.cfg != cfg {
			t.Fatalf("%s: mode %d, normal configuration: %v", when, f.mode, f.cfg == cfg)
		}
	}
	pass(59 * time.Second)
	normal("right after the start")
	pass(4 * time.Second)
	if len(f.sent) == 0 || f.mode != uint8(mode.P25) || f.cfg.Modem.TXDelay != 0 {
		t.Fatalf("%d bytes sent, mode %d", len(f.sent), f.mode)
	}
	pass(15 * time.Second)
	normal("after the beacon")
	if string(f.sent) != string(morseData("KP4RX/P")) {
		t.Fatal("wrong data sent")
	}

	// A call at the due time delays the beacon.
	n := len(f.sent)
	busy = true
	pass(15 * time.Minute)
	if len(f.sent) != n {
		t.Fatal("sent during a call")
	}
	busy = false
	pass(3 * time.Second)
	if len(f.sent) == n {
		t.Fatal("not sent after the call")
	}
	// A call during the beacon goes first, and keeps the mode it has set.
	n = len(f.sent)
	busy, f.mode = true, modem.ModeYSF
	pass(10 * time.Second)
	if f.mode != modem.ModeYSF || len(f.sent) != n {
		t.Fatal("the beacon disturbed a call")
	}
	busy = false
	pass(time.Second)
	normal("after the call")

	// Firmware without P25 has its own sender.
	f.no25 = true
	pass(11 * time.Minute)
	normal("after the firmware's beacon")
	if len(f.cwid) != 1 || f.cwid[0] != "KP4RX/P" || len(f.sent) != n {
		t.Fatalf("sent %q and %d bytes", f.cwid, len(f.sent)-n)
	}
	// A modem that sends nothing must not stay in the beacon's mode.
	f.no25, f.mute = false, true
	pass(12 * time.Minute)
	normal("without a transmitter")
}

// The data must be the usual code at the usual speed: a word like PARIS has 50 dots.
func TestMorseData(t *testing.T) {
	const wordLen = 50
	d := morseData("PARIS")
	var b strings.Builder
	for i := 3 * morseDot; i+morseDot <= len(d); i += morseDot {
		if d[i] != 0 {
			b.WriteByte('=')
		} else {
			b.WriteByte('.')
		}
	}
	const want = "=.===.===.=...=.===...=.===.=...=.=...=.=.="
	if got := b.String(); !strings.HasPrefix(got, want+"...") || strings.Contains(got[len(want):], "=") {
		t.Errorf("got %s", got)
	}
	if per := time.Duration(wordLen*morseDot*8) * time.Second / 9600; time.Minute/per != morseWPM {
		t.Errorf("a word takes %v", per)
	}
}

func TestMorseText(t *testing.T) {
	for in, want := range map[string]string{"kp4rx": "KP4RX", " n0_call\n": "N0CALL", "ÑÑ": "", "ABCDEFGHIJKLMNOP": "ABCDEFGHIJKL"} {
		if got := morseText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

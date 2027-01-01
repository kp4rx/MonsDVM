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
func (f *fakeMorse) Waiting(mode.ID) int {
	if f.until.Sub(f.now()) < time.Second {
		return 0
	}
	return morseAhead
}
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
	quiet := now
	busy := false
	cfg := config.DefaultConfig()
	f := &fakeMorse{mode: modem.ModeDMR, cfg: cfg, now: func() time.Time { return now }}
	b := &morse{
		m: f, text: morseText("n0call/p"), normal: cfg, quiet: &quiet, first: now.Add(morseDelay),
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
	pass(9*time.Minute + 59*time.Second)
	if normal("before 10 minutes"); len(f.sent) != 0 {
		t.Fatal("sent too early")
	}
	pass(4 * time.Second)
	if len(f.sent) == 0 || f.mode != uint8(mode.P25) || f.cfg.Modem.TXDelay != 0 {
		t.Fatalf("%d bytes sent, mode %d", len(f.sent), f.mode)
	}
	pass(15 * time.Second)
	normal("after the beacon")
	if string(f.sent) != string(morseData("N0CALL/P")) {
		t.Fatal("wrong data sent")
	}

	// The next one is 10 minutes after the first.
	pass(9*time.Minute + 30*time.Second)
	if len(f.sent) != len(morseData("N0CALL/P")) {
		t.Fatal("the second beacon is too early")
	}
	pass(40 * time.Second)
	if len(f.sent) != 2*len(morseData("N0CALL/P")) {
		t.Fatal("no second beacon")
	}

	// A call starts the 10 minutes again, also a short one.
	n := len(f.sent)
	busy = true
	pass(15 * time.Minute)
	if len(f.sent) != n {
		t.Fatal("sent during a call")
	}
	busy = false
	pass(9 * time.Minute)
	busy = true
	pass(20 * time.Millisecond)
	busy = false
	pass(9*time.Minute + 58*time.Second)
	if len(f.sent) != n {
		t.Fatal("sent less than 10 minutes after a call")
	}
	pass(5 * time.Second)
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
	pass(9*time.Minute + 50*time.Second)
	if len(f.sent) != n {
		t.Fatal("a beacon that was cut off was sent again too early")
	}
	pass(30 * time.Second)
	normal("after the next beacon")
	n = len(f.sent)

	// Firmware without P25 has its own sender.
	f.no25 = true
	pass(11 * time.Minute)
	normal("after the firmware's beacon")
	if len(f.cwid) != 1 || f.cwid[0] != "N0CALL/P" || len(f.sent) != n {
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
	for in, want := range map[string]string{"n0call": "N0CALL", " n0_call\n": "N0CALL", "ÑÑ": "", "ABCDEFGHIJKLMNOP": "ABCDEFGHIJKL"} {
		if got := morseText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Every mode, from the network and from the radio, must get the modem at once while
// the beacon is sent, and its first frame must not get lost.
func TestCallsEndTheMorseBeacon(t *testing.T) {
	for name, call := range map[string]struct {
		id    mode.ID
		begin func(*arbTest)
	}{
		"DMR":            {mode.DMR, func(x *arbTest) { x.dmr.busy = true }},
		"DMR wake-up":    {mode.DMR, func(x *arbTest) { x.dmr.tx = true }},
		"YSF network":    {mode.YSF, func(x *arbTest) { x.ysf.out = [][]byte{{mode.TagData, 1}} }},
		"P25 network":    {mode.P25, func(x *arbTest) { x.p25.out = [][]byte{{mode.TagHeader, 7}} }},
		"P25 radio":      {mode.P25, func(x *arbTest) { x.mock.InjectFrame(modem.CmdP25LDU, 1, 2) }},
		"POCSAG network": {mode.POCSAG, func(x *arbTest) { x.page.out = [][]byte{{1, 2, 3}} }},
	} {
		x := newArbTest(t)
		cfg := config.DefaultConfig()
		cfg.Modes.YSF.Enable, cfg.Modes.P25.Enable, cfg.Modes.POCSAG.Enable = true, true, true
		cfg.Normalize()
		quiet := x.now
		b := &morse{m: x.m, text: "N0CALL", normal: cfg, quiet: &quiet,
			busy: func() bool { return x.arb.current() != mode.Idle || x.dmr.busy || x.dmr.tx },
			back: func() error { return x.m.SetMode(modem.ModeIdle) }, logf: func(string, string, string, ...any) {}}
		x.arb.onTake = b.giveWay
		run := func(d time.Duration) {
			for range d / (5 * time.Millisecond) {
				x.run(5 * time.Millisecond)
				b.tick(x.now)
			}
		}
		quiet = x.now.Add(-morseEvery)
		run(morseReport + 200*time.Millisecond)
		if b.step != morseSends || x.mock.Mode != modem.ModeP25 {
			t.Fatalf("%s: step %d in mode %d, want the beacon", name, b.step, x.mock.Mode)
		}
		x.mock.ResetWritten()
		call.begin(x)
		run(20 * time.Millisecond)
		if b.step != morseWaits || x.arb.current() != call.id || x.mock.Mode != uint8(call.id) || !quiet.Equal(x.now) {
			t.Errorf("%s: step %d, %s has the modem, mode %d", name, b.step, x.arb.current(), x.mock.Mode)
		}
		run(100 * time.Millisecond)
		if name == "P25 network" {
			got := false
			for _, f := range x.mock.WrittenFrames() {
				got = got || f[2] == modem.CmdP25Header && f[3] == 7
			}
			if !got {
				t.Errorf("%s: the first frame was lost", name)
			}
		}
	}
}

// Saving settings restarts the engine. That must neither send a beacon nor put it off.
func TestMorseIntervalSurvivesRestarts(t *testing.T) {
	e := New(config.DefaultConfig(), Options{MockModem: true})
	e.cfg.General.Callsign, e.cfg.Beacon.Enable = "N0CALL", true
	begin := time.Now()
	if b := e.newMorse(nil, nil, nil); b == nil || e.quietSince.Before(begin) {
		t.Fatalf("the 10 minutes must begin at the start: %v", e.quietSince)
	}
	e.quietSince = begin.Add(-8 * time.Minute)
	if b := e.newMorse(nil, nil, nil); !b.quiet.Equal(begin.Add(-8 * time.Minute)) {
		t.Errorf("a restart changed the time to %v", b.quiet)
	}
	e.cfg.Beacon.Enable = false
	if e.newMorse(nil, nil, nil) != nil {
		t.Error("the beacon is off")
	}
	e.cfg.Beacon.Enable = true
	if b := e.newMorse(nil, nil, nil); b.quiet.Before(begin) {
		t.Error("turning it on again must begin a new interval")
	}
}

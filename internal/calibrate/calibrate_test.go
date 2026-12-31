package calibrate

import (
	"errors"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/modem"
)

// user plays the person with the radio. Time runs only when the session sleeps.
type user struct {
	t     *testing.T
	s     *Session
	sim   *Sim
	mu    sync.Mutex
	clock time.Time

	hold    time.Duration // how long the button is held at most
	leaves  State         // closes the page at this step
	states  []State
	since   time.Time // of the state
	keyFrom time.Time
	keyed   bool
	silent  time.Time
	st      Status
}

func (u *user) now() time.Time { u.mu.Lock(); defer u.mu.Unlock(); return u.clock }

func (u *user) sleep(d time.Duration) {
	u.mu.Lock()
	u.clock = u.clock.Add(d)
	now := u.clock
	u.mu.Unlock()
	if u.leaves != "" && u.st.State == u.leaves {
		return
	}
	u.st = u.s.Status()
	st := u.st.State
	if len(u.states) == 0 || u.states[len(u.states)-1] != st {
		u.states = append(u.states, st)
		u.since = now
	}
	in := now.Sub(u.since)
	want := in > time.Second && (st == Key || st == Check) || u.keyed && (st == RX || st == Key || st == Check) || in < time.Second && u.keyed && st == Release
	if st == Key && u.st.Again && in < time.Second {
		want = false // asked to let go and press again
	}
	if want && !u.keyed {
		u.keyFrom = now
	}
	if u.hold > 0 && u.keyed && now.Sub(u.keyFrom) > u.hold {
		want = false
		u.since = now // presses again after a second if asked
	}
	u.keyed = want
	playing := u.sim.Playing()
	if playing {
		u.silent = now
	}
	quiet := now.Sub(u.silent) > 2*time.Second // the pause between two tones
	switch {
	case st == TXReady && in > time.Second:
		_ = u.s.Answer(st, Next)
	case st == TXFind && playing:
		_ = u.s.Answer(st, Yes)
	case st == TXFind && in > 4*time.Second:
		if quiet && u.s.Answer(st, No) == nil {
			u.silent = now
		}
	case st == Channel && in > 2*time.Second:
		_ = u.s.Answer(st, Next)
	case st == Check && in > 20*time.Second:
		_ = u.s.Answer(st, No)
	}
}

func setup(t *testing.T, duplex bool, rx, tx int) *user {
	cfg := config.DefaultConfig()
	cfg.General.Duplex = duplex
	cfg.General.ID, cfg.DMR.ID = 3180001, 318000101
	cfg.Info.RXFrequency, cfg.Info.TXFrequency = 434450000, 434450000
	if duplex {
		cfg.Info.RXFrequency = 439450000
	}
	cfg.DMR.ColorCode = 1
	sim := NewSim(cfg.Info.RXFrequency, cfg.Info.TXFrequency, rx, tx)
	u := &user{t: t, sim: sim, clock: time.Unix(1e9, 0)}
	u.s = New(cfg, sim)
	u.s.now, u.s.sleep = u.now, u.sleep
	sim.now, sim.Keyed = u.now, func() bool { return u.keyed }
	sim.Direct = func() bool { return u.s.state() != Check }
	u.silent = u.clock
	return u
}

func (u *user) check(rx, tx int) {
	u.t.Helper()
	began := u.clock
	if err := u.s.Run(); err != nil {
		u.t.Fatalf("%v after %v, states %v", err, u.clock.Sub(began), u.states)
	}
	if n := len(u.sim.fifo[0]) + len(u.sim.fifo[1]); n > 0 || u.sim.started {
		u.t.Errorf("left %d bursts in the board, transmitter started: %v", n, u.sim.started)
	}
	st := u.s.Status()
	u.t.Logf("took %v: RX %+d (BER %.1f%%), TX %+d, call %q, states %v", u.clock.Sub(began).Round(time.Second), st.NewRX, st.BER, st.NewTX, st.Call, u.states)
	for _, p := range st.Points {
		u.t.Logf("  %+5d Hz %5.2f %% lost=%v", p.Offset, p.BER, p.Lost)
	}
	if d := st.NewRX - rx; d < -100 || d > 100 {
		u.t.Errorf("receive offset %+d, want %+d", st.NewRX, rx)
	}
	if d := st.NewTX - tx; d < -100 || d > 100 {
		u.t.Errorf("transmit offset %+d, want %+d", st.NewTX, tx)
	}
	if st.State != Result || !st.RXDone || !st.TXDone || st.Running {
		u.t.Errorf("status %+v", st)
	}
}

func TestSimplex(t *testing.T) {
	u := setup(t, false, 450, 400)
	u.check(450, 450)
}

// On a real board the signal vanishes suddenly, and not always at the same offset;
// now and then nothing is received although the offset is good.
func TestRepeatable(t *testing.T) {
	low, high := 1000, -1000
	for seed := range uint64(12) {
		u := setup(t, false, 300, 300)
		u.sim.Width, u.sim.Jitter, u.sim.Drop = 430, 60, 0.1
		u.sim.rng = rand.New(rand.NewPCG(seed, 7))
		began := u.clock
		if err := u.s.Run(); err != nil {
			t.Fatal(err)
		}
		rx := u.s.Status().NewRX
		low, high = min(low, rx), max(high, rx)
		if took := u.clock.Sub(began); took > 100*time.Second {
			t.Errorf("took %v", took)
		}
	}
	t.Logf("results from %+d to %+d Hz", low, high)
	if low < 200 || high > 400 {
		t.Errorf("results from %+d to %+d Hz, want +300", low, high)
	}
}

func TestDuplex(t *testing.T) {
	u := setup(t, true, -250, -300)
	u.check(-250, -250)
	st := u.s.Status()
	if st.Call != "TG 9" || st.Frequency != 434450000 || st.Check != CheckOK || st.CheckBER > 1 {
		t.Errorf("status %+v", st)
	}
	n := 0
	for _, s := range u.states {
		if s == Key {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the radio had to be keyed %d times: %v", n, u.states)
	}
}

func TestFarOff(t *testing.T) {
	u := setup(t, true, 1900, 1900)
	u.check(1900, 1900)
}

// The second radio chip of a duplex board needs other offsets than the first: the
// user must learn that the hotspot would not hear the radio.
func TestCheckFails(t *testing.T) {
	u := setup(t, true, 0, 0)
	direct := u.sim.Direct
	u.sim.Direct = func() bool {
		if d := direct(); d {
			return true
		}
		u.sim.RX = 4000 // called with the simulator unlocked
		return false
	}
	u.check(0, 0)
	if st := u.s.Status(); st.Check != CheckFailed {
		t.Errorf("status %+v", st)
	}
}

// A board full of old bursts must neither block the tone nor fake its end.
func TestFullBoard(t *testing.T) {
	u := setup(t, true, 100, 100)
	for range simFIFO - 1 {
		u.sim.fifo[1] = append(u.sim.fifo[1], make([]byte, 34))
	}
	u.check(100, 100)
}

// Letting go of the button too early must not look like the edge of the range.
func TestRadioStopsEarly(t *testing.T) {
	for _, duplex := range []bool{false, true} {
		u := setup(t, duplex, 200, 200)
		u.hold = 7 * time.Second
		u.check(200, 200)
	}
}

// If the tone is not heard where it should be, the next offsets are tried.
func TestToneElsewhere(t *testing.T) {
	u := setup(t, false, 0, 2700)
	u.check(0, 400)
}

func TestFailures(t *testing.T) {
	run := func(name, want string, change func(*user)) {
		t.Run(name, func(t *testing.T) {
			u := setup(t, false, 0, 0)
			change(u)
			err := u.s.Run()
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("got %v, want %q; states %v", err, want, u.states)
			}
			if st := u.s.Status(); st.State != Failed || st.Running || st.Error == "" {
				t.Errorf("status %+v", st)
			}
			if !u.sim.closed || u.sim.sending {
				t.Error("the modem was not released")
			}
		})
	}
	run("duplex channel", "simplex (talkaround) on 434.4500 MHz", func(u *user) {
		*u = *setup(t, true, 0, 0)
		u.s.sleep, u.s.now, u.sim.now = u.sleep, u.now, u.now
		u.sim.Keyed = func() bool { return u.keyed }
		u.sim.Direct = func() bool { return false }
	})
	run("no radio", "no signal", func(u *user) { u.sim.RX = 9000 })
	run("no tone", "does not play", func(u *user) { u.sim.TX = 9000 })
	run("page closed", "page was closed", func(u *user) { u.leaves = TXFind })
	run("repeater board", "no radio of its own", func(u *user) { u.sim.Firmware = "MMDVM 20260101 (D-Star/DMR)" })
	run("canceled", "canceled", func(u *user) { u.s.Cancel() })
}

func TestAnswer(t *testing.T) {
	u := setup(t, false, 0, 0)
	if err := u.s.Answer(TXFind, Yes); !errors.Is(err, ErrTooLate) {
		t.Errorf("answer to another step: %v", err)
	}
	u.s.enter(TXFind)
	if err := u.s.Answer(TXFind, Next); err == nil {
		t.Error("wrong answer accepted")
	}
	if err := u.s.Answer(TXFind, Yes); err != nil {
		t.Error(err)
	}
	if err := u.s.Answer(TXFind, Yes); !errors.Is(err, ErrTooLate) {
		t.Errorf("double click: %v", err)
	}
}

var _ modem.Transport = (*Sim)(nil)

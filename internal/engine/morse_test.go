package engine

import (
	"testing"
	"time"

	"monsdvm/internal/modem"
)

type fakeMorse struct {
	mode uint8
	sent []string
	tx   bool
}

func (f *fakeMorse) SetMode(m uint8) error   { f.mode = m; return nil }
func (f *fakeMorse) SendCWID(s string) error { f.sent = append(f.sent, s); return nil }
func (f *fakeMorse) HasTX() bool             { return f.tx }

func TestMorse(t *testing.T) {
	now := time.Unix(1e9, 0)
	var last time.Time
	busy := false
	f := &fakeMorse{mode: modem.ModeDMR}
	b := &morse{
		m: f, text: morseText("kp4rx/p"), every: 10 * time.Minute, last: &last, first: now.Add(morseDelay),
		busy: func() bool { return busy }, back: func() error { return f.SetMode(modem.ModeDMR) },
		logf: func(string, string, string, ...any) {},
	}
	pass := func(d time.Duration) {
		for end := now.Add(d); now.Before(end); now = now.Add(50 * time.Millisecond) {
			b.tick(now)
		}
	}
	pass(50 * time.Second)
	if len(f.sent) != 0 {
		t.Fatal("sent right after the start")
	}
	pass(11 * time.Second)
	if len(f.sent) != 1 || f.sent[0] != "KP4RX/P" || f.mode != modem.ModeIdle {
		t.Fatalf("sent %q, mode %d", f.sent, f.mode)
	}
	f.tx = true
	pass(5 * time.Second)
	if f.mode != modem.ModeIdle {
		t.Fatal("mode changed during the beacon, which cuts it off")
	}
	f.tx = false
	pass(time.Second)
	if f.mode != modem.ModeDMR {
		t.Fatal("DMR is not back after the beacon")
	}

	// A call at the due time delays the beacon.
	busy = true
	pass(15 * time.Minute)
	if len(f.sent) != 1 {
		t.Fatal("sent during a call")
	}
	busy = false
	pass(time.Second)
	if len(f.sent) != 2 {
		t.Fatal("not sent after the call")
	}
	// A call during the beacon goes first, and keeps the mode it has set.
	f.tx, busy, f.mode = true, true, modem.ModeYSF
	pass(10 * time.Second)
	if f.mode != modem.ModeYSF {
		t.Fatal("the end of the beacon disturbed a call")
	}
	f.tx, busy = false, false
	// A modem that cannot do it must not stay in idle mode.
	pass(11 * time.Minute)
	if len(f.sent) != 3 || f.mode != modem.ModeDMR {
		t.Fatalf("%d beacons, mode %d", len(f.sent), f.mode)
	}
}

func TestMorseText(t *testing.T) {
	for in, want := range map[string]string{"kp4rx": "KP4RX", " n0_call\n": "N0CALL", "ÑÑ": "", "ABCDEFGHIJKLMNOP": "ABCDEFGHIJKL"} {
		if got := morseText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

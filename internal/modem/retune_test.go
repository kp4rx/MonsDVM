package modem

import (
	"testing"

	"monsdvm/internal/config"
)

func TestTransmitterNobodyAskedForIsStopped(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.General.Duplex = true
	tr := NewAutoMockTransport()
	m := New(cfg, tr)
	if err := m.Open(); err != nil {
		t.Fatal(err)
	}
	run := func() {
		for range 200 {
			if err := m.Clock(5); err != nil {
				t.Fatal(err)
			}
		}
	}
	tr.TX = true // left over from a program that ended without stopping it
	if err := m.SetMode(ModeDMR); err != nil {
		t.Fatal(err)
	}
	if run(); tr.TX {
		t.Error("the transmitter stays on")
	}
	if err := m.WriteDMRStart(true); err != nil {
		t.Fatal(err)
	}
	if run(); !tr.TX {
		t.Error("a wanted transmission was stopped")
	}

	// The firmware goes on transmitting after a new configuration.
	c := *cfg
	c.Modem.RXOffset = 300
	if err := m.Retune(&c); err != nil {
		t.Fatal(err)
	}
	if err := m.SetMode(ModeDMR); err != nil {
		t.Fatal(err)
	}
	if run(); tr.TX {
		t.Error("the transmitter stays on after retuning")
	}
	if m.tunedRX != c.Info.RXFrequency+300 {
		t.Errorf("tuned to %d", m.tunedRX)
	}
}

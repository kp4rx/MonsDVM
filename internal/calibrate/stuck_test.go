package calibrate

import (
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/dmr"
	"monsdvm/internal/model"
	"monsdvm/internal/modem"
)

// Normal operation with a board that is full of old bursts: the firmware sends
// them only after the transmitter was started, so waiting for space would block
// the hotspot for good, also after a restart.
func TestCallThroughFullBoard(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.General.Duplex = true
	cfg.Info.RXFrequency, cfg.Info.TXFrequency = 439450000, 434450000
	sim := NewSim(cfg.Info.RXFrequency, cfg.Info.TXFrequency, 0, 0)
	clock := time.Now()
	sim.now = func() time.Time { return clock }
	for range simFIFO - 1 {
		sim.fifo[1] = append(sim.fifo[1], make([]byte, 34))
	}
	m := modem.New(cfg, sim)
	if err := m.Open(); err != nil {
		t.Fatal(err)
	}
	if err := m.SetMode(modem.ModeDMR); err != nil {
		t.Fatal(err)
	}
	ctrl := dmr.NewController(cfg, m, nil, nil, nil, nil)
	call := Call{Slot: 2, SrcID: 3180002, DstID: 9, FLCO: model.FLCOGroup}
	play := func(stream uint32) int {
		before := sim.toneSent
		for i := range 60 * 12 { // 60 bursts
			if i%12 == 0 {
				ctrl.WriteNetFrame(toneFrame(call, stream, i/12))
			}
			clock = clock.Add(5 * time.Millisecond)
			if err := m.Clock(5); err != nil {
				t.Fatal(err)
			}
			ctrl.Tick()
		}
		return sim.toneSent - before
	}
	if n := play(1); n < 10 { // the old bursts go first
		t.Errorf("the radio heard %d bursts of a call", n)
	}

	// The transmitter stops although the controller still wants it.
	sim.started = false
	if n := play(2); n < 30 {
		t.Errorf("the radio heard %d bursts after the transmitter stopped", n)
	}
}

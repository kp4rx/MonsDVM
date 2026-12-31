package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"monsdvm/internal/calibrate"
)

func TestCalibrationHoldsAndReturnsTheRadio(t *testing.T) {
	e := newTestEngine(t, Options{MockModem: true, ConfigPath: filepath.Join(t.TempDir(), "c.json")})
	e.cfg.Info.RXFrequency, e.cfg.Info.TXFrequency = 439450000, 434450000
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := e.SaveCalibration(); err == nil {
		t.Error("saved without a result")
	}
	if err := e.StartCalibration(); err != nil {
		t.Fatal(err)
	}
	if rfLoops() != 0 {
		t.Error("normal operation goes on during the calibration")
	}
	if err := e.StartCalibration(); err == nil {
		t.Error("two calibrations at once")
	}
	if err := e.RestartEngine(); !errors.Is(err, ErrModemBusy) {
		t.Errorf("RestartEngine = %v", err)
	}
	waitFor(t, "the first question", func() bool {
		return e.AnswerCalibration(calibrate.Channel, calibrate.Next) == nil
	})
	waitFor(t, "the simulated radio", func() bool {
		st, ok := e.CalibrationStatus()
		return ok && st.State == calibrate.RX && len(st.Points) > 0
	})
	if err := e.SaveCalibration(); err == nil {
		t.Error("saved before the end")
	}
	if err := e.AnswerCalibration(calibrate.TXFind, calibrate.Yes); err == nil {
		t.Error("answer to another step accepted")
	}
	e.CancelCalibration()
	if _, ok := e.CalibrationStatus(); ok {
		t.Error("still there after cancel")
	}
	waitFor(t, "normal operation", connected(e))
	if c := e.Config(); c.Modem.RXOffset != 0 || c.Modem.TXOffset != 0 {
		t.Errorf("offsets changed to %d, %d", c.Modem.RXOffset, c.Modem.TXOffset)
	}

	if err := e.StartCalibration(); err != nil {
		t.Fatal(err)
	}
	e.Stop() // must end the calibration too
	if rfLoops() != 0 || e.modemConnected() {
		t.Error("running after Stop")
	}
}

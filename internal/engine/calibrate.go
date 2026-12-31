package engine

import (
	"fmt"
	"net/http"
	"strings"

	"monsdvm/internal/calibrate"
	"monsdvm/internal/web"
)

var _ web.CalibrationBackend = (*Engine)(nil)

// StartCalibration stops the hotspot's normal work and starts calibrating with a
// radio. EndCalibration must be called to go on; if the web page is gone, the
// session does it itself.
func (e *Engine) StartCalibration() error {
	e.calMu.Lock()
	defer e.calMu.Unlock()
	cfg := e.Config()
	if cfg.Info.RXFrequency == 0 || cfg.Info.TXFrequency == 0 {
		return refuse(http.StatusConflict, "set the frequencies first")
	}
	if err := e.holdPort(); err != nil {
		return refuse(http.StatusConflict, "%v", err)
	}
	var s *calibrate.Session
	if e.opts.MockModem || cfg.Modem.Protocol == "mock" {
		s = calibrate.Demo(cfg)
	} else {
		s = calibrate.New(cfg, e.opts.ModemTx)
	}
	done := make(chan struct{})
	e.cal, e.calDone, e.calProfile = s, done, cfg.Profile.ID
	e.logf("INFO", "calibration", "Calibration started; networks are disconnected meanwhile")
	go func() {
		defer close(done)
		err := s.Run()
		st := s.Status()
		if len(st.Points) > 0 {
			e.logf("INFO", "calibration", "Error rates while calibrating: %s", points(st.Points))
		}
		if err != nil {
			e.logf("WARN", "calibration", "Calibration ended: %v", err)
		} else {
			e.logf("INFO", "calibration", "Calibration result: receive offset %+d Hz (BER %.1f%%), transmit offset %+d Hz", st.NewRX, st.BER, st.NewTX)
			if st.Check != "" {
				e.logf("INFO", "calibration", "Check on the normal channel: %s (BER %.1f%%)", st.Check, st.CheckBER)
			}
		}
		e.releasePort()
	}()
	return nil
}

// points lists the measurements in their order, for finding out why a result is off.
func points(list []calibrate.Point) string {
	var b strings.Builder
	for i, p := range list {
		if i > 0 {
			b.WriteString(", ")
		}
		if p.Lost {
			fmt.Fprintf(&b, "%+d Hz lost", p.Offset)
		} else {
			fmt.Fprintf(&b, "%+d Hz %.1f%%", p.Offset, p.BER)
		}
	}
	return b.String()
}

// CalibrationStatus also keeps a running calibration alive.
func (e *Engine) CalibrationStatus() (calibrate.Status, bool) {
	e.calMu.Lock()
	defer e.calMu.Unlock()
	if e.cal == nil {
		return calibrate.Status{}, false
	}
	return e.cal.Status(), true
}

func (e *Engine) AnswerCalibration(state calibrate.State, a calibrate.Action) error {
	e.calMu.Lock()
	defer e.calMu.Unlock()
	if e.cal == nil {
		return refuse(http.StatusConflict, "no calibration is running")
	}
	if err := e.cal.Answer(state, a); err != nil {
		return refuse(http.StatusConflict, "%v", err)
	}
	return nil
}

// CancelCalibration returns when the hotspot works normally again.
func (e *Engine) CancelCalibration() {
	e.endCalibration()
	e.calMu.Lock()
	e.cal = nil
	e.calMu.Unlock()
}

func (e *Engine) endCalibration() {
	e.calMu.Lock()
	s, done := e.cal, e.calDone
	e.calMu.Unlock()
	if s != nil {
		s.Cancel()
		<-done
	}
}

// SaveCalibration writes the offsets that were found to the active profile.
func (e *Engine) SaveCalibration() error {
	e.calMu.Lock()
	s, done, profile := e.cal, e.calDone, e.calProfile
	e.calMu.Unlock()
	if s == nil {
		return refuse(http.StatusConflict, "there is no result to save")
	}
	st := s.Status()
	if st.State != calibrate.Result || !st.RXDone {
		return refuse(http.StatusConflict, "there is no result to save")
	}
	<-done
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	cfg := cloneConfig(e.Config())
	if cfg.Profile.ID != profile {
		return refuse(http.StatusConflict, "another profile is active now")
	}
	cfg.Modem.RXOffset, cfg.Modem.TXOffset = st.NewRX, st.NewTX
	if err := e.saveConfig(cfg); err != nil {
		return err
	}
	e.calMu.Lock()
	if e.cal == s {
		e.cal = nil
	}
	e.calMu.Unlock()
	return nil
}

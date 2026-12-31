package web

import (
	"net/http"

	"monsdvm/internal/calibrate"
)

// CalibrationBackend is optionally implemented by Backend for finding the
// offsets with a radio. It is not for remote consoles: somebody must be next to
// the hotspot.
type CalibrationBackend interface {
	StartCalibration() error
	// CalibrationStatus must be asked regularly, or the calibration ends.
	CalibrationStatus() (st calibrate.Status, exists bool)
	AnswerCalibration(state calibrate.State, a calibrate.Action) error
	CancelCalibration()
	SaveCalibration() error
}

func (s *Server) registerCalibrationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/calibration", s.calibrationHandler(func(CalibrationBackend, http.ResponseWriter, *http.Request) error {
		return nil
	}))
	mux.HandleFunc("POST /api/calibration/start", s.calibrationHandler(func(b CalibrationBackend, _ http.ResponseWriter, _ *http.Request) error {
		return b.StartCalibration()
	}))
	mux.HandleFunc("POST /api/calibration/answer", s.calibrationHandler(func(b CalibrationBackend, w http.ResponseWriter, r *http.Request) error {
		var body struct {
			State  calibrate.State  `json:"state"`
			Action calibrate.Action `json:"action"`
		}
		if err := decodeJSONBody(w, r, &body); err != nil {
			return &StatusError{http.StatusBadRequest, err.Error()}
		}
		return b.AnswerCalibration(body.State, body.Action)
	}))
	mux.HandleFunc("POST /api/calibration/cancel", s.calibrationHandler(func(b CalibrationBackend, _ http.ResponseWriter, _ *http.Request) error {
		b.CancelCalibration()
		return nil
	}))
	mux.HandleFunc("POST /api/calibration/save", s.calibrationHandler(func(b CalibrationBackend, _ http.ResponseWriter, _ *http.Request) error {
		s.saveMu.Lock()
		defer s.saveMu.Unlock()
		return b.SaveCalibration()
	}))
}

// calibrationHandler runs fn and answers with the status, "none" without one.
func (s *Server) calibrationHandler(fn func(CalibrationBackend, http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, has := s.backend.(CalibrationBackend)
		if !has {
			writeError(w, http.StatusNotImplemented, "calibration is not available")
			return
		}
		if err := fn(b, w, r); err != nil {
			writeError(w, errorStatus(err), err.Error())
			return
		}
		st, ok := b.CalibrationStatus()
		if !ok {
			st.State = "none"
		}
		writeJSON(w, http.StatusOK, st)
	}
}

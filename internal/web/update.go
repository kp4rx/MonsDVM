package web

import (
	"context"
	"net/http"

	"monsdvm/internal/model"
)

// UpdateBackend is optionally implemented by Backend for software updates
// (docs/remote-protocol.md). The status never has the address of the server.
type UpdateBackend interface {
	UpdateStatus() model.UpdateStatus
	CheckUpdate(ctx context.Context) error
	InstallUpdate(version string) error // goes on in the background
	InstallSystem(version string) error // the same for Alpine
	SetUpdateSettings(s model.UpdateSettings) error
}

func (s *Server) registerUpdateRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/update", s.updateHandler(http.StatusOK, func(UpdateBackend, http.ResponseWriter, *http.Request) error {
		return nil
	}))
	mux.HandleFunc("POST /api/update/check", s.updateHandler(http.StatusOK, func(b UpdateBackend, _ http.ResponseWriter, r *http.Request) error {
		return b.CheckUpdate(r.Context())
	}))
	mux.HandleFunc("POST /api/update/install", s.updateHandler(http.StatusAccepted, func(b UpdateBackend, w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Version string `json:"version"`
		}
		if err := decodeJSONBody(w, r, &body); err != nil {
			return &StatusError{http.StatusBadRequest, err.Error()}
		}
		return b.InstallUpdate(body.Version)
	}))
	mux.HandleFunc("POST /api/update/system", s.updateHandler(http.StatusAccepted, func(b UpdateBackend, w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Version string `json:"version"`
		}
		if err := decodeJSONBody(w, r, &body); err != nil {
			return &StatusError{http.StatusBadRequest, err.Error()}
		}
		return b.InstallSystem(body.Version)
	}))
	mux.HandleFunc("PUT /api/update/settings", s.updateHandler(http.StatusOK, func(b UpdateBackend, w http.ResponseWriter, r *http.Request) error {
		body := b.UpdateStatus().Settings // what is missing stays
		if err := decodeJSONBody(w, r, &body); err != nil {
			return &StatusError{http.StatusBadRequest, err.Error()}
		}
		s.saveMu.Lock()
		defer s.saveMu.Unlock()
		return b.SetUpdateSettings(body)
	}))
}

// updateHandler runs fn and answers with the status of updates, or its error.
func (s *Server) updateHandler(ok int, fn func(UpdateBackend, http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, has := s.backend.(UpdateBackend)
		if !has {
			writeError(w, http.StatusNotImplemented, "updates are not available")
			return
		}
		if err := fn(b, w, r); err != nil {
			writeError(w, errorStatus(err), err.Error())
			return
		}
		writeJSON(w, ok, b.UpdateStatus())
	}
}

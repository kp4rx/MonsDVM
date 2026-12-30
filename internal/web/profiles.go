package web

import (
	"errors"
	"net/http"

	"monsdvm/internal/config"
)

// ProfileSummary describes a profile in the list. It has no secrets.
type ProfileSummary struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Callsign    string   `json:"callsign"`
	DMRID       uint32   `json:"dmr_id"`
	RXFrequency uint32   `json:"rx_frequency"`
	TXFrequency uint32   `json:"tx_frequency"`
	Duplex      bool     `json:"duplex"`
	Networks    []string `json:"networks"` // the enabled ones
	Active      bool     `json:"active"`
}

// ProfileBackend is optionally implemented by Backend for profiles.
type ProfileBackend interface {
	// Profiles lists the default profile first, then the others by name.
	Profiles() []ProfileSummary
	// CreateProfile starts from the default settings, or from a full copy of the
	// profile copyFrom.
	CreateProfile(name, copyFrom string) (config.ProfileInfo, error)
	ActivateProfile(id string) error
	// For remote consoles, which must not choose file and device paths.
	CreateProfileRemotely(name, copyFrom string) (config.ProfileInfo, error)
	ActivateProfileRemotely(id string) error
	RenameProfile(id, name string) error
	DeleteProfile(id string) error
}

// StatusError is an error that a Backend wants answered with this HTTP status.
type StatusError struct {
	Status int
	Msg    string
}

func (e *StatusError) Error() string { return e.Msg }

// ErrOtherProfile is returned when settings of one profile would overwrite another.
var ErrOtherProfile error = &StatusError{http.StatusConflict,
	"the hotspot now uses another profile; reload the settings and try again"}

func errorStatus(err error) int {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Status
	}
	return http.StatusInternalServerError
}

// ValidateConfig checks settings the same way as saving them does.
func ValidateConfig(cfg *config.Config) error { return validateConfig(cfg) }

// useActiveProfile gives cfg the identity of the active profile. SaveConfig
// checks it again, because the profile may be switched in the meantime.
func useActiveProfile(cfg, active *config.Config) error {
	if active == nil {
		return nil
	}
	want := active.Profile
	if want.ID == "" {
		want.ID = config.BasicProfileID
	}
	if cfg.Profile.ID != "" && cfg.Profile.ID != want.ID {
		return ErrOtherProfile
	}
	cfg.Profile = want
	return nil
}

func (s *Server) registerProfileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/profiles", s.profileHandler(func(b ProfileBackend, w http.ResponseWriter, r *http.Request) error {
		list := b.Profiles()
		active := ""
		for _, p := range list {
			if p.Active {
				active = p.ID
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"active": active, "profiles": list})
		return nil
	}))
	mux.HandleFunc("POST /api/profiles", s.profileHandler(func(b ProfileBackend, w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Name string `json:"name"`
			Copy string `json:"copy"`
		}
		if err := decodeJSONBody(w, r, &body); err != nil {
			return &StatusError{http.StatusBadRequest, err.Error()}
		}
		create := b.CreateProfile
		if isRemote(r) {
			create = b.CreateProfileRemotely
		}
		p, err := create(body.Name, body.Copy)
		if err == nil {
			writeJSON(w, http.StatusCreated, p)
		}
		return err
	}))
	mux.HandleFunc("POST /api/profiles/{id}/activate", s.profileHandler(func(b ProfileBackend, w http.ResponseWriter, r *http.Request) error {
		id := r.PathValue("id")
		activate := b.ActivateProfile
		if isRemote(r) {
			activate = b.ActivateProfileRemotely
		}
		err := activate(id)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "active": id})
		}
		return err
	}))
	mux.HandleFunc("POST /api/profiles/{id}/rename", s.profileHandler(func(b ProfileBackend, w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Name string `json:"name"`
		}
		if err := decodeJSONBody(w, r, &body); err != nil {
			return &StatusError{http.StatusBadRequest, err.Error()}
		}
		err := b.RenameProfile(r.PathValue("id"), body.Name)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		}
		return err
	}))
	mux.HandleFunc("DELETE /api/profiles/{id}", s.profileHandler(func(b ProfileBackend, w http.ResponseWriter, r *http.Request) error {
		err := b.DeleteProfile(r.PathValue("id"))
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		}
		return err
	}))
}

// profileHandler runs fn if the backend has profiles, and answers its error.
func (s *Server) profileHandler(fn func(ProfileBackend, http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, ok := s.backend.(ProfileBackend)
		if !ok {
			writeError(w, http.StatusNotImplemented, "profiles are not available")
			return
		}
		if err := fn(b, w, r); err != nil {
			writeError(w, errorStatus(err), err.Error())
		}
	}
}

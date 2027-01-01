package web

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"

	"monsdvm/internal/config"
)

// LinkBackend is optionally implemented by Backend for telemetry and remote
// management.
type LinkBackend interface {
	TelemetryStatus() TelemetryStatus
	RemoteStatus() RemoteStatus
	NewRemoteKey() error // replaces the pairing secret
}

// TelemetryStatus is the answer of GET /api/telemetry.
type TelemetryStatus struct {
	Enabled   bool       `json:"enabled"`
	Server    string     `json:"server"` // "" if there is none
	State     string     `json:"state"`  // "off", "waiting", "sending" or "error"
	LastSent  *time.Time `json:"last_sent"`
	LastError string     `json:"last_error"`
	DeviceID  string     `json:"device_id"`
	Preview   any        `json:"preview"` // exactly what would be sent now
}

// RemoteStatus is the answer of GET /api/remote. It holds the pairing code and
// must only go to the logged-in owner.
type RemoteStatus struct {
	Enabled     bool       `json:"enabled"`
	Server      string     `json:"server"` // "" if there is none
	State       string     `json:"state"`  // "off", "connecting", "connected" or "error"
	Error       string     `json:"error"`
	DeviceID    string     `json:"device_id"`
	PairingCode string     `json:"pairing_code"` // "" until remote management was turned on
	LastRequest *time.Time `json:"last_request"`
}

func (s *Server) registerLinkRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/telemetry", s.withLink(func(w http.ResponseWriter, b LinkBackend) {
		writeJSON(w, http.StatusOK, b.TelemetryStatus())
	}))
	mux.HandleFunc("GET /api/remote", s.withLink(func(w http.ResponseWriter, b LinkBackend) {
		writeJSON(w, http.StatusOK, b.RemoteStatus())
	}))
	mux.HandleFunc("PUT /api/telemetry", s.linkSwitch(
		func(c *config.Config, on bool) { c.Telemetry.Enable = on },
		func(b LinkBackend) any { return b.TelemetryStatus() }))
	mux.HandleFunc("PUT /api/remote", s.linkSwitch(
		func(c *config.Config, on bool) { c.Remote.Enable = on },
		func(b LinkBackend) any { return b.RemoteStatus() }))
	mux.HandleFunc("POST /api/remote/new-code", s.withLink(func(w http.ResponseWriter, b LinkBackend) {
		s.saveMu.Lock()
		defer s.saveMu.Unlock()
		if err := b.NewRemoteKey(); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, b.RemoteStatus())
	}))
}

// linkSwitch turns telemetry or remote management on or off and answers with its
// status. The body is {"enable": true}.
func (s *Server) linkSwitch(set func(*config.Config, bool), status func(LinkBackend) any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enable *bool `json:"enable"`
		}
		if err := decodeJSONBody(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if body.Enable == nil {
			writeError(w, http.StatusBadRequest, "enable is required")
			return
		}
		s.withLink(func(w http.ResponseWriter, b LinkBackend) {
			s.saveMu.Lock()
			defer s.saveMu.Unlock()
			cfg := cloneConfig(s.backend.Config())
			set(cfg, *body.Enable)
			if err := s.backend.SaveConfig(cfg); err != nil {
				writeError(w, errorStatus(err), fmt.Sprintf("save config: %v", err))
				return
			}
			writeJSON(w, http.StatusOK, status(b))
		})(w, r)
	}
}

func (s *Server) withLink(fn func(http.ResponseWriter, LinkBackend)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if b, ok := s.backend.(LinkBackend); ok {
			fn(w, b)
			return
		}
		writeError(w, http.StatusNotImplemented, "telemetry and remote management are not available")
	}
}

// remoteRoutes is everything a console may do (docs/remote-protocol.md). A route
// must be listed exactly as it is registered. Never add one that shows the
// pairing code, or that changes the login, Wi-Fi, firmware, telemetry remote
// management or the update server.
var remoteRoutes = []string{
	"GET /api/status",
	"GET /api/logs",
	"GET /api/config",
	"PUT /api/config",
	"GET /api/network-presets",
	"GET /api/profiles",
	"POST /api/profiles",
	"POST /api/profiles/{id}/activate",
	"POST /api/profiles/{id}/rename",
	"DELETE /api/profiles/{id}",
	"POST /api/networks/{name}/toggle",
	"POST /api/networks/{name}/unlink",
	"GET /api/bm/profile",
	"POST /api/bm/static",
	"DELETE /api/bm/static/{slot}/{tg}",
	"POST /api/bm/static/drop-all",
	"POST /api/bm/drop-dynamic",
	"POST /api/bm/drop-qso",
	"POST /api/bm/favorites",
	"DELETE /api/bm/favorites/{slot}/{tg}",
	"POST /api/bm/favorites/link-all",
	"GET /api/tgif/session",
	"POST /api/tgif/link",
	"POST /api/tgif/unlink",
	"GET /api/tgif/static",
	"POST /api/tgif/static",
	"DELETE /api/tgif/static/{slot}/{tg}",
	"GET /api/update",
	"POST /api/update/check",
	"POST /api/update/install", // only what the maintainer signed
	"PUT /api/update/settings",
	"POST /api/system/restart",
	"POST /api/system/power", // only "reboot"
}

type remoteKey struct{}

// isRemote reports whether a request came from a remote console.
func isRemote(r *http.Request) bool { return r.Context().Value(remoteKey{}) != nil }

// RemoteHandler serves the requests of remote consoles, which have proved that
// they know the pairing code. It skips the login and allows only remoteRoutes.
func (s *Server) RemoteHandler() http.Handler {
	allowed := http.NewServeMux()
	for _, p := range remoteRoutes {
		allowed.HandleFunc(p, func(http.ResponseWriter, *http.Request) {})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !plainPath(r) {
			writeError(w, http.StatusForbidden, "not allowed remotely")
			return
		}
		_, want := allowed.Handler(r)
		if method, _, _ := strings.Cut(want, " "); want == "" || method != r.Method { // GET also matches HEAD
			writeError(w, http.StatusForbidden, "not allowed remotely")
			return
		}
		switch _, got := s.mux.Handler(r); got {
		case want:
			s.mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), remoteKey{}, true)))
		case "":
			writeError(w, http.StatusNotFound, "not available in this version")
		default:
			writeError(w, http.StatusForbidden, "not allowed remotely")
		}
	})
}

// plainPath refuses addresses that two programs could read differently.
func plainPath(r *http.Request) bool {
	u := r.URL
	raw := strings.ToLower(u.EscapedPath())
	return u.Scheme == "" && u.Host == "" && u.User == nil && u.Opaque == "" &&
		strings.HasPrefix(u.Path, "/") && path.Clean(u.Path) == u.Path &&
		!strings.Contains(raw, "%2f") && !strings.ContainsAny(u.Path, "\\\x00")
}

// keepLocal puts back what a remote console must not change.
func keepLocal(cfg, existing *config.Config) {
	config.KeepDevice(cfg, existing)
	config.KeepPaths(cfg, existing)
}

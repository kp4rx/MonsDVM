package web

import (
	"context"
	"net"
	"net/http"
	"time"

	"monsdvm/internal/config"
)

// SetupStatus is what the page of the first setup needs.
type SetupStatus struct {
	Needed   bool           `json:"needed"` // the radio stays off until this is false
	Board    string         `json:"board"`
	Hostname string         `json:"hostname"`
	Station  config.Station `json:"station"`
}

// SetupRequest has the answers of the first setup.
type SetupRequest struct {
	Board    string `json:"board"`    // of the hardware presets
	Hostname string `json:"hostname"` // "" keeps it
	config.Station
}

// SetupBackend is optionally implemented by Backend for the guided first setup.
type SetupBackend interface {
	SetupStatus() SetupStatus
	SaveSetup(SetupRequest) error
	SetHostname(string) error
}

func (s *Server) registerSetupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /setup", s.handleSetupPage)
	mux.HandleFunc("GET /api/setup", s.handleSetupStatus)
	mux.HandleFunc("POST /api/setup", s.handleSetupSave)
	mux.HandleFunc("POST /api/system/hostname", s.handleHostname)
}

func (s *Server) setupNeeded() bool {
	b, ok := s.backend.(SetupBackend)
	return ok && b.SetupStatus().Needed
}

// afterLogin is the page that a visitor needs next.
func (s *Server) afterLogin() string {
	if s.setupNeeded() {
		return "/setup"
	}
	return "/dashboard"
}

// sendToSetup leads visitors of the normal pages to the first setup. The setup page itself
// links to the dashboard with ?settings, for those who want to fill in everything there.
func (s *Server) sendToSetup(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Query().Has("settings") || !s.setupNeeded() {
		return false
	}
	to := "/setup"
	if b, ok := s.backend.(WiFiAPBackend); ok && r.URL.Path == "/" && b.WiFiAPStatus().Active {
		to = "/portal" // first the Wi-Fi
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, to, http.StatusFound)
	return true
}

func (s *Server) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	if !s.setupNeeded() {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	page, err := staticFS.ReadFile("static/setup.html")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "setup page missing")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(s.withTitle(page))
}

func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backend.(SetupBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "the first setup is not available")
		return
	}
	writeJSON(w, http.StatusOK, b.SetupStatus())
}

func (s *Server) handleSetupSave(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backend.(SetupBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "the first setup is not available")
		return
	}
	var req SetupRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if err := b.SaveSetup(req); err != nil {
		writeError(w, errorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "url": s.localURL()})
}

func (s *Server) handleHostname(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backend.(SetupBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "the name cannot be changed")
		return
	}
	var req struct {
		Hostname string `json:"hostname"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if err := b.SetHostname(req.Hostname); err != nil {
		writeError(w, errorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "url": s.localURL()})
}

// portalPort is where phones look for a captive portal; they know no other.
var portalPort = "80"

// servePortal also answers on port 80 while the access point is on, if the web interface
// itself uses another port.
func (s *Server) servePortal(ctx context.Context, srv *http.Server) {
	b, ok := s.backend.(WiFiAPBackend)
	if _, port, err := net.SplitHostPort(s.listenAddr); !ok || err != nil || port == portalPort || port == "0" {
		return
	}
	id, events := s.backend.Subscribe()
	defer s.backend.Unsubscribe(id)
	var ln net.Listener
	closeIt := func() {
		if ln != nil {
			_ = ln.Close()
			ln = nil
		}
	}
	defer closeIt()
	check := time.NewTicker(5 * time.Second)
	defer check.Stop()
	for {
		if active := b.WiFiAPStatus().Active; active && ln == nil {
			if l, err := net.Listen("tcp", ":"+portalPort); err == nil {
				ln = l
				go func() { _ = srv.Serve(l) }()
			}
		} else if !active {
			closeIt()
		}
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return
			case ev, open := <-events:
				if !open {
					return
				}
				waiting = ev.Type != "wifi_ap"
			case <-check.C:
				waiting = false
			}
		}
	}
}

package web

import (
	"context"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"monsdvm/internal/mdns"
	"monsdvm/internal/wifi"
)

// captiveProbePaths are the addresses phones and computers open to detect a
// captive portal.
var captiveProbePaths = []string{
	"/hotspot-detect.html",
	"/library/test/success.html",
	"/generate_204",
	"/gen_204",
	"/connecttest.txt",
	"/ncsi.txt",
	"/canonical.html",
	"/success.txt",
	"/redirect",
}

func (s *Server) registerPortalRoutes(mux *http.ServeMux) {
	// AP settings & manual control
	mux.HandleFunc("GET /api/wifi/ap", s.handleWiFiAPStatus)
	mux.HandleFunc("PUT /api/wifi/ap", s.handleWiFiAPUpdate)
	mux.HandleFunc("POST /api/wifi/ap/start", s.handleWiFiAPStart)
	mux.HandleFunc("POST /api/wifi/ap/stop", s.handleWiFiAPStop)

	// Standalone mobile-first Captive Portal setup page & endpoints
	mux.HandleFunc("GET /portal", s.handleCaptivePortalPage)
	mux.HandleFunc("GET /api/wifi/portal/info", s.handlePortalInfo)
	mux.HandleFunc("POST /api/wifi/portal/connect", s.handlePortalConnect)

	// OS Captive Portal detection endpoints (iOS/macOS, Android/Chrome, Windows, Firefox)
	for _, probe := range captiveProbePaths {
		mux.HandleFunc("GET "+probe, s.handleCaptiveProbe)
	}
}

func (s *Server) wifiAPBackend(w http.ResponseWriter) (WiFiAPBackend, bool) {
	b, ok := s.backend.(WiFiAPBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "Wi-Fi Setup AP not enabled")
		return nil, false
	}
	return b, true
}

// captivePortalMiddleware intercepts foreign-host HTTP requests (e.g. captive.apple.com,
// connectivitycheck.gstatic.com, msftconnecttest.com) while Setup AP mode is active
// and redirects clients directly to http://<apIP>/portal.
func (s *Server) captivePortalMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := s.backend.(WiFiAPBackend); ok {
			st := b.WiFiAPStatus()
			if st.Active {
				host := r.Host
				if h, _, err := net.SplitHostPort(host); err == nil {
					host = h
				}
				path := r.URL.Path
				isLocalHost := host == "" || host == st.Config.IP || host == "localhost" || host == "127.0.0.1"
				isAllowedPath := path == "/portal" ||
					strings.HasPrefix(path, "/api/") ||
					strings.HasPrefix(path, "/static/")
				if !isLocalHost && !isAllowedPath {
					http.Redirect(w, r, st.PortalURL, http.StatusFound)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleCaptiveProbe(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.backend.(WiFiAPBackend); ok {
		st := b.WiFiAPStatus()
		if st.Active {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, st.PortalURL, http.StatusFound)
			return
		}
	}
	if strings.Contains(r.URL.Path, "204") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("<HTML><HEAD><TITLE>Success</TITLE></HEAD><BODY>Success</BODY></HTML>"))
}

func (s *Server) handleWiFiAPStatus(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, b.WiFiAPStatus())
}

func (s *Server) handleWiFiAPUpdate(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	var cfg wifi.APConfig
	if err := decodeJSONBody(w, r, &cfg); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	st, err := b.WiFiAPUpdateConfig(cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleWiFiAPStart(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	st := b.WiFiAPStatus()
	// Start AP asynchronously after 300ms so this HTTP response reaches the browser
	// before wlan0 switches from client Wi-Fi into SoftAP mode.
	go func() {
		time.Sleep(300 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = b.WiFiAPStart(ctx)
	}()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "starting",
		"ssid":       st.Config.SSID,
		"portal_url": st.PortalURL,
	})
}

func (s *Server) handleWiFiAPStop(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = b.WiFiAPStop(ctx)
	}()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "stopping",
	})
}

func (s *Server) handlePortalInfo(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	apSt := b.WiFiAPStatus()
	callsign := ""
	if cfg := s.backend.Config(); cfg != nil {
		callsign = cfg.General.Callsign
	}
	nets := b.WiFiPortalScan(r.Context())
	if nets == nil {
		nets = []wifi.ScanResult{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"callsign":  callsign,
		"ap_active": apSt.Active,
		"ap_ssid":   apSt.Config.SSID,
		"ap_ip":     apSt.Config.IP,
		"networks":  nets,
		// Where to go on once the hotspot is connected.
		"local_url":    s.localURL(),
		"setup_needed": s.setupNeeded(),
		"failed_ssid":  apSt.FailedSSID,
	})
}

func (s *Server) handlePortalConnect(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	var req wifi.AddNetworkRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.WiFiPortalConnect(r.Context(), req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "connecting",
		"ssid":    req.SSID,
		"message": "Saved. The hotspot now connects to " + req.SSID + ".",
	})
}

func (s *Server) handleCaptivePortalPage(w http.ResponseWriter, r *http.Request) {
	page, err := staticFS.ReadFile("static/portal.html")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "portal page missing")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(s.withTitle(page))
}

// localURL is the address of this hotspot by name, which works in most home networks.
func (s *Server) localURL() string {
	host, _ := os.Hostname()
	host = mdns.Label(host) + ".local"
	if _, port, err := net.SplitHostPort(s.listenAddr); err == nil && port != "80" && port != "" {
		host = net.JoinHostPort(host, port)
	}
	return "http://" + host
}

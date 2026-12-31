package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

//go:embed static/*
var staticFS embed.FS

var (
	indexHTMLOnce sync.Once
	indexHTMLData []byte
)

func renderIndexHTML() ([]byte, error) {
	var loadErr error
	indexHTMLOnce.Do(func() {
		raw, err := staticFS.ReadFile("static/index.html")
		if err != nil {
			loadErr = err
			return
		}
		h := sha256.New()
		for _, p := range []string{"static/app.css", "static/modes.js", "static/remote.js", "static/profiles.js", "static/updates.js", "static/app.js"} {
			if b, err := staticFS.ReadFile(p); err == nil {
				_, _ = h.Write(b)
			}
		}
		ver := fmt.Sprintf("%x", h.Sum(nil))[:8]
		html := strings.ReplaceAll(string(raw), `"/static/app.css"`, fmt.Sprintf(`"/static/app.css?v=%s"`, ver))
		html = strings.ReplaceAll(html, `"/static/app.js"`, fmt.Sprintf(`"/static/app.js?v=%s"`, ver))
		html = strings.ReplaceAll(html, `"/static/modes.js"`, fmt.Sprintf(`"/static/modes.js?v=%s"`, ver))
		html = strings.ReplaceAll(html, `"/static/remote.js"`, fmt.Sprintf(`"/static/remote.js?v=%s"`, ver))
		html = strings.ReplaceAll(html, `"/static/profiles.js"`, fmt.Sprintf(`"/static/profiles.js?v=%s"`, ver))
		html = strings.ReplaceAll(html, `"/static/updates.js"`, fmt.Sprintf(`"/static/updates.js?v=%s"`, ver))
		indexHTMLData = []byte(html)
	})
	if loadErr != nil {
		return nil, loadErr
	}
	if len(indexHTMLData) == 0 {
		return staticFS.ReadFile("static/index.html")
	}
	return indexHTMLData, nil
}

// ErrNotFound may be returned by Backend implementations when a named resource
// (such as a DMR network) does not exist.
var ErrNotFound = errors.New("not found")

// Backend decouples the HTTP/SSE web server from the core engine, modem,
// network gateway, and display packages to avoid circular imports.
type Backend interface {
	Status() model.FullStatus
	Config() *config.Config
	// SaveConfig refuses a configuration that names another profile than the
	// active one, and ignores a changed profile name.
	SaveConfig(cfg *config.Config) error
	OLEDSnapshot() [1024]byte
	RecentLogs(limit int) []model.LogEntry
	Subscribe() (uint64, <-chan model.Event)
	Unsubscribe(id uint64)
	SetNetworkEnabled(name string, enabled bool) error
	UnlinkNetwork(name string, slot uint8) error
	UpdateDMRIDs(ctx context.Context) (int, error)
	// UpdateTGLists returns the number of names. Some lists may have failed.
	UpdateTGLists(ctx context.Context) (int, error)
	RestartEngine() error
	SystemPower(action string) error // "reboot" or "shutdown"
}

// OLEDResponse is the JSON payload for GET /api/oled and SSE "oled" events.
type OLEDResponse struct {
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Framebuffer string `json:"framebuffer"`
}

const (
	oledWidth       = 128
	oledHeight      = 64
	redactedMask    = "********"
	maxBodyBytes    = 1 << 20 // 1 MiB
	defaultLogLimit = 200
	maxLogLimit     = 2000
)

// Server serves the embedded MonsDVM web dashboard, REST API, and SSE stream.
type Server struct {
	backend           Backend
	listenAddr        string
	mux               *http.ServeMux // the routes, without the login
	handler           http.Handler
	heartbeatInterval time.Duration
	statusInterval    time.Duration
	loginDelay        time.Duration // pause after a wrong password
	auth              authState
	publicStreams     atomic.Int32
	saveMu            sync.Mutex // held from reading the login and secrets until they are saved

	mu       sync.Mutex
	httpSrv  *http.Server
	listener net.Listener
}

// NewServer constructs a web Server bound to listenAddr. If listenAddr is empty,
// it falls back to backend.Config().Web.ListenAddr or ":8080".
func NewServer(backend Backend, listenAddr string) *Server {
	if listenAddr == "" && backend != nil {
		if cfg := backend.Config(); cfg != nil && cfg.Web.ListenAddr != "" {
			listenAddr = cfg.Web.ListenAddr
		}
	}
	if listenAddr == "" {
		listenAddr = ":8080"
	}

	s := &Server{
		backend:           backend,
		listenAddr:        listenAddr,
		heartbeatInterval: 15 * time.Second,
		statusInterval:    5 * time.Second,
		loginDelay:        time.Second,
	}
	s.handler = s.buildRouter()
	return s
}

// Handler returns the root http.Handler (useful for httptest or custom servers).
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Addr returns the bound listener address once started, or the configured listenAddr.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.listenAddr
}

// Start binds listenAddr and serves HTTP until ctx is cancelled or a fatal
// listener error occurs.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.listenAddr)
	if err != nil {
		return fmt.Errorf("web listen %s: %w", s.listenAddr, err)
	}
	return s.Serve(ctx, ln)
}

// Serve accepts connections on ln until ctx is cancelled or a fatal error occurs.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		// WriteTimeout is intentionally 0 so long-lived SSE streams are not terminated.
	}

	s.mu.Lock()
	s.listener = ln
	s.httpSrv = srv
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.listener = nil
		s.mu.Unlock()
	}()

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		return <-errCh
	case err := <-errCh:
		return err
	}
}

// Listening reports whether the web interface accepts connections.
func (s *Server) Listening() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listener != nil
}

// Shutdown gracefully stops a running server.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	srv := s.httpSrv
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

func (s *Server) buildRouter() http.Handler {
	mux := http.NewServeMux()
	s.mux = mux

	// Static assets & SPA entry routes (/ = simple timeslot home, /dashboard = full dashboard)
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /dashboard", s.handleIndex)
	mux.HandleFunc("GET /dashboard/{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dashboard", http.StatusMovedPermanently)
	})
	staticSub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(fmt.Sprintf("embed static fs: %v", err))
	}
	fileSrv := http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		fileSrv.ServeHTTP(w, r)
	}))

	// Login, and the live data of the public home page (see publicPaths)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/setup", s.handleAuthSetup)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/public/status", s.handlePublicStatus)
	mux.HandleFunc("GET /api/public/events", s.handlePublicEvents)

	// Everything below needs a login
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /api/oled", s.handleOLED)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("GET /api/logs", s.handleLogs)

	mux.HandleFunc("GET /api/config", s.handleGetConfig)
	mux.HandleFunc("PUT /api/config", s.handlePutConfig)
	mux.HandleFunc("GET /api/network-presets", s.handleNetworkPresets)
	mux.HandleFunc("POST /api/networks/{name}/toggle", s.handleNetworkToggle)
	mux.HandleFunc("POST /api/networks/{name}/unlink", s.handleNetworkUnlink)
	mux.HandleFunc("POST /api/dmrids/update", s.handleUpdateDMRIDs)
	mux.HandleFunc("POST /api/talkgroups/update", s.handleUpdateTGLists)
	mux.HandleFunc("POST /api/system/restart", s.handleSystemRestart)
	mux.HandleFunc("POST /api/system/power", s.handleSystemPower)

	s.registerExtensionRoutes(mux)
	s.registerLinkRoutes(mux)
	s.registerProfileRoutes(mux)
	s.registerUpdateRoutes(mux)

	return s.securityHeaders(s.captivePortalMiddleware(rejectCrossSiteWrites(s.requireLogin(mux))))
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// rejectCrossSiteWrites blocks state-changing requests that a browser sends on
// behalf of another website. Browsers omit Sec-Fetch-Site on plain-HTTP hosts,
// so Origin is checked as well. Clients that send neither (curl, scripts) are
// not browsers and are allowed.
func rejectCrossSiteWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		allowed := true
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
			allowed = site == "same-origin" || site == "none"
		} else if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			allowed = err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
		}
		if !allowed {
			writeError(w, http.StatusForbidden, "cross-site request blocked")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func constantTimeEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	data, err := renderIndexHTML()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "dashboard index missing")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	st := s.backend.Status()
	if isRemote(r) {
		writeJSON(w, http.StatusOK, newRemoteStatus(st))
		return
	}
	if st.Networks == nil {
		st.Networks = []model.NetworkStatus{}
	}
	if st.LastHeard == nil {
		st.LastHeard = []model.LastHeardEntry{}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleOLED(w http.ResponseWriter, r *http.Request) {
	buf := s.backend.OLEDSnapshot()
	writeJSON(w, http.StatusOK, encodeOLED(buf[:]))
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	limit := defaultLogLimit
	if q := r.URL.Query().Get("limit"); q != "" {
		if n, err := strconv.Atoi(q); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > maxLogLimit {
		limit = maxLogLimit
	}
	if isRemote(r) {
		writeJSON(w, http.StatusOK, remoteLogs(s.backend.RecentLogs(maxLogLimit), limit))
		return
	}
	logs := s.backend.RecentLogs(limit)
	if logs == nil {
		logs = []model.LogEntry{}
	}
	writeJSON(w, http.StatusOK, logs)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	s.streamEvents(w, r, false)
}

func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, public bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	subID, ch := s.backend.Subscribe()
	defer s.backend.Unsubscribe(subID)

	// Send initial snapshot immediately so the dashboard renders without waiting.
	initStatus := s.backend.Status()
	if initStatus.Networks == nil {
		initStatus.Networks = []model.NetworkStatus{}
	}
	if initStatus.LastHeard == nil {
		initStatus.LastHeard = []model.LastHeardEntry{}
	}
	if public {
		initStatus = publicStatus(initStatus)
	}
	if err := writeSSEEvent(w, flusher, "status", initStatus); err != nil {
		return
	}
	if !public {
		initOLED := s.backend.OLEDSnapshot()
		if err := writeSSEEvent(w, flusher, "oled", encodeOLED(initOLED[:])); err != nil {
			return
		}
	}

	hbInterval := s.heartbeatInterval
	if hbInterval <= 0 {
		hbInterval = 15 * time.Second
	}
	hbTicker := time.NewTicker(hbInterval)
	defer hbTicker.Stop()

	var statusTicker *time.Ticker
	var statusCh <-chan time.Time
	if s.statusInterval > 0 {
		statusTicker = time.NewTicker(s.statusInterval)
		statusCh = statusTicker.C
		defer statusTicker.Stop()
	}

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			if public {
				if ev, open = publicEvent(ev); !open {
					continue
				}
			}
			evType := ev.Type
			if evType == "" {
				evType = "message"
			}
			payload := normalizeEventData(evType, ev.Data)
			if err := writeSSEEvent(w, flusher, evType, payload); err != nil {
				return
			}
		case <-statusCh:
			if !public && !s.loggedIn(r) {
				return // the password was changed
			}
			st := s.backend.Status()
			if st.Networks == nil {
				st.Networks = []model.NetworkStatus{}
			}
			if st.LastHeard == nil {
				st.LastHeard = []model.LastHeardEntry{}
			}
			if public {
				st = publicStatus(st)
			}
			if err := writeSSEEvent(w, flusher, "status", st); err != nil {
				return
			}
		case <-hbTicker.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func normalizeEventData(evType string, data any) any {
	if evType != "oled" {
		return data
	}
	switch v := data.(type) {
	case [1024]byte:
		return encodeOLED(v[:])
	case *[1024]byte:
		if v != nil {
			return encodeOLED(v[:])
		}
	case []byte:
		return encodeOLED(v)
	}
	return data
}

func encodeOLED(buf []byte) OLEDResponse {
	return OLEDResponse{
		Width:       oledWidth,
		Height:      oledHeight,
		Framebuffer: base64.StdEncoding.EncodeToString(buf),
	}
}

func writeSSEEvent(w io.Writer, flusher http.Flusher, eventType string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, raw); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg := cloneConfig(s.backend.Config())
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	// Secrets are write-only over HTTP: clients get masks, and PUT restores them.
	redactConfig(cfg)
	if isRemote(r) {
		cfg.Update.Server = ""
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleNetworkPresets(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, config.NetworkPresets())
}

func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	// The advanced editor sends strict=1 so a misspelled setting is reported
	// instead of being dropped silently.
	var cfg config.Config
	decode := decodeJSONBody
	strict := r.URL.Query().Get("strict") == "1"
	if strict {
		decode = decodeStrictJSONBody
		if c := s.backend.Config(); c != nil {
			cfg.Update = c.Update // stays if the text does not mention it
		}
	}
	if err := decode(w, r, &cfg); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// One save at a time, so that a slow one cannot undo a later one.
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if r.Context().Err() != nil {
		return // given up meanwhile
	}

	// Preserve existing secrets if redacted placeholders were submitted.
	existing := s.backend.Config()
	if err := useActiveProfile(&cfg, existing); err != nil {
		writeError(w, errorStatus(err), err.Error())
		return
	}
	if !strict && existing != nil {
		// The other pages save these with PUT /api/update/settings. A page that was
		// opened earlier, or an older one, must not undo that.
		cfg.Update = existing.Update
	}
	if isRemote(r) {
		keepLocal(&cfg, existing)
	}
	if err := restoreRedactedSecrets(&cfg, existing); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := hashNewPassword(&cfg, existing); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := validateConfig(&cfg); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg.Normalize()

	if err := s.backend.SaveConfig(&cfg); err != nil {
		writeError(w, errorStatus(err), fmt.Sprintf("save config: %v", err))
		return
	}

	if existing != nil && existing.Web.Password != cfg.Web.Password {
		startSession(w, cfg.Web.Password) // the old session ended with the old password
	}
	saved := cloneConfig(&cfg)
	redactConfig(saved)
	if isRemote(r) {
		saved.Update.Server = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"config": saved,
	})
}

func (s *Server) handleNetworkToggle(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "network name is required")
		return
	}

	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled field is required")
		return
	}

	if err := s.backend.SetNetworkEnabled(name, *req.Enabled); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"name":    name,
		"enabled": *req.Enabled,
	})
}

func (s *Server) handleNetworkUnlink(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "network name is required")
		return
	}

	var req struct {
		Slot uint8 `json:"slot"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Slot != 1 && req.Slot != 2 {
		writeError(w, http.StatusBadRequest, "slot must be 1 or 2")
		return
	}

	if err := s.backend.UnlinkNetwork(name, req.Slot); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"name": name,
		"slot": req.Slot,
	})
}

func (s *Server) handleUpdateDMRIDs(w http.ResponseWriter, r *http.Request) {
	count, err := s.backend.UpdateDMRIDs(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("update DMR IDs: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"count": count,
	})
}

func (s *Server) handleUpdateTGLists(w http.ResponseWriter, r *http.Request) {
	count, err := s.backend.UpdateTGLists(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "count": count})
}

func (s *Server) handleSystemRestart(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.RestartEngine(); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("restart engine: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "engine restart requested",
	})
}

func (s *Server) handleSystemPower(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action != "reboot" && action != "shutdown" {
		writeError(w, http.StatusBadRequest, `action must be "reboot" or "shutdown"`)
		return
	}
	if action != "reboot" && isRemote(r) {
		writeError(w, http.StatusForbidden, "a hotspot that is turned off cannot be turned on remotely")
		return
	}

	if err := s.backend.SystemPower(action); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("system %s: %v", action, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"action": action,
	})
}

func validateConfig(cfg *config.Config) error {
	cfg.General.Callsign = strings.TrimSpace(cfg.General.Callsign)
	if cfg.General.Callsign == "" {
		return errors.New("general.callsign is required")
	}
	if cfg.DMR.ColorCode > 15 {
		return errors.New("dmr.color_code must be between 0 and 15")
	}
	if cfg.DMR.Enable {
		if cfg.Info.RXFrequency == 0 || cfg.Info.TXFrequency == 0 {
			return errors.New("info.rx_frequency and info.tx_frequency must be non-zero")
		}
	}
	if err := validateMQTT(cfg); err != nil {
		return err
	}
	if err := cfg.Update.Validate(); err != nil {
		return fmt.Errorf("update: %w", err)
	}
	if cfg.OLED.Type != 0 && cfg.OLED.Type != 3 && cfg.OLED.Type != 6 {
		return errors.New("oled.type must be 3 (SSD1306) or 6 (SH1106)")
	}
	seen := make(map[string]struct{}, len(cfg.Networks))
	for i := range cfg.Networks {
		n := &cfg.Networks[i]
		n.Name = strings.TrimSpace(n.Name)
		if n.Name == "" {
			return fmt.Errorf("networks[%d].name is required", i)
		}
		key := strings.ToLower(n.Name)
		if _, dup := seen[key]; dup {
			return fmt.Errorf("duplicate network name %q", n.Name)
		}
		seen[key] = struct{}{}
		if n.Port < 0 || n.Port > 65535 {
			return fmt.Errorf("networks[%d].port must be 0..65535", i)
		}
		if n.Enabled && strings.TrimSpace(n.Address) == "" {
			return fmt.Errorf("networks[%d].address is required when enabled", i)
		}
		for _, rules := range [][]config.RewriteRule{n.TGRewrites, n.PCRewrites, n.TypeRewrites, n.SrcRewrites} {
			for _, rule := range rules {
				if rule.FromSlot != 1 && rule.FromSlot != 2 {
					return fmt.Errorf("network %q rewrite from_slot must be 1 or 2", n.Name)
				}
				if rule.ToSlot != 1 && rule.ToSlot != 2 {
					return fmt.Errorf("network %q rewrite to_slot must be 1 or 2", n.Name)
				}
			}
		}
	}
	return nil
}

func cloneConfig(src *config.Config) *config.Config {
	if src == nil {
		return nil
	}
	raw, err := json.Marshal(src)
	if err != nil {
		cp := *src
		return &cp
	}
	var dst config.Config
	if err := json.Unmarshal(raw, &dst); err != nil {
		cp := *src
		return &cp
	}
	return &dst
}

func redactConfig(cfg *config.Config) {
	if cfg == nil {
		return
	}
	for i := range cfg.Networks {
		if cfg.Networks[i].Password != "" {
			cfg.Networks[i].Password = redactedMask
		}
	}
	if cfg.Web.Password != "" {
		cfg.Web.Password = redactedMask
	}
	if cfg.Web.BrandMeisterKey != "" {
		cfg.Web.BrandMeisterKey = redactedMask
	}
	if cfg.WiFi.APPassword != "" {
		cfg.WiFi.APPassword = redactedMask
	}
	if cfg.Modes.POCSAG.AuthKey != "" {
		cfg.Modes.POCSAG.AuthKey = redactedMask
	}
	for _, p := range []*string{&cfg.Telemetry.Password, &cfg.Remote.Password, &cfg.Remote.Key} {
		if *p != "" {
			*p = redactedMask
		}
	}
}

// restoreRedactedSecrets replaces redaction masks in dst with the stored secrets.
// It returns an error when a masked network password cannot be tied to exactly
// one stored network, so a mask is never saved as if it were a password.
func restoreRedactedSecrets(dst, existing *config.Config) error {
	if existing == nil {
		existing = &config.Config{}
	}
	if dst.Web.Password == redactedMask || dst.Web.Password == "" { // a login is always required
		dst.Web.Password = existing.Web.Password
	}
	if dst.Web.BrandMeisterKey == redactedMask {
		dst.Web.BrandMeisterKey = existing.Web.BrandMeisterKey
	}
	if dst.WiFi.APPassword == redactedMask {
		dst.WiFi.APPassword = existing.WiFi.APPassword
	}
	if dst.Modes.POCSAG.AuthKey == redactedMask {
		dst.Modes.POCSAG.AuthKey = existing.Modes.POCSAG.AuthKey
	}
	// The key is made and replaced only by its own request, never by an edit.
	dst.Remote.Key = existing.Remote.Key
	for _, p := range []struct {
		what     string
		new, old *config.MQTTServer
	}{
		{"telemetry", &dst.Telemetry.MQTTServer, &existing.Telemetry.MQTTServer},
		{"remote management", &dst.Remote.MQTTServer, &existing.Remote.MQTTServer},
	} {
		if p.new.Password != redactedMask {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(p.new.Server), p.old.Server) {
			return fmt.Errorf("re-enter the password of the %s server", p.what)
		}
		p.new.Password = p.old.Password
	}

	sameName := func(a, b string) bool {
		return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	// Networks that kept their name claim their stored entry first.
	claimed := make([]bool, len(existing.Networks))
	match := make([]int, len(dst.Networks))
	for i := range dst.Networks {
		match[i] = -1
		for j := range existing.Networks {
			if !claimed[j] && sameName(dst.Networks[i].Name, existing.Networks[j].Name) {
				match[i], claimed[j] = j, true
				break
			}
		}
	}
	for i := range dst.Networks {
		n := &dst.Networks[i]
		if n.Password != redactedMask {
			continue
		}
		if match[i] < 0 {
			// Renamed: accept only a single unclaimed entry for the same server, so
			// a stored password is never sent somewhere it was not entered for.
			// BrandMeister's servers count as one: they share the password.
			candidates := 0
			for j, old := range existing.Networks {
				same := strings.EqualFold(n.Address, old.Address) || isBMServer(n.Address) && isBMServer(old.Address)
				if !claimed[j] && same && n.Port == old.Port && n.ID == old.ID {
					match[i] = j
					candidates++
				}
			}
			if candidates != 1 {
				return fmt.Errorf("re-enter the password for network %q", n.Name)
			}
			claimed[match[i]] = true
		}
		n.Password = existing.Networks[match[i]].Password
		if n.Password == redactedMask {
			return fmt.Errorf("the saved password for network %q was lost; re-enter it", n.Name)
		}
	}
	return nil
}

// isBMServer reports whether host is a name in BrandMeister's own domain.
func isBMServer(host string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(host)), ".master.brandmeister.network")
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	return decodeBody(w, r, dst, false)
}

func decodeStrictJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	return decodeBody(w, r, dst, true)
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any, strict bool) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("request body is empty")
		}
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

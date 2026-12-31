package web

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

const (
	sessionCookie     = "monsdvm_session"
	sessionLifetime   = 30 * 24 * time.Hour
	minPasswordLen    = 8
	maxPasswordLen    = 128
	passwordHashIter  = 50000 // about a quarter second on a Pi Zero W
	passwordHashLabel = "pbkdf2-sha256"

	publicLastHeard  = 10
	maxPublicStreams = 20
)

// publicPaths can be opened without logging in. Everything else needs a login,
// including any route added later.
var publicPaths = map[string]bool{
	"/":                  true,
	"/login":             true,
	"/api/auth/login":    true,
	"/api/auth/setup":    true,
	"/api/public/status": true,
	"/api/public/events": true,
}

// setupPaths are also public while the setup access point is active, so a
// phone can give the hotspot new Wi-Fi details.
var setupPaths = map[string]bool{
	"/portal":                  true,
	"/api/wifi/portal/info":    true,
	"/api/wifi/portal/connect": true,
}

func init() {
	for _, p := range captiveProbePaths {
		setupPaths[p] = true
	}
}

// authState remembers the last password that verified, so that clients using
// Basic Auth do not pay for the slow hash on every request.
type authState struct {
	mu       sync.Mutex // held while a password is checked: one attempt at a time
	cacheMu  sync.Mutex
	okStored string
	okSum    [32]byte
}

func (s *Server) webConfig() config.WebConfig {
	if cfg := s.backend.Config(); cfg != nil {
		return cfg.Web
	}
	return config.WebConfig{}
}

func (s *Server) isPublic(path string) bool {
	if publicPaths[path] || strings.HasPrefix(path, "/static/") {
		return true
	}
	if setupPaths[path] {
		if b, ok := s.backend.(WiFiAPBackend); ok {
			return b.WiFiAPStatus().Active
		}
	}
	return false
}

// requireLogin protects every route that is not listed as public. Until a
// password has been chosen nothing else is reachable either.
func (s *Server) requireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.isPublic(r.URL.Path) || s.loggedIn(r) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusUnauthorized, "login required")
			return
		}
		http.Redirect(w, r, "/login", http.StatusFound)
	})
}

func (s *Server) loggedIn(r *http.Request) bool {
	web := s.webConfig()
	if web.Password == "" {
		return false
	}
	if c, err := r.Cookie(sessionCookie); err == nil && validSession(c.Value, web.Password, time.Now()) {
		return true
	}
	user, pass, ok := r.BasicAuth()
	if !ok || (web.Username != "" && !constantTimeEqual(user, web.Username)) {
		return false
	}
	good, err := s.checkPassword(pass, web.Password)
	return err == nil && good
}

var errTooManyAttempts = errors.New("another login is being checked, try again in a moment")

// checkPassword verifies one password at a time and answers a wrong one after a
// second, which limits guessing and the load it puts on the Pi.
func (s *Server) checkPassword(given, stored string) (bool, error) {
	sum := sha256.Sum256([]byte(given))
	s.auth.cacheMu.Lock()
	cached := s.auth.okStored == stored && subtle.ConstantTimeCompare(sum[:], s.auth.okSum[:]) == 1
	s.auth.cacheMu.Unlock()
	if cached {
		return true, nil
	}
	if !s.auth.mu.TryLock() {
		return false, errTooManyAttempts
	}
	defer s.auth.mu.Unlock()
	if !verifyPassword(given, stored) {
		time.Sleep(s.loginDelay)
		return false, nil
	}
	s.auth.cacheMu.Lock()
	s.auth.okStored, s.auth.okSum = stored, sum
	s.auth.cacheMu.Unlock()
	return true, nil
}

func hashPassword(pass string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, pass, salt, passwordHashIter, 32)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("%s$%d$%s$%s", passwordHashLabel, passwordHashIter, enc(salt), enc(key)), nil
}

func isPasswordHash(s string) bool {
	return strings.HasPrefix(s, passwordHashLabel+"$") && strings.Count(s, "$") == 3
}

// verifyPassword also accepts a plain-text stored password, which is how a
// forgotten one is replaced by editing monsdvm.json.
func verifyPassword(given, stored string) bool {
	if stored == "" {
		return false
	}
	if !isPasswordHash(stored) {
		return constantTimeEqual(given, stored)
	}
	f := strings.Split(stored, "$")
	iter, err := strconv.Atoi(f[1])
	if err != nil || iter < 1 || iter > 10_000_000 {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(f[2])
	want, err2 := base64.RawStdEncoding.DecodeString(f[3])
	if err1 != nil || err2 != nil || len(want) != 32 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, given, salt, iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// hashNewPassword replaces a newly entered password in cfg by its hash.
func hashNewPassword(cfg, existing *config.Config) error {
	p := cfg.Web.Password
	if existing != nil && p == existing.Web.Password {
		return nil
	}
	if err := checkNewPassword(p); err != nil {
		return err
	}
	h, err := hashPassword(p)
	if err != nil {
		return err
	}
	cfg.Web.Password = h
	return nil
}

func checkNewPassword(p string) error {
	if len(p) < minPasswordLen || len(p) > maxPasswordLen {
		return fmt.Errorf("the password must have %d to %d characters", minPasswordLen, maxPasswordLen)
	}
	return nil
}

// A session is an expiry time signed with a key derived from the stored
// password. It survives restarts, and changing the password ends all sessions.
func newSession(stored string, now time.Time) string {
	exp := strconv.FormatInt(now.Add(sessionLifetime).Unix(), 10)
	return exp + "." + signSession(exp, stored)
}

func signSession(exp, stored string) string {
	key := sha256.Sum256([]byte("monsdvm session key\x00" + stored))
	m := hmac.New(sha256.New, key[:])
	m.Write([]byte(exp))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func validSession(token, stored string, now time.Time) bool {
	exp, sig, ok := strings.Cut(token, ".")
	if !ok || stored == "" || !hmac.Equal([]byte(sig), []byte(signSession(exp, stored))) {
		return false
	}
	t, err := strconv.ParseInt(exp, 10, 64)
	return err == nil && now.Unix() < t
}

func setSessionCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func startSession(w http.ResponseWriter, stored string) {
	setSessionCookie(w, newSession(stored, time.Now()), int(sessionLifetime.Seconds()))
}

type passwordRequest struct {
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req passwordRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	stored := s.webConfig().Password
	if stored == "" {
		writeError(w, http.StatusConflict, "no password has been set yet")
		return
	}
	ok, err := s.checkPassword(req.Password, stored)
	if err != nil {
		writeError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusUnauthorized, "wrong password")
		return
	}
	startSession(w, stored)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "next": s.afterLogin()})
}

// handleAuthSetup stores the first password. It is refused once one exists.
func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	var req passwordRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.auth.mu.Lock()
	defer s.auth.mu.Unlock()
	cur := s.backend.Config()
	if cur == nil {
		writeError(w, http.StatusInternalServerError, "configuration unavailable")
		return
	}
	if cur.Web.Password != "" {
		writeError(w, http.StatusConflict, "a password is already set")
		return
	}
	cfg := *cur
	cfg.Web.Password = req.Password
	if err := hashNewPassword(&cfg, cur); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.backend.SaveConfig(&cfg); err != nil {
		writeError(w, errorStatus(err), err.Error())
		return
	}
	startSession(w, cfg.Web.Password)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "next": s.afterLogin()})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	setSessionCookie(w, "", -1)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if s.loggedIn(r) {
		http.Redirect(w, r, s.afterLogin(), http.StatusFound)
		return
	}
	page, err := staticFS.ReadFile("static/login.html")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "login page missing")
		return
	}
	mode := "login"
	if s.webConfig().Password == "" {
		mode = "setup"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(strings.Replace(string(page), `data-mode=""`, `data-mode="`+mode+`"`, 1)))
}

// publicStatus keeps only what the home page shows. New status fields stay
// private unless they are added here.
func publicStatus(st model.FullStatus) model.FullStatus {
	heard := st.LastHeard
	if len(heard) > publicLastHeard {
		older := heard[publicLastHeard:]
		heard = append([]model.LastHeardEntry(nil), heard[:publicLastHeard]...)
		// An idle timeslot shows its last talker, however long ago that was.
		for slot := uint8(1); slot <= 2; slot++ {
			if model.LastOnSlot(heard, slot) == nil {
				if e := model.LastOnSlot(older, slot); e != nil {
					heard = append(heard, *e)
				}
			}
		}
	}
	if heard == nil {
		heard = []model.LastHeardEntry{}
	}
	return model.FullStatus{
		System:    model.SystemStatus{Callsign: st.System.Callsign, DMRId: st.System.DMRId, Profile: st.System.Profile, Profiles: st.System.Profiles, Modes: st.System.Modes, UpdateVersion: st.System.UpdateVersion},
		Modem:     publicModem(st.Modem),
		Slots:     st.Slots,
		Networks:  []model.NetworkStatus{},
		LastHeard: heard,
	}
}

func publicModem(m model.ModemStatus) model.ModemStatus {
	return model.ModemStatus{
		Connected: m.Connected, Duplex: m.Duplex, Slot1: m.Slot1, Slot2: m.Slot2,
		ColorCode: m.ColorCode, RXFreqHz: m.RXFreqHz, TXFreqHz: m.TXFreqHz,
	}
}

// publicEvent reports whether an event may go to visitors who are not logged in.
func publicEvent(ev model.Event) (model.Event, bool) {
	switch ev.Type {
	case "slot", "last_heard":
		return ev, true
	case "modem":
		if m, ok := ev.Data.(model.ModemStatus); ok {
			ev.Data = publicModem(m)
			return ev, true
		}
	}
	return ev, false
}

func (s *Server) handlePublicStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, publicStatus(s.backend.Status()))
}

func (s *Server) handlePublicEvents(w http.ResponseWriter, r *http.Request) {
	defer s.publicStreams.Add(-1)
	if s.publicStreams.Add(1) > maxPublicStreams {
		writeError(w, http.StatusServiceUnavailable, "too many viewers")
		return
	}
	s.streamEvents(w, r, true)
}

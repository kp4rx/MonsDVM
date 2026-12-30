package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"monsdvm/internal/model"
	"monsdvm/internal/wifi"
)

const testPassword = "hamradio73"

// authed serves requests as a logged-in user.
func authed(s *Server) http.Handler {
	h := s.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			r.SetBasicAuth("admin", testPassword)
		}
		h.ServeHTTP(w, r)
	})
}

func call(h http.Handler, method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for _, c := range cookies {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func quickServer(b Backend) *Server {
	s := NewServer(b, ":0")
	s.loginDelay = 0
	return s
}

func sessionFrom(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			if !c.HttpOnly {
				t.Error("session cookie is readable by scripts")
			}
			return c
		}
	}
	t.Fatalf("no session cookie (HTTP %d %s)", rec.Code, rec.Body.String())
	return nil
}

func TestOnlyHomePageIsPublic(t *testing.T) {
	for _, pass := range []string{testPassword, ""} {
		mb := newFullMockBackend()
		mb.cfg.Web.Password = pass
		h := quickServer(mb).Handler()
		for _, p := range []string{"/", "/static/app.js", "/login", "/api/public/status"} {
			if rec := call(h, "GET", p, ""); rec.Code != http.StatusOK {
				t.Errorf("password %q: GET %s = %d, want 200", pass, p, rec.Code)
			}
		}
		for _, p := range []string{"/api/status", "/api/oled", "/api/logs", "/api/events", "/api/config",
			"/api/bm/profile", "/api/tgif/session", "/api/wifi/status", "/api/wifi/ap", "/api/flasher/status",
			"/api/hardware/presets", "/api/wifi/portal/info", "/api/some/future/route"} {
			if rec := call(h, "GET", p, ""); rec.Code != http.StatusUnauthorized {
				t.Errorf("password %q: GET %s = %d, want 401", pass, p, rec.Code)
			}
		}
		for _, p := range []string{"/dashboard", "/portal", "/static/../dashboard"} {
			rec := call(h, "GET", p, "")
			if strings.Contains(rec.Body.String(), "<html") || rec.Code/100 != 3 {
				t.Errorf("password %q: GET %s = %d, want a redirect", pass, p, rec.Code)
			}
		}
	}
}

func TestPublicStatusHidesPrivateDetails(t *testing.T) {
	st := model.FullStatus{
		System:   model.SystemStatus{Callsign: "W1AW", IPAddress: "10.9.8.7", Hostname: "secret-host", Version: "v-secret"},
		Modem:    model.ModemStatus{Connected: true, Port: "/dev/secret", Firmware: "fw-secret"},
		Networks: []model.NetworkStatus{{Name: "net-secret", Address: "addr-secret"}},
	}
	for i := 0; i < 25; i++ {
		st.LastHeard = append(st.LastHeard, model.LastHeardEntry{ID: uint64(i + 1)})
	}
	raw, _ := json.Marshal(publicStatus(st))
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "10.9.8.7") {
		t.Errorf("public status leaks details: %s", raw)
	}
	if n := len(publicStatus(st).LastHeard); n != publicLastHeard {
		t.Errorf("public status lists %d calls, want %d", n, publicLastHeard)
	}
	for i := range st.LastHeard {
		st.LastHeard[i].Slot = 2
	}
	st.LastHeard[19].Slot, st.LastHeard[22].Slot = 1, 1
	if h := publicStatus(st).LastHeard; len(h) != publicLastHeard+1 || h[publicLastHeard].ID != 20 {
		t.Errorf("the last talker on a quiet timeslot is missing: %+v", h)
	}
	for _, typ := range []string{"log", "oled", "network", "wifi_ap", "flash_progress", "new_type"} {
		if _, ok := publicEvent(model.Event{Type: typ}); ok {
			t.Errorf("event %q is public", typ)
		}
	}
	if ev, ok := publicEvent(model.Event{Type: "modem", Data: st.Modem}); !ok || ev.Data.(model.ModemStatus).Port != "" {
		t.Errorf("modem event = %+v, %v", ev, ok)
	}
}

func TestFirstPasswordAndLogin(t *testing.T) {
	mb := newMockBackend()
	mb.cfg.Web.Password = ""
	h := quickServer(mb).Handler()

	if rec := call(h, "GET", "/login", ""); !strings.Contains(rec.Body.String(), `data-mode="setup"`) {
		t.Error("login page does not offer to choose a password")
	}
	if rec := call(h, "POST", "/api/auth/login", `{"password":""}`); rec.Code != http.StatusConflict {
		t.Errorf("login without a password set = %d, want 409", rec.Code)
	}
	if rec := call(h, "POST", "/api/auth/setup", `{"password":"short"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("short password = %d, want 400", rec.Code)
	}
	first := sessionFrom(t, call(h, "POST", "/api/auth/setup", `{"password":"my first password"}`))
	if stored := mb.Config().Web.Password; !isPasswordHash(stored) || strings.Contains(stored, "first") {
		t.Errorf("password stored as %q, want a hash", stored)
	}
	if rec := call(h, "GET", "/api/config", "", first); rec.Code != http.StatusOK {
		t.Errorf("session after setup = %d, want 200", rec.Code)
	}
	if rec := call(h, "POST", "/api/auth/setup", `{"password":"someone else's"}`); rec.Code != http.StatusConflict {
		t.Errorf("second setup = %d, want 409", rec.Code)
	}
	if rec := call(h, "POST", "/api/auth/login", `{"password":"wrong password"}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong password = %d, want 401", rec.Code)
	}
	sessionFrom(t, call(h, "POST", "/api/auth/login", `{"password":"my first password"}`))

	// Changing the password ends old sessions but keeps the one that changed it.
	cfg := mb.Config()
	c := *cfg
	c.Web.Password = "my second password"
	body, _ := json.Marshal(c)
	rec := call(h, "PUT", "/api/config", string(body), first)
	second := sessionFrom(t, rec)
	if strings.Contains(rec.Body.String(), "pbkdf2") {
		t.Error("the password hash was returned")
	}
	if rec := call(h, "GET", "/api/config", "", first); rec.Code != http.StatusUnauthorized {
		t.Errorf("old session = %d, want 401", rec.Code)
	}
	if rec := call(h, "GET", "/api/config", "", second); rec.Code != http.StatusOK {
		t.Errorf("new session = %d, want 200", rec.Code)
	}

	// A blank password keeps the current one: the login cannot be switched off.
	before := mb.Config().Web.Password
	c.Web.Password = ""
	body, _ = json.Marshal(c)
	if rec := call(h, "PUT", "/api/config", string(body), second); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body.String())
	}
	if mb.Config().Web.Password != before {
		t.Error("saving a blank password changed it")
	}
}

func TestSessionValidity(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tok := newSession("stored", now)
	exp, sig, _ := strings.Cut(tok, ".")
	for name, c := range map[string]struct {
		token, stored string
		at            time.Time
		want          bool
	}{
		"fresh":         {tok, "stored", now, true},
		"expired":       {tok, "stored", now.Add(sessionLifetime), false},
		"other key":     {tok, "changed", now, false},
		"later expiry":  {"9" + exp + "." + sig, "stored", now, false},
		"no password":   {newSession("", now), "", now, false},
		"empty":         {"", "stored", now, false},
		"no signature":  {exp + ".", "stored", now, false},
		"not a session": {"garbage", "stored", now, false},
	} {
		if got := validSession(c.token, c.stored, c.at); got != c.want {
			t.Errorf("%s: valid = %v, want %v", name, got, c.want)
		}
	}
}

func TestSetupPortalIsPublicOnlyInSetupMode(t *testing.T) {
	mb := &mockAPBackend{fullMockBackend: newFullMockBackend()}
	h := quickServer(mb).Handler()
	const connect = `{"ssid":"HomeWiFi","psk":"password123"}`
	if rec := call(h, "POST", "/api/wifi/portal/connect", connect); rec.Code != http.StatusUnauthorized {
		t.Errorf("connect outside setup mode = %d, want 401", rec.Code)
	}
	mb.apStatus = wifi.APStatus{Active: true, Config: wifi.NormalizeAPConfig(wifi.APConfig{Enabled: true}), PortalURL: "http://192.168.50.1/portal"}
	if rec := call(h, "GET", "/portal", ""); rec.Code != http.StatusOK {
		t.Errorf("portal in setup mode = %d, want 200", rec.Code)
	}
	if rec := call(h, "GET", "/generate_204", ""); rec.Header().Get("Location") != "http://192.168.50.1/portal" {
		t.Errorf("probe went to %q", rec.Header().Get("Location"))
	}
	if rec := call(h, "POST", "/api/wifi/portal/connect", connect); rec.Code != http.StatusOK {
		t.Errorf("connect in setup mode = %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(h, "GET", "/api/wifi/networks", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("saved networks in setup mode = %d, want 401", rec.Code)
	}
}

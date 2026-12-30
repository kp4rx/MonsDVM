package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"monsdvm/internal/config"
)

func getConfig(t *testing.T, h http.Handler, path string) (config.Config, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", path, rec.Code)
	}
	raw := rec.Body.String()
	var cfg config.Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	return cfg, raw
}

func putConfig(h http.Handler, cfg config.Config) *httptest.ResponseRecorder {
	body, _ := json.Marshal(cfg)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(body)))
	return rec
}

func TestConfigAPINeverReturnsSecrets(t *testing.T) {
	mb := newMockBackend()
	mb.cfg.WiFi.APPassword = "ap-secret-password"
	h := authed(NewServer(mb, ":0"))
	secrets := []string{"super-secret-password", "bm-secret-key", "ap-secret-password"}

	for _, path := range []string{"/api/config", "/api/config?redact=0", "/api/config?redact=1"} {
		_, raw := getConfig(t, h, path)
		for _, s := range secrets {
			if strings.Contains(raw, s) {
				t.Errorf("GET %s leaked %q", path, s)
			}
		}
	}

	cfg, _ := getConfig(t, h, "/api/config")
	rec := putConfig(h, cfg)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	for _, s := range secrets {
		if strings.Contains(rec.Body.String(), s) {
			t.Errorf("PUT response leaked %q", s)
		}
	}
	saved := mb.Config()
	if saved.Networks[0].Password != secrets[0] || saved.Web.BrandMeisterKey != secrets[1] || saved.WiFi.APPassword != secrets[2] {
		t.Error("saving a redacted config lost a stored secret")
	}
}

func TestRenamedNetworkKeepsPassword(t *testing.T) {
	mb := newMockBackend()
	h := authed(NewServer(mb, ":0"))
	cfg, _ := getConfig(t, h, "/api/config?redact=1")
	cfg.Networks[0].Name = "BM USA"
	if rec := putConfig(h, cfg); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if got := mb.Config().Networks[0].Password; got != "super-secret-password" {
		t.Fatalf("password after rename = %q", got)
	}
}

// A mask that cannot be tied to one stored network must never be saved, and the
// stored password must not be handed to a different server.
func TestUnresolvableMaskIsRejected(t *testing.T) {
	mb := newMockBackend()
	h := authed(NewServer(mb, ":0"))
	cfg, _ := getConfig(t, h, "/api/config?redact=1")
	cfg.Networks[0].Name = "Other"
	cfg.Networks[0].Address = "other.example.net"
	rec := putConfig(h, cfg)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "password") {
		t.Fatalf("PUT = %d (%s), want 400 naming the password", rec.Code, rec.Body.String())
	}
	if got := mb.Config().Networks[0].Password; got != "super-secret-password" {
		t.Fatalf("stored password changed to %q", got)
	}
}

func TestCrossSiteWritesAreRejected(t *testing.T) {
	for _, tc := range []struct {
		name, origin, fetchSite string
		allowed                 bool
	}{
		{"same origin", "http://hotspot.local:8080", "", true},
		{"same origin, fetch metadata", "", "same-origin", true},
		{"non-browser client", "", "", true},
		{"other site", "http://evil.example", "", false},
		{"other port", "http://hotspot.local:9999", "", false},
		{"opaque origin", "null", "", false},
		{"cross-site fetch metadata", "", "cross-site", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mb := newMockBackend()
			h := authed(NewServer(mb, ":0"))
			req := httptest.NewRequest(http.MethodPost, "/api/system/power", strings.NewReader(`{"action":"reboot"}`))
			req.Host = "hotspot.local:8080"
			req.Header.Set("Content-Type", "text/plain")
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if got := len(mb.powerActions) == 1; got != tc.allowed {
				t.Errorf("reboot ran = %v, want %v (HTTP %d)", got, tc.allowed, rec.Code)
			}
			if !tc.allowed && rec.Code != http.StatusForbidden {
				t.Errorf("HTTP %d, want 403", rec.Code)
			}
		})
	}
}

func TestCrossSiteReadsAreNotBlocked(t *testing.T) {
	h := authed(NewServer(newMockBackend(), ":0"))
	req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("following a link to the dashboard = %d, want 200", rec.Code)
	}
}

func TestPasswordFollowsBrandMeisterServerOnly(t *testing.T) {
	const bm = ".master.brandmeister.network"
	for _, c := range []struct {
		addr string
		id   uint32
		ok   bool
	}{
		{"3103" + bm, 0, true},
		{"3102" + bm, 0, true},
		{"3103" + bm, 1234567, false},
		{"evil.example.org", 0, false},
		{"3103" + bm + ".example.org", 0, false},
		{"master.brandmeister.network.example.org", 0, false},
	} {
		old := config.DefaultConfig()
		old.Networks = []config.NetworkConfig{{Name: "BM_3102_United_States", Address: "3102" + bm, Port: 62031, Password: "secret"}}
		cfg := config.DefaultConfig()
		cfg.Networks = []config.NetworkConfig{{Name: "BM_3103_United_States", Address: c.addr, Port: 62031, ID: c.id, Password: redactedMask}}
		err := restoreRedactedSecrets(cfg, old)
		if (err == nil) != c.ok || c.ok && cfg.Networks[0].Password != "secret" || !c.ok && cfg.Networks[0].Password == "secret" {
			t.Errorf("%s %d: %v", c.addr, c.id, err)
		}
	}
}

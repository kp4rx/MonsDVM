package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"monsdvm/internal/config"
)

type linkMock struct {
	*mockBackend
	keys int
}

func (l *linkMock) TelemetryStatus() TelemetryStatus { return TelemetryStatus{State: "off"} }
func (l *linkMock) RemoteStatus() RemoteStatus       { return RemoteStatus{PairingCode: "MDVM1-SECRET"} }
func (l *linkMock) NewRemoteKey() error              { l.keys++; return nil }

func remoteDo(h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	u, err := url.Parse(target)
	if err != nil {
		panic(err)
	}
	r, _ := http.NewRequest(method, "/", strings.NewReader(body))
	r.URL, r.RequestURI = u, target
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestRemoteAllowList(t *testing.T) {
	mb := newMockBackend()
	b := &linkMock{mockBackend: mb}
	h := NewServer(b, ":0").RemoteHandler()
	mb.cfg.Networks[1].Name = "My net"

	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/api/status", "", 200},
		{"GET", "/api/logs?limit=1", "", 200},
		{"GET", "/api/config", "", 200},
		{"GET", "/api/network-presets", "", 200},
		{"POST", "/api/networks/BrandMeister/toggle", `{"enabled":false}`, 200},
		{"POST", "/api/networks/My%20net/unlink", `{"slot":1}`, 200},
		{"POST", "/api/networks/nope/toggle", `{"enabled":false}`, 404},
		{"POST", "/api/system/restart", "", 200},
		{"POST", "/api/system/power", `{"action":"reboot"}`, 200},
		{"POST", "/api/system/power", `{"action":"shutdown"}`, 403},
		{"POST", "/api/system/power", `{"action":" ShutDown "}`, 403},

		{"HEAD", "/api/status", "", 403},
		{"POST", "/api/status", "", 403},
		{"DELETE", "/api/config", "", 403},
		{"get", "/api/status", "", 403},
		{"CONNECT", "/api/status", "", 403},
		{"GET", "/", "", 403},
		{"GET", "/static/app.js", "", 403},
		{"GET", "/api/events", "", 403},
		{"GET", "/api/remote", "", 403},
		{"POST", "/api/remote/new-code", "", 403},
		{"GET", "/api/telemetry", "", 403},
		{"PUT", "/api/telemetry", `{"enable":true}`, 403},
		{"PUT", "/api/remote", `{"enable":false}`, 403},
		{"POST", "/api/auth/setup", `{"password":"12345678"}`, 403},
		{"POST", "/api/auth/login", `{}`, 403},
		{"GET", "/api/wifi/networks", "", 403},
		{"POST", "/api/wifi/portal/connect", `{}`, 403},
		{"POST", "/api/flasher/flash", "", 403},
		{"POST", "/api/hardware/apply", `{}`, 403},
		{"POST", "/api/dmrids/update", "", 403},
		{"POST", "/api/lists/refresh", "", 403},

		// Odd addresses.
		{"GET", "/api/status/", "", 403},
		{"GET", "//api/status", "", 403},
		{"GET", "/api//status", "", 403},
		{"GET", "/api/./status", "", 403},
		{"GET", "/api/networks/../status", "", 403},
		{"POST", "/api/networks/%2e%2e/toggle", `{"enabled":true}`, 403},
		{"POST", "/api/networks/a%2Fb/toggle", `{"enabled":true}`, 403},
		{"POST", "/api/networks/..%2fremote/toggle", `{"enabled":true}`, 403},
		{"POST", "/api/networks/a%5Cb/toggle", `{"enabled":true}`, 403},
		{"GET", "http://127.0.0.1/api/status", "", 403},
		{"GET", "//127.0.0.1/api/status", "", 403},
		{"GET", "api/status", "", 403},
		{"GET", "", "", 403},
	} {
		rec := remoteDo(h, c.method, c.path, c.body)
		if rec.Code != c.want {
			t.Errorf("%s %s = %d, want %d (%s)", c.method, c.path, rec.Code, c.want, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "MDVM1") {
			t.Errorf("%s %s shows the pairing code", c.method, c.path)
		}
	}
	if b.keys != 0 || !reflect.DeepEqual(mb.powerActions, []string{"reboot"}) {
		t.Errorf("keys %d, power %v", b.keys, mb.powerActions)
	}
}

// A listed route that this version does not have gives 404, and every listed
// route that exists has the same pattern in the web API.
func TestRemoteRoutesMatchTheWebAPI(t *testing.T) {
	s := NewServer(newMockBackend(), ":0")
	h := s.RemoteHandler()
	fill := strings.NewReplacer("{id}", "x", "{name}", "x", "{slot}", "2", "{tg}", "91")
	for _, p := range remoteRoutes {
		method, path, _ := strings.Cut(p, " ")
		r := httptest.NewRequest(method, fill.Replace(path), nil)
		_, got := s.mux.Handler(r)
		if got != p {
			t.Errorf("%s is registered as %q", p, got)
		}
	}
	s.mux = http.NewServeMux()
	if rec := remoteDo(h, "GET", "/api/status", ""); rec.Code != 404 {
		t.Errorf("missing route = %d, want 404", rec.Code)
	}
}

func TestRemoteConfigKeepsDeviceAndPaths(t *testing.T) {
	mb := newMockBackend()
	c := mb.cfg
	c.WiFi.APPassword = "ap-password"
	c.Remote = config.RemoteConfig{Enable: true, Key: "000102030405060708090a0b0c0d0e0f",
		MQTTServer: config.MQTTServer{Server: "mqtts://mine.example", Username: "u", Password: "mqtt-password"}}
	c.Telemetry.Enable = false
	c.Flasher.STM32FlashPath = "/usr/bin/stm32flash"
	before := mb.Config()
	h := NewServer(mb, ":0").RemoteHandler()

	raw := remoteDo(h, "GET", "/api/config", "").Body.String()
	for _, secret := range []string{testPassword, "super-secret-password", "bm-secret-key", "ap-password", "mqtt-password", c.Remote.Key} {
		if strings.Contains(raw, secret) {
			t.Errorf("shows %q", secret)
		}
	}
	var evil config.Config
	if err := json.Unmarshal([]byte(raw), &evil); err != nil {
		t.Fatal(err)
	}
	evil.General.Callsign = "K1ABC"
	evil.Web.Password, evil.Web.Username, evil.Web.Enable, evil.Web.ListenAddr = "hijacked-password", "evil", false, ":1"
	evil.WiFi = config.WiFiConfig{ConfPath: "/etc/passwd", APSSID: "evil", APEnable: config.BoolPtr(false)}
	evil.Flasher.STM32FlashPath = "/tmp/evil"
	evil.Telemetry = config.TelemetryConfig{Enable: true, MQTTServer: config.MQTTServer{Server: "mqtt://evil.example"}}
	evil.Remote = config.RemoteConfig{Key: strings.Repeat("ff", 16), MQTTServer: config.MQTTServer{Server: "nonsense"}}
	evil.Modem.Port, evil.Modem.Protocol, evil.Modem.RSSIMappingFile = "/dev/sda", "mock", "/etc/shadow"
	evil.OLED.I2CBus, evil.DMR.DMRIdFile = "/dev/sda", "/etc/passwd"
	evil.Web.BMFavoritesFile, evil.Web.TGIFTGFile = "/etc/passwd", "/etc/shadow"
	body, _ := json.Marshal(evil)
	rec := remoteDo(h, "PUT", "/api/config", string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Error("a remote change started a login session")
	}
	got := mb.Config()
	if got.General.Callsign != "K1ABC" {
		t.Error("the change was not saved")
	}
	before.General.Callsign = "K1ABC"
	before.Normalize()
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(got)
	if !bytes.Equal(a, b) {
		t.Errorf("changed more than allowed:\n%s\n%s", a, b)
	}
}

func TestRemoteProfiles(t *testing.T) {
	mb := &profileMock{mockBackend: newMockBackend()}
	h := NewServer(mb, ":0").RemoteHandler()
	for _, c := range []struct {
		method, path, body, call string
		want                     int
	}{
		{"GET", "/api/profiles", "", "", 200},
		{"POST", "/api/profiles", `{"name":"A","copy":"b"}`, "remote create A b", 201},
		{"POST", "/api/profiles/b/activate", "", "remote activate b", 200},
		{"POST", "/api/profiles/b/rename", `{"name":"C"}`, "rename b C", 200},
		{"DELETE", "/api/profiles/b", "", "delete b", 200},
	} {
		mb.calls = nil
		rec := remoteDo(h, c.method, c.path, c.body)
		if rec.Code != c.want || strings.Join(mb.calls, ";") != c.call {
			t.Errorf("%s %s = %d, calls %v", c.method, c.path, rec.Code, mb.calls)
		}
	}
}

// The servers can only be changed in the file itself. Pages of older versions
// still send them, and must not get an error for that.
func TestServersCannotBeChanged(t *testing.T) {
	mb := newMockBackend()
	mb.cfg.Telemetry = config.TelemetryConfig{Enable: true, MQTTServer: config.MQTTServer{Server: "mqtts://mine.example", Username: "u", Password: "mqtt-password"}}
	mb.cfg.Remote = config.RemoteConfig{MQTTServer: config.MQTTServer{Server: "typing error in the file"}}
	mb.cfg.Update.Server = "https://mine.example"
	want := mb.Config()
	h := authed(NewServer(mb, ":0"))
	base, _ := getConfig(t, h, "/api/config")
	for _, server := range []string{"", "wss://evil.example", "mqtts://MINE.example", "nonsense"} {
		for _, path := range []string{"/api/config", "/api/config?strict=1"} {
			cfg := base
			cfg.General.Callsign = "K1ABC"
			cfg.Telemetry.Enable, cfg.Remote.Enable = false, true
			cfg.Telemetry.Server, cfg.Remote.Server, cfg.Update.Server = server, server, server
			cfg.Telemetry.Username, cfg.Telemetry.Password, cfg.Remote.Password = "evil", "evil", redactedMask
			body, _ := json.Marshal(cfg)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("PUT", path, bytes.NewReader(body)))
			got := mb.Config()
			if rec.Code != 200 || got.General.Callsign != "K1ABC" || got.Telemetry.Enable || !got.Remote.Enable {
				t.Errorf("%s %q = %d (%s), saved %+v %+v", path, server, rec.Code, rec.Body, got.Telemetry, got.Remote)
			}
			if got.Telemetry.MQTTServer != want.Telemetry.MQTTServer || got.Remote.MQTTServer != want.Remote.MQTTServer || got.Update.Server != want.Update.Server {
				t.Errorf("%s %q changed a server: %+v %+v %+v", path, server, got.Telemetry, got.Remote, got.Update)
			}
			*mb.cfg = *want
		}
	}
	// The Advanced editor does not show the servers, so they are missing.
	raw, _ := json.Marshal(base)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, k := range []string{"telemetry", "remote", "update"} {
		delete(m[k].(map[string]any), "server")
	}
	raw, _ = json.Marshal(m)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("PUT", "/api/config?strict=1", bytes.NewReader(raw)))
	if got := mb.Config(); rec.Code != 200 || got.Telemetry.MQTTServer != want.Telemetry.MQTTServer || got.Update.Server != want.Update.Server {
		t.Errorf("without servers = %d, saved %+v %+v", rec.Code, got.Telemetry, got.Update)
	}
}

func TestLinkSwitches(t *testing.T) {
	mb := newMockBackend()
	mb.cfg.Telemetry = config.TelemetryConfig{Enable: true, MQTTServer: config.MQTTServer{Server: "mqtts://mine.example", Password: "p"}}
	s := NewServer(&linkMock{mockBackend: mb}, ":0")
	want := mb.Config()
	do := func(path, body string) int {
		rec := httptest.NewRecorder()
		authed(s).ServeHTTP(rec, httptest.NewRequest("PUT", path, strings.NewReader(body)))
		return rec.Code
	}
	for _, body := range []string{"", "{}", "x"} {
		if c := do("/api/telemetry", body); c != 400 {
			t.Errorf("%q = %d", body, c)
		}
	}
	if c := do("/api/telemetry", `{"enable":false}`); c != 200 {
		t.Errorf("telemetry off = %d", c)
	}
	if c := do("/api/remote", `{"enable":true,"server":"wss://evil.example"}`); c != 200 {
		t.Errorf("remote on = %d", c)
	}
	want.Telemetry.Enable, want.Remote.Enable = false, true
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(mb.Config())
	if !bytes.Equal(a, b) {
		t.Errorf("changed something else:\n%s\n%s", a, b)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("PUT", "/api/remote", strings.NewReader(`{"enable":false}`)))
	if rec.Code != http.StatusUnauthorized || !mb.Config().Remote.Enable {
		t.Errorf("without a login = %d", rec.Code)
	}
}

func TestLinkRoutesNeedLogin(t *testing.T) {
	b := &linkMock{mockBackend: newMockBackend()}
	s := NewServer(b, ":0")
	for _, p := range []string{"GET /api/remote", "GET /api/telemetry", "POST /api/remote/new-code"} {
		method, path, _ := strings.Cut(p, " ")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without a login = %d", p, rec.Code)
		}
		rec = httptest.NewRecorder()
		authed(s).ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s = %d", p, rec.Code)
		}
	}
	if b.keys != 1 {
		t.Errorf("%d new codes", b.keys)
	}
}

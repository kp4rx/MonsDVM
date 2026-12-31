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
		{"GET", "/api/oled", "", 403},
		{"GET", "/api/remote", "", 403},
		{"POST", "/api/remote/new-code", "", 403},
		{"GET", "/api/telemetry", "", 403},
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

func TestMQTTServerIsChecked(t *testing.T) {
	h := authed(NewServer(newMockBackend(), ":0"))
	base, _ := getConfig(t, h, "/api/config")
	for server, want := range map[string]int{"": 200, "mqtts://a.example": 200, "a.example:1883": 400, "mqtt://u:p@a.example": 400} {
		tele, rem := base, base
		tele.Telemetry.Server, rem.Remote.Server = server, server
		for name, cfg := range map[string]config.Config{"telemetry.server": tele, "remote.server": rem} {
			rec := putConfig(h, cfg)
			if rec.Code != want || want != 200 && !strings.Contains(rec.Body.String(), name) || strings.Contains(rec.Body.String(), "u:p") {
				t.Errorf("%s %q = %d (%s)", name, server, rec.Code, rec.Body)
			}
		}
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

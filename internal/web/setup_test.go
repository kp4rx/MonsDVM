package web

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/wifi"
)

type setupBackend struct {
	*mockAPBackend
	needed bool
	saved  SetupRequest
}

func (m *setupBackend) SetupStatus() SetupStatus { return SetupStatus{Needed: m.needed} }

func (m *setupBackend) SaveSetup(req SetupRequest) error {
	if err := req.Station.Check(false); err != nil {
		return &StatusError{Status: http.StatusBadRequest, Msg: err.Error()}
	}
	m.saved, m.needed = req, false
	return nil
}

func (m *setupBackend) SetHostname(name string) error {
	if name != "shack" {
		return &StatusError{Status: http.StatusBadRequest, Msg: "bad name"}
	}
	return nil
}

func newSetupBackend() *setupBackend {
	return &setupBackend{needed: true, mockAPBackend: &mockAPBackend{
		fullMockBackend: newFullMockBackend(),
		apStatus: wifi.APStatus{Config: wifi.NormalizeAPConfig(wifi.APConfig{Enabled: true}),
			PortalURL: "http://192.168.50.1/portal", FailedSSID: "Home"},
	}}
}

func TestFirstSetupLeadsThroughThePages(t *testing.T) {
	mb := newSetupBackend()
	s := NewServer(mb, ":8080")
	open, h := s.Handler(), authed(s)
	goes := func(h http.Handler, path, want string) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if got := rec.Header().Get("Location"); got != want {
			t.Errorf("%s goes to %q (%d), want %q", path, got, rec.Code, want)
		}
	}
	goes(open, "/", "/setup")
	goes(open, "/setup", "/login")
	goes(open, "/api/setup", "")
	goes(h, "/login", "/setup")
	goes(h, "/dashboard", "/setup")
	goes(h, "/dashboard?settings", "")
	goes(h, "/setup", "")
	mb.apStatus.Active = true
	goes(open, "http://192.168.50.1/", "/portal")
	goes(open, "http://192.168.50.1/setup", "/login")
	if rec := call(open, http.MethodGet, "/api/setup", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("the station data without a login: %d", rec.Code)
	}
	if rec := call(open, http.MethodPost, "/api/setup", "{}"); rec.Code != http.StatusUnauthorized {
		t.Errorf("setup without a login: %d", rec.Code)
	}
	if rec := call(open, http.MethodPost, "/api/auth/login", `{"username":"admin","password":"`+testPassword+`"}`); !strings.Contains(rec.Body.String(), `"next":"/setup"`) {
		t.Errorf("login: %d %s", rec.Code, rec.Body)
	}

	var info struct {
		LocalURL string `json:"local_url"`
		Needed   bool   `json:"setup_needed"`
		Failed   string `json:"failed_ssid"`
	}
	if err := json.Unmarshal(call(open, http.MethodGet, "/api/wifi/portal/info", "").Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if !info.Needed || info.Failed != "Home" || !strings.HasSuffix(info.LocalURL, ".local:8080") {
		t.Errorf("%+v", info)
	}

	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/setup", strings.NewReader(body)))
		return rec
	}
	if rec := post(`{"callsign":"T3ST","dmr_id":1000001,"rx_frequency":436000000,"tx_frequency":436000000,"color_code":1}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "satellites") {
		t.Errorf("satellite band: %d %s", rec.Code, rec.Body)
	}
	if rec := post(`{"callsign":"T3ST","dmr_id":1000001,"rx_frequency":433450000,"tx_frequency":433450000,"color_code":2,"board":"x"}`); rec.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body)
	}
	want := SetupRequest{Board: "x", Station: config.Station{Callsign: "T3ST", DMRID: 1000001, RXFrequency: 433_450_000, TXFrequency: 433_450_000, ColorCode: 2}}
	if mb.saved != want {
		t.Errorf("saved %+v", mb.saved)
	}
	mb.apStatus.Active = false
	goes(open, "/", "")
	goes(h, "/setup", "/dashboard")
	goes(h, "/login", "/dashboard")
}

// Phones look for a captive portal on port 80 only.
func TestPortalOnItsOwnPort(t *testing.T) {
	free := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Skip(err)
		}
		defer l.Close()
		_, port, _ := net.SplitHostPort(l.Addr().String())
		return port
	}
	old := portalPort
	portalPort = free()
	t.Cleanup(func() { portalPort = old })

	mb := newSetupBackend()
	mb.apStatus.Active = true
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewServer(mb, "127.0.0.1:"+free()).Start(ctx) }()
	var page string
	for end := time.Now().Add(5 * time.Second); page == "" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if resp, err := http.Get("http://127.0.0.1:" + portalPort + "/portal"); err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			page = string(b)
		}
	}
	if !strings.Contains(page, "MonsDVM Wi-Fi Setup") {
		t.Errorf("no portal: %q", page)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the server does not end")
	}
	if c, err := net.Dial("tcp", "127.0.0.1:"+portalPort); err == nil {
		c.Close()
		t.Error("the portal's port stays open")
	}
}

func TestHostname(t *testing.T) {
	mb := newSetupBackend()
	s := NewServer(mb, ":8080")
	for _, c := range []struct {
		h    http.Handler
		name string
		want int
	}{{s.Handler(), "shack", 401}, {s.RemoteHandler(), "shack", 403}, {authed(s), "a b", 400}, {authed(s), "shack", 200}} {
		if rec := call(c.h, http.MethodPost, "/api/system/hostname", `{"hostname":"`+c.name+`"}`); rec.Code != c.want {
			t.Errorf("%q: %d %s, want %d", c.name, rec.Code, rec.Body, c.want)
		}
	}
}

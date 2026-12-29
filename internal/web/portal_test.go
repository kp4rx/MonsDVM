package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"monsdvm/internal/wifi"
)

type mockAPBackend struct {
	*fullMockBackend
	apStatus wifi.APStatus
}

func (m *mockAPBackend) WiFiAPStatus() wifi.APStatus {
	return m.apStatus
}

func (m *mockAPBackend) WiFiAPUpdateConfig(cfg wifi.APConfig) (wifi.APStatus, error) {
	norm := wifi.NormalizeAPConfig(cfg)
	if err := wifi.ValidateAPConfig(norm); err != nil {
		return wifi.APStatus{}, err
	}
	m.apStatus.Config = norm
	m.apStatus.PortalURL = "http://" + norm.IP + "/portal"
	return m.apStatus, nil
}

func (m *mockAPBackend) WiFiAPStart(_ context.Context) error {
	m.apStatus.Active = true
	return nil
}

func (m *mockAPBackend) WiFiAPStop(_ context.Context) error {
	m.apStatus.Active = false
	return nil
}

func (m *mockAPBackend) WiFiPortalScan(_ context.Context) []wifi.ScanResult {
	return m.wifiScan
}

func (m *mockAPBackend) WiFiPortalConnect(ctx context.Context, req wifi.AddNetworkRequest) error {
	return m.WiFiAddOrUpdate(ctx, req)
}

func TestCaptivePortalAndAPEndpoints(t *testing.T) {
	base := newFullMockBackend()
	apCfg := wifi.NormalizeAPConfig(wifi.APConfig{Enabled: true, Password: wifi.DefaultAPPassword})
	mb := &mockAPBackend{
		fullMockBackend: base,
		apStatus: wifi.APStatus{
			Config:    apCfg,
			Active:    false,
			PortalURL: "http://192.168.50.1/portal",
		},
	}
	srv := NewServer(mb, ":0")
	h := srv.Handler()

	// 1. Standby probe returns normal 204 / 200
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/generate_204", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 when AP inactive, got %d", rec.Code)
	}

	// 2. PUT /api/wifi/ap updates portal config
	body := `{"enabled":true,"ssid":"MyHotspot-AP","password":"secret123","channel":11,"ip":"192.168.60.1","timeout_sec":90,"retry_interval_sec":300}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/wifi/ap", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/wifi/ap failed: %d %s", rec.Code, rec.Body.String())
	}
	var got wifi.APStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal APStatus: %v", err)
	}
	if got.Config.SSID != "MyHotspot-AP" || got.Config.Channel != 11 || got.Config.IP != "192.168.60.1" {
		t.Fatalf("unexpected AP config: %+v", got.Config)
	}

	// 3. When AP is active, captive probes and foreign hosts redirect to /portal
	mb.apStatus.Active = true
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hotspot-detect.html", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "http://192.168.60.1/portal" {
		t.Fatalf("expected 302 redirect to portal, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	reqForeign := httptest.NewRequest(http.MethodGet, "http://captive.apple.com/", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqForeign)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "http://192.168.60.1/portal" {
		t.Fatalf("expected foreign host redirect, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// 4. GET /portal renders standalone setup HTML
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/portal", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "MonsDVM Wi-Fi Setup") {
		t.Fatalf("unexpected /portal response: %d", rec.Code)
	}

	// 5. POST /api/wifi/portal/connect saves credentials
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/wifi/portal/connect", strings.NewReader(`{"ssid":"HomeWiFi","psk":"password123"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/wifi/portal/connect failed: %d %s", rec.Code, rec.Body.String())
	}
}

package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/display"
	"monsdvm/internal/model"
	"monsdvm/internal/web"
)

func TestEngineEndToEndWithMockModemAndWeb(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.General.Callsign = "N0CALL"
	cfg.General.ID = 3110001
	cfg.General.Duplex = true
	cfg.DMR.ColorCode = 10
	cfg.DMR.DMRIdFile = ""
	cfg.Modem.RSSIMappingFile = ""
	cfg.Networks = nil // offline integration test

	cfg.Web.Password = "test-password"
	eng := New(cfg, Options{
		Version:    "test-1.0",
		MockModem:  true,
		DisableI2C: true,
		OLEDBus:    display.NopBus{},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := eng.Start(ctx); err != nil {
		t.Fatalf("Engine.Start failed: %v", err)
	}
	defer eng.Stop()

	time.Sleep(50 * time.Millisecond)

	// Verify status through the embedded web server
	srv := web.NewServer(eng, ":0")
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.SetBasicAuth("admin", "test-password")
		srv.Handler().ServeHTTP(w, r)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/public/status", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var status model.FullStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status JSON: %v", err)
	}
	if status.System.Callsign != "N0CALL" || !status.Modem.Connected {
		t.Fatalf("unexpected status: system=%+v modem=%+v", status.System, status.Modem)
	}

	// Verify OLED snapshot has rendered pixels
	fb := eng.OLEDSnapshot()
	nonZero := 0
	for _, b := range fb {
		if b != 0 {
			nonZero++
		}
	}
	if nonZero == 0 {
		t.Fatal("expected non-empty OLED framebuffer after engine startup")
	}

	// Verify Wi-Fi mock status endpoint through embedded web server
	wifiReq := httptest.NewRequest(http.MethodGet, "/api/wifi/status", nil)
	wifiRec := httptest.NewRecorder()
	handler.ServeHTTP(wifiRec, wifiReq)
	if wifiRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/wifi/status, got %d: %s", wifiRec.Code, wifiRec.Body.String())
	}

	// Verify Flasher status endpoint through embedded web server
	flReq := httptest.NewRequest(http.MethodGet, "/api/flasher/status", nil)
	flRec := httptest.NewRecorder()
	handler.ServeHTTP(flRec, flReq)
	if flRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/flasher/status, got %d: %s", flRec.Code, flRec.Body.String())
	}

	// Verify Hardware & Display presets endpoint
	hwReq := httptest.NewRequest(http.MethodGet, "/api/hardware/presets", nil)
	hwRec := httptest.NewRecorder()
	handler.ServeHTTP(hwRec, hwReq)
	if hwRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/hardware/presets, got %d: %s", hwRec.Code, hwRec.Body.String())
	}
	var hwResp web.HardwarePresetsResponse
	if err := json.Unmarshal(hwRec.Body.Bytes(), &hwResp); err != nil {
		t.Fatalf("decode hardware presets: %v", err)
	}
	if len(hwResp.Boards) < 40 || len(hwResp.Displays) < 6 {
		t.Fatalf("expected full Pi-Star/WPSD catalog, got %d boards and %d displays", len(hwResp.Boards), len(hwResp.Displays))
	}

	// Verify Auto-Detect endpoint in mock mode
	detReq := httptest.NewRequest(http.MethodPost, "/api/hardware/detect", nil)
	detRec := httptest.NewRecorder()
	handler.ServeHTTP(detRec, detReq)
	if detRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/hardware/detect, got %d: %s", detRec.Code, detRec.Body.String())
	}

	// Verify Applying a Simplex board with custom LCD override
	applyBody := []byte(`{"board_id":"mmdvmhshat","display_id":"oled-sh1106-130-rot","preserve_offsets":true}`)
	appReq := httptest.NewRequest(http.MethodPost, "/api/hardware/apply", bytes.NewReader(applyBody))
	appRec := httptest.NewRecorder()
	handler.ServeHTTP(appRec, appReq)
	if appRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/hardware/apply, got %d: %s", appRec.Code, appRec.Body.String())
	}
	updated := eng.Config()
	if updated.Modem.Hardware != "mmdvmhshat" || updated.General.Duplex || updated.DMR.Slot1 || !updated.DMR.Slot2 {
		t.Fatalf("expected simplex mmdvmhshat config, got duplex=%v slot1=%v slot2=%v hw=%q",
			updated.General.Duplex, updated.DMR.Slot1, updated.DMR.Slot2, updated.Modem.Hardware)
	}
	if updated.Info.TXFrequency != updated.Info.RXFrequency {
		t.Fatalf("expected simplex TX=RX freq sync, got RX=%d TX=%d", updated.Info.RXFrequency, updated.Info.TXFrequency)
	}
	if updated.OLED.Preset != "oled-sh1106-130-rot" || updated.OLED.Type != 6 || !updated.OLED.Rotate {
		t.Fatalf("expected custom SH1106 rotated OLED override, got %+v", updated.OLED)
	}
}

package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"monsdvm/internal/brandmeister"
	"monsdvm/internal/config"
	"monsdvm/internal/flasher"
	"monsdvm/internal/model"
	"monsdvm/internal/tgif"
	"monsdvm/internal/wifi"
)

// fullMockBackend embeds mockBackend and implements all four optional extension
// backend interfaces (BrandMeister, TGIF, Wi-Fi, STM32 Flasher).
type fullMockBackend struct {
	*mockBackend

	// BrandMeister state
	bmProfile        *brandmeister.Profile
	bmErr            error
	bmLinkedStatic   [][2]uint32
	bmDroppedStatic  [][2]uint32
	bmDroppedDynamic []uint8
	bmDroppedQSO     []uint8
	bmAddedFav       []struct {
		slot    uint8
		tg      uint32
		linkNow bool
	}
	bmRemovedFav []struct {
		slot    uint8
		tg      uint32
		dropNow bool
	}
	bmLinkedAllFavs    int
	bmDroppedAllStatic []bool

	// TGIF state
	tgifSession  *tgif.Session
	tgifErr      error
	tgifStatic   []string
	tgifLinked   [][2]uint32
	tgifUnlinked []uint8

	// Wi-Fi state
	wifiStatus    wifi.Status
	wifiScan      []wifi.ScanResult
	wifiSaved     []wifi.SavedNetwork
	wifiErr       error
	wifiAdded     []wifi.AddNetworkRequest
	wifiDeleted   []string
	wifiConnected []string
	wifiCountries []string

	// Flasher state
	flashStatus    FlashStatus
	flashResult    *flasher.Result
	flashErr       error
	lastFlashBytes []byte
	lastFlashReq   FlashRequest
}

func newFullMockBackend() *fullMockBackend {
	mb := newMockBackend()
	mb.status.System.FSMode = "alpine-ram-ro"
	mb.status.System.FSReadOnly = true

	return &fullMockBackend{
		mockBackend: mb,
		bmProfile: &brandmeister.Profile{
			DMRID:     310123401,
			HasAPIKey: true,
			Static: []brandmeister.Subscription{
				{Talkgroup: 3100, Slot: 2, Name: "USA Nationwide", Linked: true},
			},
			Dynamic: []brandmeister.Subscription{
				{Talkgroup: 91, Slot: 1, Name: "World-wide", Timeout: 540},
			},
			Favorites: []brandmeister.Subscription{
				{Talkgroup: 3100, Slot: 2, Name: "USA Nationwide", Linked: true},
				{Talkgroup: 91, Slot: 1, Name: "World-wide", Linked: false},
			},
		},
		tgifSession: &tgif.Session{
			DMRID:     310123401,
			Found:     true,
			Slot1TG:   31665,
			Slot1Name: "TGIF",
			Slot2TG:   4000,
			Slot2Name: "",
		},
		wifiStatus: wifi.Status{
			Interface:     "wlan0",
			Available:     true,
			Connected:     true,
			State:         "COMPLETED",
			SSID:          "ShackWiFi",
			BSSID:         "aa:bb:cc:dd:ee:ff",
			IPAddress:     "192.168.1.42",
			FreqMHz:       2437,
			Channel:       6,
			RSSIdBm:       -58,
			SignalPercent: 84,
			Country:       "US",
		},
		wifiScan: []wifi.ScanResult{
			{
				SSID:          "ShackWiFi",
				BSSID:         "aa:bb:cc:dd:ee:ff",
				FreqMHz:       2437,
				Channel:       6,
				RSSIdBm:       -58,
				SignalPercent: 84,
				Security:      "WPA2",
				Connected:     true,
			},
			{
				SSID:          "PortableHotspot",
				BSSID:         "11:22:33:44:55:66",
				FreqMHz:       5180,
				Channel:       36,
				RSSIdBm:       -67,
				SignalPercent: 66,
				Security:      "WPA3",
				Connected:     false,
			},
		},
		wifiSaved: []wifi.SavedNetwork{
			{Index: 0, SSID: "ShackWiFi", HasPSK: true, KeyMgmt: "WPA-PSK", Priority: 10},
			{Index: 1, SSID: "FieldDayOpen", HasPSK: false, KeyMgmt: "NONE", Priority: 1, Hidden: true},
		},
		flashStatus: FlashStatus{
			Available:        true,
			Mock:             true,
			ToolPath:         "/usr/bin/stm32flash",
			Port:             "/dev/ttyAMA0",
			Boot0Pin:         20,
			ResetPin:         21,
			AutoSwapPolarity: true,
			Flashing:         false,
			Progress: flasher.Progress{
				Stage:   "idle",
				Percent: 0,
				Message: "Ready",
			},
		},
		flashResult: &flasher.Result{
			BinaryPath:    "/usr/bin/stm32flash",
			BaseAddr:      0x08000000,
			Format:        "bin",
			ChipID:        0x0410,
			ChipName:      "STM32F103x8/B (Medium-density)",
			BootloaderVer: "2.2",
			BytesWritten:  65536,
			Verified:      true,
			Boot0PinUsed:  20,
			ResetPinUsed:  21,
		},
	}
}

// --- BrandMeisterBackend ---

func (f *fullMockBackend) BMProfile(_ context.Context) (*brandmeister.Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bmErr != nil {
		return nil, f.bmErr
	}
	return f.bmProfile, nil
}

func (f *fullMockBackend) BMLinkStatic(_ context.Context, slot uint8, tg uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bmErr != nil {
		return f.bmErr
	}
	if slot != 1 && slot != 2 {
		return brandmeister.ErrInvalidSlot
	}
	if tg == 0 {
		return brandmeister.ErrInvalidTG
	}
	f.bmLinkedStatic = append(f.bmLinkedStatic, [2]uint32{uint32(slot), tg})
	return nil
}

func (f *fullMockBackend) BMDropStatic(_ context.Context, slot uint8, tg uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bmErr != nil {
		return f.bmErr
	}
	f.bmDroppedStatic = append(f.bmDroppedStatic, [2]uint32{uint32(slot), tg})
	return nil
}

func (f *fullMockBackend) BMDropDynamic(_ context.Context, slot uint8) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bmErr != nil {
		return f.bmErr
	}
	if slot > 2 {
		return brandmeister.ErrInvalidSlot
	}
	f.bmDroppedDynamic = append(f.bmDroppedDynamic, slot)
	return nil
}

func (f *fullMockBackend) BMDropQSO(_ context.Context, slot uint8) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bmErr != nil {
		return f.bmErr
	}
	f.bmDroppedQSO = append(f.bmDroppedQSO, slot)
	return nil
}

func (f *fullMockBackend) BMAddFavorite(_ context.Context, slot uint8, tg uint32, linkNow bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bmErr != nil {
		return f.bmErr
	}
	f.bmAddedFav = append(f.bmAddedFav, struct {
		slot    uint8
		tg      uint32
		linkNow bool
	}{slot: slot, tg: tg, linkNow: linkNow})
	return nil
}

func (f *fullMockBackend) BMRemoveFavorite(_ context.Context, slot uint8, tg uint32, dropNow bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bmErr != nil {
		return f.bmErr
	}
	f.bmRemovedFav = append(f.bmRemovedFav, struct {
		slot    uint8
		tg      uint32
		dropNow bool
	}{slot: slot, tg: tg, dropNow: dropNow})
	return nil
}

func (f *fullMockBackend) BMLinkAllFavorites(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bmErr != nil {
		return f.bmErr
	}
	f.bmLinkedAllFavs++
	return nil
}

func (f *fullMockBackend) BMDropAllStatic(_ context.Context, clearFavorites bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bmErr != nil {
		return f.bmErr
	}
	f.bmDroppedAllStatic = append(f.bmDroppedAllStatic, clearFavorites)
	return nil
}

// --- TGIFBackend ---

func (f *fullMockBackend) TGIFSession(_ context.Context) (*tgif.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tgifErr != nil {
		return nil, f.tgifErr
	}
	return f.tgifSession, nil
}

func (f *fullMockBackend) TGIFStatic(_ context.Context, fresh bool) (*tgif.Static, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tgifStatic = append(f.tgifStatic, fmt.Sprint("get ", fresh))
	return &tgif.Static{DMRID: 1000001}, f.tgifErr
}

func (f *fullMockBackend) TGIFLinkStatic(_ context.Context, slot uint8, tg uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tgifStatic = append(f.tgifStatic, fmt.Sprint("link ", slot, " ", tg))
	return f.tgifErr
}

func (f *fullMockBackend) TGIFDropStatic(_ context.Context, slot uint8, tg uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tgifStatic = append(f.tgifStatic, fmt.Sprint("drop ", slot, " ", tg))
	return f.tgifErr
}

func (f *fullMockBackend) TGIFLink(_ context.Context, slot uint8, tg uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tgifErr != nil {
		return f.tgifErr
	}
	if slot != 1 && slot != 2 {
		return tgif.ErrInvalidSlot
	}
	if tg == 0 {
		return tgif.ErrInvalidTG
	}
	f.tgifLinked = append(f.tgifLinked, [2]uint32{uint32(slot), tg})
	return nil
}

func (f *fullMockBackend) TGIFUnlink(_ context.Context, slot uint8) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tgifErr != nil {
		return f.tgifErr
	}
	if slot != 1 && slot != 2 {
		return tgif.ErrInvalidSlot
	}
	f.tgifUnlinked = append(f.tgifUnlinked, slot)
	return nil
}

// --- WiFiBackend ---

func (f *fullMockBackend) WiFiStatus(_ context.Context) (wifi.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wifiErr != nil {
		return wifi.Status{}, f.wifiErr
	}
	return f.wifiStatus, nil
}

func (f *fullMockBackend) WiFiScan(_ context.Context) ([]wifi.ScanResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wifiErr != nil {
		return nil, f.wifiErr
	}
	return f.wifiScan, nil
}

func (f *fullMockBackend) WiFiSaved() ([]wifi.SavedNetwork, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wifiErr != nil {
		return nil, f.wifiErr
	}
	return f.wifiSaved, nil
}

func (f *fullMockBackend) WiFiAddOrUpdate(_ context.Context, req wifi.AddNetworkRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wifiErr != nil {
		return f.wifiErr
	}
	if strings.TrimSpace(req.SSID) == "" {
		return wifi.ErrInvalidSSID
	}
	f.wifiAdded = append(f.wifiAdded, req)
	return nil
}

func (f *fullMockBackend) WiFiDelete(_ context.Context, ssid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wifiErr != nil {
		return f.wifiErr
	}
	if ssid == "MissingNet" {
		return wifi.ErrNetworkNotFound
	}
	f.wifiDeleted = append(f.wifiDeleted, ssid)
	return nil
}

func (f *fullMockBackend) WiFiConnect(_ context.Context, ssid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wifiErr != nil {
		return f.wifiErr
	}
	if ssid == "MissingNet" {
		return wifi.ErrNetworkNotFound
	}
	f.wifiConnected = append(f.wifiConnected, ssid)
	return nil
}

func (f *fullMockBackend) WiFiSetCountry(_ context.Context, country string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wifiErr != nil {
		return f.wifiErr
	}
	if len(country) != 2 {
		return wifi.ErrInvalidCountry
	}
	f.wifiCountries = append(f.wifiCountries, strings.ToUpper(country))
	return nil
}

// --- FlasherBackend ---

func (f *fullMockBackend) FlashStatus() FlashStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.flashStatus
}

func (f *fullMockBackend) FlashModem(_ context.Context, imageBytes []byte, req FlashRequest) (*flasher.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastFlashBytes = append([]byte(nil), imageBytes...)
	f.lastFlashReq = req
	if f.flashErr != nil {
		return nil, f.flashErr
	}
	return f.flashResult, nil
}

func TestExtensionsNotImplementedOnBaseBackend(t *testing.T) {
	mb := newMockBackend()
	srv := NewServer(mb, ":0")
	h := authed(srv)

	paths := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/bm/profile"},
		{http.MethodGet, "/api/tgif/session"},
		{http.MethodGet, "/api/wifi/status"},
		{http.MethodGet, "/api/flasher/status"},
	}
	for _, tc := range paths {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("%s %s = %d, want 501", tc.method, tc.path, rec.Code)
		}
	}
}

func TestBrandMeisterEndpoints(t *testing.T) {
	fb := newFullMockBackend()
	srv := NewServer(fb, ":0")
	h := authed(srv)

	// GET /api/bm/profile
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/bm/profile", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/bm/profile = %d, want 200", rec.Code)
	}
	var prof brandmeister.Profile
	if err := json.Unmarshal(rec.Body.Bytes(), &prof); err != nil {
		t.Fatalf("decode profile: %v", err)
	}
	if prof.DMRID != 310123401 || !prof.HasAPIKey || len(prof.Static) != 1 || len(prof.Favorites) != 2 {
		t.Fatalf("unexpected BM profile: %+v", prof)
	}

	// POST /api/bm/static
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bm/static", strings.NewReader(`{"slot":2,"tg":3100}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/bm/static = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if len(fb.bmLinkedStatic) != 1 || fb.bmLinkedStatic[0] != [2]uint32{2, 3100} {
		t.Fatalf("unexpected linked static: %+v", fb.bmLinkedStatic)
	}

	// Invalid slot -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bm/static", strings.NewReader(`{"slot":9,"tg":3100}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/bm/static invalid slot = %d, want 400", rec.Code)
	}

	// Missing API key -> 428 Precondition Required
	fb.bmErr = brandmeister.ErrMissingAPIKey
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bm/static", strings.NewReader(`{"slot":2,"tg":3100}`)))
	if rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("POST /api/bm/static missing key = %d, want 428", rec.Code)
	}
	fb.bmErr = nil

	// DELETE /api/bm/static/{slot}/{tg}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/bm/static/2/3100", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/bm/static/2/3100 = %d, want 200", rec.Code)
	}
	if len(fb.bmDroppedStatic) != 1 || fb.bmDroppedStatic[0] != [2]uint32{2, 3100} {
		t.Fatalf("unexpected dropped static: %+v", fb.bmDroppedStatic)
	}

	// Bad path params -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/bm/static/bad/tg", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("DELETE /api/bm/static/bad/tg = %d, want 400", rec.Code)
	}

	// POST /api/bm/drop-dynamic (slot 0 = all)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bm/drop-dynamic", strings.NewReader(`{"slot":0}`)))
	if rec.Code != http.StatusOK || len(fb.bmDroppedDynamic) != 1 || fb.bmDroppedDynamic[0] != 0 {
		t.Fatalf("drop-dynamic failed: code=%d calls=%+v", rec.Code, fb.bmDroppedDynamic)
	}

	// POST /api/bm/drop-qso
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bm/drop-qso", strings.NewReader(`{"slot":1}`)))
	if rec.Code != http.StatusOK || len(fb.bmDroppedQSO) != 1 || fb.bmDroppedQSO[0] != 1 {
		t.Fatalf("drop-qso failed: code=%d calls=%+v", rec.Code, fb.bmDroppedQSO)
	}

	// POST /api/bm/favorites
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bm/favorites", strings.NewReader(`{"slot":1,"tg":91,"link_now":true}`)))
	if rec.Code != http.StatusOK || len(fb.bmAddedFav) != 1 || !fb.bmAddedFav[0].linkNow {
		t.Fatalf("add favorite failed: code=%d calls=%+v", rec.Code, fb.bmAddedFav)
	}

	// DELETE /api/bm/favorites/{slot}/{tg}?drop=1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/bm/favorites/1/91?drop=1", nil))
	if rec.Code != http.StatusOK || len(fb.bmRemovedFav) != 1 || !fb.bmRemovedFav[0].dropNow {
		t.Fatalf("remove favorite failed: code=%d calls=%+v", rec.Code, fb.bmRemovedFav)
	}

	// POST /api/bm/favorites/link-all
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bm/favorites/link-all", nil))
	if rec.Code != http.StatusOK || fb.bmLinkedAllFavs != 1 {
		t.Fatalf("link-all failed: code=%d count=%d", rec.Code, fb.bmLinkedAllFavs)
	}

	// POST /api/bm/static/drop-all
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bm/static/drop-all", strings.NewReader(`{"clear_favorites":true}`)))
	if rec.Code != http.StatusOK || len(fb.bmDroppedAllStatic) != 1 || !fb.bmDroppedAllStatic[0] {
		t.Fatalf("drop-all failed: code=%d calls=%+v", rec.Code, fb.bmDroppedAllStatic)
	}
}

func TestTGIFEndpoints(t *testing.T) {
	fb := newFullMockBackend()
	srv := NewServer(fb, ":0")
	h := authed(srv)

	// GET /api/tgif/session
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tgif/session", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tgif/session = %d, want 200", rec.Code)
	}
	var sess tgif.Session
	if err := json.Unmarshal(rec.Body.Bytes(), &sess); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if !sess.Found || sess.Slot1TG != 31665 || sess.Slot1Name != "TGIF" {
		t.Fatalf("unexpected TGIF session: %+v", sess)
	}

	// POST /api/tgif/link
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tgif/link", strings.NewReader(`{"slot":2,"tg":31665}`)))
	if rec.Code != http.StatusOK || len(fb.tgifLinked) != 1 || fb.tgifLinked[0] != [2]uint32{2, 31665} {
		t.Fatalf("POST /api/tgif/link failed: code=%d calls=%+v", rec.Code, fb.tgifLinked)
	}

	// Invalid slot -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tgif/link", strings.NewReader(`{"slot":3,"tg":31665}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/tgif/link invalid slot = %d, want 400", rec.Code)
	}

	// POST /api/tgif/unlink
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tgif/unlink", strings.NewReader(`{"slot":1}`)))
	if rec.Code != http.StatusOK || len(fb.tgifUnlinked) != 1 || fb.tgifUnlinked[0] != 1 {
		t.Fatalf("POST /api/tgif/unlink failed: code=%d calls=%+v", rec.Code, fb.tgifUnlinked)
	}
}

func TestWiFiEndpoints(t *testing.T) {
	fb := newFullMockBackend()
	srv := NewServer(fb, ":0")
	h := authed(srv)

	// GET /api/wifi/status
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/wifi/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/wifi/status = %d, want 200", rec.Code)
	}
	var st wifi.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode wifi status: %v", err)
	}
	if !st.Connected || st.SSID != "ShackWiFi" || st.SignalPercent != 84 {
		t.Fatalf("unexpected wifi status: %+v", st)
	}

	// GET /api/wifi/scan
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/wifi/scan", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/wifi/scan = %d, want 200", rec.Code)
	}
	var scanResp struct {
		Networks []wifi.ScanResult `json:"networks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &scanResp); err != nil || len(scanResp.Networks) != 2 {
		t.Fatalf("unexpected scan response: %s", rec.Body.String())
	}

	// GET /api/wifi/networks
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/wifi/networks", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/wifi/networks = %d, want 200", rec.Code)
	}
	var savedResp struct {
		Networks []wifi.SavedNetwork `json:"networks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &savedResp); err != nil || len(savedResp.Networks) != 2 {
		t.Fatalf("unexpected saved networks response: %s", rec.Body.String())
	}

	// POST /api/wifi/networks
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/wifi/networks", strings.NewReader(`{"ssid":"PortableHotspot","psk":"hamradio73","priority":5,"hidden":true}`)))
	if rec.Code != http.StatusOK || len(fb.wifiAdded) != 1 || fb.wifiAdded[0].SSID != "PortableHotspot" || !fb.wifiAdded[0].Hidden {
		t.Fatalf("POST /api/wifi/networks failed: code=%d added=%+v", rec.Code, fb.wifiAdded)
	}

	// Empty SSID -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/wifi/networks", strings.NewReader(`{"ssid":""}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST empty SSID = %d, want 400", rec.Code)
	}

	// POST /api/wifi/connect
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/wifi/connect", strings.NewReader(`{"ssid":"ShackWiFi"}`)))
	if rec.Code != http.StatusOK || len(fb.wifiConnected) != 1 || fb.wifiConnected[0] != "ShackWiFi" {
		t.Fatalf("POST /api/wifi/connect failed: code=%d calls=%+v", rec.Code, fb.wifiConnected)
	}

	// Connect unknown -> 404
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/wifi/connect", strings.NewReader(`{"ssid":"MissingNet"}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST /api/wifi/connect missing = %d, want 404", rec.Code)
	}

	// DELETE /api/wifi/networks/{ssid}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/wifi/networks/FieldDayOpen", nil))
	if rec.Code != http.StatusOK || len(fb.wifiDeleted) != 1 || fb.wifiDeleted[0] != "FieldDayOpen" {
		t.Fatalf("DELETE /api/wifi/networks failed: code=%d calls=%+v", rec.Code, fb.wifiDeleted)
	}

	// DELETE unknown -> 404
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/wifi/networks/MissingNet", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE missing SSID = %d, want 404", rec.Code)
	}

	// POST /api/wifi/country
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/wifi/country", strings.NewReader(`{"country":"gb"}`)))
	if rec.Code != http.StatusOK || len(fb.wifiCountries) != 1 || fb.wifiCountries[0] != "GB" {
		t.Fatalf("POST /api/wifi/country failed: code=%d calls=%+v", rec.Code, fb.wifiCountries)
	}

	// Invalid country -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/wifi/country", strings.NewReader(`{"country":"USA"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST invalid country = %d, want 400", rec.Code)
	}
}

func buildFirmwareMultipartRequest(t *testing.T, firmware []byte, fields map[string]string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if firmware != nil {
		fw, err := mw.CreateFormFile("firmware", "mmdvm_hs.bin")
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := fw.Write(firmware); err != nil {
			t.Fatalf("write form file: %v", err)
		}
	}
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("write field %s: %v", k, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/flasher/flash", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestFlasherEndpointsAndMultipartUpload(t *testing.T) {
	fb := newFullMockBackend()
	srv := NewServer(fb, ":0")
	h := authed(srv)

	// GET /api/flasher/status
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/flasher/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/flasher/status = %d, want 200", rec.Code)
	}
	var st FlashStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode flash status: %v", err)
	}
	if !st.Available || st.Boot0Pin != 20 || st.ResetPin != 21 || !st.AutoSwapPolarity {
		t.Fatalf("unexpected flash status: %+v", st)
	}

	// Missing firmware file -> 400
	req := buildFirmwareMultipartRequest(t, nil, map[string]string{"port": "/dev/ttyAMA0"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/flasher/flash without file = %d, want 400", rec.Code)
	}

	// Valid multipart upload with options
	fwPayload := []byte("STM32-FAKE-FIRMWARE-IMAGE-BYTES")
	req = buildFirmwareMultipartRequest(t, fwPayload, map[string]string{
		"port":               "/dev/ttyS0",
		"boot0_pin":          "20",
		"reset_pin":          "21",
		"auto_swap_polarity": "false",
		"verify":             "true",
		"unlock":             "true",
		"skip_vector_check":  "1",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/flasher/flash = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var res flasher.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode flash result: %v", err)
	}
	if res.ChipID != 0x0410 || !res.Verified || res.BytesWritten != 65536 {
		t.Fatalf("unexpected flash result: %+v", res)
	}
	if !bytes.Equal(fb.lastFlashBytes, fwPayload) {
		t.Fatalf("uploaded firmware bytes mismatch: got %q", fb.lastFlashBytes)
	}
	if fb.lastFlashReq.Port != "/dev/ttyS0" || fb.lastFlashReq.Boot0Pin != 20 || fb.lastFlashReq.ResetPin != 21 ||
		fb.lastFlashReq.AutoSwapPolarity || !fb.lastFlashReq.Verify || !fb.lastFlashReq.Unlock || !fb.lastFlashReq.SkipVectorCheck {
		t.Fatalf("unexpected parsed FlashRequest: %+v", fb.lastFlashReq)
	}

	// Backend error -> 500
	fb.flashErr = errors.New("stm32 bootloader timeout")
	req = buildFirmwareMultipartRequest(t, fwPayload, map[string]string{"port": "/dev/ttyAMA0"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /api/flasher/flash backend error = %d, want 500", rec.Code)
	}
}

func TestSSEFlashProgressDelivery(t *testing.T) {
	fb := newFullMockBackend()
	srv := NewServer(fb, ":0")
	srv.heartbeatInterval = 1 * time.Second
	srv.statusInterval = 0

	pr, pw := io.Pipe()
	rw := newSSEPipeWriter(pw)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer pw.Close()
		authed(srv).ServeHTTP(rw, req)
	}()

	reader := bufio.NewReader(pr)
	readSSE := func() (string, string, bool) {
		var evName, data string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return "", "", false
			}
			line = strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(line, ":") {
				continue
			}
			if line == "" {
				if evName != "" || data != "" {
					return evName, data, true
				}
				continue
			}
			if strings.HasPrefix(line, "event: ") {
				evName = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				data = strings.TrimPrefix(line, "data: ")
			}
		}
	}

	// Drain the initial status.
	ev1, data1, ok := readSSE()
	if !ok || ev1 != "status" || !strings.Contains(data1, `"fs_read_only":true`) || !strings.Contains(data1, `"alpine-ram-ro"`) {
		t.Fatalf("expected initial status with fs_read_only, got %q %q", ev1, data1)
	}

	// Publish live flash_progress events.
	stages := []flasher.Progress{
		{
			Stage:         "entering_bootloader",
			Percent:       5,
			Message:       "Entering STM32 bootloader",
			ChipID:        0x0410,
			ChipName:      "STM32F103x8/B",
			BootloaderVer: "2.2",
		},
		{
			Stage:         "writing",
			Percent:       64,
			Message:       "Writing flash memory...",
			ChipID:        0x0410,
			ChipName:      "STM32F103x8/B",
			BootloaderVer: "2.2",
			BytesWritten:  41943,
			TotalBytes:    65536,
		},
		{
			Stage:         "done",
			Percent:       100,
			Message:       "Flash verified and modem rebooted",
			ChipID:        0x0410,
			ChipName:      "STM32F103x8/B",
			BootloaderVer: "2.2",
			BytesWritten:  65536,
			TotalBytes:    65536,
		},
	}
	for _, p := range stages {
		fb.bus.Publish(model.Event{Type: "flash_progress", Data: p})
	}

	for _, want := range stages {
		ev, data, ok := readSSE()
		if !ok {
			t.Fatalf("SSE ended before receiving flash_progress stage %q", want.Stage)
		}
		if ev != "flash_progress" {
			t.Fatalf("expected event flash_progress, got %q (%s)", ev, data)
		}
		var got flasher.Progress
		if err := json.Unmarshal([]byte(data), &got); err != nil {
			t.Fatalf("unmarshal flash_progress: %v", err)
		}
		if got.Stage != want.Stage || got.Percent != want.Percent || got.ChipID != want.ChipID || got.BootloaderVer != want.BootloaderVer {
			t.Fatalf("flash_progress mismatch: got=%+v want=%+v", got, want)
		}
	}

	cancel()
	_ = pr.Close()
	<-done
}

func TestExtensionsBasicAuthAndSecretPreservation(t *testing.T) {
	fb := newFullMockBackend()
	fb.cfg.Web.Username = "admin"
	fb.cfg.Web.Password = "hamradio73"
	fb.cfg.Web.BrandMeisterKey = "bm-super-secret-api-v2-key-1234567890"
	fb.cfg.WiFi.Interface = "wlan0"
	fb.cfg.Flasher.Boot0Pin = 20
	fb.cfg.Flasher.ResetPin = 21

	srv := NewServer(fb, ":0")
	h := srv.Handler()

	// Protected extension endpoints reject unauthenticated requests with 401.
	protected := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/bm/static", `{"slot":2,"tg":3100}`},
		{http.MethodDelete, "/api/bm/static/2/3100", ""},
		{http.MethodPost, "/api/bm/drop-dynamic", `{"slot":0}`},
		{http.MethodPost, "/api/bm/drop-qso", `{"slot":1}`},
		{http.MethodPost, "/api/bm/favorites", `{"slot":2,"tg":3100,"link_now":true}`},
		{http.MethodDelete, "/api/bm/favorites/2/3100", ""},
		{http.MethodPost, "/api/bm/favorites/link-all", ""},
		{http.MethodPost, "/api/bm/static/drop-all", `{"clear_favorites":false}`},
		{http.MethodPost, "/api/tgif/link", `{"slot":1,"tg":31665}`},
		{http.MethodPost, "/api/tgif/unlink", `{"slot":1}`},
		{http.MethodGet, "/api/wifi/scan", ""},
		{http.MethodGet, "/api/wifi/networks", ""},
		{http.MethodPost, "/api/wifi/networks", `{"ssid":"TestNet","psk":"12345678"}`},
		{http.MethodDelete, "/api/wifi/networks/TestNet", ""},
		{http.MethodPost, "/api/wifi/connect", `{"ssid":"ShackWiFi"}`},
		{http.MethodPost, "/api/wifi/country", `{"country":"US"}`},
	}

	for _, tc := range protected {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without auth = %d, want 401", tc.method, tc.path, rec.Code)
		}

		// With valid Basic Auth -> 200
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.SetBasicAuth("admin", "hamradio73")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s with auth = %d (%s), want 200", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// POST /api/flasher/flash requires Basic Auth.
	unauthFlash := buildFirmwareMultipartRequest(t, []byte("BIN"), map[string]string{"port": "/dev/ttyAMA0"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, unauthFlash)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /api/flasher/flash without auth = %d, want 401", rec.Code)
	}

	authFlash := buildFirmwareMultipartRequest(t, []byte("BIN"), map[string]string{"port": "/dev/ttyAMA0"})
	authFlash.SetBasicAuth("admin", "hamradio73")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, authFlash)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/flasher/flash with auth = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// Verify GET /api/config?redact=1 redacts brandmeister_api_key and PUT preserves it.
	req := httptest.NewRequest(http.MethodGet, "/api/config?redact=1", nil)
	req.SetBasicAuth("admin", "hamradio73")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config?redact=1 = %d, want 200", rec.Code)
	}
	var redacted config.Config
	if err := json.Unmarshal(rec.Body.Bytes(), &redacted); err != nil {
		t.Fatalf("decode redacted config: %v", err)
	}
	if redacted.Web.BrandMeisterKey != redactedMask || redacted.Web.Password != redactedMask {
		t.Fatalf("expected redacted BM key & web password, got bm=%q pass=%q", redacted.Web.BrandMeisterKey, redacted.Web.Password)
	}

	// Update Wi-Fi & Flasher fields while submitting masked secrets -> secrets preserved.
	redacted.WiFi.Interface = "wlan1"
	redacted.Flasher.Boot0Pin = 18
	redacted.Flasher.ResetPin = 19
	body, _ := json.Marshal(redacted)
	req = httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(body))
	req.SetBasicAuth("admin", "hamradio73")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/config = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	saved := fb.Config()
	if saved.Web.BrandMeisterKey != "bm-super-secret-api-v2-key-1234567890" {
		t.Fatalf("BM API key was not preserved: got %q", saved.Web.BrandMeisterKey)
	}
	if saved.WiFi.Interface != "wlan1" || saved.Flasher.Boot0Pin != 18 || saved.Flasher.ResetPin != 19 {
		t.Fatalf("Wi-Fi/Flasher config not saved: wifi=%+v flasher=%+v", saved.WiFi, saved.Flasher)
	}
}

func TestEmbeddedDashboardIncludesNewPanels(t *testing.T) {
	fb := newFullMockBackend()
	srv := NewServer(fb, ":0")
	rec := httptest.NewRecorder()
	authed(srv).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	html := rec.Body.String()
	for _, marker := range []string{
		`id="fs-badge"`,
		`id="tab-selfcare"`,
		`id="panel-wifi"`,
		`id="panel-flasher"`,
		`id="bm-link-form"`,
		`id="tgif-link-form"`,
		`id="wifi-add-form"`,
		`id="flash-form"`,
		`id="lists-hosts-btn"`,
		`id="cfg-flasher-boot0"`,
		`id="cfg-flasher-reset"`,
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("index.html missing expected UI marker %s", marker)
		}
	}
}

func TestTGIFStaticRoutes(t *testing.T) {
	fb := newFullMockBackend()
	fb.cfg.Web.TGIFStaticToken = "tgif-secret"
	s := NewServer(fb, ":0")
	do := func(h http.Handler, method, path, body string, want int) string {
		t.Helper()
		rec := call(h, method, path, body)
		if rec.Code != want {
			t.Errorf("%s %s: %d %s, want %d", method, path, rec.Code, rec.Body, want)
		}
		return rec.Body.String()
	}
	for _, h := range []http.Handler{authed(s), s.RemoteHandler()} {
		fb.tgifStatic, fb.tgifErr = nil, nil
		do(h, "GET", "/api/tgif/static", "", 200)
		do(h, "GET", "/api/tgif/static?fresh=1", "", 200)
		do(h, "POST", "/api/tgif/static", `{"slot":2,"tg":31665}`, 200)
		do(h, "DELETE", "/api/tgif/static/2/31665", "", 200)
		do(h, "DELETE", "/api/tgif/static/2/x", "", 400)
		if got := strings.Join(fb.tgifStatic, ", "); got != "get false, get true, link 2 31665, drop 2 31665" {
			t.Error(got)
		}
		// 401 would send the user to the login page.
		for err, want := range map[error]int{tgif.ErrNoStaticToken: 428, &tgif.StaticError{Status: 401}: 502, &tgif.StaticError{Status: 403}: 502,
			&tgif.StaticError{Status: 409}: 502, &tgif.StaticError{Status: 422}: 400, tgif.ErrInvalidTG: 400} {
			fb.tgifErr = err
			do(h, "POST", "/api/tgif/static", `{"slot":2,"tg":9}`, want)
		}
		if b := do(h, "GET", "/api/config", "", 200); strings.Contains(b, "tgif-secret") || !strings.Contains(b, `"tgif_static_token":"`+redactedMask) {
			t.Error("the token is shown")
		}
	}
	do(s.Handler(), "GET", "/api/tgif/static", "", 401)
	cfg := *fb.cfg
	cfg.Web.TGIFStaticToken = redactedMask
	if err := restoreRedactedSecrets(&cfg, fb.cfg); err != nil || cfg.Web.TGIFStaticToken != "tgif-secret" {
		t.Errorf("the mask replaced the token: %q %v", cfg.Web.TGIFStaticToken, err)
	}
}

package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

type mockBackend struct {
	mu           sync.Mutex
	cfg          *config.Config
	status       model.FullStatus
	oled         [1024]byte
	logs         []model.LogEntry
	bus          *model.EventBus
	activeSubs   int
	unsubCount   int
	toggled      map[string]bool
	unlinked     []unlinkCall
	dmrIDUpdates int
	restarts     int
	powerActions []string
}

type unlinkCall struct {
	name string
	slot uint8
}

func newMockBackend() *mockBackend {
	cfg := config.DefaultConfig()
	cfg.General.Callsign = "W1AW"
	cfg.General.ID = 3101234
	cfg.DMR.ID = 310123401
	cfg.Web.BrandMeisterKey = "bm-secret-key"
	cfg.Web.Password = testPassword
	cfg.Networks = []config.NetworkConfig{
		{
			Name:     "BrandMeister",
			Enabled:  true,
			Address:  "3102.master.brandmeister.network",
			Port:     62031,
			Password: "super-secret-password",
		},
		{
			Name:     "TGIF",
			Enabled:  false,
			Address:  "tgif.network",
			Port:     62031,
			Password: "tgif-password",
		},
	}

	var oled [1024]byte
	for i := range oled {
		oled[i] = byte((i * 7) & 0xFF)
	}

	return &mockBackend{
		cfg:  cfg,
		oled: oled,
		bus:  model.NewEventBus(),
		toggled: map[string]bool{
			"BrandMeister": true,
			"TGIF":         false,
		},
		status: model.FullStatus{
			System: model.SystemStatus{
				Hostname:    "monsdvm-zero",
				Callsign:    "W1AW",
				DMRId:       310123401,
				Version:     "0.1.0",
				IPAddress:   "192.168.1.42",
				CPUTempC:    41.5,
				MemUsedMB:   48,
				MemTotalMB:  430,
				ProcMemMB:   11.2,
				UptimeSec:   3665,
				DMRIdCount:  265000,
				OLEDEnabled: true,
				OLEDType:    3,
			},
			Modem: model.ModemStatus{
				Connected: true,
				Port:      "/dev/ttyAMA0",
				Firmware:  "MMDVM_HS_Dual_Hat-v1.6.1",
				Mode:      "DMR",
				RXFreqHz:  439450000,
				TXFreqHz:  434450000,
				Duplex:    true,
				ColorCode: 1,
			},
			Slots: [2]model.SlotActivity{
				{Slot: 1, Active: false},
				{
					Slot:        2,
					Active:      true,
					Direction:   model.DirNet,
					SrcID:       3109999,
					SrcCallsign: "K1ABC",
					SrcName:     "Alice",
					DstID:       3100,
					FLCO:        "Group",
					Network:     "BrandMeister",
					BER:         0.4,
					DurationSec: 4.2,
				},
			},
			Networks: []model.NetworkStatus{
				{
					Name:      "BrandMeister",
					Address:   "3102.master.brandmeister.network",
					Port:      62031,
					Enabled:   true,
					State:     "connected",
					Connected: true,
					RTTMs:     21.4,
					TXFrames:  120,
					RXFrames:  450,
				},
			},
			LastHeard: []model.LastHeardEntry{
				{
					ID:          1,
					Timestamp:   time.Now().UTC(),
					Slot:        2,
					Direction:   model.DirNet,
					SrcID:       3109999,
					SrcCallsign: "K1ABC",
					DstID:       3100,
					FLCO:        "Group",
					Network:     "BrandMeister",
					DurationSec: 4.2,
					BERPercent:  0.4,
				},
			},
		},
		logs: []model.LogEntry{
			{Time: time.Now().UTC(), Level: "INFO", Source: "engine", Message: "MonsDVM started"},
			{Time: time.Now().UTC(), Level: "RF", Source: "dmr", Message: "TS2 voice header from K1ABC"},
			{Time: time.Now().UTC(), Level: "NET", Source: "bm", Message: "Logged into 3102"},
		},
	}
}

func (m *mockBackend) Status() model.FullStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

func (m *mockBackend) Config() *config.Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneConfig(m.cfg)
}

func (m *mockBackend) SaveConfig(cfg *config.Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg = cloneConfig(cfg)
	return nil
}

func (m *mockBackend) OLEDSnapshot() [1024]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.oled
}

func (m *mockBackend) RecentLogs(limit int) []model.LogEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 || limit >= len(m.logs) {
		out := make([]model.LogEntry, len(m.logs))
		copy(out, m.logs)
		return out
	}
	out := make([]model.LogEntry, limit)
	copy(out, m.logs[len(m.logs)-limit:])
	return out
}

func (m *mockBackend) Subscribe() (uint64, <-chan model.Event) {
	m.mu.Lock()
	m.activeSubs++
	m.mu.Unlock()
	return m.bus.Subscribe(32)
}

func (m *mockBackend) Unsubscribe(id uint64) {
	m.bus.Unsubscribe(id)
	m.mu.Lock()
	m.activeSubs--
	m.unsubCount++
	m.mu.Unlock()
}

func (m *mockBackend) SetNetworkEnabled(name string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.cfg.Networks {
		if m.cfg.Networks[i].Name == name {
			m.cfg.Networks[i].Enabled = enabled
			m.toggled[name] = enabled
			return nil
		}
	}
	return ErrNotFound
}

func (m *mockBackend) UnlinkNetwork(name string, slot uint8) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.cfg.Networks {
		if m.cfg.Networks[i].Name == name {
			m.unlinked = append(m.unlinked, unlinkCall{name: name, slot: slot})
			return nil
		}
	}
	return ErrNotFound
}

func (m *mockBackend) UpdateDMRIDs(ctx context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dmrIDUpdates++
	return 271234, nil
}

func (m *mockBackend) UpdateTGLists(context.Context) (int, error) { return 5228, nil }

func (m *mockBackend) RestartEngine() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.restarts++
	return nil
}

func (m *mockBackend) SystemPower(action string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.powerActions = append(m.powerActions, action)
	return nil
}

func TestStaticAndIndex(t *testing.T) {
	mb := newMockBackend()
	srv := NewServer(mb, ":0")
	h := authed(srv)

	// Root HTML
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET / content-type = %q, want text/html", ct)
	}
	if !strings.Contains(rec.Body.String(), "MonsDVM") {
		t.Fatalf("GET / body missing MonsDVM marker")
	}

	// Embedded CSS & JS
	for _, path := range []string{"/static/app.css", "/static/app.js"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
		}
		if rec.Body.Len() == 0 {
			t.Fatalf("GET %s returned empty body", path)
		}
	}

	// Unknown route -> 404
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/does-not-exist", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /does-not-exist status = %d, want 404", rec.Code)
	}
}

func TestStatusOLEDAndLogsEndpoints(t *testing.T) {
	mb := newMockBackend()
	srv := NewServer(mb, ":0")
	h := authed(srv)

	// GET /api/status
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/status = %d, want 200", rec.Code)
	}
	var st model.FullStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode /api/status: %v", err)
	}
	if st.System.Callsign != "W1AW" || !st.Modem.Duplex || st.Slots[1].SrcCallsign != "K1ABC" {
		t.Fatalf("unexpected status payload: %+v", st)
	}

	// GET /api/oled
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/oled", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/oled = %d, want 200", rec.Code)
	}
	var oledResp OLEDResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &oledResp); err != nil {
		t.Fatalf("decode /api/oled: %v", err)
	}
	if oledResp.Width != 128 || oledResp.Height != 64 {
		t.Fatalf("unexpected OLED dimensions %dx%d", oledResp.Width, oledResp.Height)
	}
	raw, err := base64.StdEncoding.DecodeString(oledResp.Framebuffer)
	if err != nil {
		t.Fatalf("base64 decode framebuffer: %v", err)
	}
	if len(raw) != 1024 || !bytes.Equal(raw, mb.oled[:]) {
		t.Fatalf("framebuffer mismatch: len=%d", len(raw))
	}

	// GET /api/logs?limit=2
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/logs?limit=2", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/logs = %d, want 200", rec.Code)
	}
	var logs []model.LogEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &logs); err != nil {
		t.Fatalf("decode /api/logs: %v", err)
	}
	if len(logs) != 2 || logs[1].Source != "bm" {
		t.Fatalf("unexpected logs: %+v", logs)
	}
}

func TestConfigGetRedactionAndPutValidation(t *testing.T) {
	mb := newMockBackend()
	srv := NewServer(mb, ":0")
	h := authed(srv)

	// GET /api/config is always redacted
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config = %d, want 200", rec.Code)
	}
	var full config.Config
	if err := json.Unmarshal(rec.Body.Bytes(), &full); err != nil {
		t.Fatalf("decode full config: %v", err)
	}
	if full.Networks[0].Password != redactedMask {
		t.Fatalf("expected redacted password, got %q", full.Networks[0].Password)
	}

	// Redacted GET /api/config?redact=1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/config?redact=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config?redact=1 = %d, want 200", rec.Code)
	}
	var redacted config.Config
	if err := json.Unmarshal(rec.Body.Bytes(), &redacted); err != nil {
		t.Fatalf("decode redacted config: %v", err)
	}
	if redacted.Networks[0].Password != redactedMask || redacted.Web.BrandMeisterKey != redactedMask {
		t.Fatalf("expected redacted secrets, got net=%q bm=%q", redacted.Networks[0].Password, redacted.Web.BrandMeisterKey)
	}
	// Ensure backend config was not mutated
	if mb.Config().Networks[0].Password != "super-secret-password" {
		t.Fatalf("redaction mutated backend config!")
	}

	// PUT /api/config with redacted mask preserves existing secret
	redacted.General.Callsign = "K2XYZ"
	redacted.DMR.ColorCode = 5
	body, _ := json.Marshal(redacted)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/config = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	saved := mb.Config()
	if saved.General.Callsign != "K2XYZ" || saved.DMR.ColorCode != 5 {
		t.Fatalf("saved config not updated: callsign=%q cc=%d", saved.General.Callsign, saved.DMR.ColorCode)
	}
	if saved.Networks[0].Password != "super-secret-password" {
		t.Fatalf("redacted secret was not preserved, got %q", saved.Networks[0].Password)
	}

	// PUT /api/config invalid ColorCode -> 400
	bad := mb.Config()
	bad.DMR.ColorCode = 22
	badBody, _ := json.Marshal(bad)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(badBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT invalid color code = %d, want 400", rec.Code)
	}

	// PUT /api/config empty callsign -> 400
	bad = mb.Config()
	bad.General.Callsign = "   "
	badBody, _ = json.Marshal(bad)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(badBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT empty callsign = %d, want 400", rec.Code)
	}
}

func TestNetworkActionsAndSystemEndpoints(t *testing.T) {
	mb := newMockBackend()
	srv := NewServer(mb, ":0")
	h := authed(srv)

	// Toggle network
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/networks/TGIF/toggle", strings.NewReader(`{"enabled":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("toggle TGIF = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if !mb.toggled["TGIF"] {
		t.Fatalf("expected TGIF to be enabled")
	}

	// Toggle unknown network -> 404
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/networks/Unknown/toggle", strings.NewReader(`{"enabled":false}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("toggle unknown = %d, want 404", rec.Code)
	}

	// Unlink TS2
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/networks/BrandMeister/unlink", strings.NewReader(`{"slot":2}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("unlink BrandMeister TS2 = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if len(mb.unlinked) != 1 || mb.unlinked[0].name != "BrandMeister" || mb.unlinked[0].slot != 2 {
		t.Fatalf("unexpected unlink calls: %+v", mb.unlinked)
	}

	// Unlink invalid slot -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/networks/BrandMeister/unlink", strings.NewReader(`{"slot":3}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unlink invalid slot = %d, want 400", rec.Code)
	}

	// Update DMR IDs
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/dmrids/update", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("update dmrids = %d, want 200", rec.Code)
	}
	var dmrResp struct {
		OK    bool `json:"ok"`
		Count int  `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &dmrResp)
	if !dmrResp.OK || dmrResp.Count != 271234 {
		t.Fatalf("unexpected dmrids response: %+v", dmrResp)
	}

	// Restart engine
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/system/restart", nil))
	if rec.Code != http.StatusOK || mb.restarts != 1 {
		t.Fatalf("restart engine failed: code=%d restarts=%d", rec.Code, mb.restarts)
	}

	// System power reboot & invalid action
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/system/power", strings.NewReader(`{"action":"reboot"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("power reboot = %d, want 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/system/power", strings.NewReader(`{"action":"explode"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("power invalid = %d, want 400", rec.Code)
	}
}

type ssePipeWriter struct {
	mu      sync.Mutex
	hdr     http.Header
	code    int
	wrote   chan struct{}
	once    sync.Once
	pw      *io.PipeWriter
	flushes int
}

func newSSEPipeWriter(pw *io.PipeWriter) *ssePipeWriter {
	return &ssePipeWriter{
		hdr:   make(http.Header),
		wrote: make(chan struct{}),
		pw:    pw,
	}
}

func (w *ssePipeWriter) Header() http.Header { return w.hdr }

func (w *ssePipeWriter) WriteHeader(statusCode int) {
	w.mu.Lock()
	if w.code == 0 {
		w.code = statusCode
	}
	w.mu.Unlock()
	w.once.Do(func() { close(w.wrote) })
}

func (w *ssePipeWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.pw.Write(p)
}

func (w *ssePipeWriter) Flush() {
	w.mu.Lock()
	w.flushes++
	w.mu.Unlock()
}

func TestSSEStreamingAndCleanDisconnect(t *testing.T) {
	mb := newMockBackend()
	srv := NewServer(mb, ":0")
	srv.heartbeatInterval = 40 * time.Millisecond
	srv.statusInterval = 0 // disable periodic status ticker to keep assertions deterministic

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
				return ":comment", line, true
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

	// 1. Expect initial status & oled events
	ev1, data1, ok := readSSE()
	if !ok || ev1 != "status" || !strings.Contains(data1, `"W1AW"`) {
		t.Fatalf("expected initial status event, got %q %q", ev1, data1)
	}
	<-rw.wrote
	rw.mu.Lock()
	statusCode := rw.code
	contentType := rw.hdr.Get("Content-Type")
	rw.mu.Unlock()
	if statusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", statusCode)
	}
	if !strings.HasPrefix(contentType, "text/event-stream") {
		t.Fatalf("SSE content-type = %q, want text/event-stream", contentType)
	}

	ev2, data2, ok := readSSE()
	if !ok || ev2 != "oled" || !strings.Contains(data2, `"framebuffer"`) {
		t.Fatalf("expected initial oled event, got %q %q", ev2, data2)
	}

	// 2. Publish live slot & raw [1024]byte oled events
	mb.bus.Publish(model.Event{
		Type: "slot",
		Data: model.SlotActivity{Slot: 1, Active: true, Direction: model.DirRF, SrcCallsign: "N0XYZ", DstID: 91},
	})
	var nextOLED [1024]byte
	nextOLED[0] = 0xAA
	mb.bus.Publish(model.Event{Type: "oled", Data: nextOLED})

	seenSlot := false
	seenOLED := false
	seenHB := false

	for !(seenSlot && seenOLED && seenHB) {
		ev, data, ok := readSSE()
		if !ok {
			t.Fatalf("SSE stream ended prematurely (slot=%v oled=%v hb=%v)", seenSlot, seenOLED, seenHB)
		}
		switch ev {
		case "slot":
			if strings.Contains(data, `"N0XYZ"`) {
				seenSlot = true
			}
		case "oled":
			var o OLEDResponse
			if err := json.Unmarshal([]byte(data), &o); err == nil && o.Width == 128 {
				raw, _ := base64.StdEncoding.DecodeString(o.Framebuffer)
				if len(raw) == 1024 && raw[0] == 0xAA {
					seenOLED = true
				}
			}
		case ":comment":
			if strings.Contains(data, "heartbeat") {
				seenHB = true
			}
		}
	}

	// 3. Disconnect and verify Unsubscribe is called cleanly
	cancel()
	_ = pr.Close()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatalf("SSE handler did not exit after disconnect")
	}

	mb.mu.Lock()
	subs := mb.activeSubs
	unsubs := mb.unsubCount
	mb.mu.Unlock()
	if subs != 0 || unsubs < 1 {
		t.Fatalf("expected clean unsubscribe after disconnect: active=%d unsubs=%d", subs, unsubs)
	}
}

func TestBasicAuthProtection(t *testing.T) {
	mb := newMockBackend()
	mb.cfg.Web.Username = "admin"
	mb.cfg.Web.Password = "hamradio73"

	srv := NewServer(mb, ":0")
	srv.loginDelay = 0
	h := srv.Handler()

	// Only the home page and its data are public
	for _, path := range []string{"/", "/api/public/status"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("public GET %s = %d, want 200", path, rec.Code)
		}
	}

	// Protected endpoints reject missing or wrong credentials with 401
	protected := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/config", ""},
		{http.MethodPut, "/api/config", `{}`},
		{http.MethodPost, "/api/networks/BrandMeister/toggle", `{"enabled":false}`},
		{http.MethodPost, "/api/networks/BrandMeister/unlink", `{"slot":1}`},
		{http.MethodPost, "/api/dmrids/update", ""},
		{http.MethodGet, "/api/lists", ""},
		{http.MethodPost, "/api/lists/refresh", ""},
		{http.MethodPost, "/api/system/restart", ""},
		{http.MethodPost, "/api/system/power", `{"action":"reboot"}`},
	}

	for _, tc := range protected {
		// No auth
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without auth = %d, want 401", tc.method, tc.path, rec.Code)
		}

		// Wrong password
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.SetBasicAuth("admin", "wrong")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s with wrong auth = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// Valid Basic Auth succeeds
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req.SetBasicAuth("admin", "hamradio73")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config with valid auth = %d, want 200", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/networks/BrandMeister/unlink", strings.NewReader(`{"slot":1}`))
	req.SetBasicAuth("admin", "hamradio73")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST unlink with valid auth = %d, want 200", rec.Code)
	}
}

type memAddr string

func (a memAddr) Network() string { return "pipe" }
func (a memAddr) String() string  { return string(a) }

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns:  make(chan net.Conn, 4),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return memAddr("pipe:in-memory") }

func (l *pipeListener) Dial() (net.Conn, error) {
	c1, c2 := net.Pipe()
	select {
	case l.conns <- c2:
		return c1, nil
	case <-l.closed:
		c1.Close()
		c2.Close()
		return nil, net.ErrClosed
	}
}

func TestServerServeAndGracefulShutdown(t *testing.T) {
	mb := newMockBackend()
	srv := NewServer(mb, ":0")
	ln := newPipeListener()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ctx, ln)
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return ln.Dial()
			},
		},
	}
	defer client.CloseIdleConnections()

	resp, err := client.Get("http://monsdvm.local/api/public/status")
	if err != nil {
		cancel()
		t.Fatalf("GET started server: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("GET started server status = %d, want 200", resp.StatusCode)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("server shutdown error: %v", err)
	}
}

package engine

import (
	"bytes"
	"context"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/display"
	"monsdvm/internal/modem"
	"monsdvm/internal/qr"
	"monsdvm/internal/web"
	"monsdvm/internal/wifi"
)

// watchedTransport counts everything that is written to the modem.
type watchedTransport struct {
	*modem.MockTransport
	writes atomic.Int32
}

func (w *watchedTransport) Write(p []byte) (int, error) {
	// Every stop says once more: transmitter off, idle.
	if bytes.Equal(p, modem.BuildDMRStartFrame(false)) || bytes.Equal(p, modem.BuildSetModeFrame(modem.ModeIdle)) {
		return len(p), nil
	}
	w.writes.Add(1)
	return w.MockTransport.Write(p)
}

func (w *watchedTransport) Close() error { return nil } // the next engine uses it again

func firstEngine(t *testing.T, cfg *config.Config, opts Options) *Engine {
	t.Helper()
	cfg.DMR.DMRIdFile, cfg.Modem.RSSIMappingFile = "", ""
	cfg.WiFi.APEnable = config.BoolPtr(false)
	opts.DisableI2C, opts.OLEDBus = true, display.NopBus{}
	opts.ConfigPath = filepath.Join(t.TempDir(), "monsdvm.json")
	e := New(cfg, opts)
	t.Cleanup(e.Stop)
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e
}

// Without callsign, ID and frequency nothing may go to the modem or to a network.
func TestSilentUntilSetUp(t *testing.T) {
	master, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer master.Close()
	var packets atomic.Int32
	go func() {
		for buf := make([]byte, 500); ; packets.Add(1) {
			if _, _, err := master.ReadFrom(buf); err != nil {
				return
			}
		}
	}()
	network := config.NetworkConfig{Name: "Test", Enabled: true, Address: "127.0.0.1", Port: master.LocalAddr().(*net.UDPAddr).Port, Password: "x"}

	blank, example, noFreq := config.FirstSetup(), config.DefaultConfig(), config.DefaultConfig()
	noFreq.General.Callsign, noFreq.General.ID = "T3ST", 1000001
	noFreq.Info.TXFrequency = 0
	for name, cfg := range map[string]*config.Config{"blank": blank, "examples": example, "no frequency": noFreq} {
		cfg.Networks = []config.NetworkConfig{network}
		cfg.Modes.YSF.Enable = true
		tr := &watchedTransport{MockTransport: modem.NewAutoMockTransport()}
		e := firstEngine(t, cfg, Options{ModemTx: tr})
		if !e.SetupStatus().Needed {
			t.Errorf("%s: no setup needed", name)
		}
		_ = e.SetNetworkEnabled("Test", false)
		_ = e.SetNetworkEnabled("Test", true)
		_ = e.UnlinkNetwork("Test", 1)
		if err := e.StartCalibration(); err == nil {
			t.Errorf("%s: calibration would transmit", name)
		}
		_ = e.RestartEngine()
		time.Sleep(1200 * time.Millisecond)
		if n := tr.writes.Load(); n != 0 {
			t.Errorf("%s: %d writes to the modem: % x", name, n, tr.WrittenBytes())
		}
		if n := packets.Load(); n != 0 {
			t.Errorf("%s: %d packets to the network", name, n)
		}
		if e.link.telemetry.Settings().Enable || e.updates.Notices() {
			t.Errorf("%s: telemetry is on", name)
		}
	}
}

func TestSetupStartsTheRadio(t *testing.T) {
	master, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer master.Close()
	cfg := config.FirstSetup()
	cfg.Networks = []config.NetworkConfig{{Name: "Test", Enabled: true, Address: "127.0.0.1", Port: master.LocalAddr().(*net.UDPAddr).Port, Password: "x"}}
	tr := &watchedTransport{MockTransport: modem.NewAutoMockTransport()}
	e := firstEngine(t, cfg, Options{ModemTx: tr})

	req := web.SetupRequest{Station: config.Station{Callsign: "t3st", DMRID: 1000001, RXFrequency: 439_450_000, TXFrequency: 434_450_000, ColorCode: 3}}
	if err := e.SaveSetup(req); err == nil || !strings.Contains(err.Error(), "board") {
		t.Errorf("without a board: %v", err)
	}
	req.Board = "no-such-board"
	if e.SaveSetup(req) == nil {
		t.Error("an unknown board was accepted")
	}
	req.Board = "lshsdualhatgpio"
	req.Callsign = "N0CALL"
	if e.SaveSetup(req) == nil || !e.SetupStatus().Needed || tr.writes.Load() != 0 {
		t.Error("the example callsign was accepted")
	}
	req.Callsign = "t3st"
	if err := e.SaveSetup(req); err != nil {
		t.Fatal(err)
	}
	if st := e.SetupStatus(); st.Needed || st.Station.Callsign != "T3ST" || st.Board != "lshsdualhatgpio" {
		t.Errorf("%+v", st)
	}
	waitFor(t, "the modem", connected(e))
	_ = master.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := master.ReadFrom(make([]byte, 500)); err != nil {
		t.Errorf("the network does not start: %v", err)
	}
	saved, err := config.LoadJSON(e.opts.ConfigPath)
	if err != nil || saved.SetupNeeded() || saved.Networks[0].ID != 1000001 || saved.DMR.ColorCode != 3 {
		t.Errorf("saved: %v %+v", err, saved)
	}
}

// Whoever sets up the hotspot through its own Wi-Fi must stay connected when the engine
// restarts for a new password or board.
func TestAccessPointSurvivesRestarts(t *testing.T) {
	e := firstEngine(t, config.FirstSetup(), Options{MockModem: true})
	if err := e.WiFiAPStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg := e.Config()
	cfg.Web.Password = "another-password"
	if err := e.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DetectHardware(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !e.WiFiAPStatus().Active {
		t.Error("the access point went off")
	}
	e.Stop()
	if e.WiFiAPStatus().Active {
		t.Error("the access point stays on after the end")
	}
}

func TestSetupInstructions(t *testing.T) {
	old := portalReadTime
	portalReadTime = time.Millisecond
	t.Cleanup(func() { portalReadTime = old })
	e := firstEngine(t, config.FirstSetup(), Options{MockModem: true})
	ctx := context.Background()
	if err := e.WiFiAPStart(ctx); err != nil {
		t.Fatal(err)
	}
	o, s := e.oledSetup(e.Config()), e.screenSetup(e.Config())
	if o == nil || o.Code != qr.WiFi("MonsDVM-Setup") || o.Lines[1] != "MonsDVM-Setup" || o.Lines[3] != "192.168.50.1/portal" {
		t.Errorf("small display: %+v", o)
	}
	if s == nil || len(s.Steps) != 3 || s.Steps[0].Code != qr.WiFi("MonsDVM-Setup") || s.Steps[1].Code != "http://192.168.50.1/portal" {
		t.Errorf("monitor: %+v", s)
	}

	// An access point with a password: neither the password nor a code that lacks it.
	ap := wifi.APConfig{Enabled: true, SSID: "MonsDVM-Setup", Password: "ap-secret-1"}
	if _, err := e.WiFiAPUpdateConfig(ap); err != nil {
		t.Fatal(err)
	}
	o, s = e.oledSetup(e.Config()), e.screenSetup(e.Config())
	if o.Code != "" || s.Steps[0].Code != "" || strings.Contains(s.Steps[0].Text, "secret") {
		t.Errorf("with a password: %+v %+v", o, s)
	}

	if err := e.WiFiPortalConnect(ctx, wifi.AddNetworkRequest{SSID: "Home", PSK: "12345678"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the access point to go off", func() bool { return !e.WiFiAPStatus().Active })
	if s = e.screenSetup(e.Config()); s == nil {
		t.Fatal("no instructions how to go on")
	}
	if lanAddress() != "" && (s.Steps[0].Value != "Home" || s.Steps[1].Code != webURL(e.Config(), lanAddress())) {
		t.Errorf("%+v", s)
	}

	cfg := e.Config()
	config.Station{Callsign: "T3ST", DMRID: 1000001, RXFrequency: 433_450_000, TXFrequency: 433_450_000}.Apply(cfg)
	if e.oledSetup(cfg) != nil || e.screenSetup(cfg) != nil {
		t.Error("instructions on a hotspot that is set up")
	}
}

func TestWebURL(t *testing.T) {
	for listen, want := range map[string]string{":80": "http://192.0.2.1", ":8080": "http://192.0.2.1:8080", "0.0.0.0:80": "http://192.0.2.1"} {
		cfg := config.DefaultConfig()
		cfg.Web.ListenAddr = listen
		if got := webURL(cfg, "192.0.2.1"); got != want {
			t.Errorf("%s: %s", listen, got)
		}
	}
}

type renamer struct {
	System
	names []string
}

func (r *renamer) SetHostname(name string) error { r.names = append(r.names, name); return nil }

func TestHostname(t *testing.T) {
	sys := &renamer{}
	e := New(config.FirstSetup(), Options{System: sys, ConfigPath: filepath.Join(t.TempDir(), "monsdvm.json")})
	for _, bad := range []string{"", "a b", "a\nb", "-x"} {
		if err := e.SetHostname(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := e.SetHostname(e.SetupStatus().Hostname); err != nil || len(sys.names) != 0 {
		t.Errorf("the same name: %v, %v", err, sys.names)
	}
	if err := e.SetHostname("Test-Shack"); err != nil || len(sys.names) != 1 || sys.names[0] != "test-shack" {
		t.Errorf("%v, %v", err, sys.names)
	}
}

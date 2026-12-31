package engine

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/display"
	"monsdvm/internal/modem"
	"monsdvm/internal/web"
)

// flakyTransport is a mock modem whose cable can be pulled.
type flakyTransport struct {
	*modem.MockTransport
	unplugged atomic.Bool
}

var errUnplugged = errors.New("unplugged")

func (f *flakyTransport) Read(p []byte) (int, error) {
	if f.unplugged.Load() {
		return 0, errUnplugged
	}
	return f.MockTransport.Read(p)
}

func (f *flakyTransport) Write(p []byte) (int, error) {
	if f.unplugged.Load() {
		return 0, errUnplugged
	}
	return f.MockTransport.Write(p)
}

func newTestEngine(t *testing.T, opts Options) *Engine {
	t.Helper()
	oldMin := modemRetryMin
	modemRetryMin = 20 * time.Millisecond
	cfg := config.DefaultConfig()
	cfg.General.Callsign, cfg.General.ID = "T3ST", 1000001 // it stays silent with the examples
	cfg.DMR.DMRIdFile = ""
	cfg.Modem.RSSIMappingFile = ""
	cfg.Networks = nil
	cfg.WiFi.APEnable = config.BoolPtr(false)
	opts.DisableI2C = true
	opts.OLEDBus = display.NopBus{}
	e := New(cfg, opts)
	t.Cleanup(func() {
		e.Stop()
		modemRetryMin = oldMin
	})
	return e
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func connected(e *Engine) func() bool {
	return func() bool { return e.Status().Modem.Connected }
}

func rfLoops() int {
	buf := make([]byte, 4<<20)
	return strings.Count(string(buf[:runtime.Stack(buf, true)]), "(*Engine).runRF(")
}

func TestModemAbsentAtBootIsPickedUp(t *testing.T) {
	tr := &flakyTransport{MockTransport: modem.NewAutoMockTransport()}
	tr.unplugged.Store(true)
	e := newTestEngine(t, Options{ModemTx: tr})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.Status().Modem.Connected {
		t.Fatal("connected without a modem")
	}
	tr.unplugged.Store(false)
	waitFor(t, "modem to connect", connected(e))
}

func TestUnpluggedModemRecoversWithoutFloodingLog(t *testing.T) {
	tr := &flakyTransport{MockTransport: modem.NewAutoMockTransport()}
	e := newTestEngine(t, Options{ModemTx: tr})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first connection", connected(e))
	before := len(e.RecentLogs(0))
	tr.unplugged.Store(true)
	waitFor(t, "disconnect", func() bool { return !e.Status().Modem.Connected })
	time.Sleep(500 * time.Millisecond)
	if n := len(e.RecentLogs(0)) - before; n > 5 {
		t.Errorf("%d log lines in 0.5 s of outage", n)
	}
	tr.unplugged.Store(false)
	waitFor(t, "reconnect", connected(e))
}

func TestParallelRestartsLeaveOneEngine(t *testing.T) {
	e := newTestEngine(t, Options{MockModem: true})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = e.RestartEngine() }()
	}
	wg.Wait()
	waitFor(t, "a running RF loop", func() bool { return rfLoops() > 0 })
	if n := rfLoops(); n != 1 {
		t.Fatalf("%d RF loops running, want 1", n)
	}
	e.Stop()
	if n := rfLoops(); n != 0 {
		t.Fatalf("%d RF loops left after Stop", n)
	}
}

func TestNothingRestartsEngineWhilePortIsHeld(t *testing.T) {
	e := newTestEngine(t, Options{MockModem: true, ConfigPath: filepath.Join(t.TempDir(), "c.json")})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := e.holdPort(); err != nil {
		t.Fatal(err)
	}
	if err := e.holdPort(); !errors.Is(err, ErrModemBusy) {
		t.Errorf("second holdPort = %v", err)
	}
	if err := e.RestartEngine(); !errors.Is(err, ErrModemBusy) {
		t.Errorf("RestartEngine = %v", err)
	}
	if err := e.SystemPower("reboot"); !errors.Is(err, ErrModemBusy) {
		t.Errorf("SystemPower = %v", err)
	}
	cfg := e.Config()
	cfg.DMR.ColorCode = 7
	if err := e.SaveConfig(cfg); err != nil {
		t.Errorf("SaveConfig = %v, want the change saved for later", err)
	}
	if rfLoops() != 0 {
		t.Fatal("engine running while the port is held")
	}
	e.releasePort()
	waitFor(t, "engine to resume", connected(e))
	if cc := e.Status().Modem.ColorCode; cc != 7 {
		t.Errorf("resumed with color code %d, want 7", cc)
	}
}

func TestStopDuringHoldIsNotUndone(t *testing.T) {
	e := newTestEngine(t, Options{MockModem: true})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := e.holdPort(); err != nil {
		t.Fatal(err)
	}
	e.Stop()
	e.releasePort()
	if rfLoops() != 0 {
		t.Fatal("engine restarted after shutdown")
	}
}

func TestFlashSurvivesBrowserDisconnect(t *testing.T) {
	e := newTestEngine(t, Options{MockModem: true})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.FlashModem(ctx, make([]byte, 2048), web.FlashRequest{SkipVectorCheck: true}); err != nil {
		t.Fatalf("flash aborted: %v", err)
	}
	waitFor(t, "engine to resume", connected(e))
}

func TestMonitorSettingsDoNotRestartRadio(t *testing.T) {
	e := newTestEngine(t, Options{MockModem: true, ConfigPath: filepath.Join(t.TempDir(), "c.json")})
	e.cfg.Networks = []config.NetworkConfig{{Name: "TGIF_Network"}} // not enabled
	e.cfg.Normalize()
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer e.Stop()
	radio := func() any { e.mu.RLock(); defer e.mu.RUnlock(); return e.modem }
	before := radio()

	cfg := e.Config()
	cfg.Screen.Enable, cfg.Screen.Theme = false, "light"
	if err := e.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if radio() != before {
		t.Error("a monitor setting restarted the radio")
	}
	if s := e.Config().Screen; s.Enable || s.Theme != "light" {
		t.Errorf("monitor settings not applied: %+v", s)
	}
	if saved, err := config.LoadJSON(e.opts.ConfigPath); err != nil || saved.Screen.Theme != "light" {
		t.Errorf("monitor settings not saved: %v", err)
	}

	cfg = e.Config()
	cfg.Networks[0].HidePrefix = true
	if err := e.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if radio() != before || !e.Config().Networks[0].HidePrefix {
		t.Error("hiding a prefix restarted the radio or was not applied")
	}
	if e.Status(); e.tgLists.WithoutPrefix("TGIF_Network", 1, 5000091, false) != 0 {
		t.Error("prefix hidden without a rule")
	}
	cfg = e.Config()
	cfg.Networks[0].TGRewrites = []config.RewriteRule{{FromSlot: 1, FromID: 5000001, ToSlot: 1, ToID: 1, Range: 999999}}
	if err := e.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if radio() == before {
		t.Error("a routing rule did not restart the radio")
	}
	if n := e.tgLists.WithoutPrefix("TGIF_Network", 1, 5000091, false); n != 91 {
		t.Errorf("TG 5000091 is shown as %d, want 91", n)
	}
	before = radio()

	// A setting that cannot be saved does not stay in use.
	path := e.opts.ConfigPath
	e.opts.ConfigPath = filepath.Join(path, "not-a-folder", "c.json")
	cfg = e.Config()
	cfg.Screen.Theme = "dark"
	if err := e.SaveConfig(cfg); err == nil || e.Config().Screen.Theme != "light" {
		t.Errorf("failed save: err = %v, theme %q", err, e.Config().Screen.Theme)
	}
	e.opts.ConfigPath = path

	cfg = e.Config()
	cfg.Screen.Theme, cfg.DMR.ColorCode = "dark", 9
	if err := e.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if radio() == before {
		t.Error("a radio setting did not restart the radio")
	}
}

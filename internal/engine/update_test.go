package engine

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
	"monsdvm/internal/mqtttest"
	"monsdvm/internal/release"
	"monsdvm/internal/securelink"
	"monsdvm/internal/update"
)

type updateRoot struct {
	update.Root
	replace func(modem bool) error
}

func (u *updateRoot) Usable() error                              { return nil }
func (u *updateRoot) Unpack(_ release.Signed, r io.Reader) error { _, err := io.ReadAll(r); return err }
func (u *updateRoot) Discard()                                   {}
func (u *updateRoot) Replace(modem bool) error                   { return u.replace(modem) }
func (u *updateRoot) OnTrial() (bool, bool)                      { return false, false }
func (u *updateRoot) Settle() error                              { return nil }
func (u *updateRoot) Offer() *release.Signed                     { return nil }
func (u *updateRoot) SaveOffer(*release.Signed) error            { return nil }
func (u *updateRoot) Last() *model.UpdateResult                  { return nil }

func TestUpdateFromTheEngine(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	defer func(k ed25519.PublicKey) { release.PublicKey = k }(release.PublicKey)
	release.PublicKey = pub
	signed, err := release.Sign(key, release.Manifest{Product: release.Product, Version: "0.9.1", Arch: release.Arch, Date: "2026-12-31",
		Size: 4, SHA256: strings.Repeat("ab", 32), GzSize: 4})
	must(t, err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/updates/latest.json" {
			json.NewEncoder(w).Encode(signed)
			return
		}
		io.WriteString(w, "PACK")
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "monsdvm.json")
	replaced := make(chan bool, 1)
	var e *Engine
	root := &updateRoot{replace: func(modem bool) error {
		if !modem || !e.portBusy() {
			t.Errorf("modem %v, radio held %v", modem, e.portBusy())
		}
		replaced <- true
		return errors.New("no")
	}}
	e = newTestEngine(t, Options{MockModem: true, ConfigPath: path, Version: "0.9", Updater: root})
	e.cfg.Update.Server = srv.URL
	must(t, e.Start(context.Background()))
	waitFor(t, "modem", connected(e))
	radio := func() any { e.mu.RLock(); defer e.mu.RUnlock(); return e.modem }
	before := radio()

	wantStatus(t, "nothing offered yet", e.InstallUpdate("0.9.1"), http.StatusConflict)
	_, events := e.Subscribe()
	must(t, e.CheckUpdate(context.Background()))
	if v := e.Status().System.UpdateVersion; v != "0.9.1" {
		t.Errorf("update_version %q", v)
	}
	waitFor(t, "event for the pages", func() bool {
		ev := <-events
		st, ok := ev.Data.(model.UpdateStatus)
		return ok && ev.Type == "update" && st.Available != nil
	})

	// Settings: checked, saved, and the radio keeps running.
	s := model.UpdateSettings{WaitIdle: true, Auto: true, Day: "daily", Time: "05:30", TimeZone: "Europe/Berlin"}
	must(t, e.SetUpdateSettings(s))
	bad := s
	bad.Time = "5"
	wantStatus(t, "bad time", e.SetUpdateSettings(bad), http.StatusBadRequest)
	if c := onDisk(t, path).Update; e.UpdateStatus().Settings != s || c.Day != "daily" || c.Server != srv.URL || radio() != before {
		t.Errorf("saved %+v, radio restarted %v", c, radio() != before)
	}

	// They belong to the hotspot, whatever the profile's file says.
	want := e.Config().Update
	p, err := e.CreateProfile("Other", "")
	must(t, err)
	file := config.ProfilePath(path, p.ID)
	c := onDisk(t, file)
	if c.Update != want {
		t.Errorf("new profile: %+v", c.Update)
	}
	c.Update = config.UpdateConfig{Day: "monday", Server: "https://other.example"}
	must(t, config.SaveJSON(file, c))
	must(t, e.ActivateProfile(p.ID))
	if e.Config().Update != want || onDisk(t, path).Update != want {
		t.Errorf("after switching: %+v", e.Config().Update)
	}

	// The radio is off while the program is replaced, and on again if that fails.
	waitFor(t, "modem", connected(e))
	must(t, e.InstallUpdate("0.9.1"))
	<-replaced
	waitFor(t, "radio", func() bool { return e.UpdateStatus().State == "idle" && !e.portBusy() && connected(e)() })
	if st := e.UpdateStatus(); st.Error != "no" {
		t.Errorf("%+v", st)
	}

	// Without an updater there is only a reason.
	e = newTestEngine(t, Options{MockModem: true, Version: "0.9"})
	if st := e.UpdateStatus(); st.Supported || st.Error == "" {
		t.Errorf("%+v", st)
	}
	wantStatus(t, "check", e.CheckUpdate(context.Background()), http.StatusConflict)
}

// An announcement on either connection makes the release known.
func TestAnnouncedUpdate(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	defer func(k ed25519.PublicKey) { release.PublicKey = k }(release.PublicKey)
	release.PublicKey = pub
	signed, err := release.Sign(key, release.Manifest{Product: release.Product, Version: "0.9.1", Arch: release.Arch, Date: "2026-12-31",
		Size: 4, SHA256: strings.Repeat("ab", 32), GzSize: 4})
	must(t, err)
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		json.NewEncoder(w).Encode(signed)
	}))
	defer srv.Close()
	const notice = `{"v":1,"version":"0.9.1"}`

	for _, over := range []string{"remote", "telemetry"} {
		asked.Store(0)
		b := mqtttest.New(t)
		b.Retain(securelink.UpdateTopic, notice)
		e := newTestEngine(t, Options{MockModem: true, ConfigPath: filepath.Join(t.TempDir(), "monsdvm.json"), Version: "0.9", Updater: &updateRoot{}})
		e.cfg.Update.Server = srv.URL
		e.cfg.Telemetry.Enable = false
		if e.UpdateStatus().Notices {
			t.Error("notices without a connection")
		}
		if over == "remote" {
			e.cfg.Remote = config.RemoteConfig{Enable: true, Key: securelink.NewSecret(), MQTTServer: config.MQTTServer{Server: b.Addr}}
		} else {
			e.cfg.Telemetry = config.TelemetryConfig{Enable: true, MQTTServer: config.MQTTServer{Server: b.Addr}}
		}
		if !e.UpdateStatus().Notices {
			t.Errorf("%s: no notices", over)
		}
		e.updates.NoticeDelay = 0
		ctx, cancel := context.WithCancel(context.Background())
		must(t, e.Start(ctx))
		e.StartUpdates(ctx, func() bool { return true })
		if over == "remote" {
			e.StartLink(ctx, http.NotFoundHandler())
		} else {
			e.link.telemetry.Notice([]byte(notice)) // the first report comes much later
		}
		waitFor(t, over, func() bool { return e.Status().System.UpdateVersion == "0.9.1" })
		if n := asked.Load(); n != 1 {
			t.Errorf("%s: %d requests", over, n)
		}
		cancel()
	}
}

func TestHealthOnTrial(t *testing.T) {
	e := newTestEngine(t, Options{MockModem: true})
	web := false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.StartUpdates(ctx, func() bool { return web })
	check := func(want string) {
		t.Helper()
		if err := e.updates.Healthy(true); err == nil && want != "" || err != nil && (want == "" || !strings.Contains(err.Error(), want)) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
	check("radio")
	must(t, e.Start(context.Background()))
	check("web")
	web = true
	waitFor(t, "modem", connected(e))
	check("")
	must(t, e.holdPort())
	if err := e.updates.Healthy(true); err != update.ErrModemHeld {
		t.Error(err)
	}
	e.releasePort()
}

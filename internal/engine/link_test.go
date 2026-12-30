package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"monsdvm/internal/config"
	"monsdvm/internal/mqtttest"
	"monsdvm/internal/securelink"
	"monsdvm/internal/web"
)

// From the settings page to a console's request and back, with a real engine,
// web API and MQTT connection.
func TestRemoteManagementEndToEnd(t *testing.T) {
	b := mqtttest.New(t)
	dir := t.TempDir()
	e := newTestEngine(t, Options{MockModem: true, ConfigPath: filepath.Join(dir, "monsdvm.json")})
	e.cfg.Web.Enable = false // works without the web interface
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	e.StartLink(ctx, web.NewServer(e, ":0").RemoteHandler())
	radio := func() any { e.mu.RLock(); defer e.mu.RUnlock(); return e.modem }
	before := radio()

	// Everything is off, and looking at the settings page writes nothing.
	if st := e.RemoteStatus(); st.State != "off" || st.PairingCode != "" || st.DeviceID == "" {
		t.Errorf("remote: %+v", st)
	}
	if st := e.TelemetryStatus(); config.DefaultMQTTServer == "" && (!st.Enabled || st.State != "off") {
		t.Errorf("telemetry: %+v", st)
	}
	if f, _ := os.ReadDir(dir); len(f) != 0 {
		t.Errorf("files written: %v", f)
	}

	cfg := e.Config()
	cfg.Remote = config.RemoteConfig{Enable: true, MQTTServer: config.MQTTServer{Server: b.Addr}}
	if err := e.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	b.Wait(t, "connection", func() bool { return e.RemoteStatus().State == "connected" })
	if radio() != before {
		t.Error("turning on remote management restarted the radio")
	}
	st := e.RemoteStatus()
	id, key, err := securelink.ParsePairingCode(st.PairingCode)
	if err != nil || id != st.DeviceID {
		t.Fatalf("pairing code %q: %v", st.PairingCode, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "device.json")); err != nil {
		t.Error(err)
	}

	link, _ := securelink.New(id, key)
	n := 0
	ask := func(method, path string, body any) (int, json.RawMessage) {
		t.Helper()
		var s struct{ Session string }
		m := b.Messages(securelink.StatusTopic(id))
		json.Unmarshal([]byte(m[len(m)-1].Payload), &s)
		n++
		req, _ := json.Marshal(map[string]any{"id": fmt.Sprint(n), "session": s.Session, "method": method, "path": path, "body": body})
		msg, _ := link.SealRequest(req)
		b.Publish(securelink.RequestTopic(id), msg)
		var r struct {
			ID     string
			Status int
			Body   json.RawMessage
		}
		b.Wait(t, method+" "+path, func() bool {
			for _, m := range b.Messages(securelink.ResponseTopic(id)) {
				if p, err := link.OpenResponse([]byte(m.Payload)); err == nil && json.Unmarshal(p, &r) == nil && r.ID == fmt.Sprint(n) {
					return true
				}
			}
			return false
		})
		return r.Status, r.Body
	}

	status, body := ask("GET", "/api/config", nil)
	var got map[string]any
	if json.Unmarshal(body, &got); status != 200 || got["general"] == nil {
		t.Fatalf("config: %d %.200s", status, body)
	}
	// A change that restarts the engine is answered, over the same connection.
	got["general"].(map[string]any)["callsign"] = "K1ABC"
	got["remote"] = map[string]any{"enable": false}
	if status, body = ask("PUT", "/api/config", got); status != 200 {
		t.Fatalf("PUT: %d %s", status, body)
	}
	if radio() == before {
		t.Error("the radio did not restart")
	}
	c := e.Config()
	if c.General.Callsign != "K1ABC" || !c.Remote.Enable || c.Remote.Key != key {
		t.Errorf("saved %q, remote %v", c.General.Callsign, c.Remote.Enable)
	}
	if l := len(b.Logins()); l != 1 {
		t.Errorf("%d logins: the connection did not survive the restart", l)
	}
	logs := ""
	for _, l := range e.RecentLogs(0) {
		logs += l.Message + "\n"
	}
	if !strings.Contains(logs, "Remote: PUT /api/config: 200") || strings.Contains(logs, key) || strings.Contains(logs, st.PairingCode) {
		t.Errorf("log:\n%s", logs)
	}

	// A new code, then off.
	before = radio()
	if err := e.NewRemoteKey(); err != nil {
		t.Fatal(err)
	}
	if e.RemoteStatus().PairingCode == st.PairingCode {
		t.Error("the code did not change")
	}
	cfg = e.Config()
	cfg.Remote.Enable = false
	if err := e.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	b.Wait(t, "disconnect", func() bool { return b.Clients() == 0 })
	if radio() != before {
		t.Error("remote settings restarted the radio")
	}
}

// Opting out must not wait for the SD card, and a failed save undoes nothing
// else than what it changed.
func TestOptOutTakesEffectBeforeSaving(t *testing.T) {
	dir := t.TempDir()
	e := newTestEngine(t, Options{MockModem: true, ConfigPath: filepath.Join(dir, "no", "monsdvm.json")})
	if err := os.WriteFile(filepath.Join(dir, "no"), nil, 0o600); err != nil { // saving fails
		t.Fatal(err)
	}
	old := e.cfg
	cfg := e.Config()
	cfg.Telemetry.Enable = false
	cfg.General.Callsign = "K1ABC"
	if err := e.SaveConfig(cfg); err == nil {
		t.Fatal("saved to a file that cannot exist")
	}
	if e.cfg != old || !e.Config().Telemetry.Enable {
		t.Error("the old settings are not back")
	}
}

func TestCounters(t *testing.T) {
	e := newTestEngine(t, Options{MockModem: true})
	e.logMin.Store(logRank("error"))
	e.logf("WARN", "x", "hidden")
	e.logf("ERROR", "x", "%v", errors.New("shown"))
	c := e.telemetryReport("").Counts
	if c.Warnings != 1 || c.Errors != 1 || c.CallsRF != 0 {
		t.Errorf("%+v", c)
	}
}

// A profile can have its own modem port and files. The owner may switch to
// them, a remote console may not.
func TestRemoteProfileChangesKeepPaths(t *testing.T) {
	e := newTestEngine(t, Options{MockModem: true, ConfigPath: filepath.Join(t.TempDir(), "monsdvm.json")})
	other := e.Config()
	other.Profile = config.ProfileInfo{ID: "other", Name: "Other"}
	other.General.Callsign, other.Modem.Port, other.OLED.I2CBus = "K1ABC", "/dev/other", "/dev/bus"
	other.Remote = config.RemoteConfig{Enable: true}
	if err := e.saveProfile(other); err != nil {
		t.Fatal(err)
	}
	if n := e.telemetryReport("").Profiles; n != 2 {
		t.Errorf("%d profiles counted, want 2", n)
	}
	own := e.Config()
	p, err := e.CreateProfileRemotely("Copy", "other")
	if err != nil {
		t.Fatal(err)
	}
	if c, err := e.loadProfile(p.ID); err != nil || c.Modem.Port != own.Modem.Port || c.General.Callsign != "K1ABC" {
		t.Errorf("copy: %+v, %v", c, err)
	}
	if err := e.ActivateProfileRemotely("other"); err != nil {
		t.Fatal(err)
	}
	c := e.Config()
	if c.General.Callsign != "K1ABC" || c.Modem.Port != own.Modem.Port || c.OLED.I2CBus != own.OLED.I2CBus || c.Remote != own.Remote {
		t.Errorf("after switching: port %q, bus %q, remote %+v", c.Modem.Port, c.OLED.I2CBus, c.Remote)
	}
}

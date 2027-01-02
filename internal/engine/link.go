package engine

import (
	"context"
	"net/http"
	"strings"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/device"
	"monsdvm/internal/model"
	"monsdvm/internal/remote"
	"monsdvm/internal/securelink"
	"monsdvm/internal/telemetry"
	"monsdvm/internal/web"
)

var _ web.LinkBackend = (*Engine)(nil)

// link holds telemetry and remote management. They keep running while the
// engine restarts.
type link struct {
	device    *device.Store
	telemetry *telemetry.Sender
	remote    *remote.Service
	counters  telemetry.Counters
}

func (e *Engine) initLink() {
	e.link.device = device.NewStore(e.opts.ConfigPath)
	e.link.telemetry = &telemetry.Sender{
		Settings: func() config.TelemetryConfig {
			e.mu.RLock()
			defer e.mu.RUnlock()
			t := e.cfg.Telemetry
			t.Enable = t.Enable && !e.needsSetup(e.cfg) // nothing is sent before the setup
			return t
		},
		Identity: e.link.device.Get,
		Report:   e.telemetryReport,
		Notice:   func(p []byte) { e.updates.Notice(p) },
		Logf:     func(level, format string, args ...any) { e.logf(level, "telemetry", format, args...) },
	}
	e.link.remote = &remote.Service{
		Settings: func() config.RemoteConfig {
			e.mu.RLock()
			defer e.mu.RUnlock()
			c := e.cfg.Remote
			c.Enable = c.Enable && !e.needsSetup(e.cfg)
			return c
		},
		Identity: e.link.device.Get,
		Notice:   func(p []byte) { e.updates.Notice(p) },
		Logf:     func(level, format string, args ...any) { e.logf(level, "remote", format, args...) },
	}
}

// StartLink starts telemetry and remote management, whose requests go to h.
// Call it once. Both stop when ctx ends.
func (e *Engine) StartLink(ctx context.Context, h http.Handler) {
	e.link.remote.Handler = h
	go e.link.telemetry.Run(ctx)
	go func() {
		if err := e.repairRemoteKey(); err != nil {
			e.logf("ERROR", "remote", "Remote: could not save a new pairing code: %v", err)
		}
		e.link.remote.Run(ctx)
	}()
}

// repairRemoteKey makes a pairing secret if the file was edited by hand and has
// none.
func (e *Engine) repairRemoteKey() error {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	if cfg := e.Config(); cfg.Remote.Enable && !validRemoteKey(cfg.Remote.Key) {
		return e.saveConfig(cfg)
	}
	return nil
}

// linkChanged makes telemetry, remote management and updates look at the
// configuration.
func (e *Engine) linkChanged() {
	e.updates.Changed()
	e.link.telemetry.Changed()
	e.link.remote.Changed()
}

// countCall counts a finished call for telemetry.
func (l *link) countCall(d model.CallDirection) {
	if d == model.DirRF {
		l.counters.CallsRF.Add(1)
	} else {
		l.counters.CallsNet.Add(1)
	}
}

// countLog counts problems, also those below the chosen log level.
func (l *link) countLog(rank int32) {
	switch rank {
	case 2:
		l.counters.Warnings.Add(1)
	case 3:
		l.counters.Errors.Add(1)
	}
}

func (e *Engine) telemetryReport(id string) telemetry.Report {
	e.mu.RLock()
	m, gw := e.modem, e.gateway
	e.mu.RUnlock()
	in := telemetry.Input{
		ID: id, Version: e.opts.Version, Config: e.Config(),
		Monitor:  strings.HasPrefix(e.screen.State(), "showing"),
		Profiles: len(e.profileIDs()),
		Counters: &e.link.counters,
	}
	if m != nil {
		in.Modem = m.Status()
	}
	if gw != nil {
		in.Networks = gw.Statuses()
	}
	if s := e.updates.Status().System; s != nil && s.Version != "original" {
		in.System = s.Version
	}
	return telemetry.Collect(in)
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (e *Engine) TelemetryStatus() web.TelemetryStatus {
	cfg := e.Config().Telemetry
	st := e.link.telemetry.Status()
	id, _ := e.link.device.Peek()
	out := web.TelemetryStatus{
		Enabled: cfg.Enable, Server: cfg.Address(), State: st.State, LastSent: timeOrNil(st.LastSent),
		LastError: st.LastError, DeviceID: id.ID, Preview: e.telemetryReport(id.ID),
	}
	if !cfg.Enable || out.Server == "" {
		out.State = "off"
	}
	return out
}

func (e *Engine) RemoteStatus() web.RemoteStatus {
	cfg := e.Config().Remote
	st := e.link.remote.Status()
	id, _ := e.link.device.Peek()
	out := web.RemoteStatus{
		Enabled: cfg.Enable, Server: cfg.Address(), State: st.State, Error: st.Error,
		DeviceID: id.ID, LastRequest: timeOrNil(st.LastRequest),
	}
	if !cfg.Enable {
		out.State, out.Error = "off", ""
	}
	if validRemoteKey(cfg.Key) {
		out.PairingCode, _ = securelink.PairingCode(id.ID, cfg.Key)
	}
	return out
}

// NewRemoteKey replaces the pairing secret, which locks out all consoles.
func (e *Engine) NewRemoteKey() error {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	cfg := e.Config()
	cfg.Remote.Key = securelink.NewSecret()
	if err := e.saveConfig(cfg); err != nil {
		return err
	}
	e.logf("INFO", "remote", "Remote: made a new pairing code; consoles with the old one are locked out")
	return nil
}

func validRemoteKey(key string) bool {
	_, err := securelink.PairingCode(strings.Repeat("0", 2*securelink.IDLen), key)
	return err == nil
}

// ensureRemoteKey makes a pairing secret when remote management is turned on.
func ensureRemoteKey(cfg *config.Config) {
	if cfg.Remote.Enable && !validRemoteKey(cfg.Remote.Key) {
		cfg.Remote.Key = securelink.NewSecret()
	}
}

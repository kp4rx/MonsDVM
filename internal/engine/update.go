package engine

import (
	"context"
	"errors"
	"net/http"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
	"monsdvm/internal/sysinfo"
	"monsdvm/internal/update"
	"monsdvm/internal/web"
)

var _ web.UpdateBackend = (*Engine)(nil)

func (e *Engine) initUpdates() {
	e.updates = &update.Manager{
		Root:    e.opts.Updater,
		System:  e.opts.Alpine,
		Version: e.opts.Version,
		Settings: func() config.UpdateConfig {
			e.mu.RLock()
			defer e.mu.RUnlock()
			return e.cfg.Update
		},
		Idle: func() bool { return !e.callActive() },
		Held: e.portBusy,
		Notices: func() bool {
			e.mu.RLock()
			defer e.mu.RUnlock()
			t, r := e.cfg.Telemetry, e.cfg.Remote
			return !e.needsSetup(e.cfg) && (t.Enable && t.Address() != "" || r.Enable && r.Address() != "")
		},
		NoticeDelay: 20 * time.Second,
		Online:      e.online,
		Connected:   e.modemConnected,
		Hold: func() error {
			if e.holdPort() != nil {
				return update.ErrModemHeld
			}
			return nil
		},
		Release:  e.releasePort,
		OnChange: e.updateChanged,
		Logf:     func(level, format string, args ...any) { e.logf(level, "update", format, args...) },
	}
}

// StartUpdates installs announced updates from now on, until ctx ends. If this version is
// on trial, webOK decides together with the radio whether it is kept.
func (e *Engine) StartUpdates(ctx context.Context, webOK func() bool) {
	e.updates.Healthy = func(modem bool) error {
		e.mu.RLock()
		started := e.started
		e.mu.RUnlock()
		switch {
		case e.portBusy():
			return update.ErrModemHeld
		case !started:
			return errors.New("the radio part does not run")
		case !webOK():
			return errors.New("the web interface does not run")
		case modem && !e.modemConnected():
			return errors.New("the modem does not answer")
		}
		return nil
	}
	go e.updates.Run(ctx)
}

// updateChanged tells the open pages and the display.
func (e *Engine) updateChanged() {
	e.bus.Publish(model.Event{Type: "update", Data: e.UpdateStatus()})
	e.mu.RLock()
	oled := e.oled
	e.mu.RUnlock()
	if oled != nil {
		oled.SetUpdate(e.updates.Available())
	}
}

// online reports whether the hotspot is in a network. Its own setup Wi-Fi does not count.
func (e *Engine) online() bool {
	ip := sysinfo.Collect().IPAddress
	return !e.wifiAPController().Status().Active && ip != "" && ip != "127.0.0.1"
}

func (e *Engine) portBusy() bool {
	e.lifeMu.Lock()
	defer e.lifeMu.Unlock()
	return e.portHeld
}

func (e *Engine) modemConnected() bool {
	e.mu.RLock()
	m := e.modem
	e.mu.RUnlock()
	return m != nil && m.Status().Connected
}

// callActive reports a call on any timeslot, from a radio or a network.
func (e *Engine) callActive() bool {
	e.mu.RLock()
	ctrl, modes := e.dmrCtrl, e.modes
	e.mu.RUnlock()
	var slots [2]model.SlotActivity
	if ctrl != nil {
		slots = ctrl.Slots()
	}
	if modes != nil {
		modes.calls.apply(&slots, nil)
	}
	return slots[0].Active || slots[1].Active
}

func (e *Engine) UpdateStatus() model.UpdateStatus { return e.updates.Status() }

func (e *Engine) CheckUpdate(ctx context.Context) error {
	if st := e.updates.Status(); !st.Supported {
		return refuse(http.StatusConflict, "%s", st.Error)
	}
	if err := e.updates.Check(ctx); err != nil {
		return refuse(http.StatusBadGateway, "%v", err)
	}
	return nil
}

func (e *Engine) InstallUpdate(version string) error {
	if err := e.updates.Install(version); err != nil {
		return refuse(http.StatusConflict, "%v", err)
	}
	return nil
}

func (e *Engine) InstallSystem(version string) error {
	if err := e.updates.InstallSystem(version); err != nil {
		return refuse(http.StatusConflict, "%v", err)
	}
	return nil
}

// SetUpdateSettings does not restart the radio.
func (e *Engine) SetUpdateSettings(s model.UpdateSettings) error {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	cfg := e.Config()
	u := &cfg.Update
	u.Auto, u.Day, u.Time, u.TimeZone, u.WaitIdle = s.Auto, s.Day, s.Time, s.TimeZone, s.WaitIdle
	if err := u.Validate(); err != nil {
		return refuse(http.StatusBadRequest, "%v", err)
	}
	return e.saveConfig(cfg)
}

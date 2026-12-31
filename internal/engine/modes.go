package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/hosts"
	"monsdvm/internal/mode"
	"monsdvm/internal/model"
	"monsdvm/internal/modem"
	"monsdvm/internal/rssi"
)

// nxdnIDURL is RadioID's list of NXDN IDs, in the format of its DMR list.
const nxdnIDURL = "https://radioid.net/static/nxdn.csv"

// modeKeys are the names of the modes in the settings and the API.
var modeKeys = map[mode.ID]string{
	mode.DStar: "dstar", mode.YSF: "ysf", mode.P25: "p25", mode.NXDN: "nxdn", mode.M17: "m17", mode.POCSAG: "pocsag",
}

// enabledModes names the modes that are turned on, for the displays.
func enabledModes(cfg *config.Config) []string {
	var out []string
	for _, id := range modem.EnabledModes(cfg) {
		out = append(out, id.String())
	}
	return out
}

// modeSet is what runs while a mode other than DMR is on.
type modeSet struct {
	arb   *arbiter
	calls *callLog
}

// newModes creates the enabled modes, or returns nil if there is only DMR.
func (e *Engine) newModes(cfg *config.Config, m *modem.Modem, gate *dmrGate, rssiMap *rssi.Interpolator, calls *callLog) *modeSet {
	if !cfg.Modes.Any() {
		return nil
	}
	a := &arbiter{
		m: m, gate: gate, logf: e.logf,
		rfHang:  time.Duration(cfg.Modes.RFHang) * time.Second,
		netHang: time.Duration(cfg.Modes.NetHang) * time.Second,
	}
	for _, id := range modem.EnabledModes(cfg) {
		create := modeHandlers[id]
		if create == nil {
			continue
		}
		source := modeKeys[id]
		a.handlers = append(a.handlers, create(mode.Deps{
			Config:   cfg,
			Report:   calls.report,
			Logf:     func(level, format string, args ...any) { e.logf(level, source, format, args...) },
			RSSI:     rssiMap.Interpolate,
			Find:     e.hosts.Find,
			List:     e.hosts.List,
			Callsign: calls.callsign,
		}))
	}
	return &modeSet{arb: a, calls: calls}
}

func (s *modeSet) start(ctx context.Context, logf func(level, source, format string, args ...any)) {
	for _, h := range s.arb.handlers {
		if err := h.Start(ctx); err != nil {
			logf("ERROR", modeKeys[h.ID()], "Could not start: %v", err)
		} else {
			logf("INFO", modeKeys[h.ID()], "%s started", h.ID())
		}
	}
}

func (s *modeSet) stop() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, h := range s.arb.handlers {
			h.Stop()
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

// modeStatuses describes the enabled modes other than DMR.
func modeStatuses(s *modeSet, m *modem.Modem) []model.ModeStatus {
	if s == nil {
		return nil
	}
	missing := map[mode.ID]bool{}
	for _, id := range m.Unsupported() {
		missing[id] = true
	}
	out := make([]model.ModeStatus, 0, len(s.arb.handlers))
	for _, h := range s.arb.handlers {
		st := h.Status()
		out = append(out, model.ModeStatus{
			Mode: h.ID().String(), Key: modeKeys[h.ID()], Supported: !missing[h.ID()],
			Target: st.Target, Name: st.Name, Connected: st.Connected, Detail: st.Detail,
		})
	}
	return out
}

// ErrModeOff is returned for a mode that is not enabled.
var ErrModeOff = errors.New("this mode is not enabled")

// LinkMode connects a mode to a reflector until the next start, "" to disconnect.
func (e *Engine) LinkMode(key, target string) error {
	e.mu.RLock()
	set := e.modes
	e.mu.RUnlock()
	if set != nil {
		for _, h := range set.arb.handlers {
			if modeKeys[h.ID()] == key {
				if err := h.Link(strings.TrimSpace(target)); err != nil {
					return err
				}
				e.logf("INFO", key, "Link requested on the dashboard: %q", target)
				return nil
			}
		}
	}
	return ErrModeOff
}

// Pages returns the pager messages sent since the start, newest first.
func (e *Engine) Pages() []model.Page {
	e.mu.RLock()
	set := e.modes
	e.mu.RUnlock()
	if set == nil {
		return []model.Page{}
	}
	return set.calls.sentPages()
}

// Reflectors returns a list and its state. If refresh is set, it is downloaded first.
func (e *Engine) Reflectors(ctx context.Context, kind string, refresh bool) ([]mode.Reflector, hosts.ListStatus, error) {
	k := mode.Kind(kind)
	known := false
	for _, x := range hosts.Kinds() {
		known = known || x == k
	}
	if !known {
		return nil, hosts.ListStatus{}, fmt.Errorf("unknown list %q", kind)
	}
	var err error
	if refresh {
		err = e.hosts.Refresh(ctx, k)
	}
	return e.hosts.List(k), e.hosts.Status(k), err
}

// Lists returns the state of all lists of reflectors and servers that are in use.
func (e *Engine) Lists() []hosts.ListStatus {
	out := []hosts.ListStatus{}
	for _, k := range hosts.Wanted(e.Config()) {
		out = append(out, e.hosts.Status(k))
	}
	return out
}

// RefreshLists asks the console for all lists in use.
func (e *Engine) RefreshLists(ctx context.Context) ([]hosts.ListStatus, error) {
	err := e.hosts.Refresh(ctx, hosts.Wanted(e.Config())...)
	return e.Lists(), err
}

// modeFile returns the path of a data file next to the DMR ID list.
func modeFile(cfg *config.Config, name string) string {
	if cfg.DMR.DMRIdFile == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(cfg.DMR.DMRIdFile), name)
}

// callCard returns the card that shows calls of modes without timeslots.
func callCard(cfg *config.Config) uint8 {
	if !cfg.General.Duplex && cfg.DMR.Slot2 && !cfg.DMR.Slot1 {
		return 2
	}
	return 1
}

// linkDefaults links the modes whose reflector could not be found at the start,
// because it is not in the built-in list and the first download had not ended yet.
func (e *Engine) linkDefaults(k mode.Kind) {
	e.mu.RLock()
	set, md := e.modes, e.cfg.Modes
	e.mu.RUnlock()
	if set == nil {
		return
	}
	number := func(n uint16) string {
		if n == 0 {
			return ""
		}
		return strconv.Itoa(int(n))
	}
	for _, h := range set.arb.handlers {
		target := ""
		switch h.ID() {
		case mode.DStar:
			if k == mode.KindREF || k == mode.KindXRF || k == mode.KindDCS || k == mode.KindXLX {
				target = md.DStar.Reflector
			}
		case mode.YSF:
			if k == mode.KindYSF || k == mode.KindFCS {
				target = md.YSF.Reflector
			}
		case mode.P25:
			if k == mode.KindP25 {
				target = number(md.P25.Talkgroup)
			}
		case mode.NXDN:
			if k == mode.KindNXDN {
				target = number(md.NXDN.Talkgroup)
			}
		case mode.M17:
			if k == mode.KindM17 {
				target = md.M17.Reflector
			}
		}
		if target == "" || h.Status().Target != "" {
			continue
		}
		if err := h.Link(target); err != nil {
			e.logf("WARN", modeKeys[h.ID()], "Could not link to %s: %v", target, err)
		}
	}
}

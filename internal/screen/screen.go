// Package screen shows the public home page on a monitor connected to the
// hotspot (HDMI), without a desktop or browser. It uses the kernel's DRM/KMS
// interface, draws everything itself, and never blocks the rest of MonsDVM.
package screen

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"monsdvm/internal/model"
)

var (
	errNoHardware = errors.New("no graphics driver")
	errNoMonitor  = errors.New("no monitor connected")
)

// maxPixels limits the picture to about 720p: monitors scale it up, and
// drawing more is slow on a Pi Zero and takes memory from the hotspot.
const maxPixels = 1280 * 800

// drmMode is struct drm_mode_modeinfo.
type drmMode struct {
	clock                                       uint32
	width, hsyncStart, hsyncEnd, htotal, hskew  uint16
	height, vsyncStart, vsyncEnd, vtotal, vscan uint16
	refresh, flags, typ                         uint32
	name                                        [32]byte
}

const (
	modePreferred  = 1 << 3
	modeInterlaced = 1 << 4
)

// pickMode chooses the monitor's own resolution if it is small enough, and
// otherwise the largest smaller one, favouring the same picture shape.
func pickMode(modes []drmMode) (best drmMode, ok bool) {
	var own drmMode
	for _, m := range modes {
		if m.typ&modePreferred != 0 {
			own = m
			break
		}
	}
	if own.width == 0 && len(modes) > 0 {
		own = modes[0]
	}
	if own.width == 0 || own.height == 0 {
		return own, false
	}
	area := func(m drmMode) int { return int(m.width) * int(m.height) }
	if area(own) <= maxPixels {
		return own, true
	}
	sameShape := func(m drmMode) bool {
		d := int(m.width)*int(own.height) - int(own.width)*int(m.height)
		return max(d, -d)*50 <= int(own.width)*int(m.height)
	}
	score := func(m drmMode) int {
		s := area(m)
		if sameShape(m) {
			s += maxPixels
		}
		if m.refresh >= 50 && m.refresh <= 61 {
			s++ // the usual rate wins between equal sizes
		}
		return s
	}
	for _, m := range modes {
		if m.width < 640 || m.height < 400 || area(m) > maxPixels || m.flags&modeInterlaced != 0 {
			continue
		}
		if !ok || score(m) > score(best) {
			best, ok = m, true
		}
	}
	if !ok {
		return own, true
	}
	return best, true
}

// usablePort and usableConnector leave out analog TV, which cannot tell
// whether something is connected, and the virtual write-back port.
func usablePort(name string) bool {
	for _, p := range []string{"Composite", "SVIDEO", "Component", "TV", "Writeback", "Virtual"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	return true
}

func usableConnector(typ uint32) bool {
	switch typ {
	case 5, 6, 8, 13, 15, 18: // composite, S-Video, component, TV, virtual, write-back
		return false
	}
	return true
}

type display interface {
	Size() (w, h int)
	Show(c *canvas, areas []rect)
	Close()
}

// Screen runs the monitor output.
type Screen struct {
	Enabled func() bool // read again every few seconds
	View    func() View
	Bus     *model.EventBus
	Logf    func(level, format string, args ...any)

	state atomic.Value // string

	probe func() (string, error)
	open  func(card string) (display, error)
	poll  time.Duration
}

// State describes the output in a few words for the settings page.
func (s *Screen) State() string {
	v, _ := s.state.Load().(string)
	return v
}

// setState logs changes only, so a missing monitor does not fill the log.
func (s *Screen) setState(level, st string) {
	if s.State() != st {
		s.state.Store(st)
		s.Logf(level, "Monitor output: %s", st)
	}
}

const (
	pollInterval = 3 * time.Second
	retryDelay   = 30 * time.Second // after a failure
	minRedraw    = 200 * time.Millisecond
)

// Run shows the home page whenever it is enabled and a monitor is connected.
// It returns when ctx ends. A failure is logged and tried again later.
func (s *Screen) Run(ctx context.Context) {
	lowPriority()
	if s.probe == nil {
		s.probe, s.open = probe, openDisplay
	}
	if s.poll == 0 {
		s.poll = pollInterval
	}
	for {
		wait := s.poll
		if card := s.ready(); card != "" {
			if err := s.show(ctx, card); err != nil {
				s.setState("WARN", err.Error())
				wait = max(s.poll, retryDelay)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// ready returns the graphics device to use, or "" if nothing is to be shown.
func (s *Screen) ready() string {
	if !s.Enabled() {
		s.setState("INFO", "off")
		return ""
	}
	card, err := s.probe()
	if err != nil {
		s.setState("INFO", err.Error())
		return ""
	}
	return card
}

// show draws until the monitor is unplugged, the output is disabled or ctx ends.
func (s *Screen) show(ctx context.Context, card string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			s.Logf("ERROR", "Monitor output crashed: %v\n%s", r, debug.Stack())
			err = errors.New("internal error")
		}
	}()
	d, err := s.open(card)
	if err != nil {
		return err
	}
	defer d.Close()

	w, h := d.Size()
	p := newPage(w, h)
	id, events := s.Bus.Subscribe(32)
	defer s.Bus.Unsubscribe(id)

	var view View
	clear := time.NewTimer(time.Hour) // when a last talker disappears
	clear.Stop()
	defer clear.Stop()
	refresh := func() bool {
		view = s.View()
		if areas := p.draw(view, time.Now()); len(areas) > 0 {
			d.Show(p.c, areas)
		}
		if p.lastUntil.IsZero() {
			clear.Stop()
		} else {
			clear.Reset(time.Until(p.lastUntil) + 10*time.Millisecond)
		}
		return view.Status.Slots[0].Active || view.Status.Slots[1].Active
	}
	active := refresh()
	s.setState("INFO", fmt.Sprintf("showing %d×%d", w, h))

	poll := time.NewTicker(s.poll)
	defer poll.Stop()
	second := time.NewTicker(time.Second)
	defer second.Stop()
	redraw := time.NewTimer(time.Hour)
	redraw.Stop()
	pending := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-poll.C:
			if s.ready() == "" {
				return nil
			}
			active = refresh()
		case <-second.C:
			if active { // the call timer
				active = refresh()
			}
		case ev := <-events:
			if (ev.Type == "slot" || ev.Type == "last_heard" || ev.Type == "wifi_ap") && !pending {
				pending = true
				redraw.Reset(minRedraw)
			}
		case <-clear.C:
			active = refresh()
		case <-redraw.C:
			pending = false
			active = refresh()
		}
	}
}

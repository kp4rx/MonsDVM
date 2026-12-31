package screen

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"monsdvm/internal/model"
)

func mode(w, h uint16, hz uint32, typ, flags uint32) drmMode {
	return drmMode{width: w, height: h, refresh: hz, typ: typ, flags: flags}
}

func TestPickMode(t *testing.T) {
	const pref = modePreferred
	for name, c := range map[string]struct {
		modes []drmMode
		w, h  uint16
	}{
		"small display keeps its size":   {[]drmMode{mode(1920, 1080, 60, 0, 0), mode(800, 480, 60, pref, 0)}, 800, 480},
		"full HD uses 720p":              {[]drmMode{mode(1920, 1080, 60, pref, 0), mode(1280, 1024, 60, 0, 0), mode(1024, 768, 60, 0, 0), mode(1280, 720, 60, 0, 0)}, 1280, 720},
		"4:3 monitor keeps its shape":    {[]drmMode{mode(1600, 1200, 60, pref, 0), mode(1280, 720, 60, 0, 0), mode(1024, 768, 60, 0, 0)}, 1024, 768},
		"never interlaced":               {[]drmMode{mode(1920, 1080, 60, pref, 0), mode(1280, 720, 60, 0, modeInterlaced), mode(720, 480, 60, 0, 0)}, 720, 480},
		"only a large one":               {[]drmMode{mode(1920, 1080, 60, pref, 0)}, 1920, 1080},
		"no preferred mode, first is it": {[]drmMode{mode(1024, 600, 60, 0, 0), mode(640, 480, 60, 0, 0)}, 1024, 600},
	} {
		m, ok := pickMode(c.modes)
		if !ok || m.width != c.w || m.height != c.h {
			t.Errorf("%s: got %dx%d (%v), want %dx%d", name, m.width, m.height, ok, c.w, c.h)
		}
	}
	if _, ok := pickMode(nil); ok {
		t.Error("picked a mode from an empty list")
	}
}

type fakeDisplay struct {
	shown, closed atomic.Int32
	panics        bool
}

func (f *fakeDisplay) Size() (int, int) { return 320, 240 }
func (f *fakeDisplay) Close()           { f.closed.Add(1) }
func (f *fakeDisplay) Show(*canvas, []rect) {
	if f.panics {
		panic("boom")
	}
	f.shown.Add(1)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestMonitorComesAndGoes(t *testing.T) {
	var enabled, plugged atomic.Bool
	var calls atomic.Int32
	enabled.Store(true)
	d := &fakeDisplay{}
	s := &Screen{
		Enabled: enabled.Load, Bus: model.NewEventBus(), poll: 5 * time.Millisecond,
		Logf: func(string, string, ...any) {},
		View: func() View {
			v := sampleView(true)
			v.Status.LastHeard = v.Status.LastHeard[:calls.Load()]
			return v
		},
		probe: func() (string, error) {
			if plugged.Load() {
				return "card0", nil
			}
			return "", errNoMonitor
		},
		open: func(string) (display, error) { return d, nil },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()

	waitFor(t, "no monitor", func() bool { return s.State() == errNoMonitor.Error() })
	plugged.Store(true)
	waitFor(t, "picture", func() bool { return d.shown.Load() > 0 && strings.HasPrefix(s.State(), "showing") })
	calls.Store(3)
	n := d.shown.Load()
	waitFor(t, "update", func() bool { return d.shown.Load() > n })
	enabled.Store(false)
	waitFor(t, "switching off", func() bool { return d.closed.Load() == 1 && s.State() == "off" })
	enabled.Store(true)
	waitFor(t, "switching on", func() bool { return strings.HasPrefix(s.State(), "showing") })
	plugged.Store(false)
	waitFor(t, "unplugging", func() bool { return d.closed.Load() == 2 })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestFailuresStayInside(t *testing.T) {
	var mu sync.Mutex
	var logs []string
	for name, open := range map[string]func(string) (display, error){
		"driver error": func(string) (display, error) { return nil, errors.New("set mode: busy") },
		"crash":        func(string) (display, error) { return &fakeDisplay{panics: true}, nil },
	} {
		s := &Screen{
			Enabled: func() bool { return true }, Bus: model.NewEventBus(), poll: time.Millisecond,
			View: func() View { return sampleView(false) }, open: open,
			probe: func() (string, error) { return "card0", nil },
			Logf:  func(level, _ string, _ ...any) { mu.Lock(); logs = append(logs, level); mu.Unlock() },
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { s.Run(ctx); close(done) }()
		waitFor(t, name, func() bool { return s.State() != "" })
		cancel()
		<-done
		if strings.HasPrefix(s.State(), "showing") {
			t.Errorf("%s: state = %q", name, s.State())
		}
	}
}

// The card must be cleared on time, not only with the next poll.
func TestLastTalkerDisappearsOnTime(t *testing.T) {
	ended := time.Now().Add(100*time.Millisecond - model.LastTalkerShown)
	d := &fakeDisplay{}
	s := &Screen{
		Enabled: func() bool { return true }, Bus: model.NewEventBus(), poll: time.Hour,
		Logf: func(string, string, ...any) {},
		View: func() View {
			v := idleView()
			v.Status.LastHeard = v.Status.LastHeard[:1]
			v.Status.LastHeard[0].EndedAt = ended
			return v
		},
		probe: func() (string, error) { return "card0", nil },
		open:  func(string) (display, error) { return d, nil },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	waitFor(t, "the talker", func() bool { return d.shown.Load() == 1 })
	waitFor(t, "the cleared card", func() bool { return d.shown.Load() == 2 })
	time.Sleep(50 * time.Millisecond)
	if n := d.shown.Load(); n != 2 {
		t.Errorf("drawn %d times", n)
	}
	cancel()
	<-done
}

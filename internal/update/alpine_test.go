package update

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"monsdvm/internal/release"
	"monsdvm/internal/system"
)

type fakeAlpine struct {
	r        *rig
	info     system.Info
	same     bool // the kernel did not change
	startErr error
}

func (f *fakeAlpine) Info() system.Info {
	f.r.root.mu.Lock()
	defer f.r.root.mu.Unlock()
	return f.info
}
func (f *fakeAlpine) Begin(s release.Signed) ([]release.Part, error) {
	d, err := s.OpenSystem()
	if err != nil {
		return nil, err
	}
	f.r.root.note("begin")
	if f.same {
		return d.Parts[1:], nil
	}
	return d.Parts, nil
}
func (f *fakeAlpine) AddPart(n string, r io.Reader) error {
	b, err := io.ReadAll(r)
	f.r.root.note("add " + n + " " + string(b))
	return err
}
func (f *fakeAlpine) CopyPart(n string) error { f.r.root.note("copy " + n); return nil }
func (f *fakeAlpine) Discard()                { f.r.root.note("discard system") }
func (f *fakeAlpine) Start(h system.Had) error {
	if h.Modem && h.Network {
		f.r.root.note("start")
	}
	return f.startErr
}
func (f *fakeAlpine) Confirm() error {
	f.r.root.note("confirm system")
	f.r.root.mu.Lock()
	defer f.r.root.mu.Unlock()
	f.info.Trial = false
	return nil
}
func (f *fakeAlpine) GiveUp() error { f.r.root.note("give up"); return nil }

func systemRig(t *testing.T) (*rig, *fakeAlpine) {
	r := newRig(t)
	sum := strings.Repeat("a", 64)
	d := release.System{Product: release.SystemProduct, Version: "2027.1.0", Arch: release.Arch, Alpine: "3.25.1", Kernel: "6.18", Date: "2027-01-02", Security: true,
		Parts: []release.Part{{Name: "boot", URL: "https://github.com/x/boot.tar", Size: 4, SHA256: sum, Index: sum}, {Name: "packages", URL: "https://github.com/x/packages.tar", Size: 8, SHA256: sum, Index: sum}}}
	s, err := release.SignSystem(r.key, d)
	if err != nil {
		t.Fatal(err)
	}
	r.server.respond = func(w http.ResponseWriter, q *http.Request) bool {
		switch q.URL.Path {
		case "/updates/latest.json":
			w.WriteHeader(404)
		case "/updates/system.json":
			json.NewEncoder(w).Encode(s)
		case "/x/boot.tar":
			io.WriteString(w, "boot")
		case "/x/packages.tar":
			io.WriteString(w, "packages")
		default:
			return false
		}
		return true
	}
	f := &fakeAlpine{r: r, info: system.Info{Version: "original"}}
	r.System, r.Online = f, func() bool { return true }
	return r, f
}

func TestSystemInstall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, f := systemRig(t)
		if err := r.InstallSystem("2027.1.0"); err != ErrOther {
			t.Error(err)
		}
		if err := r.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s := r.Status().System; s == nil || s.Available == nil || s.Available.Size != 12 || !s.Available.Security || r.Available() != "" {
			t.Fatalf("%+v", s)
		}
		// Downloading does not wait for the radio, the restart does.
		r.busy.Store(true)
		if err := r.InstallSystem("2027.1.0"); err != nil {
			t.Fatal(err)
		}
		if err := r.Install("0.9.1"); err != ErrBusy {
			t.Error(err)
		}
		pass(30 * time.Second)
		r.want(t, "begin, add boot boot, add packages packages")
		if st := r.Status(); st.State != "waiting" || st.What != "system" {
			t.Errorf("%+v", st)
		}
		r.busy.Store(false)
		pass(10 * time.Second)
		r.want(t, "hold, start")

		// Only the packages changed, and the restart fails.
		r, f = systemRig(t)
		f.same, f.startErr = true, errors.New("the card is broken")
		r.Check(t.Context())
		r.InstallSystem("2027.1.0")
		pass(10 * time.Second)
		r.want(t, "begin, copy boot, add packages packages, hold, start, release, discard system")
		if st := r.Status(); st.State != "idle" || !strings.Contains(st.Error, "card is broken") || st.What != "" {
			t.Errorf("%+v", st)
		}
	})
}

func TestSystemTrial(t *testing.T) {
	for name, c := range map[string]struct {
		online, healthy bool
		want            string
	}{
		"good":       {true, true, "confirm system"},
		"no network": {false, true, "give up"},
		"no modem":   {true, false, "give up"},
	} {
		synctest.Test(t, func(t *testing.T) {
			r, f := systemRig(t)
			f.info = system.Info{Version: "2027.1.0", Trial: true, Had: system.Had{Modem: true, Network: true}}
			r.Online = func() bool { return c.online }
			r.Healthy = func(bool) error {
				if !c.healthy {
					return errors.New("the modem does not answer")
				}
				return nil
			}
			if st := r.Status(); st.State != "installing" || st.What != "system" {
				t.Errorf("%+v", st)
			}
			go r.proveSystem(t.Context())
			pass(30 * time.Second)
			r.want(t, "")
			pass(7 * time.Minute)
			if got := r.root.done(); got != c.want {
				t.Errorf("%s: %q", name, got)
			}
		})
	}
}

// One question to the server for each announcement, none without.
func TestSystemNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := systemRig(t)
		asked := func() (n int) {
			for _, q := range r.server.seen {
				if q.URL.Path == "/updates/system.json" {
					n++
				}
			}
			return n
		}
		go r.watchSystem(t.Context())
		pass(48 * time.Hour)
		if asked() != 0 {
			t.Error("asked without a notice")
		}
		for range 3 {
			r.Notice([]byte(`{"v":1,"version":"","system":"2027.1.0"}`))
			pass(time.Hour)
		}
		if n := asked(); n != 1 {
			t.Errorf("asked %d times", n)
		}
		if s := r.Status().System; s.Available == nil {
			t.Error("not offered")
		}
		r.Notice([]byte(`{"v":1,"version":""}`)) // an older console says nothing about it
		if r.Status().System.Available == nil {
			t.Error("forgotten")
		}
		r.Notice([]byte(`{"v":1,"version":"","system":""}`))
		if r.Status().System.Available != nil {
			t.Error("a withdrawn system is still offered")
		}
	})
}

// A system that failed is not installed again by itself.
func TestSystemAuto(t *testing.T) {
	for _, failed := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r, f := systemRig(t)
			r.cfg.Auto = true
			if failed {
				f.info.Last = &system.Result{To: "2027.1.0"}
			}
			r.Check(t.Context())
			r.auto(t.Context())
			if got := strings.Contains(r.root.done(), "start"); got == failed {
				t.Errorf("failed before: %v, started: %v", failed, got)
			}
		})
	}
}

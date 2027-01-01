package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
	"monsdvm/internal/release"
)

// turn orders the accesses to server: pass gives it to the other goroutines.
var turn sync.Mutex

// server is the console's part of the protocol.
type server struct {
	signed  release.Signed
	gz      []byte
	checks  int
	seen    []*http.Request
	respond func(w http.ResponseWriter, r *http.Request) bool // true if it answered
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	turn.Lock()
	defer turn.Unlock()
	s.seen = append(s.seen, r)
	if s.respond != nil && s.respond(w, r) {
		return
	}
	switch {
	case s.signed.Manifest == nil:
		http.NotFound(w, r)
	case r.URL.Path == "/updates/latest.json":
		s.checks++
		json.NewEncoder(w).Encode(s.signed)
	case r.URL.Path == "/updates/0.9.1/monsdvm-linux-armv6.gz":
		w.Write(s.gz)
	default:
		http.NotFound(w, r)
	}
}

// RoundTrip answers without a network, for the tests with artificial time.
func (s *server) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec.Result(), nil
}

type fakeRoot struct {
	trial, modem bool
	last         *model.UpdateResult
	confirmErr   error
	mu           sync.Mutex
	offer        *release.Signed
	saves        int // on the SD card
	did          []string
}

func (f *fakeRoot) note(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.did = append(f.did, s)
}

// done returns what was done since the last time.
func (f *fakeRoot) done() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := strings.Join(f.did, ", ")
	f.did = nil
	return s
}

func (f *fakeRoot) Usable() error { return nil }
func (f *fakeRoot) Unpack(_ release.Signed, gz io.Reader) error {
	f.note("unpack")
	_, err := io.Copy(io.Discard, gz)
	return err
}
func (f *fakeRoot) Discard()                 { f.note("discard") }
func (f *fakeRoot) Replace(modem bool) error { f.note(fmt.Sprint("replace ", modem)); return nil }
func (f *fakeRoot) Restart()                 { f.note("restart") }
func (f *fakeRoot) OnTrial() (bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.trial, f.modem
}
func (f *fakeRoot) Rollback(r string) error { f.note("rollback: " + r); return nil }
func (f *fakeRoot) Settle() error           { f.note("settle"); return nil }
func (f *fakeRoot) Offer() *release.Signed {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.offer
}
func (f *fakeRoot) SaveOffer(s *release.Signed) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s != nil && (f.offer == nil || !bytes.Equal(s.Manifest, f.offer.Manifest)) {
		f.saves++
	}
	f.offer = s
	return nil
}
func (f *fakeRoot) Last() *model.UpdateResult { return f.last }
func (f *fakeRoot) Confirm() error {
	f.note("confirm")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.confirmErr == nil {
		f.trial = false
	}
	return f.confirmErr
}

type rig struct {
	*Manager
	root   *fakeRoot
	server *server
	cfg    config.UpdateConfig
	key    ed25519.PrivateKey
	busy   atomic.Bool   // somebody talks
	held   atomic.Bool   // the modem is in use
	mu     sync.Mutex    // cfg and jump
	jump   time.Duration // of the clock
}

func newRig(t *testing.T) *rig {
	key := newKey(t)
	r := &rig{root: &fakeRoot{}, server: &server{}, key: key}
	r.server.signed, r.server.gz = pack(t, key, "0.9.1", program("0.9.1"), nil)
	r.cfg = config.UpdateConfig{WaitIdle: true, Day: "daily", Time: "04:00", TimeZone: "UTC", Server: "https://console.example"}
	r.Manager = &Manager{
		NoticeDelay: noticeDelay,
		Root:        r.root, Version: "0.9", Settings: func() (c config.UpdateConfig) { r.set(func() { c = r.cfg }); return c },
		Idle: func() bool { return !r.busy.Load() }, Held: r.held.Load, Connected: func() bool { return true },
		Hold: func() error { r.root.note("hold"); return nil }, Release: func() { r.root.note("release") },
		Logf: func(l, f string, a ...any) { t.Logf(l+" "+f, a...) }, Transport: r.server,
		Now: func() (n time.Time) { r.set(func() { n = time.Now().Add(r.jump).Round(0) }); return n },
	}
	return r
}

func (r *rig) set(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

// pass lets artificial time go by.
func pass(d time.Duration) {
	turn.Lock()
	turn.Unlock()
	time.Sleep(d)
	synctest.Wait()
}

func (r *rig) want(t *testing.T, what string) {
	t.Helper()
	if got := r.root.done(); got != what {
		t.Errorf("did %q, want %q", got, what)
	}
}

// to2027 sets the clock to a Friday; artificial time starts in 2000.
func (r *rig) to2027(hm string) {
	d, _ := time.Parse("2006-01-02 15:04", "2027-01-01 "+hm)
	r.jump = d.Sub(time.Now())
}

// From the server's files to the new program in its place, over HTTP.
func TestEndToEnd(t *testing.T) {
	defer func(d time.Duration) { quiet = d }(quiet)
	quiet = 0
	key := newKey(t)
	h := &server{}
	h.signed, h.gz = pack(t, key, "0.9.1", program("0.9.1"), nil)
	web := httptest.NewServer(h)
	defer web.Close()
	dir := t.TempDir()
	install(t, dir, "0.9")
	sys := newSystem(t, dir, "0.9")
	started, ended := "", make(chan bool)
	sys.exec = func(p string, args, _ []string) error {
		inPlace(t, dir, "0.9.1")
		started = p + strings.Join(args, " ")
		return errors.New("test")
	}
	sys.exit = func(int) { close(ended) }
	r := newRig(t)
	r.Root, r.Transport, r.cfg.Server = sys, nil, web.URL
	release.PublicKey = key.Public().(ed25519.PublicKey)

	if err := r.Install("0.9.1"); err != ErrOther {
		t.Errorf("before a check: %v", err)
	}
	if err := r.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := r.Status()
	if a := st.Available; !st.Supported || a == nil || a.Version != "0.9.1" || a.Notes != "New" || st.CheckedAt == 0 || r.Available() != "0.9.1" {
		t.Fatalf("%+v", st)
	}
	if err := r.Install("0.9.2"); err != ErrOther {
		t.Errorf("another version: %v", err)
	}
	if err := r.Install("0.9.1"); err != nil {
		t.Fatal(err)
	}
	if err := r.Install("0.9.1"); err != ErrBusy {
		t.Errorf("twice: %v", err)
	}
	select {
	case <-ended:
		if started != sys.program+"monsdvm -config x" {
			t.Errorf("started %s", started)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("not installed: %+v", r.Status())
	}
	for _, q := range h.seen {
		if q.UserAgent() != "MonsDVM" || q.Header.Get("Connection") != "close" || len(q.Header) != 2 || q.URL.RawQuery != "" {
			t.Errorf("%s tells %v", q.URL, q.Header)
		}
	}
}

func TestCheckRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(r *rig, w http.ResponseWriter)
		want string // "" for no error, but nothing available either
	}{
		"nothing released": {func(_ *rig, w http.ResponseWriter) { w.WriteHeader(404) }, ""},
		"server error":     {func(_ *rig, w http.ResponseWriter) { w.WriteHeader(500) }, "500"},
		"no JSON":          {func(_ *rig, w http.ResponseWriter) { io.WriteString(w, "<html>") }, "something else"},
		"too large":        {func(_ *rig, w http.ResponseWriter) { io.WriteString(w, `{"x":"`+strings.Repeat("x", maxResponse)+`"}`) }, "something else"},
		"bad signature": {func(r *rig, w http.ResponseWriter) {
			s := r.server.signed
			s.Manifest = bytes.Replace(s.Manifest, []byte("0.9.1"), []byte("0.9.9"), 1)
			json.NewEncoder(w).Encode(s)
		}, "not signed"},
		"to http": {func(_ *rig, w http.ResponseWriter) {
			w.Header().Set("Location", "http://console.example/")
			w.WriteHeader(302)
		}, "redirects"},
		"to http local": {func(_ *rig, w http.ResponseWriter) {
			w.Header().Set("Location", "http://127.0.0.1/")
			w.WriteHeader(302)
		}, "redirects"},
	} {
		r := newRig(t)
		r.server.respond = func(w http.ResponseWriter, _ *http.Request) bool { c.do(r, w); return true }
		err := r.Check(context.Background())
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) || r.Available() != "" {
			t.Errorf("%s: %v, available %q", name, err, r.Available())
		}
		if err != nil && (r.Status().Error != err.Error() || strings.Contains(err.Error(), "console.example")) {
			t.Errorf("%s: status %q", name, r.Status().Error)
		}
	}
	for _, v := range []string{"0.9.1", "0.9.2", "1.0"} {
		r := newRig(t)
		r.Version = v
		if err := r.Check(context.Background()); err != nil || r.Available() != "" {
			t.Errorf("running %s: %v, offers %q", v, err, r.Available())
		}
	}
}

// The console counts a download and leads to another address, which a cache may keep.
func TestProgramBehindRedirect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.cfg.WaitIdle = false
		const cached = "/updates/0.9.1/0123abcd/monsdvm-linux-armv6.gz"
		r.server.respond = func(w http.ResponseWriter, q *http.Request) bool {
			switch q.URL.Path {
			case "/updates/0.9.1/monsdvm-linux-armv6.gz":
				w.Header().Set("Location", cached)
				w.WriteHeader(http.StatusFound)
			case cached:
				w.Write(r.server.gz)
			default:
				return false
			}
			return true
		}
		r.Check(t.Context())
		if err := r.Install("0.9.1"); err != nil {
			t.Fatal(err)
		}
		pass(3 * time.Second)
		r.want(t, "unpack, hold, replace true, restart")
	})
}

func TestUnsupported(t *testing.T) {
	for want, change := range map[string]func(*rig){
		"development": func(r *rig) { r.Version = "dev" },
		"cannot":      func(r *rig) { r.Root = nil },
		"no update":   func(r *rig) { r.cfg.Server = "" },
		"https":       func(r *rig) { r.cfg.Server = "http://console.example" },
	} {
		r := newRig(t)
		change(r)
		if want == "no update" && config.DefaultUpdateServer != "" {
			continue
		}
		if st := r.Status(); st.Supported || !strings.Contains(st.Error, want) || r.Check(context.Background()) == nil || r.Install("0.9.1") == nil {
			t.Errorf("%s: %+v", want, st)
		}
	}
}

func TestWaitsForIdleTimeslots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.busy.Store(true)
		if err := r.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		r.Install("0.9.1")
		pass(3 * time.Minute)
		if st := r.Status(); st.State != "waiting" {
			t.Errorf("%+v", st)
		}
		r.want(t, "")
		r.busy.Store(false) // a short pause
		pass(2 * time.Second)
		r.busy.Store(true)
		pass(10 * time.Second)
		r.want(t, "")
		r.busy.Store(false)
		pass(20 * time.Second)
		r.want(t, "unpack, hold, replace true, restart")

		// It never ends.
		again := func() {
			r = newRig(t)
			r.busy.Store(true)
			r.Check(t.Context())
			r.Install("0.9.1")
			pass(time.Minute)
			r.want(t, "")
		}
		again()
		pass(manualWait)
		if st := r.Status(); st.State != "idle" || !strings.Contains(st.Error, "never idle") || !strings.Contains(st.Error, "Wait for idle channels") {
			t.Errorf("%+v", st)
		}

		// The owner does not want to wait any more.
		again()
		r.set(func() { r.cfg.WaitIdle = false })
		pass(10 * time.Second)
		r.want(t, "unpack, hold, replace true, restart")

		// The release is withdrawn meanwhile.
		again()
		go r.watch(t.Context())
		r.Notice([]byte(`{"v":1,"version":""}`))
		pass(10 * time.Second)
		if st := r.Status(); st.State != "idle" || !strings.Contains(st.Error, "withdrawn") {
			t.Errorf("%+v", st)
		}
	})
}

// Without waiting, a call is cut off, but never a firmware flash.
func TestInstallAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.cfg.WaitIdle = false
		r.busy.Store(true)
		r.held.Store(true)
		r.Check(t.Context())
		r.Install("0.9.1")
		pass(time.Minute)
		r.want(t, "")
		r.held.Store(false)
		pass(3 * time.Second)
		r.want(t, "unpack, hold, replace true, restart")

		r = newRig(t)
		r.held.Store(true)
		r.Check(t.Context())
		r.Install("0.9.1")
		pass(manualWait + 5*time.Second)
		if st := r.Status(); st.Error != ErrModemHeld.Error() {
			t.Errorf("%+v", st)
		}
	})
}

const noticeDelay = 20 * time.Second

const notice091 = `{"v":1,"version":"0.9.1"}`

// started runs a hotspot; it is 03:00 and updates are due daily at 04:00.
func started(t *testing.T, change func(*rig)) (*rig, func()) {
	r := newRig(t)
	r.cfg.Auto = true
	r.to2027("03:00")
	if change != nil {
		change(r)
	}
	ctx, stop := context.WithCancel(t.Context())
	go r.Run(ctx)
	synctest.Wait()
	return r, func() { stop(); synctest.Wait() }
}

func TestScheduledUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := func(change func(*rig)) (*rig, func()) {
			r, stop := started(t, change)
			r.Notice([]byte(notice091))
			pass(time.Minute)
			return r, stop
		}

		r, stop := run(nil)
		if n := r.Status().NextInstall; n != time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC).Unix() {
			t.Errorf("next install %v", time.Unix(n, 0).UTC())
		}
		pass(58 * time.Minute)
		if r.want(t, "settle"); r.server.checks != 1 {
			t.Errorf("%d checks", r.server.checks)
		}
		pass(3 * time.Minute)
		if r.want(t, "unpack, hold, replace true, restart"); r.server.checks != 2 {
			t.Errorf("%d checks", r.server.checks)
		}
		stop()

		// Somebody talks for two hours; the next day it works.
		r, stop = run(func(r *rig) { r.busy.Store(true) })
		pass(200 * time.Minute)
		r.busy.Store(false)
		pass(10 * time.Hour)
		r.want(t, "settle")
		pass(13 * time.Hour)
		r.want(t, "unpack, hold, replace true, restart")
		stop()

		r, stop = run(func(r *rig) { r.cfg.Auto = false })
		pass(50 * time.Hour)
		if r.want(t, "settle"); r.Status().NextInstall != 0 || r.server.checks != 1 {
			t.Errorf("%+v", r.Status())
		}
		stop()

		// Withdrawn, but the notice of that did not arrive.
		r, stop = run(nil)
		r.server.signed = release.Signed{}
		pass(50 * time.Hour)
		if r.want(t, "settle"); r.Available() != "" || r.Status().NextInstall != 0 || len(r.server.seen) != 2 {
			t.Errorf("%+v, %d requests", r.Status(), len(r.server.seen))
		}
		stop()

		// Failed before: only by hand.
		r, stop = run(func(r *rig) { r.root.last = &model.UpdateResult{From: "0.9", To: "0.9.1"} })
		pass(25 * time.Hour)
		if r.want(t, "settle"); r.Status().NextInstall != 0 {
			t.Error("next_install of a version that is not installed by itself")
		}
		r.Install("0.9.1")
		pass(time.Minute)
		r.want(t, "unpack, hold, replace true, restart")
		stop()

		// Without the time nothing is installed. Then the clock is set to shortly after
		// four, and at four the hotspot was running.
		r, stop = run(func(r *rig) { r.jump = 0 })
		pass(30 * time.Minute)
		if r.want(t, "settle"); r.Available() != "0.9.1" || r.Status().NextInstall != 0 {
			t.Errorf("%+v", r.Status())
		}
		r.set(func() { r.to2027("04:10") })
		pass(time.Minute)
		r.want(t, "unpack, hold, replace true, restart")
		r.set(func() { r.jump -= 20 * time.Minute }) // and is corrected
		pass(time.Hour)
		r.want(t, "")
		stop()

		// Choosing a time that has just passed means tomorrow.
		r, stop = run(func(r *rig) { r.to2027("04:30"); r.cfg.Time = "12:00" })
		r.set(func() { r.cfg.Time = "04:20" })
		r.Changed()
		pass(time.Hour)
		r.want(t, "settle")
		stop()

		// So does an announcement shortly after the time.
		r, stop = started(t, nil)
		pass(70 * time.Minute)
		r.Notice([]byte(notice091))
		pass(time.Hour)
		r.want(t, "settle")
		pass(23 * time.Hour)
		r.want(t, "unpack, hold, replace true, restart")
		stop()
	})
}

func TestNoNoticeNoTraffic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, stop := started(t, nil)
		pass(100 * time.Hour)
		for _, n := range []string{`{"v":1,"version":"0.9"}`, `{"v":1,"version":"0.8.9"}`, `{"v":1,"version":""}`, `{"v":2,"version":"0.9.1"}`, `{"v":1}`,
			`{"v":1,"version":"0.9.1-x"}`, `{"v":1,"version":91}`, "", "null", "[]", `{"v":1,"version":"0.9.1","x":"` + strings.Repeat("x", maxNotice) + `"}`} {
			r.Notice([]byte(n))
			pass(30 * time.Hour)
		}
		if r.want(t, "settle"); len(r.server.seen) != 0 || r.root.saves != 0 {
			t.Errorf("%d requests, %d writes", len(r.server.seen), r.root.saves)
		}
		stop()
	})
}

func TestNotices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		off := func(r *rig) { r.cfg.Auto = false }
		// Telemetry brings the same notice with every report.
		repeat := func(r *rig, n string, d time.Duration) {
			for end := time.Now().Add(d); time.Now().Before(end); pass(4 * time.Hour) {
				r.Notice([]byte(n))
			}
		}
		check := func(r *rig, what, offer string, requests, saves int) {
			t.Helper()
			if r.Available() != offer || len(r.server.seen) != requests || r.root.saves != saves {
				t.Errorf("%s: offers %q, %d requests, %d writes; want %q, %d, %d", what, r.Available(), len(r.server.seen), r.root.saves, offer, requests, saves)
			}
		}

		r, stop := started(t, off)
		r.Notice([]byte(notice091))
		pass(noticeDelay)
		check(r, "soon", "0.9.1", 1, 1)
		repeat(r, notice091, 72*time.Hour)
		check(r, "for days", "0.9.1", 1, 1)
		r.server.signed, _ = pack(t, r.key, "0.9.2", program("0.9.2"), nil)
		repeat(r, `{"v":1,"version":"0.9.2"}`, 24*time.Hour)
		check(r, "next release", "0.9.2", 2, 2)

		// Over a restart of the Pi, with the same notice again.
		kept, srv, key := r.root.offer, r.server, r.key
		stop()
		r, stop = started(t, func(r *rig) {
			off(r)
			r.root.offer, r.Transport, r.server, r.key = kept, srv, srv, key
			release.PublicKey = key.Public().(ed25519.PublicKey)
		})
		check(r, "restart", "0.9.2", 2, 0)
		repeat(r, `{"v":1,"version":"0.9.2"}`, 24*time.Hour)
		check(r, "restart, notice", "0.9.2", 2, 0)
		r.Notice([]byte(`{"v":1,"version":""}`))
		pass(time.Minute)
		if check(r, "withdrawn", "", 2, 0); r.root.Offer() != nil {
			t.Error("the withdrawn release is still saved")
		}
		stop()

		// The server is away: a few attempts, then rarely, although the notices go on.
		r, stop = started(t, off)
		r.server.respond = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(500); return true }
		r.Notice([]byte(notice091))
		pass(2 * time.Hour)
		check(r, "away", "", 4, 0)
		pass(100 * time.Hour)
		check(r, "away, no notice", "", 4, 0)
		repeat(r, notice091, 24*time.Hour)
		if n := len(r.server.seen); n < 6 || n > 9 {
			t.Errorf("%d requests", n)
		}
		r.server.respond = nil
		repeat(r, notice091, 7*time.Hour)
		if r.Available() != "0.9.1" {
			t.Error("not found when the server was back")
		}
		stop()

		// Somebody announces nonsense all the time.
		r, stop = started(t, off)
		for i := range 24 * 60 {
			r.Notice(fmt.Appendf(nil, `{"v":1,"version":"9.%d"}`, i%7))
			pass(time.Minute)
		}
		if n := len(r.server.seen); n > 25*maxPerHour {
			t.Errorf("%d requests in a day", n)
		}
		stop()
	})
}

func TestProving(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := func(card error, healthy func(modem bool) error) *rig {
			r := newRig(t)
			r.Version, r.root.trial, r.root.modem, r.Healthy = "0.9.1", true, true, healthy
			r.root.confirmErr = card
			go r.Run(t.Context())
			synctest.Wait()
			return r
		}
		start := time.Now()
		r := run(nil, func(modem bool) error {
			if modem && time.Since(start) < 3*time.Minute {
				return errors.New("no modem")
			}
			return nil
		})
		pass(3*time.Minute + 50*time.Second)
		if r.want(t, ""); r.Status().State != "installing" || r.Install("0.9.1") != ErrBusy {
			t.Errorf("%+v", r.Status())
		}
		pass(30 * time.Second)
		if r.want(t, "confirm"); r.Status().State != "idle" {
			t.Errorf("%+v", r.Status())
		}

		r = run(nil, func(bool) error { return errors.New("no modem") })
		pass(4*time.Minute + 50*time.Second)
		r.want(t, "")
		pass(20 * time.Second)
		r.want(t, "hold, rollback: no modem, restart")

		// Somebody flashes firmware.
		r = run(nil, func(bool) error { return ErrModemHeld })
		pass(20 * time.Minute)
		r.want(t, "")

		r = run(errors.New("card"), func(bool) error { return nil })
		pass(6 * time.Minute)
		if d := r.root.done(); !strings.HasSuffix(d, "hold, rollback: it could not be saved: card, restart") {
			t.Error(d)
		}
	})
}

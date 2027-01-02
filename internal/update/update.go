// Package update keeps the program up to date: it fetches the signed releases that
// the console announces, installs them at the chosen time or on request, and goes
// back to the old version if the new one does not work. docs/remote-protocol.md has the protocol, docs/updates.md
// the explanation.
//
// SPDX-License-Identifier: GPL-2.0-only
package update

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
	"monsdvm/internal/release"
)

const (
	checkLimit  = 30 * time.Second
	stallLimit  = 2 * time.Minute // without any data
	manualWait  = 5 * time.Minute // for idle timeslots
	autoWait    = 2 * time.Hour
	proveFor    = time.Minute // of healthy running
	proveLimit  = 5 * time.Minute
	maxResponse = 2 * release.MaxManifest
)

// quiet is how long both timeslots must have been idle.
var quiet = 4 * time.Second

var (
	// ErrBusy means that something else is going on.
	ErrBusy = errors.New("an update is already running")
	// ErrOther means that the version is not the one on offer.
	ErrOther = errors.New("this version is not available (any more); check for updates again")
	// ErrModemHeld is returned by Healthy and Hold while something else has the modem.
	ErrModemHeld = errors.New("the modem is in use for something else")
)

// Manager looks for updates and installs them. The functions must be set.
type Manager struct {
	Root     Root       // nil if this program cannot update itself
	System   SystemRoot // nil if the system is not updated
	Version  string
	Settings func() config.UpdateConfig
	Notices  func() bool // whether announcements can arrive
	// NoticeDelay spreads the requests of all hotspots after an announcement.
	NoticeDelay time.Duration
	// Idle reports whether nobody talks, on a radio or a network.
	Idle func() bool
	// Held reports whether something else has the modem, such as the flasher.
	Held func() bool
	// Online reports whether the hotspot is in a network.
	Online func() bool
	// Connected reports whether the modem works.
	Connected func() bool
	// Healthy tells what does not work, nil if everything does.
	Healthy func(modem bool) error
	// Hold turns the radio off before the restart, Release turns it on again.
	Hold     func() error
	Release  func()
	OnChange func() // the status changed
	Logf     func(level, format string, args ...any)

	Transport http.RoundTripper // for tests
	Now       func() time.Time  // the clock, which can jump; for tests

	mu        sync.Mutex
	state     string // "" for idle
	progress  int
	err       string
	checkedAt time.Time
	signed    release.Signed
	available *release.Manifest // never changed in place
	checking  chan struct{}     // closed when the running check ends
	checkErr  error             // of the last check
	ctx       context.Context   // of Run
	started   time.Time
	done      time.Time // see due
	cur       config.UpdateConfig
	announced string        // by the last notice
	settled   string        // the announced version that was dealt with
	noticed   bool          // a notice came since watch looked
	news      chan struct{} // wakes watch
	saveMu    sync.Mutex
	sys       systemState
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now().Round(0) // the clock on the wall, not the time since the start
}

// supported tells why there are no updates, nil if there are.
func (m *Manager) supported() error {
	c := m.Settings()
	switch {
	case m.Root == nil:
		return errors.New("this program cannot update itself")
	case !release.ValidVersion(m.Version):
		return fmt.Errorf("this is a development version (%s)", m.Version)
	case m.Root.Usable() != nil:
		return m.Root.Usable()
	case c.Address() == "":
		return errors.New("no update server is set up")
	}
	return config.CheckUpdateServer(c.Address())
}

func (m *Manager) Status() model.UpdateStatus {
	c := m.Settings()
	unsupported := m.supported()
	m.mu.Lock()
	defer m.mu.Unlock()
	st := model.UpdateStatus{
		Supported: unsupported == nil, Version: m.Version, State: m.state, Progress: m.progress, Error: m.err,
		Settings: model.UpdateSettings{Auto: c.Auto, Day: c.Day, Time: c.Time, TimeZone: c.TimeZone, WaitIdle: c.WaitIdle},
	}
	if st.State == "" {
		st.State = "idle"
	}
	if m.Notices != nil {
		st.Notices = m.Notices()
	}
	if m.Root != nil {
		st.Last = m.Root.Last()
		if trial, _ := m.Root.OnTrial(); trial && m.state == "" {
			st.State = "installing" // not finished before the new version has proved itself
		}
	}
	if unsupported != nil {
		st.Error = unsupported.Error()
		return st
	}
	if !m.checkedAt.IsZero() {
		st.CheckedAt = m.checkedAt.Unix()
	}
	if a := m.available; a != nil {
		st.Available = &model.UpdateAvailable{Version: a.Version, Date: a.Date, Notes: a.Notes, Size: a.Size}
	}
	m.systemStatusLocked(&st)
	failed := st.Available != nil && st.Last != nil && !st.Last.OK && st.Last.To == st.Available.Version
	if now := m.now(); c.Auto && (st.Available != nil && !failed || m.systemWaitsLocked()) && clockSet(now) && !m.started.IsZero() {
		st.NextInstall = due(c, now, m.done, time.Since(m.started)).Unix()
	}
	return st
}

// Available returns the newer version on offer, "" if there is none.
func (m *Manager) Available() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.available == nil {
		return ""
	}
	return m.available.Version
}

func (m *Manager) changed() {
	if m.OnChange != nil {
		m.OnChange()
	}
}

func (m *Manager) set(state string, progress int) {
	m.mu.Lock()
	m.state, m.progress = state, progress
	m.mu.Unlock()
	m.changed()
}

// Changed tells the manager that the settings may have changed. A time that has
// already passed today does not count for new settings.
func (m *Manager) Changed() {
	c := m.Settings()
	m.mu.Lock()
	old := m.cur
	m.cur = c
	if !m.started.IsZero() && c != old {
		m.done = m.now()
		if c.Address() != old.Address() {
			m.available, m.settled = nil, ""
			go m.keep()
			m.wakeLocked()
		}
	}
	m.mu.Unlock()
	if c != old {
		m.changed()
	}
}

// Check asks the server for a newer version. If a check is running, it waits for
// that one; while an update is being installed it does nothing.
func (m *Manager) Check(ctx context.Context) error {
	if err := m.supported(); err != nil {
		return err
	}
	m.mu.Lock()
	if running := m.checking; running != nil {
		m.mu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
			return ctx.Err()
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.checkErr
	}
	if m.state != "" {
		m.mu.Unlock()
		return nil
	}
	m.state, m.checking = "checking", make(chan struct{})
	m.mu.Unlock()
	m.changed()

	server := m.Settings().Address()
	s, found, err := m.ask(ctx, server)
	var sysSigned release.Signed
	var sysFound *release.System
	if err == nil {
		sysSigned, sysFound, err = m.askSystem(ctx, server)
	}

	m.mu.Lock()
	m.state, m.checkErr, m.err = "", err, ""
	close(m.checking)
	m.checking = nil
	news := ""
	if err != nil {
		m.err = err.Error()
	} else if m.Settings().Address() == server {
		if found != nil && (m.available == nil || m.available.Version != found.Version) {
			news = found.Version
		}
		m.signed, m.available, m.checkedAt = s, found, m.now()
		m.sys.signed, m.sys.available = sysSigned, sysFound
	}
	m.mu.Unlock()
	m.changed()
	if err == nil {
		go m.keep() // writing to the SD card takes long
	}
	if news != "" {
		m.Logf("INFO", "Update: version %s is available", news)
	}
	return err
}

// Reason explains a failed connection without the server's address, which remote
// consoles must not learn.
func Reason(err error, server string) string {
	var dns *net.DNSError
	var op *net.OpError
	var cert *tls.CertificateVerificationError
	var u *url.Error
	switch {
	case errors.As(err, &dns):
		return "its name was not found"
	case errors.As(err, &cert):
		return "its certificate is not valid"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), os.IsTimeout(err):
		return "it does not answer"
	case errors.As(err, &op):
		return op.Err.Error()
	case errors.As(err, &u):
		err = u.Err
	}
	if a, perr := url.Parse(server); perr == nil {
		return strings.ReplaceAll(err.Error(), a.Hostname(), "the server")
	}
	return err.Error()
}

// get follows redirects only to addresses that would be allowed as a server.
// The hotspot tells nothing about itself.
func (m *Manager) get(ctx context.Context, address string) (*http.Response, error) {
	tr := m.Transport
	if tr == nil {
		// A handshake takes long on a Pi Zero. The program is packed already.
		tr = &http.Transport{TLSHandshakeTimeout: 30 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
			DisableKeepAlives: true, DisableCompression: true, ForceAttemptHTTP2: true}
	}
	c := http.Client{Transport: tr, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 || r.URL.Scheme != via[0].URL.Scheme || !config.UpdateURLAllowed(r.URL) {
			return errors.New("the update server redirects to a wrong address")
		}
		r.Header.Del("Referer")
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "MonsDVM")
	return c.Do(req)
}

// ask returns nil if there is nothing newer.
func (m *Manager) ask(ctx context.Context, server string) (s release.Signed, _ *release.Manifest, err error) {
	ctx, cancel := context.WithTimeout(ctx, checkLimit)
	defer cancel()
	res, err := m.get(ctx, server+"/updates/latest.json")
	if err != nil {
		return s, nil, fmt.Errorf("the update server cannot be reached: %s", Reason(err, server))
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound: // nothing was released yet
		return s, nil, nil
	default:
		return s, nil, fmt.Errorf("the update server answered %s", res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return s, nil, fmt.Errorf("the update server cannot be reached: %s", Reason(err, server))
	}
	if len(b) > maxResponse || json.Unmarshal(b, &s) != nil {
		return s, nil, errors.New("the update server sent something else than a release")
	}
	man, err := s.Open()
	if err != nil {
		return s, nil, err
	}
	if !release.Newer(man.Version, m.Version) {
		return s, nil, nil
	}
	return s, &man, nil
}

// Install starts to install the available version and returns at once.
func (m *Manager) Install(version string) error {
	return m.install(version, false, func(f func()) { go f() })
}

func (m *Manager) install(version string, auto bool, run func(func())) error {
	if err := m.supported(); err != nil {
		return err
	}
	trial, _ := m.Root.OnTrial()
	trial = trial || m.systemOnTrial()
	m.mu.Lock()
	switch {
	case m.state != "" || trial:
		m.mu.Unlock()
		return ErrBusy
	case m.available == nil || m.available.Version != version:
		m.mu.Unlock()
		return ErrOther
	}
	m.state, m.progress, m.err, m.sys.working = "waiting", 0, "", false
	s, man, ctx := m.signed, *m.available, m.ctx
	m.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	m.changed()
	run(func() {
		err := m.work(ctx, s, man, auto)
		if err == nil {
			return // the new version starts
		}
		if ctx.Err() == nil {
			m.Logf("WARN", "Update: version %s was not installed: %v", version, err)
		}
		m.mu.Lock()
		m.state, m.progress, m.err = "", 0, err.Error()
		m.mu.Unlock()
		m.changed()
	})
	return nil
}

func (m *Manager) work(ctx context.Context, s release.Signed, man release.Manifest, auto bool) error {
	limit := manualWait
	if auto {
		limit = autoWait
	}
	until := time.Now().Add(limit)
	offered := func() bool { return m.Available() == man.Version }
	if err := m.waitIdle(ctx, offered, until, auto); err != nil {
		return err
	}
	m.set("downloading", 0)
	m.Logf("INFO", "Update: downloading version %s", man.Version)
	if err := m.download(ctx, s, man); err != nil {
		return err
	}
	// Somebody may be talking by now.
	m.set("waiting", 100)
	if soon := time.Now().Add(time.Minute); until.Before(soon) {
		until = soon // the download took long
	}
	if err := m.waitIdle(ctx, offered, until, auto); err != nil {
		m.Root.Discard()
		return err
	}
	m.set("installing", 100)
	modem := m.Connected()
	if err := m.Hold(); err != nil {
		m.Root.Discard()
		return err
	}
	if err := m.Root.Replace(modem); err != nil {
		m.Release()
		return err
	}
	m.Logf("INFO", "Update: restarting with version %s", man.Version)
	m.set("restarting", 100)
	m.Root.Restart()
	return nil
}

// waitIdle returns when both timeslots have been idle for a moment. If the owner
// does not want to wait, only something else that has the modem is waited for.
func (m *Manager) waitIdle(ctx context.Context, offered func() bool, until time.Time, auto bool) error {
	var since time.Time
	for {
		c, now := m.Settings(), time.Now()
		held := m.Held()
		switch {
		case auto && !c.Auto:
			return errors.New("automatic updates were turned off")
		case !offered():
			return errors.New("this version was withdrawn")
		case held:
			since = time.Time{}
		case !c.WaitIdle:
			return nil
		case !m.Idle():
			since = time.Time{}
		case since.IsZero():
			since = now
		case now.Sub(since) >= quiet:
			return nil
		}
		if now.After(until) {
			if held {
				return ErrModemHeld
			}
			return errors.New(`the timeslots were never idle; try again later, or turn off "Wait for idle channels"`)
		}
		if err := sleep(ctx, time.Second); err != nil {
			return err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (m *Manager) download(ctx context.Context, s release.Signed, man release.Manifest) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(stallLimit, cancel)
	defer stall.Stop()
	server := m.Settings().Address()
	res, err := m.get(ctx, server+"/updates/"+man.Version+"/monsdvm-"+release.Arch+".gz")
	if err != nil {
		return fmt.Errorf("the download failed: %s", Reason(err, server))
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the download failed: the server answered %s", res.Status)
	}
	if res.ContentLength >= 0 && res.ContentLength != man.GzSize {
		return errors.New("the download failed: the file has the wrong size")
	}
	return m.Root.Unpack(s, &progress{m: m, r: res.Body, size: man.GzSize, stall: stall, server: server})
}

// progress reports how much has been downloaded, in steps of 5 %.
type progress struct {
	m       *Manager
	r       io.Reader
	n, size int64
	shown   int
	stall   *time.Timer
	server  string
}

func (p *progress) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.stall.Reset(stallLimit)
	}
	p.n += int64(n)
	if pct := int(min(p.n*100/p.size, 100)); pct >= p.shown+5 {
		p.shown = pct
		p.m.set("downloading", pct)
	}
	if err != nil && err != io.EOF {
		err = errors.New(Reason(err, p.server))
	}
	return n, err
}

// Run does what is due until ctx ends. Call it once.
func (m *Manager) Run(ctx context.Context) {
	start := time.Now()
	m.mu.Lock()
	m.ctx, m.started, m.cur = ctx, start, m.Settings()
	m.mu.Unlock()
	if m.Root == nil || m.Root.Usable() != nil {
		return
	}
	m.load()
	if trial, modem := m.Root.OnTrial(); trial {
		m.prove(ctx, modem)
	} else if err := m.Root.Settle(); err != nil {
		m.Logf("WARN", "Update: could not save that the last update failed: %v", err)
	}
	m.proveSystem(ctx)
	go m.watch(ctx)
	go m.watchSystem(ctx)
	for sleep(ctx, 20*time.Second) == nil {
		c, now := m.Settings(), m.now()
		if !c.Auto || !clockSet(now) || m.supported() != nil {
			continue
		}
		m.mu.Lock()
		install := false
		if c == m.cur {
			if d := due(c, now, m.done, time.Since(start)); !d.After(now) {
				// Also without an offer: one that comes later has to wait for the next time.
				install, m.done = m.available != nil || m.sys.available != nil, d
			}
		}
		m.mu.Unlock()
		if install {
			m.auto(ctx)
		}
	}
}

// auto installs the release on offer at the chosen time. It asks the server once
// more, because the release could have been withdrawn.
func (m *Manager) auto(ctx context.Context) {
	if v := m.Available(); m.failedBefore(v) {
		m.Logf("INFO", "Update: version %s failed before and is not installed again by itself", v)
		if !m.systemWaits() {
			return
		}
	}
	for try := 1; ; try++ {
		err := m.Check(ctx)
		if err == nil {
			break
		}
		m.Logf("INFO", "Update: %v", err)
		if try == 3 || sleep(ctx, 5*time.Minute) != nil {
			return
		}
	}
	v := m.Available()
	if v == "" || m.failedBefore(v) {
		m.autoSystem(ctx)
		return
	}
	if err := m.install(v, true, func(f func()) { f() }); err != nil {
		m.Logf("INFO", "Update: version %s was not installed: %v", v, err)
	}
}

func (m *Manager) failedBefore(version string) bool {
	l := m.Root.Last()
	return l != nil && !l.OK && l.To == version
}

// prove watches a new version that is on trial. If it works for a minute, it is
// kept; if it does not work after five, the previous one comes back.
func (m *Manager) prove(ctx context.Context, modem bool) {
	limit := time.Now().Add(proveLimit)
	var since time.Time
	for sleep(ctx, 5*time.Second) == nil {
		err := m.Healthy(modem)
		switch {
		case errors.Is(err, ErrModemHeld): // firmware is being flashed: says nothing about the program
			since, limit = time.Time{}, limit.Add(5*time.Second)
			continue
		case err != nil:
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		case time.Since(since) >= proveFor:
			if err = m.Root.Confirm(); err == nil {
				from := "the previous version"
				if l := m.Root.Last(); l != nil && l.OK && l.To == m.Version {
					from = l.From
				}
				m.Logf("INFO", "The update from %s to %s was successful", from, m.Version)
				m.changed()
				return
			}
			err = fmt.Errorf("it could not be saved: %w", err)
			since = time.Time{}
		}
		if err == nil || time.Now().Before(limit) || m.Hold() != nil {
			continue
		}
		m.Logf("ERROR", "The update to %s was not successful, going back to the previous version: %v", m.Version, err)
		if back := m.Root.Rollback(err.Error()); back != nil {
			m.Logf("ERROR", "Update: could not put the previous version back: %v", back)
			m.Release()
			return
		}
		m.set("restarting", 0)
		m.Root.Restart()
		return
	}
}

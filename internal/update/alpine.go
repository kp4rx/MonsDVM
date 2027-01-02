package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"time"

	"monsdvm/internal/model"
	"monsdvm/internal/release"
	"monsdvm/internal/system"
)

// SystemRoot is everything about updates of Alpine that needs root rights, see
// system.Card. It checks what it gets, in the same way as Root.
type SystemRoot interface {
	Info() system.Info
	// Begin returns the parts to download; the others are copied with CopyPart.
	Begin(release.Signed) ([]release.Part, error)
	AddPart(name string, r io.Reader) error
	CopyPart(name string) error
	Discard()
	// Start restarts the Pi with the new system, on trial.
	Start(system.Had) error
	Confirm() error
	// GiveUp restarts the Pi, which then has the old system again.
	GiveUp() error
}

const (
	systemDownload = 2 * time.Hour // for all of it, on a slow connection
	systemProve    = 6 * time.Minute
)

type systemState struct {
	signed    release.Signed
	available *release.System // never changed in place
	working   bool            // the state of the manager is about the system
	announced string
	news      chan struct{}
}

func (m *Manager) systemOnTrial() bool { return m.System != nil && m.System.Info().Trial }

// systemWaitsLocked reports whether there is a system that may be installed by itself.
func (m *Manager) systemWaitsLocked() bool {
	if m.System == nil || m.sys.available == nil {
		return false
	}
	l := m.System.Info().Last
	return l == nil || l.OK || l.To != m.sys.available.Version
}

func (m *Manager) systemWaits() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.systemWaitsLocked()
}

func (m *Manager) systemStatusLocked(st *model.UpdateStatus) {
	if m.System == nil {
		return
	}
	i := m.System.Info()
	s := &model.SystemUpdate{Supported: i.Error == "", Error: i.Error, Version: i.Version, Alpine: i.Alpine, Trial: i.Trial}
	if l := i.Last; l != nil {
		s.Last = &model.UpdateResult{From: l.From, To: l.To, At: l.At, OK: l.OK, Error: l.Error}
	}
	if a := m.sys.available; a != nil && s.Supported {
		s.Available = &model.SystemAvailable{Alpine: a.Alpine, Kernel: a.Kernel, Security: a.Security,
			UpdateAvailable: model.UpdateAvailable{Version: a.Version, Date: a.Date, Notes: a.Notes, Size: size(a.Parts)}}
	}
	if i.Trial && st.State == "idle" {
		st.State = "installing"
	}
	if i.Trial || m.sys.working && m.state != "" && m.state != "checking" {
		st.What = "system"
	}
	st.System = s
}

func size(parts []release.Part) (n int64) {
	for _, p := range parts {
		n += p.Size
	}
	return n
}

// askSystem returns nil if there is nothing newer.
func (m *Manager) askSystem(ctx context.Context, server string) (s release.Signed, _ *release.System, err error) {
	if m.System == nil {
		return s, nil, nil
	}
	info := m.System.Info()
	if info.Error != "" {
		return s, nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, checkLimit)
	defer cancel()
	res, err := m.get(ctx, server+"/updates/system.json")
	if err != nil {
		return s, nil, fmt.Errorf("the update server cannot be reached: %s", Reason(err, server))
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound { // nothing was released yet, or an older console
		return s, nil, nil
	}
	if res.StatusCode != http.StatusOK {
		return s, nil, fmt.Errorf("the update server answered %s", res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return s, nil, fmt.Errorf("the update server cannot be reached: %s", Reason(err, server))
	}
	if len(b) > maxResponse || json.Unmarshal(b, &s) != nil {
		return s, nil, errors.New("the update server sent something else than a system")
	}
	d, err := s.OpenSystem()
	if err != nil {
		return s, nil, err
	}
	if info.Version != "original" && !release.Newer(d.Version, info.Version) || release.Newer(d.MinApp, m.Version) {
		return s, nil, nil
	}
	return s, &d, nil
}

// InstallSystem starts to install the available system and returns at once.
func (m *Manager) InstallSystem(version string) error {
	return m.installSystem(version, false, func(f func()) { go f() })
}

func (m *Manager) installSystem(version string, auto bool, run func(func())) error {
	if err := m.supported(); err != nil {
		return err
	}
	if m.System == nil {
		return errors.New("the system of this hotspot cannot be updated")
	}
	trial, _ := m.Root.OnTrial()
	trial = trial || m.systemOnTrial()
	m.mu.Lock()
	switch {
	case m.state != "" || trial:
		m.mu.Unlock()
		return ErrBusy
	case m.sys.available == nil || m.sys.available.Version != version:
		m.mu.Unlock()
		return ErrOther
	}
	m.state, m.progress, m.err, m.sys.working = "downloading", 0, "", true
	s, ctx := m.sys.signed, m.ctx
	m.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	m.changed()
	run(func() {
		err := m.workSystem(ctx, s, version, auto)
		if err == nil {
			return // the Pi restarts
		}
		m.System.Discard()
		if ctx.Err() == nil {
			m.Logf("WARN", "Update: system %s was not installed: %v", version, err)
		}
		m.mu.Lock()
		m.state, m.progress, m.err, m.sys.working = "", 0, err.Error(), false
		m.mu.Unlock()
		m.changed()
	})
	return nil
}

// workSystem downloads while the radio works; only the restart waits for idle timeslots.
func (m *Manager) workSystem(ctx context.Context, s release.Signed, version string, auto bool) error {
	d, err := s.OpenSystem()
	if err != nil {
		return err
	}
	m.Logf("INFO", "Update: preparing system %s", version)
	need, err := m.System.Begin(s)
	if err != nil {
		return err
	}
	load := map[string]bool{}
	for _, p := range need {
		load[p.Name] = true
	}
	total, before := size(need), int64(0)
	for _, p := range d.Parts {
		if !load[p.Name] {
			if err := m.System.CopyPart(p.Name); err != nil {
				return err
			}
			continue
		}
		if err := m.downloadPart(ctx, p, before, total); err != nil {
			return err
		}
		before += p.Size
	}
	limit := manualWait
	if auto {
		limit = autoWait
	}
	m.set("waiting", 100)
	offered := func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.sys.available != nil && m.sys.available.Version == version
	}
	if err := m.waitIdle(ctx, offered, time.Now().Add(limit), auto); err != nil {
		return err
	}
	m.set("installing", 100)
	had := system.Had{Modem: m.Connected(), Network: m.Online != nil && m.Online()}
	if err := m.Hold(); err != nil {
		return err
	}
	m.Logf("INFO", "Update: restarting the Pi with system %s", version)
	m.set("restarting", 100)
	if err := m.System.Start(had); err != nil {
		m.Release()
		return err
	}
	return nil
}

func (m *Manager) downloadPart(ctx context.Context, p release.Part, before, total int64) error {
	ctx, cancel := context.WithTimeout(ctx, systemDownload)
	defer cancel()
	stall := time.AfterFunc(stallLimit, cancel)
	defer stall.Stop()
	res, err := m.get(ctx, p.URL)
	if err != nil {
		return fmt.Errorf("the download failed: %s", Reason(err, p.URL))
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the download failed: the server answered %s", res.Status)
	}
	if res.ContentLength >= 0 && res.ContentLength != p.Size {
		return errors.New("the download failed: the file has the wrong size")
	}
	return m.System.AddPart(p.Name, &progress{m: m, r: res.Body, n: before, size: total, shown: int(before * 100 / total), stall: stall, server: p.URL})
}

func (m *Manager) autoSystem(ctx context.Context) {
	if !m.systemWaits() || ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	v := m.sys.available.Version
	m.mu.Unlock()
	if err := m.installSystem(v, true, func(f func()) { f() }); err != nil {
		m.Logf("INFO", "Update: system %s was not installed: %v", v, err)
	}
}

// proveSystem watches a system that is on trial. If everything works for a minute it is
// kept. If not, the Pi restarts with the old one; the watchdog does that if this program
// does not get so far.
func (m *Manager) proveSystem(ctx context.Context) {
	if m.System == nil {
		return
	}
	info := m.System.Info()
	if !info.Trial {
		return
	}
	m.Logf("INFO", "Update: system %s is on trial", info.Version)
	limit := time.Now().Add(systemProve)
	var since time.Time
	for sleep(ctx, 5*time.Second) == nil {
		err := m.Healthy(info.Had.Modem)
		if err == nil && info.Had.Network && m.Online != nil && !m.Online() {
			err = errors.New("there is no network")
		}
		switch {
		case err != nil:
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		case time.Since(since) >= proveFor:
			if err = m.System.Confirm(); err == nil {
				m.Logf("INFO", "The update to system %s was successful", info.Version)
				m.changed()
				return
			}
			since = time.Time{}
		}
		if err == nil || time.Now().Before(limit) {
			continue
		}
		m.Logf("ERROR", "The update to system %s was not successful, going back to the previous one: %v", info.Version, err)
		m.set("restarting", 0)
		if err := m.System.GiveUp(); err != nil {
			m.Logf("ERROR", "Update: %v; the watchdog will restart the Pi", err)
		}
		return
	}
}

// systemNotice takes an announcement. It is only a hint, as for the program.
func (m *Manager) systemNotice(version string) {
	if m.System == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if a := m.sys.available; a != nil && a.Version != version {
		m.sys.available = nil // withdrawn or replaced
	}
	if version == m.sys.announced {
		return // once for each
	}
	m.sys.announced = version
	select {
	case m.systemNewsLocked() <- struct{}{}:
	default:
	}
}

func (m *Manager) systemNewsLocked() chan struct{} {
	if m.sys.news == nil {
		m.sys.news = make(chan struct{}, 1)
	}
	return m.sys.news
}

// watchSystem fetches each announced system once. Without a notice it does nothing.
func (m *Manager) watchSystem(ctx context.Context) {
	if m.System == nil {
		return
	}
	m.mu.Lock()
	news := m.systemNewsLocked()
	m.mu.Unlock()
	for {
		select {
		case <-news:
		case <-ctx.Done():
			return
		}
		for try := 0; try <= len(noticeRetry); try++ {
			wait := rand.N(max(m.NoticeDelay, 1))
			if try > 0 {
				wait = noticeRetry[try-1]
			}
			if sleep(ctx, wait) != nil {
				return
			}
			m.mu.Lock()
			v, a := m.sys.announced, m.sys.available
			m.mu.Unlock()
			info := m.System.Info()
			if v == "" || a != nil && a.Version == v || info.Error != "" ||
				info.Version != "original" && !release.Newer(v, info.Version) || m.supported() != nil {
				break
			}
			if err := m.Check(ctx); err == nil {
				break
			}
		}
	}
}

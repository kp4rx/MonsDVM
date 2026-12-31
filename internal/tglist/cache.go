package tglist

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"monsdvm/internal/config"
)

const (
	// MaxAge is how old a list gets before it is downloaded again.
	MaxAge = 7 * 24 * time.Hour

	forgetAfter = 60 * 24 * time.Hour // lists of networks that are no longer used
	settle      = 2 * time.Minute     // an old list waits until the Pi has started
	tick        = 15 * time.Second
	maxFile     = 32 << 20
)

// list is one download. Networks with the same URL share it.
type list struct {
	Fetched time.Time         `json:"fetched"`
	Names   map[uint32]string `json:"names"`

	fails int
	retry time.Time
}

type savedLists struct {
	Lists map[string]*list `json:"lists"` // by URL
}

func (l *list) due(now time.Time, settled bool) bool {
	switch {
	case l == nil:
		return true
	case l.fails > 0:
		return !now.Before(l.retry)
	case len(l.Names) == 0:
		return true
	}
	return settled && now.Sub(l.Fetched) >= MaxAge
}

// retryAfter gives a Pi that is still starting a few quick tries. After that, a
// server that does not answer is left alone for longer and longer.
func retryAfter(fails int) time.Duration {
	if fails <= 3 {
		return time.Duration(fails) * 20 * time.Second
	}
	return min(time.Hour<<min(fails-4, 5), 24*time.Hour)
}

// Run loads the saved lists, downloads those that are missing or older than MaxAge
// and saves them, until ctx ends. changed is called when there are new names.
func (m *Manager) Run(ctx context.Context, logf func(level, format string, args ...any), save func(path string, src *os.File) error, changed func()) {
	if m.load() {
		changed()
	}
	start := time.Now()
	for {
		counts, errs := m.refresh(ctx, func(l *list) bool { return l.due(time.Now(), time.Since(start) >= settle) })
		m.report(ctx, logf, counts, errs, save, changed)
		select {
		case <-ctx.Done():
			return
		case <-time.After(tick):
		}
	}
}

// RefreshNow downloads the lists of all enabled networks, however old they are.
func (m *Manager) RefreshNow(ctx context.Context, logf func(level, format string, args ...any), save func(path string, src *os.File) error, changed func()) (map[string]int, error) {
	m.load()
	counts, errs := m.refresh(ctx, func(*list) bool { return true })
	m.report(ctx, logf, counts, errs, save, changed)
	if len(counts) == 0 && len(errs) == 0 {
		return nil, errors.New("no enabled network has a talkgroup list")
	}
	var all []error
	for name, err := range errs {
		all = append(all, errors.New(name+": "+err.Error()))
	}
	return counts, errors.Join(all...)
}

func (m *Manager) report(ctx context.Context, logf func(level, format string, args ...any), counts map[string]int, errs map[string]error, save func(string, *os.File) error, changed func()) {
	if ctx.Err() == nil {
		for name, err := range errs {
			logf("WARN", "Could not download the talkgroup list for %s: %v", name, err)
		}
	}
	if len(counts) == 0 {
		return
	}
	for name, n := range counts {
		logf("INFO", "Downloaded the talkgroup list for %s: %d names", name, n)
	}
	changed()
	if err := m.save(save); err != nil {
		logf("WARN", "Could not save the talkgroup lists: %v", err)
	}
}

// load reads the saved lists once and reports whether there were any.
func (m *Manager) load() (found bool) {
	m.loadOnce.Do(func() {
		if m.path == "" {
			return
		}
		f, err := os.Open(m.path)
		if err != nil {
			return
		}
		defer f.Close()
		zr, err := gzip.NewReader(f)
		if err != nil {
			return
		}
		var s savedLists
		if json.NewDecoder(io.LimitReader(zr, maxFile)).Decode(&s) != nil {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		for url, l := range s.Lists {
			if l != nil && len(l.Names) > 0 && m.lists[url] == nil {
				m.lists[url] = l
				found = true
			}
		}
		m.assignLocked()
	})
	return found
}

func (m *Manager) save(save func(path string, src *os.File) error) error {
	if m.path == "" {
		return nil
	}
	tmp, err := os.CreateTemp("", "talkgroups-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	out := savedLists{Lists: map[string]*list{}}
	m.mu.Lock()
	used := map[string]bool{}
	for _, n := range m.networks {
		used[DefaultURLForNetwork(n)] = true
	}
	for url, l := range m.lists {
		if !used[url] && time.Since(l.Fetched) > forgetAfter {
			delete(m.lists, url)
		} else if len(l.Names) > 0 {
			out.Lists[url] = &list{Fetched: l.Fetched, Names: l.Names} // Names never change
		}
	}
	m.mu.Unlock()

	zw := gzip.NewWriter(tmp)
	if err := errors.Join(json.NewEncoder(zw).Encode(out), zw.Close()); err != nil {
		return err
	}
	return save(m.path, tmp)
}

// assignLocked gives every enabled network the names of its URL.
func (m *Manager) assignLocked() {
	for _, n := range m.networks {
		url := DefaultURLForNetwork(n)
		if old := m.from[n.Name]; old != "" && old != url {
			delete(m.byNet, n.Name)
			delete(m.from, n.Name)
		}
		if l := m.lists[url]; n.Enabled && l != nil && len(l.Names) > 0 {
			m.byNet[n.Name], m.from[n.Name] = l.Names, url
		}
	}
}

// Has reports whether the names of a network are loaded.
func (m *Manager) Has(network string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.byNet[network]) > 0
}

// Updated returns when the oldest list in use was downloaded, zero without any.
func (m *Manager) Updated() (oldest time.Time) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, n := range m.networks {
		if l := m.lists[DefaultURLForNetwork(n)]; n.Enabled && l != nil && len(l.Names) > 0 && (oldest.IsZero() || l.Fetched.Before(oldest)) {
			oldest = l.Fetched
		}
	}
	return oldest
}

// refresh downloads the lists of the enabled networks for which want is true.
func (m *Manager) refresh(ctx context.Context, want func(*list) bool) (map[string]int, map[string]error) {
	m.fetchMu.Lock()
	defer m.fetchMu.Unlock()

	names := map[string][]string{} // networks by URL
	m.mu.RLock()
	for _, n := range m.networks {
		if url := DefaultURLForNetwork(n); n.Enabled && url != "" && want(m.lists[url]) {
			names[url] = append(names[url], n.Name)
		}
	}
	m.mu.RUnlock()

	counts, errs := map[string]int{}, map[string]error{}
	for url, nets := range names {
		tgs, err := m.fetchURL(ctx, url)
		if ctx.Err() != nil {
			break
		}
		m.mu.Lock()
		l := m.lists[url]
		if l == nil {
			l = &list{}
			m.lists[url] = l
		}
		if err != nil {
			l.fails++
			l.retry = time.Now().Add(retryAfter(l.fails))
		} else {
			m.lists[url] = &list{Fetched: time.Now().UTC().Round(time.Second), Names: tgs}
			m.assignLocked()
		}
		m.mu.Unlock()
		for _, name := range nets {
			if err != nil {
				errs[name] = err
			} else {
				counts[name] = len(tgs)
			}
		}
	}
	return counts, errs
}

func normalized(networks []config.NetworkConfig) []config.NetworkConfig {
	cp := append([]config.NetworkConfig(nil), networks...)
	for i := range cp {
		cp[i].TGListURL = strings.TrimSpace(cp[i].TGListURL)
	}
	return cp
}

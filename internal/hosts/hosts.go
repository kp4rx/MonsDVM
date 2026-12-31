// Package hosts keeps the lists of reflectors to choose from.
//
//   - YSF, P25, NXDN and M17 come from DVRef (https://dvref.com/), which asks
//     every downloader for a callsign and allows a list every six hours.
//   - XRF, DCS and XLX (D-Star) come from the XLX registry, REF from a list built
//     into the program, completed at login by the D-Star servers themselves.
//   - FCS rooms are built in and refreshed from G4KLX's list.
//
// A list is downloaded only for modes in use or when the settings page asks. The
// last good copy is kept in one file, written rarely to spare the SD card.
package hosts

import (
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

//go:embed data
var builtin embed.FS

const (
	maxDownload = 4 << 20
	interval    = 7 * 24 * time.Hour
	minInterval = 6 * time.Hour // DVRef's limit for one list
	retry       = time.Hour
	maxRetry    = 24 * time.Hour
)

// source is one download. It can fill several lists.
type source struct {
	name  string
	kinds []mode.Kind
	url   string
	dvref bool
	parse func([]byte) (map[mode.Kind][]mode.Reflector, error)
	min   int // fewer entries than this are not a complete list
}

func sources() []*source {
	dvref := func(k mode.Kind, slug string, port, min int) *source {
		return &source{name: string(k), kinds: []mode.Kind{k}, url: "https://dvref.com/api/v2/" + slug + "/reflectors/",
			dvref: true, min: min, parse: func(b []byte) (map[mode.Kind][]mode.Reflector, error) { return parseDVRef(k, port, b) }}
	}
	return []*source{
		dvref(mode.KindYSF, "ysf", 42000, 500),
		dvref(mode.KindP25, "p25", 41000, 100),
		dvref(mode.KindNXDN, "nxdn", 41400, 100),
		dvref(mode.KindM17, "mrefd", 17000, 40),
		{name: "fcs", kinds: []mode.Kind{mode.KindFCS}, min: 1000, parse: parseFCS,
			url: "https://raw.githubusercontent.com/g4klx/YSFClients/HEAD/YSFGateway/FCSRooms.txt"},
		{name: "bm", kinds: []mode.Kind{mode.KindBM}, min: 20, parse: parseBM,
			url: "https://api.brandmeister.network/v2/master"},
		{name: "xlx", kinds: []mode.Kind{mode.KindXRF, mode.KindDCS, mode.KindXLX}, min: 300, parse: parseXLX,
			url: "http://xlxapi.rlx.lu/api.php?do=GetReflectorHostname"},
	}
}

// state is when a source was last tried and what came of it. Times are kept
// with the monotonic clock: a Pi has no battery clock and jumps after boot.
type state struct {
	fails       int
	tried, next time.Time
	fetched     time.Time
	err         string
}

// Manager holds the lists. Its methods are safe for concurrent use.
type Manager struct {
	path    string
	version string
	client  *http.Client
	sources []*source

	mu       sync.RWMutex
	callsign string
	custom   []config.HostConfig
	base     map[mode.Kind][]mode.Reflector // built in
	got      map[mode.Kind][]mode.Reflector // downloaded
	lists    map[mode.Kind][]mode.Reflector // merged and sorted by ID
	index    map[mode.Kind]map[string]int
	states   map[string]*state
	dirty    bool
	saveNext time.Time // after a write that failed

	// OnFirst is called after a download when a list was empty before. Set it
	// before Run.
	OnFirst func(mode.Kind)

	loadOnce sync.Once
	fetchMu  sync.Mutex // one download at a time
}

// New returns a manager for the lists saved at path. They are read when first
// needed, which takes a moment on a Pi Zero.
func New(path, version string, cfg *config.Config) *Manager {
	m := &Manager{
		path: path, version: version, sources: sources(),
		client: &http.Client{Timeout: 90 * time.Second, Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: 20 * time.Second}).DialContext,
			TLSHandshakeTimeout: 30 * time.Second, // slow on a Pi Zero that is still starting
		}},
		base: map[mode.Kind][]mode.Reflector{}, got: map[mode.Kind][]mode.Reflector{},
		lists: map[mode.Kind][]mode.Reflector{}, index: map[mode.Kind]map[string]int{}, states: map[string]*state{},
	}
	m.Configure(cfg)
	return m
}

func (m *Manager) load() {
	m.loadOnce.Do(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.loadBuiltin()
		m.loadSaved()
		for _, k := range Kinds() {
			m.mergeLocked(k)
		}
	})
}

// Configure takes the callsign and the user's own entries.
func (m *Manager) Configure(cfg *config.Config) {
	m.mu.Lock()
	m.callsign = strings.ToUpper(strings.TrimSpace(cfg.General.Callsign))
	m.custom = slices.Clone(cfg.Modes.Hosts)
	for _, k := range Kinds() {
		m.mergeLocked(k)
	}
	m.mu.Unlock()
}

// Kinds returns all lists.
func Kinds() []mode.Kind {
	return []mode.Kind{mode.KindYSF, mode.KindFCS, mode.KindREF, mode.KindXRF, mode.KindDCS, mode.KindXLX,
		mode.KindP25, mode.KindNXDN, mode.KindM17, mode.KindBM, mode.KindTGIF, mode.KindFreeDMR, mode.KindSystemX}
}

// Wanted returns the lists the enabled modes use.
func Wanted(cfg *config.Config) []mode.Kind {
	var out []mode.Kind
	md := &cfg.Modes
	if md.YSF.Enable {
		out = append(out, mode.KindYSF, mode.KindFCS)
	}
	if md.DStar.Enable {
		out = append(out, mode.KindXLX)
	}
	if md.P25.Enable {
		out = append(out, mode.KindP25)
	}
	if md.NXDN.Enable {
		out = append(out, mode.KindNXDN)
	}
	if md.M17.Enable {
		out = append(out, mode.KindM17)
	}
	return out
}

// List returns a list sorted by ID. The caller must not change it.
func (m *Manager) List(k mode.Kind) []mode.Reflector {
	m.load()
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.lists[k]
}

// Find returns an entry by ID, or by name if no ID matches, ignoring case.
func (m *Manager) Find(k mode.Kind, id string) (mode.Reflector, bool) {
	id = strings.ToUpper(strings.TrimSpace(id))
	if id == "" {
		return mode.Reflector{}, false
	}
	m.load()
	m.mu.RLock()
	defer m.mu.RUnlock()
	if i, ok := m.index[k][id]; ok {
		return m.lists[k][i], true
	}
	if k != mode.KindYSF && k != mode.KindFCS {
		return mode.Reflector{}, false
	}
	for _, r := range m.lists[k] {
		if strings.EqualFold(strings.TrimSpace(r.Name), id) {
			return r, true
		}
	}
	return mode.Reflector{}, false
}

// ListStatus describes a list for the settings page.
type ListStatus struct {
	Kind    mode.Kind `json:"kind"`
	Count   int       `json:"count"`
	AgeSec  float64   `json:"age_sec,omitempty"` // since the last download, 0 if none since the start
	WaitSec float64   `json:"wait_sec,omitempty"`
	Error   string    `json:"error,omitempty"`
}

// Status describes a list.
func (m *Manager) Status(k mode.Kind) ListStatus {
	m.load()
	m.mu.RLock()
	defer m.mu.RUnlock()
	st := ListStatus{Kind: k, Count: len(m.lists[k])}
	if src := m.sourceOf(k); src != nil {
		if s := m.states[src.name]; s != nil {
			st.Error = s.err
			if !s.fetched.IsZero() {
				st.AgeSec = time.Since(s.fetched).Seconds()
			}
			st.WaitSec = max(0, time.Until(s.tried.Add(minWait(src))).Seconds())
		}
	}
	return st
}

func minWait(src *source) time.Duration {
	if src.dvref {
		return minInterval
	}
	return time.Minute
}

func (m *Manager) sourceOf(k mode.Kind) *source {
	for _, s := range m.sources {
		if slices.Contains(s.kinds, k) {
			return s
		}
	}
	return nil
}

// ErrTooSoon is returned when a source does not allow another download yet.
var ErrTooSoon = errors.New("this list was requested recently")

// Refresh downloads a list now, unless its source does not allow that yet.
func (m *Manager) Refresh(ctx context.Context, k mode.Kind) error {
	src := m.sourceOf(k)
	if src == nil {
		return nil // built in
	}
	m.load()
	m.fetchMu.Lock()
	defer m.fetchMu.Unlock()
	m.mu.Lock()
	s := m.states[src.name]
	if s == nil {
		s = &state{}
		m.states[src.name] = s
	}
	if wait := time.Until(s.tried.Add(minWait(src))); !s.tried.IsZero() && wait > 0 && wait <= minWait(src) && s.err != errNoCallsign.Error() {
		m.mu.Unlock()
		return fmt.Errorf("%w; it can be updated again in %s", ErrTooSoon, wait.Round(time.Minute))
	}
	s.tried = time.Now()
	call := m.callsign
	m.mu.Unlock()

	lists, err := m.download(ctx, src, call)

	var first []mode.Kind
	defer func() { // after the lock is released
		for _, kind := range first {
			if m.OnFirst != nil {
				m.OnFirst(kind)
			}
		}
	}()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		s.err = err.Error()
		s.next = time.Now().Add(min(max(retry, minWait(src))<<min(s.fails, 5), maxRetry))
		s.fails++
		return err
	}
	s.err, s.fails, s.fetched = "", 0, time.Now()
	m.dirty = true // also if only the date changed
	s.next = s.fetched.Add(interval + rand.N(2*time.Hour))
	for kind, l := range lists {
		sortList(l)
		if !reflect.DeepEqual(m.got[kind], l) {
			m.got[kind] = l
			if len(m.lists[kind]) == 0 {
				first = append(first, kind)
			}
			m.mergeLocked(kind)
		}
	}
	return nil
}

var errNoCallsign = errors.New("set your callsign first; the list's operator asks for it")

func (m *Manager) download(ctx context.Context, src *source, call string) (map[mode.Kind][]mode.Reflector, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "MonsDVM/"+m.version)
	if src.dvref {
		if call == "" || call == "N0CALL" || strings.ContainsFunc(call, func(r rune) bool {
			return (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '/'
		}) {
			return nil, errNoCallsign
		}
		base, _, _ := strings.Cut(call, "-")
		req.Header.Set("X-DVRef-Callsign", base)
		req.Header.Set("X-DVRef-Contact", "https://www.qrz.com/db/"+base)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, errors.New("the server allows one download every few hours; keeping the current list")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the server answered HTTP %d; keeping the current list", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDownload+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxDownload {
		return nil, errors.New("the list is too large; keeping the current one")
	}
	lists, err := src.parse(body)
	if err != nil {
		return nil, fmt.Errorf("not a reflector list (%w); keeping the current one", err)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, k := range src.kinds {
		if n := len(lists[k]); n < src.min || n*2 < len(m.got[k]) {
			return nil, fmt.Errorf("the list has only %d entries; keeping the current one", n)
		}
	}
	return lists, nil
}

// Run keeps the wanted lists fresh until ctx ends. save wraps the writing of the
// file, which unlocks the SD card.
func (m *Manager) Run(ctx context.Context, wanted []mode.Kind, logf func(level, format string, args ...any), save func(path string, src *os.File) error) {
	wait := time.Minute + rand.N(2*time.Minute) // after the ID list has loaded
	if m.missing(wanted) {
		wait = 15 * time.Second
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = 5 * time.Minute
		done := map[string]bool{}
		for _, k := range wanted {
			src := m.sourceOf(k)
			if src == nil || done[src.name] || !m.due(src) {
				continue
			}
			done[src.name] = true
			switch err := m.Refresh(ctx, k); {
			case ctx.Err() != nil:
				return
			case errors.Is(err, ErrTooSoon):
			case err != nil:
				logf("WARN", "Could not update the %s list: %v", strings.ToUpper(src.name), err)
			default:
				logf("INFO", "Updated the %s list: %d entries", strings.ToUpper(src.name), len(m.List(k)))
			}
		}
		if err := m.saveIfDue(save); err != nil {
			logf("WARN", "Could not save the reflector lists: %v", err)
		}
	}
}

func (m *Manager) missing(wanted []mode.Kind) bool {
	for _, k := range wanted {
		if len(m.List(k)) == 0 {
			return true
		}
	}
	return false
}

func (m *Manager) due(src *source) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.states[src.name]
	return s == nil || !time.Now().Before(s.next)
}

// saved is the file format.
type saved struct {
	Lists   map[mode.Kind][]mode.Reflector `json:"lists"`
	Fetched map[string]time.Time           `json:"fetched,omitempty"` // by source
}

// saveIfDue writes the lists after a download.
func (m *Manager) saveIfDue(save func(path string, src *os.File) error) error {
	m.mu.Lock()
	if m.path == "" || !m.dirty || time.Now().Before(m.saveNext) {
		m.mu.Unlock()
		return nil
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	fetched := map[string]time.Time{}
	for name, s := range m.states {
		if !s.fetched.IsZero() {
			fetched[name] = s.fetched.UTC().Round(time.Second)
		}
	}
	err := json.NewEncoder(zw).Encode(saved{m.got, fetched})
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	m.dirty = false
	m.mu.Unlock()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "reflectors-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		return err
	}
	if err := save(m.path, tmp); err != nil {
		m.mu.Lock()
		m.dirty, m.saveNext = true, time.Now().Add(retry)
		m.mu.Unlock()
		return err
	}
	return nil
}

func (m *Manager) loadSaved() {
	f, err := os.Open(m.path)
	if err != nil {
		return
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return
	}
	var s saved
	if json.NewDecoder(io.LimitReader(zr, 8*maxDownload)).Decode(&s) != nil {
		return
	}
	for _, k := range Kinds() {
		if len(s.Lists[k]) > 0 {
			sortList(s.Lists[k])
			m.got[k] = s.Lists[k]
		}
	}
	for name, at := range s.Fetched {
		m.states[name] = &state{fetched: at, tried: at, next: at.Add(interval)}
	}
}

func (m *Manager) loadBuiltin() {
	read := func(name string) []byte {
		f, err := builtin.Open("data/" + name)
		if err != nil {
			return nil
		}
		defer f.Close()
		zr, err := gzip.NewReader(f)
		if err != nil {
			return nil
		}
		b, _ := io.ReadAll(zr)
		return b
	}
	if l, err := parseFCS(read("FCSRooms.txt.gz")); err == nil {
		m.base[mode.KindFCS] = l[mode.KindFCS]
	}
	if l, err := parseBM(read("BM_Masters.json.gz")); err == nil {
		m.base[mode.KindBM] = l[mode.KindBM]
	}
	for k, v := range dmrServers() {
		m.base[k] = v
	}
	if l, err := parseDStarJSON(read("DStar_Hosts.json.gz")); err == nil {
		for k, v := range l {
			m.base[k] = v
		}
	}
}

// mergeLocked builds a list from the built-in entries, the downloaded ones and
// the user's own. Later ones win, with one exception: a built-in host name beats
// a downloaded address, because the XLX registry reuses the numbers of other
// XRF and DCS reflectors.
func (m *Manager) mergeLocked(k mode.Kind) {
	byID := map[string]mode.Reflector{}
	replace := (k == mode.KindFCS || k == mode.KindBM) && len(m.got[k]) > 0 // the download is complete
	if !replace {
		for _, r := range m.base[k] {
			byID[r.ID] = r
		}
	}
	for _, r := range m.got[k] {
		if b, ok := byID[r.ID]; ok && net.ParseIP(b.Host) == nil {
			continue
		}
		byID[r.ID] = r
	}
	for _, h := range m.custom {
		if !strings.EqualFold(h.List, string(k)) || strings.TrimSpace(h.ID) == "" || strings.TrimSpace(h.Host) == "" {
			continue
		}
		r := mode.Reflector{ID: strings.ToUpper(strings.TrimSpace(h.ID)), Name: h.Name, Host: strings.TrimSpace(h.Host), Port: h.Port}
		if r.Port <= 0 || r.Port > 65535 {
			r.Port = usualPort(k)
		}
		if r.Name == "" {
			r.Name = r.ID
		}
		byID[r.ID] = r
	}
	l := make([]mode.Reflector, 0, len(byID))
	for _, r := range byID {
		l = append(l, r)
	}
	sortList(l)
	idx := make(map[string]int, len(l))
	for i, r := range l {
		idx[strings.ToUpper(r.ID)] = i
	}
	m.lists[k], m.index[k] = l, idx
}

// sortList sorts by ID, numbers by value.
func sortList(l []mode.Reflector) {
	sort.SliceStable(l, func(i, j int) bool {
		a, b := l[i].ID, l[j].ID
		x, errA := strconv.Atoi(a)
		y, errB := strconv.Atoi(b)
		if errA == nil && errB == nil && x != y {
			return x < y
		}
		return a < b
	})
}

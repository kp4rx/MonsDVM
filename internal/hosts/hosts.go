// Package hosts keeps the lists of reflectors and of DMR servers to choose from.
//
// All of them come from the MonsDVM console (config.UpdateConfig.Address), which
// gets them from their operators; docs/remote-protocol.md, Lists, has the format. The
// operators allow few downloads, so hotspots never ask them. The hotspot tells the
// console nothing about itself, and neither telemetry nor remote management is needed.
//
// Copies of the lists are built into the program, for a hotspot that is new or
// offline. REF reflectors are only built in; the D-Star servers complete them at login.
//
// The console is asked once a week for the lists in use, and answers "not changed"
// most of the time. The last good copies are kept in one file. Lists are read into
// memory when they are first needed.
package hosts

import (
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
	"monsdvm/internal/update"
)

//go:embed data/*.gz
var builtin embed.FS

const (
	maxDownload = 4 << 20
	interval    = config.MinListHours * time.Hour
	manualWait  = time.Minute
	firstRetry  = 5 * time.Minute // the Wi-Fi may still be starting
	retry       = time.Hour
	maxRetry    = 24 * time.Hour

	// The console makes its lists on Sundays at 3:00 in Chicago. Hotspots ask some
	// hours later, spread over half a day so that they do not come all at once.
	settle = 4 * time.Hour
	spread = 12 * time.Hour
)

// source is a file on the console. It can fill several lists.
type source struct {
	name  string
	kinds []mode.Kind
	min   int // fewer entries than this are not a complete list
}

func newSources() []*source {
	return []*source{
		{"ysf", []mode.Kind{mode.KindYSF}, 500},
		{"fcs", []mode.Kind{mode.KindFCS}, 1000},
		{"xlx", []mode.Kind{mode.KindXLX, mode.KindXRF, mode.KindDCS}, 300},
		{"p25", []mode.Kind{mode.KindP25}, 100},
		{"nxdn", []mode.Kind{mode.KindNXDN}, 100},
		{"m17", []mode.Kind{mode.KindM17}, 40},
		{"bm", []mode.Kind{mode.KindBM}, 20},
		{"dmr", []mode.Kind{mode.KindTGIF, mode.KindFreeDMR, mode.KindSystemX}, 1},
	}
}

// state is when a source was last asked for and what came of it.
type state struct {
	fails   int
	tried   time.Time // only of this run of the program, with the monotonic clock
	checked time.Time // the last good answer, also if nothing had changed
	next    time.Time // of the automatic checks
	tag     string    // of the version in memory or in the file
	err     string
}

// Manager holds the lists. Its methods are safe for concurrent use.
type Manager struct {
	path    string
	version string
	client  *http.Client
	sources []*source

	mu       sync.RWMutex
	server   string
	custom   []config.HostConfig
	base     map[mode.Kind][]mode.Reflector // built in
	got      map[mode.Kind][]mode.Reflector // from the console
	lists    map[mode.Kind][]mode.Reflector // merged and sorted by ID, only what was needed
	index    map[mode.Kind]map[string]int
	states   map[string]*state // by source, all of them
	changed  map[string]bool   // sources with new lists that are not in the file
	dirty    bool              // the file must be written, perhaps only for the dates
	saveNext time.Time         // after a write that failed

	// OnFirst is called after the first download of a list, which can have reflectors
	// that were unknown before. Set it before Run.
	OnFirst func(mode.Kind)

	loadMu  sync.Mutex // held while files are read, which takes a moment on a Pi Zero
	fetchMu sync.Mutex // one download at a time
}

// New returns a manager for the lists saved at path.
func New(path, version string, cfg *config.Config) *Manager {
	m := &Manager{
		path: path, version: version, sources: newSources(),
		client: &http.Client{Timeout: 90 * time.Second, CheckRedirect: checkRedirect, Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: 20 * time.Second}).DialContext,
			TLSHandshakeTimeout: 30 * time.Second, // slow on a Pi Zero that is still starting
			IdleConnTimeout:     30 * time.Second,
			ForceAttemptHTTP2:   true,
		}},
		base: map[mode.Kind][]mode.Reflector{}, got: map[mode.Kind][]mode.Reflector{},
		lists: map[mode.Kind][]mode.Reflector{}, index: map[mode.Kind]map[string]int{},
		states: map[string]*state{}, changed: map[string]bool{},
	}
	s := m.readSaved(false)
	for _, src := range m.sources {
		st := &state{}
		if at := s.Fetched[src.name]; !at.IsZero() {
			st.checked, st.next, st.tag = at, nextCheck(at), s.Tags[src.name]
		}
		m.states[src.name] = st
	}
	m.Configure(cfg)
	return m
}

func checkRedirect(r *http.Request, via []*http.Request) error {
	if len(via) > 3 || r.URL.Scheme != via[0].URL.Scheme || !config.UpdateURLAllowed(r.URL) {
		return errors.New("it redirects to a wrong address")
	}
	r.Header.Del("Referer")
	return nil
}

// Configure takes the address of the console and the user's own entries.
func (m *Manager) Configure(cfg *config.Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.server = cfg.Update.Address()
	m.custom = slices.Clone(cfg.Modes.Hosts)
	for k := range m.lists {
		m.mergeLocked(k)
	}
}

// Kinds returns all lists.
func Kinds() []mode.Kind {
	return []mode.Kind{mode.KindYSF, mode.KindFCS, mode.KindREF, mode.KindXRF, mode.KindDCS, mode.KindXLX,
		mode.KindP25, mode.KindNXDN, mode.KindM17, mode.KindBM, mode.KindTGIF, mode.KindFreeDMR, mode.KindSystemX}
}

// Wanted returns the lists that the enabled modes and DMR networks use.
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
	if cfg.DMR.Enable {
		for _, n := range cfg.Networks {
			if k := DMRKind(n.Address); n.Enabled && k != "" && !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	return out
}

// load reads a list, unless it is in memory already.
func (m *Manager) load(k mode.Kind) {
	loaded := func() bool {
		m.mu.RLock()
		defer m.mu.RUnlock()
		_, ok := m.lists[k]
		return ok
	}
	if loaded() {
		return
	}
	m.loadMu.Lock()
	defer m.loadMu.Unlock()
	if loaded() {
		return
	}
	kinds := []mode.Kind{k}
	if src := m.sourceOf(k); src != nil {
		kinds = slices.Clone(src.kinds)
		if src.name == "xlx" {
			kinds = append(kinds, mode.KindREF)
		}
	}
	saved := m.readSaved(true)
	got, base := map[mode.Kind][]mode.Reflector{}, map[mode.Kind][]mode.Reflector{}
	for _, kind := range kinds {
		var l []mode.Reflector
		if raw := saved.Lists[kind]; raw != nil && json.Unmarshal(raw, &l) == nil && len(l) > 0 {
			got[kind] = l
		} else if m.sourceOf(kind) != nil && m.sourceOf(kind).name != "xlx" {
			base[kind] = builtinList(kind)
		}
	}
	if slices.Contains(kinds, mode.KindREF) {
		base = dstarLists()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, kind := range kinds {
		if m.got[kind] == nil { // a download may have been faster
			m.got[kind] = got[kind]
		}
		m.base[kind] = base[kind]
		m.mergeLocked(kind)
	}
}

// List returns a list sorted by ID. The caller must not change it.
func (m *Manager) List(k mode.Kind) []mode.Reflector {
	m.load(k)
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
	m.load(k)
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
	AgeSec  float64   `json:"age_sec,omitempty"`  // since the last good answer of the console, 0 if there was none
	WaitSec float64   `json:"wait_sec,omitempty"` // until it can be updated by hand again
	Error   string    `json:"error,omitempty"`    // of the last try; the list from before stays
}

// Status describes a list.
func (m *Manager) Status(k mode.Kind) ListStatus {
	m.load(k)
	m.mu.RLock()
	defer m.mu.RUnlock()
	st := ListStatus{Kind: k, Count: len(m.lists[k])}
	if src := m.sourceOf(k); src != nil {
		s := m.states[src.name]
		st.Error = s.err
		if !s.checked.IsZero() {
			st.AgeSec = max(1, time.Since(s.checked).Seconds()) // a Pi has no clock until it is online
		}
		st.WaitSec = s.wait().Seconds()
	}
	return st
}

// wait is how long nobody can ask again by hand.
func (s *state) wait() time.Duration {
	if s.tried.IsZero() {
		return 0
	}
	return max(0, time.Until(s.tried.Add(manualWait)))
}

func (m *Manager) sourceOf(k mode.Kind) *source {
	for _, s := range m.sources {
		if slices.Contains(s.kinds, k) {
			return s
		}
	}
	return nil
}

func (m *Manager) sourcesOf(kinds []mode.Kind) []*source {
	var out []*source
	for _, k := range kinds {
		if s := m.sourceOf(k); s != nil && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

var (
	// ErrTooSoon is returned if somebody asks by hand again and again.
	ErrTooSoon = errors.New("the lists were updated less than a minute ago")

	errNoServer    = errors.New("this version of MonsDVM has no server for lists; it uses the ones built in")
	errUnreachable = errors.New("the server for lists cannot be reached")
)

// Refresh asks the console for lists now, for a user. Lists asked for within the
// last minute are left out; if that is all of them, the answer is ErrTooSoon.
func (m *Manager) Refresh(ctx context.Context, kinds ...mode.Kind) error {
	srcs := m.sourcesOf(kinds)
	if len(srcs) == 0 {
		return nil // built in
	}
	m.mu.RLock()
	none := m.server == ""
	m.mu.RUnlock()
	if none {
		return errNoServer
	}
	m.fetchMu.Lock()
	defer m.fetchMu.Unlock()
	m.mu.RLock()
	due := slices.DeleteFunc(srcs, func(s *source) bool { return m.states[s.name].wait() > 0 })
	m.mu.RUnlock()
	if len(due) == 0 {
		return ErrTooSoon
	}
	var all []error
	for _, r := range m.fetch(ctx, due, false) {
		if r.err != nil && !slices.ContainsFunc(all, func(e error) bool { return e.Error() == r.err.Error() }) {
			all = append(all, r.err)
		}
	}
	return errors.Join(all...)
}

type result struct {
	src     *source
	changed bool
	err     error
}

// fetch asks for some lists, one after the other. Needs m.fetchMu. If the console
// cannot be reached, it does not ask for the others.
func (m *Manager) fetch(ctx context.Context, srcs []*source, automatic bool) []result {
	var out []result
	var down error
	for _, src := range srcs {
		r := result{src: src, err: down}
		if down == nil {
			r.changed, r.err = m.fetchOne(ctx, src, automatic)
			if errors.Is(r.err, errUnreachable) {
				down = r.err
			}
		} else {
			m.failed(src, down, automatic)
		}
		if ctx.Err() != nil {
			break
		}
		out = append(out, r)
	}
	return out
}

func (m *Manager) fetchOne(ctx context.Context, src *source, automatic bool) (changed bool, err error) {
	m.load(src.kinds[0]) // a tag only counts together with its list
	m.mu.Lock()
	s := m.states[src.name]
	before := s.tried
	s.tried = time.Now()
	server, tag := m.server, s.tag
	for _, k := range src.kinds {
		if len(m.got[k]) == 0 {
			tag = ""
		}
	}
	m.mu.Unlock()

	lists, tag, err := m.download(ctx, src, server, tag)
	if ctx.Err() != nil { // not the console's fault
		m.mu.Lock()
		s.tried = before
		m.mu.Unlock()
		return false, ctx.Err()
	}
	if err != nil {
		m.failed(src, err, automatic)
		return false, err
	}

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
	now := time.Now()
	s.err, s.fails, s.tag, s.checked, s.next = "", 0, tag, now, nextCheck(now)
	// The date of an automatic check must survive a restart, or the hotspot would ask
	// again too early. After a click it is not worth a write.
	m.dirty = m.dirty || automatic
	if lists == nil {
		return false, nil
	}
	m.dirty, m.changed[src.name] = true, true
	for _, kind := range src.kinds {
		if len(m.got[kind]) == 0 {
			first = append(first, kind)
		}
		m.got[kind] = lists[kind]
		if !adds(kind) {
			delete(m.base, kind)
		}
		m.mergeLocked(kind)
	}
	return true, nil
}

func (m *Manager) failed(src *source, err error, automatic bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, now := m.states[src.name], time.Now()
	s.tried, s.err = now, err.Error()
	if !automatic && now.Before(s.next) {
		return // a click that failed is no reason to ask by itself earlier than planned
	}
	wait := firstRetry
	if s.fails > 0 {
		wait = min(retry<<min(s.fails-1, 5), maxRetry)
	}
	s.fails++
	s.next = now.Add(wait + rand.N(wait/4))
}

// download returns no lists if they are still those with the given tag.
func (m *Manager) download(ctx context.Context, src *source, server, tag string) (map[mode.Kind][]mode.Reflector, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/lists/"+src.name+".json", nil)
	if err != nil {
		return nil, "", errUnreachable // the address, which must not get into the log
	}
	req.Header.Set("User-Agent", "MonsDVM/"+m.version)
	if tag != "" {
		req.Header.Set("If-None-Match", tag)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s", errUnreachable, update.Reason(err, server))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && tag != "":
		return nil, tag, nil
	case resp.StatusCode == http.StatusNotFound:
		return nil, "", errors.New("the server does not have this list yet")
	case resp.StatusCode != http.StatusOK:
		return nil, "", fmt.Errorf("the server for lists answered HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDownload+1))
	if err != nil {
		return nil, "", errors.New("the download was interrupted")
	}
	if len(body) > maxDownload {
		return nil, "", errors.New("the list is too large")
	}
	lists, err := src.parse(body)
	return lists, resp.Header.Get("ETag"), err
}

// weekStart returns the last Sunday 3:00 in Chicago up to t.
func weekStart(t time.Time) time.Time {
	l := t.In(central)
	at := time.Date(l.Year(), l.Month(), l.Day()-int(l.Weekday()), 3, 0, 0, 0, central)
	if at.After(t) {
		at = at.AddDate(0, 0, -7)
	}
	return at
}

var central = func() *time.Location {
	z, err := time.LoadLocation("America/Chicago")
	if err != nil {
		return time.FixedZone("CST", -6*3600)
	}
	return z
}()

// nextCheck returns when to ask by itself after a good answer: at least 7 days
// later, on a Sunday after the console has made its new lists. It has no monotonic
// time, because it is compared with the clock, which a Pi only has once it is online.
func nextCheck(last time.Time) time.Time {
	earliest := last.Round(0).Add(interval)
	week := weekStart(earliest)
	from := week.Add(settle)
	if !earliest.Before(from.Add(spread)) {
		from = weekStart(week.AddDate(0, 0, 8)).Add(settle)
	}
	if earliest.After(from) {
		return earliest // the time of last week
	}
	return from.Add(rand.N(spread))
}

// Run keeps the wanted lists fresh until ctx ends. save wraps the writing of the
// file, which unlocks the SD card.
func (m *Manager) Run(ctx context.Context, wanted []mode.Kind, logf func(level, format string, args ...any), save func(path string, src *os.File) error) {
	for _, k := range wanted {
		m.load(k) // now, so that nobody has to wait for it later
	}
	m.mu.RLock()
	server := m.server
	m.mu.RUnlock()
	srcs := m.sourcesOf(wanted)
	if server == "" || len(srcs) == 0 {
		return
	}
	wait := time.Minute + rand.N(2*time.Minute) // after the ID list has loaded
	if len(m.due(srcs, true)) > 0 {
		wait = 15*time.Second + rand.N(30*time.Second)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = 5 * time.Minute
		m.check(ctx, srcs, logf)
		if ctx.Err() != nil {
			return
		}
		if err := m.saveIfDue(save); err != nil {
			logf("WARN", "Could not save the lists of reflectors and servers: %v", err)
		}
	}
}

// check asks for the lists that are due.
func (m *Manager) check(ctx context.Context, srcs []*source, logf func(level, format string, args ...any)) {
	m.fetchMu.Lock()
	defer m.fetchMu.Unlock()
	var same []string
	var errs []error
	for _, r := range m.fetch(ctx, m.due(srcs, false), true) {
		name := strings.ToUpper(r.src.name)
		switch {
		case errors.Is(r.err, errUnreachable):
			if len(errs) == 0 {
				logf("WARN", "Could not update the lists of reflectors and servers: %v", r.err)
			}
			errs = append(errs, r.err)
		case r.err != nil:
			logf("WARN", "Could not update the %s list: %v", name, r.err)
		case r.changed:
			logf("INFO", "Updated the %s list: %d entries", name, len(m.List(r.src.kinds[0])))
		default:
			same = append(same, name)
		}
	}
	if len(same) > 0 {
		logf("INFO", "Lists without changes: %s", strings.Join(same, ", "))
	}
}

// due returns the sources to ask for now, or those that never were.
func (m *Manager) due(srcs []*source, never bool) []*source {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*source
	for _, src := range srcs {
		s := m.states[src.name]
		if never && s.checked.IsZero() && s.fails == 0 || !never && !time.Now().Before(s.next) {
			out = append(out, src)
		}
	}
	return out
}

// saved is the file format. 0.11 had no tags.
type saved struct {
	Lists   map[mode.Kind]json.RawMessage `json:"lists"`
	Fetched map[string]time.Time          `json:"fetched,omitempty"` // last good answer, by source
	Tags    map[string]string             `json:"tags,omitempty"`    // ETag, by source
}

// readSaved returns what is in the file, with or without the lists.
func (m *Manager) readSaved(lists bool) (s saved) {
	f, err := os.Open(m.path)
	if err != nil {
		return saved{}
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return saved{}
	}
	d := json.NewDecoder(io.LimitReader(zr, 8*maxDownload))
	if lists {
		if d.Decode(&s) != nil {
			return saved{}
		}
		return s
	}
	var x struct {
		Fetched map[string]time.Time `json:"fetched"`
		Tags    map[string]string    `json:"tags"`
	}
	if d.Decode(&x) != nil {
		return saved{}
	}
	return saved{Fetched: x.Fetched, Tags: x.Tags}
}

// saveIfDue writes the file if something changed. Lists that did not change are
// copied from the old one, because not all of them are in memory.
func (m *Manager) saveIfDue(save func(path string, src *os.File) error) error {
	m.mu.RLock()
	idle := m.path == "" || !m.dirty || time.Now().Before(m.saveNext)
	m.mu.RUnlock()
	if idle {
		return nil
	}
	old := m.readSaved(true)
	out := saved{Lists: old.Lists, Fetched: map[string]time.Time{}, Tags: map[string]string{}}
	if out.Lists == nil {
		out.Lists = map[mode.Kind]json.RawMessage{}
	}
	m.mu.Lock()
	written := maps.Clone(m.changed)
	fresh := map[mode.Kind][]mode.Reflector{}
	for _, src := range m.sources {
		if s := m.states[src.name]; !s.checked.IsZero() {
			out.Fetched[src.name] = s.checked.UTC().Round(time.Second)
			if s.tag != "" {
				out.Tags[src.name] = s.tag
			}
		}
		for _, k := range src.kinds {
			if m.changed[src.name] || out.Lists[k] == nil && len(m.got[k]) > 0 {
				fresh[k] = m.got[k] // is replaced, never changed in place
			}
		}
	}
	m.dirty = false
	clear(m.changed)
	m.mu.Unlock()

	err := func() error {
		for k, l := range fresh {
			b, err := json.Marshal(l)
			if err != nil {
				return err
			}
			out.Lists[k] = b
		}
		tmp, err := os.CreateTemp("", "reflectors-*")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		defer tmp.Close()
		zw := gzip.NewWriter(tmp)
		if err := errors.Join(json.NewEncoder(zw).Encode(out), zw.Close()); err != nil {
			return err
		}
		return save(m.path, tmp)
	}()
	if err != nil {
		m.mu.Lock()
		m.dirty, m.saveNext = true, time.Now().Add(retry)
		maps.Copy(m.changed, written)
		m.mu.Unlock()
	}
	return err
}

// adds tells whether a downloaded list only completes the built-in one.
func adds(k mode.Kind) bool {
	return k == mode.KindXRF || k == mode.KindDCS || k == mode.KindXLX
}

// mergeLocked builds a list from the downloaded entries, or else the built-in
// ones, and the user's own, which always win. The downloaded XLX, XRF and DCS lists
// only add to the built-in ones, and a built-in host name beats a downloaded address:
// the XLX registry reuses the numbers of other XRF and DCS reflectors.
func (m *Manager) mergeLocked(k mode.Kind) {
	byID := map[string]mode.Reflector{}
	if adds(k) || len(m.got[k]) == 0 {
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

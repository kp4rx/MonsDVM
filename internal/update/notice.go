package update

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"time"

	"monsdvm/internal/release"
)

const (
	maxNotice = 256 // bytes
	// However often something is announced, by whomever, the server is not asked more
	// often than this.
	maxPerHour = 4
)

// Pauses after failed attempts to fetch an announced release. After the last one
// it takes another notice, and the same one comes again with every report of
// telemetry, so noticeRest keeps that from becoming a regular question.
var (
	noticeRetry = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}
	noticeRest  = 6 * time.Hour
)

// Notice takes an announcement from the MQTT server. It proves nothing: it only
// makes the hotspot look at the signed release. It does not block.
func (m *Manager) Notice(payload []byte) {
	var n struct {
		V       int     `json:"v"`
		Version *string `json:"version"`
		System  *string `json:"system"` // of Alpine; missing from older consoles
	}
	if len(payload) > maxNotice || json.Unmarshal(payload, &n) != nil || n.V != 1 || n.Version == nil ||
		*n.Version != "" && !release.ValidVersion(*n.Version) {
		return
	}
	if n.System != nil && (*n.System == "" || release.ValidVersion(*n.System)) {
		m.systemNotice(*n.System)
	}
	m.mu.Lock()
	if *n.Version != m.announced {
		m.settled = ""
	}
	m.announced, m.noticed = *n.Version, true
	m.wakeLocked()
	m.mu.Unlock()
}

func (m *Manager) wakeLocked() {
	select {
	case m.newsLocked() <- struct{}{}:
	default:
	}
}

func (m *Manager) newsLocked() chan struct{} {
	if m.news == nil {
		m.news = make(chan struct{}, 1)
	}
	return m.news
}

// look compares the last notice with what is known. It returns the version to
// fetch, "" for none, and whether a notice came since the last time.
func (m *Manager) look() (fetch string, noticed bool) {
	if m.supported() != nil {
		return "", false
	}
	m.mu.Lock()
	noticed, m.noticed = m.noticed, false
	v, offered, forget := m.announced, "", false
	if m.available != nil {
		offered = m.available.Version
	}
	if release.Newer(v, m.Version) && v != offered && v != m.settled {
		fetch = v
	} else if noticed && offered != "" && v != offered && (v == "" || v != m.settled) {
		m.available, forget = nil, true
	}
	m.mu.Unlock()
	if forget {
		m.Logf("INFO", "Update: version %s was withdrawn", offered)
		m.changed()
		m.keep()
	}
	return fetch, noticed
}

// watch fetches each announced release once. Without a notice it does nothing.
func (m *Manager) watch(ctx context.Context) {
	m.mu.Lock()
	news := m.newsLocked()
	m.mu.Unlock()
	var (
		version string      // being fetched
		tries   int         // for it
		next    time.Time   // not before
		asked   []time.Time // the last hour
	)
	for ctx.Err() == nil {
		v, noticed := m.look()
		if v != version {
			version, tries, next = v, 0, time.Now().Add(rand.N(max(m.NoticeDelay, 1)))
		}
		if v == "" || tries > len(noticeRetry) && !(noticed && !time.Now().Before(next)) {
			select {
			case <-news:
			case <-ctx.Done():
			}
			continue
		}
		now := time.Now()
		for len(asked) > 0 && now.Sub(asked[0]) >= time.Hour {
			asked = asked[1:]
		}
		at := next
		if len(asked) >= maxPerHour && at.Before(asked[0].Add(time.Hour)) {
			at = asked[0].Add(time.Hour)
		}
		if at.After(now) {
			select {
			case <-time.After(at.Sub(now)):
			case <-news:
			case <-ctx.Done():
			}
			continue
		}
		if m.busy() {
			next = now.Add(time.Minute)
			continue
		}
		asked = append(asked, now)
		err := m.Check(ctx)
		// If that version or a newer one is on offer now, all is well. If not, the
		// console may not be ready yet.
		if err == nil && m.settle(v) {
			continue
		}
		if err != nil && ctx.Err() == nil {
			m.Logf("INFO", "Update: version %s was announced, but %v", v, err)
		}
		wait := noticeRest
		if tries < len(noticeRetry) {
			wait = noticeRetry[tries]
		}
		tries++
		next = time.Now().Add(wait)
	}
}

func (m *Manager) busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state != ""
}

// settle ends the search for the announced version v if there is an offer.
func (m *Manager) settle(v string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.available == nil || release.Newer(v, m.available.Version) {
		return false
	}
	if m.announced == v {
		m.settled = v
	}
	return true
}

// load takes up the release that was on offer before the restart.
func (m *Manager) load() {
	s := m.Root.Offer()
	if s == nil || m.supported() != nil {
		return
	}
	man, err := s.Open()
	if err != nil || !release.Newer(man.Version, m.Version) {
		return
	}
	m.mu.Lock()
	if m.available == nil {
		m.signed, m.available = *s, &man
	}
	m.mu.Unlock()
	m.changed()
}

// keep makes the offer survive a restart of the Pi, or forgets the old one.
func (m *Manager) keep() {
	if m.Root == nil {
		return
	}
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.mu.Lock()
	var s *release.Signed
	if m.available != nil {
		c := m.signed
		s = &c
	}
	m.mu.Unlock()
	if err := m.Root.SaveOffer(s); err != nil {
		m.Logf("WARN", "Update: could not save the release on offer: %v", err)
	}
}

package tgif

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// defaultStaticURL is TGIF's API for static talkgroups, described at
// https://tgif.network/api_helper.php. TGIF forbids regular requests: read once when the
// page is opened or the user asks for it, write only what the user changes.
var defaultStaticURL = "https://api.tgif.network/v1/static-talkgroups/"

const (
	maxStaticBytes = 64 << 10
	staticPause    = 10 * time.Second // between two readings, however often somebody asks
	staticBackoff  = time.Minute      // after the server was busy or not reachable
)

// ErrNoStaticToken is returned for changes without a token.
var ErrNoStaticToken = errors.New("TGIF needs a static talkgroups token for this (Settings → Modes → TGIF)")

// StaticError is an answer of the API other than success, in plain words.
type StaticError struct {
	Status int
	Code   string // as TGIF names it
	msg    string
}

func (e *StaticError) Error() string { return e.msg }

func staticError(status int, code string, id uint32) error {
	msg := fmt.Sprintf("TGIF answered with error %d", status)
	switch status {
	case http.StatusUnauthorized:
		msg = "TGIF does not accept the static talkgroups token"
	case http.StatusForbidden:
		msg = fmt.Sprintf("TGIF does not allow this: the token must be made for the ID %d, and the hotspot must use the security key of your account as its password", id)
	case http.StatusConflict:
		msg = "TGIF cannot do this now: the hotspot is not connected to TGIF, or static talkgroups are turned off there"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		msg = "TGIF refuses this talkgroup: it is reserved, the timeslot is not available, or all places for static talkgroups are taken"
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		msg = "TGIF is busy; try again in some minutes"
	}
	if code != "" {
		msg += " (" + code + ")"
	}
	return &StaticError{status, code, msg}
}

// StaticTG is a talkgroup that stays linked.
type StaticTG struct {
	Slot      uint8  `json:"slot"`
	Talkgroup uint32 `json:"talkgroup"`
	Name      string `json:"name,omitempty"`
}

// Static is what TGIF says about the static talkgroups of the hotspot.
type Static struct {
	DMRID    uint32     `json:"dmr_id"`
	HasToken bool       `json:"has_token"`
	Enabled  bool       `json:"enabled"`
	Limit    int        `json:"limit"` // for each timeslot; 0 if not known
	Slots    []int      `json:"slots"` // that can have static talkgroups; as []uint8 it would be text in JSON
	List     []StaticTG `json:"static"`
}

// staticState remembers the last answer, because the pages ask much more often than TGIF
// may be asked.
type staticState struct {
	busy sync.Mutex // one request at a time; taken before mu

	mu    sync.Mutex // only for moments: the engine waits for it while it holds its own lock
	url   string
	hc    *http.Client
	token string
	id    uint32 // value and err belong to
	value *Static
	err   error
	next  time.Time // no reading before this
}

// SetStaticToken sets the token. It belongs to one DMR ID and is not the hotspot's password.
func (c *Client) SetStaticToken(token string) {
	s := &c.static
	s.mu.Lock()
	defer s.mu.Unlock()
	if token = strings.TrimSpace(token); token != s.token {
		s.token = token
		s.forget()
	}
}

// SetStaticURL is for tests.
func (c *Client) SetStaticURL(url string, hc *http.Client) {
	c.static.mu.Lock()
	c.static.url, c.static.hc = url, hc
	c.static.mu.Unlock()
}

func (s *staticState) forget() { s.value, s.err, s.next = nil, nil, time.Time{} }

// use returns the token for an ID and forgets what belonged to another one.
func (s *staticState) use(id uint32) (token string) {
	if s.id != id {
		s.forget()
		s.id = id
	}
	return s.token
}

// Static returns the static talkgroups, from memory unless there is nothing yet or the user
// asks for a fresh answer.
func (c *Client) Static(ctx context.Context, fresh bool) (*Static, error) {
	id := c.DMRID()
	if id == 0 {
		return nil, ErrInvalidDMRID
	}
	s := &c.static
	s.busy.Lock()
	defer s.busy.Unlock()

	s.mu.Lock()
	token := s.use(id)
	value, err, next := s.value, s.err, s.next
	s.mu.Unlock()
	if token == "" {
		return &Static{DMRID: id, Slots: []int{}, List: []StaticTG{}}, nil
	}
	if (value != nil || err != nil) && (!fresh || time.Now().Before(next)) {
		return c.named(value), err
	}
	a, err := s.request(ctx, token, http.MethodGet, id, nil)
	if err == nil {
		value = &Static{DMRID: id, HasToken: true, Enabled: a.Enabled, Limit: a.Limit, Slots: []int{}, List: a.list()}
		if a.TS1 {
			value.Slots = append(value.Slots, 1)
		}
		if a.TS2 {
			value.Slots = append(value.Slots, 2)
		}
	} else if value = nil; ctx.Err() != nil {
		return nil, err // the page was closed; that says nothing about TGIF
	}
	s.mu.Lock()
	if s.token == token && s.id == id {
		s.value, s.err = value, err
	}
	s.mu.Unlock()
	return c.named(value), err
}

// AddStatic links a talkgroup for good. It is no error if it is linked already.
func (c *Client) AddStatic(ctx context.Context, slot uint8, tg uint32) error {
	return c.changeStatic(ctx, http.MethodPost, slot, tg)
}

// RemoveStatic is the opposite of AddStatic.
func (c *Client) RemoveStatic(ctx context.Context, slot uint8, tg uint32) error {
	return c.changeStatic(ctx, http.MethodDelete, slot, tg)
}

func (c *Client) changeStatic(ctx context.Context, method string, slot uint8, tg uint32) error {
	id := c.DMRID()
	switch {
	case id == 0:
		return ErrInvalidDMRID
	case slot != 1 && slot != 2:
		return fmt.Errorf("%w: got %d", ErrInvalidSlot, slot)
	case tg == 0 || tg > 1<<24-1:
		return ErrInvalidTG
	}
	s := &c.static
	s.busy.Lock()
	defer s.busy.Unlock()
	s.mu.Lock()
	token := s.use(id)
	s.mu.Unlock()
	if token == "" {
		return ErrNoStaticToken
	}
	a, err := s.request(ctx, token, method, id, StaticTG{Slot: slot, Talkgroup: tg})
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.token != token || s.id != id:
	case err == nil && s.value != nil && a.Memberships != nil:
		// The answer has the new list, so there is no need to ask again.
		v := *s.value
		v.List = a.list()
		s.value = &v
	case err == nil || ctx.Err() != nil: // it may have worked
		s.forget()
	}
	return err
}

// named returns a copy with the names of the talkgroups.
func (c *Client) named(v *Static) *Static {
	if v == nil {
		return nil
	}
	n := *v
	n.List = slices.Clone(v.List)
	for i := range n.List {
		n.List[i].Name = c.ResolveTGName(n.List[i].Talkgroup)
	}
	return &n
}

type staticAnswer struct {
	OK          bool       `json:"ok"`
	Error       string     `json:"error"`
	Enabled     bool       `json:"enabled"`
	Limit       int        `json:"limit"`
	TS1         bool       `json:"supports_ts1"`
	TS2         bool       `json:"supports_ts2"`
	Memberships []StaticTG `json:"memberships"`
}

func (a *staticAnswer) list() []StaticTG {
	l := append([]StaticTG{}, a.Memberships...)
	slices.SortFunc(l, func(a, b StaticTG) int {
		if a.Slot != b.Slot {
			return int(a.Slot) - int(b.Slot)
		}
		return int(a.Talkgroup) - int(b.Talkgroup)
	})
	return l
}

func (s *staticState) request(ctx context.Context, token, method string, id uint32, body any) (*staticAnswer, error) {
	s.mu.Lock()
	s.next = time.Now().Add(staticPause)
	url, hc := s.url, s.hc
	s.mu.Unlock()
	var send io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		send = bytes.NewReader(b)
	}
	if url == "" {
		url = defaultStaticURL
	}
	if hc == nil {
		hc = staticHTTP
	}
	req, err := http.NewRequestWithContext(ctx, method, url+strconv.FormatUint(uint64(id), 10), send)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "MonsDVM")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			s.wait(0)
		}
		return nil, fmt.Errorf("TGIF cannot be reached: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxStaticBytes))
	var a staticAnswer
	bad := err != nil || json.Unmarshal(b, &a) != nil
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		sec, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		s.wait(time.Duration(min(max(sec, 0), 3600)) * time.Second)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, staticError(resp.StatusCode, errorCode(a.Error), id)
	}
	if bad || !a.OK {
		return nil, errors.New("TGIF's answer about static talkgroups cannot be read")
	}
	return &a, nil
}

// wait puts off the next reading, for some random time more so that hotspots do not all
// come back at once.
func (s *staticState) wait(d time.Duration) {
	d = max(d, staticBackoff)
	s.mu.Lock()
	s.next = time.Now().Add(d + rand.N(d/2))
	s.mu.Unlock()
}

// errorCode passes on only what looks like a code.
func errorCode(s string) string {
	if len(s) > 40 || strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789_-") != "" {
		return ""
	}
	return s
}

// staticHTTP does not follow redirects: the token is only for TGIF's own address.
var staticHTTP = &http.Client{
	Timeout:       15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

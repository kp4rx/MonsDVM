// Package remote lets paired consoles manage the hotspot through an MQTT server.
// The messages are encrypted end to end. See docs/remote-protocol.md.
//
// SPDX-License-Identifier: GPL-2.0-only
package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"monsdvm/internal/config"
	"monsdvm/internal/device"
	"monsdvm/internal/securelink"
)

const (
	maxMessage  = 512 << 10 // bytes in one MQTT message
	maxRequests = 4096      // in one session
	sessionTime = time.Hour
	queueLen    = 16 // requests waiting; more are dropped

	retryMin   = 5 * time.Second
	retryMax   = 5 * time.Minute
	stableTime = time.Minute // a connection that lasted this long resets the delay

	statusOffline = `{"v":1,"online":false}`
)

// Service answers the consoles while remote management is on.
type Service struct {
	Settings func() config.RemoteConfig
	Identity func() (device.Identity, error)
	Handler  http.Handler         // decides what is allowed
	Notice   func(payload []byte) // an announced new version; nil if nobody wants to know
	Logf     func(level, format string, args ...any)

	once    sync.Once
	changed chan struct{}
	retry   time.Duration // for tests
	session time.Duration

	mu          sync.Mutex
	state       string
	lastErr     string
	lastRequest time.Time
}

// Status is the current state for the settings page.
type Status struct {
	State       string // "off", "connecting", "connected" or "error"
	Error       string
	LastRequest time.Time
}

func (s *Service) init() {
	s.once.Do(func() {
		s.changed = make(chan struct{}, 1)
		if s.retry == 0 {
			s.retry = retryMin
		}
		if s.session == 0 {
			s.session = sessionTime
		}
	})
}

// Changed tells the service to look at its settings again. It does not block.
func (s *Service) Changed() {
	s.init()
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{s.state, s.lastErr, s.lastRequest}
	if st.State == "" {
		st.State = "off"
	}
	return st
}

// setState reports whether the error is a new one.
func (s *Service) setState(state, err string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	isNew := err != "" && err != s.lastErr
	s.state, s.lastErr = state, err
	return isNew
}

// Run returns when ctx ends. While remote management is off it does nothing but
// wait for Changed.
func (s *Service) Run(ctx context.Context) {
	s.init()
	for ctx.Err() == nil {
		cfg := s.Settings()
		stop := func() {}
		switch {
		case !cfg.Enable:
			s.setState("off", "")
		case cfg.Address() == "":
			s.setState("error", "no server is set up")
		default:
			cctx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				s.stayConnected(cctx, cfg)
			}()
			stop = func() { cancel(); <-done }
		}
		for ctx.Err() == nil && s.Settings() == cfg {
			select {
			case <-ctx.Done():
			case <-s.changed:
			}
		}
		stop()
	}
}

func (s *Service) stayConnected(ctx context.Context, cfg config.RemoteConfig) {
	delay := s.retry
	s.setState("connecting", "")
	for {
		start := time.Now()
		err := s.connect(ctx, cfg)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > stableTime {
			delay = s.retry
		}
		if s.setState("error", err.Error()) {
			s.Logf("WARN", "Remote: %v; trying again", err)
		}
		// Between half and one and a half times the delay, so that hotspots do not
		// all return at once after the server was away.
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(delay)+1))
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay/2 + time.Duration(n.Int64())):
		}
		delay = min(delay*2, retryMax)
	}
}

// connect serves requests until the connection or ctx ends.
func (s *Service) connect(ctx context.Context, cfg config.RemoteConfig) error {
	id, err := s.Identity()
	if err != nil {
		return err
	}
	link, err := securelink.New(id.ID, cfg.Key)
	if err != nil {
		return err
	}
	opts, err := id.ClientOptions(cfg.MQTTServer, id.ID+"-r")
	if err != nil {
		return err
	}
	opts.SetWill(securelink.StatusTopic(id.ID), statusOffline, 1, true)
	lost := make(chan error, 1)
	opts.SetConnectionLostHandler(func(_ mqtt.Client, err error) { lost <- err })

	c := &conn{s: s, id: id.ID, link: link, mqtt: mqtt.NewClient(opts), queue: make(chan request, queueLen)}
	if err := device.Connect(ctx, c.mqtt); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.newSession()
	t := c.mqtt.Subscribe(securelink.RequestTopic(id.ID), 1, func(_ mqtt.Client, m mqtt.Message) { c.receive(ctx, m) })
	err = device.Wait(ctx, t, 30*time.Second)
	if err == nil && t.(*mqtt.SubscribeToken).Result()[securelink.RequestTopic(id.ID)] > 2 {
		err = errors.New("the server refused the subscription")
	}
	if err == nil {
		err = c.publishStatus(ctx)
	}
	if err != nil {
		c.goOffline() // a clean disconnect does not send the will
		c.mqtt.Disconnect(250)
		return err
	}
	s.setState("connected", "")
	s.Logf("INFO", "Remote: connected; waiting for paired consoles")

	if s.Notice != nil {
		go func() { // sending can block for long if the connection is lost right now
			if err := device.SubscribeUpdates(c.mqtt, s.Notice)(ctx); err != nil && ctx.Err() == nil && c.mqtt.IsConnectionOpen() {
				s.Logf("DEBUG", "Remote: no announcements of new versions: %v", err)
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.work(ctx)
	}()
	select {
	case err = <-lost:
		err = errors.New("connection lost: " + err.Error())
	case <-ctx.Done():
		c.goOffline()
		err = ctx.Err()
	}
	cancel()
	c.mqtt.Disconnect(250)
	<-done // a request that has been started is finished
	return err
}

type request struct {
	ID      string          `json:"id"`
	Session string          `json:"session"`
	Method  string          `json:"method"`
	Path    string          `json:"path"`
	Body    json.RawMessage `json:"body"`
}

type response struct {
	ID      string          `json:"id"`
	Status  int             `json:"status"`
	Session string          `json:"session,omitempty"`
	Body    json.RawMessage `json:"body"`
}

// conn is one connection to the server.
type conn struct {
	s     *Service
	id    string
	link  *securelink.Link
	mqtt  mqtt.Client
	queue chan request

	statusMu sync.Mutex
	offline  bool // the last status has been sent

	// Used only by receive.
	bad      int
	badSince time.Time

	// Used only by work once that runs.
	session string
	seen    map[string]bool
}

func (c *conn) newSession() {
	b := make([]byte, 16)
	rand.Read(b)
	c.session, c.seen = hex.EncodeToString(b), map[string]bool{}
}

func (c *conn) publishStatus(ctx context.Context) error {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	if c.offline {
		return nil
	}
	msg := `{"v":1,"online":true,"session":"` + c.session + `"}`
	return device.Wait(ctx, c.mqtt.Publish(securelink.StatusTopic(c.id), 1, true, msg), 30*time.Second)
}

func (c *conn) goOffline() {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	c.offline = true
	_ = device.Wait(context.Background(), c.mqtt.Publish(securelink.StatusTopic(c.id), 1, true, statusOffline), 2*time.Second)
}

// receive runs on the MQTT client's goroutine and must not wait.
func (c *conn) receive(ctx context.Context, m mqtt.Message) {
	if ctx.Err() != nil || m.Retained() { // a kept request is an old one
		return
	}
	var r request
	if len(m.Payload()) <= maxMessage {
		if plain, err := c.link.OpenRequest(m.Payload()); err == nil {
			_ = json.Unmarshal(plain, &r)
		}
	}
	if r.ID == "" || len(r.ID) > 64 {
		c.badMessage()
		return
	}
	select {
	case c.queue <- r:
	default: // the console gives up waiting
	}
}

// badMessage makes messages that cannot be read cheap: they are counted, logged
// now and then, and slowed down if there are many.
func (c *conn) badMessage() {
	if now := time.Now(); now.Sub(c.badSince) > 10*time.Minute {
		c.s.Logf("WARN", "Remote: ignored a message that was not made with this hotspot's pairing code")
		c.bad, c.badSince = 0, now
	}
	if c.bad++; c.bad > 20 {
		time.Sleep(50 * time.Millisecond)
	}
}

// work carries out requests one at a time.
func (c *conn) work(ctx context.Context) {
	rotate := time.NewTicker(c.s.session)
	defer rotate.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-rotate.C:
			c.newSession()
			_ = c.publishStatus(ctx)
			continue
		case r := <-c.queue:
			if ctx.Err() != nil {
				return
			}
			c.handle(ctx, r)
		}
		if len(c.seen) >= maxRequests {
			c.newSession()
			_ = c.publishStatus(ctx)
		}
	}
}

func (c *conn) handle(ctx context.Context, r request) {
	if r.Session != c.session {
		c.send(ctx, response{ID: r.ID, Status: http.StatusConflict, Session: c.session, Body: errorBody("the session has ended")})
		return
	}
	if c.seen[r.ID] {
		return
	}
	c.seen[r.ID] = true
	c.s.mu.Lock()
	c.s.lastRequest = time.Now()
	c.s.mu.Unlock()

	status, body := c.s.serve(ctx, r)
	c.send(ctx, response{ID: r.ID, Status: status, Body: body})
}

func errorBody(msg string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"error": msg})
	return b
}

func (c *conn) send(ctx context.Context, r response) {
	seal := func() ([]byte, error) {
		plain, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		return c.link.SealResponse(plain)
	}
	msg, err := seal()
	if err != nil || len(msg) > maxMessage {
		r.Status, r.Body = http.StatusInternalServerError, errorBody("the answer is too large to send")
		if msg, err = seal(); err != nil {
			return
		}
	}
	if err := device.Wait(ctx, c.mqtt.Publish(securelink.ResponseTopic(c.id), 1, false, msg), 30*time.Second); err != nil && ctx.Err() == nil {
		c.s.Logf("DEBUG", "Remote: answer not sent: %v", err)
	}
}

// serve passes a request to the web API.
func (s *Service) serve(ctx context.Context, r request) (status int, body json.RawMessage) {
	u, err := url.ParseRequestURI(r.Path)
	if err != nil || !strings.HasPrefix(r.Path, "/") {
		return http.StatusForbidden, errorBody("not allowed")
	}
	var in io.Reader = http.NoBody
	if len(r.Body) > 0 && string(r.Body) != "null" {
		in = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, "/", in)
	if err != nil {
		return http.StatusForbidden, errorBody("not allowed")
	}
	req.URL, req.RequestURI = u, r.Path
	req.Header.Set("Content-Type", "application/json")

	w := &recorder{status: http.StatusOK, header: http.Header{}}
	func() {
		defer func() {
			if p := recover(); p != nil {
				s.Logf("ERROR", "Remote: %s %s failed: %v\n%s", r.Method, u.EscapedPath(), p, debug.Stack())
				w.status = http.StatusInternalServerError
				w.body.Reset()
				w.body.WriteString(`{"error":"internal error"}`)
			}
		}()
		s.Handler.ServeHTTP(w, req)
	}()
	body = w.body.Bytes()
	switch {
	case w.tooLarge:
		w.status, body = http.StatusInternalServerError, errorBody("the answer is too large to send")
	case !json.Valid(body):
		body = errorBody(http.StatusText(w.status))
	}
	if r.Method != http.MethodGet {
		s.Logf("INFO", "Remote: %s %s: %d %s", r.Method, u.EscapedPath(), w.status, http.StatusText(w.status))
	}
	return w.status, body
}

// recorder keeps an answer of the web API in memory.
type recorder struct {
	header   http.Header
	status   int
	wrote    bool
	tooLarge bool
	body     bytes.Buffer
}

func (w *recorder) Header() http.Header { return w.header }

func (w *recorder) WriteHeader(status int) {
	if !w.wrote {
		w.status, w.wrote = status, true
	}
}

func (w *recorder) Write(p []byte) (int, error) {
	w.wrote = true
	if w.body.Len()+len(p) > securelink.MaxPlain-1024 {
		w.tooLarge = true
		return 0, errors.New("answer too large")
	}
	return w.body.Write(p)
}

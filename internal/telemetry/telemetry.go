package telemetry

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"monsdvm/internal/config"
	"monsdvm/internal/device"
	"monsdvm/internal/securelink"
)

const (
	firstDelay = 2 * time.Minute // up to twice this
	interval   = 4 * time.Hour   // the charts of monsdvm-telemetry are made for it (ranges in web.go)
	retryDelay = 5 * time.Minute // doubles with each failure
	retryMax   = 2 * time.Hour
	noticeWait = 2 * time.Second // for the announced version, after the report
)

// Sender sends a report from time to time while telemetry is on.
type Sender struct {
	Settings func() config.TelemetryConfig
	Identity func() (device.Identity, error)
	Report   func(id string) Report
	Notice   func(payload []byte) // an announced new version; nil if nobody wants to know
	Logf     func(level, format string, args ...any)

	once    sync.Once
	changed chan struct{}
	first   time.Duration // for tests
	every   time.Duration

	mu       sync.Mutex
	state    string
	lastSent time.Time
	lastErr  string
}

// Status is the current state for the settings page.
type Status struct {
	State     string // "off", "waiting", "sending" or "error"
	LastSent  time.Time
	LastError string
}

func (s *Sender) init() {
	s.once.Do(func() {
		s.changed = make(chan struct{}, 1)
		if s.first == 0 {
			s.first, s.every = firstDelay, interval
		}
	})
}

// Changed tells the sender to look at its settings again. It does not block.
func (s *Sender) Changed() {
	s.init()
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

func (s *Sender) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{s.state, s.lastSent, s.lastErr}
	if st.State == "" {
		st.State = "off"
	}
	return st
}

func (s *Sender) setState(state string) {
	s.mu.Lock()
	s.state = state
	s.mu.Unlock()
}

// spread adds up to a fifth, but at most 15 minutes, so that hotspots do not all
// send at once.
func spread(d time.Duration) time.Duration { return d + rand.N(min(d/5, 15*time.Minute)+1) }

// Run returns when ctx ends. While telemetry is off or has no server it does
// nothing but wait for Changed.
func (s *Sender) Run(ctx context.Context) {
	s.init()
	var cur config.TelemetryConfig // in use; zero while off
	var timer *time.Timer
	var due <-chan time.Time
	failures := 0
	schedule := func(d time.Duration) {
		if timer != nil {
			timer.Stop()
		}
		timer = time.NewTimer(d)
		due = timer.C
	}
	for {
		cfg := s.Settings()
		switch {
		case !cfg.Enable || cfg.Address() == "":
			if timer != nil {
				timer.Stop()
			}
			timer, due, cur = nil, nil, config.TelemetryConfig{}
			s.setState("off")
		case cfg != cur:
			cur, failures = cfg, 0
			schedule(s.first + rand.N(s.first))
			s.setState("waiting")
		}

		select {
		case <-ctx.Done():
			return
		case <-s.changed:
			continue
		case <-due:
		}

		s.setState("sending")
		err := s.send(ctx, cur)
		if s.Settings() != cur || ctx.Err() != nil {
			continue
		}
		s.mu.Lock()
		if err == nil {
			failures = 0
			s.state, s.lastErr, s.lastSent = "waiting", "", time.Now()
			schedule(spread(s.every))
		} else {
			if s.lastErr != err.Error() { // log each distinct failure once
				s.Logf("INFO", "Statistics not sent: %v", err)
			}
			s.state, s.lastErr = "error", err.Error()
			schedule(spread(min(retryDelay<<min(failures, 8), retryMax)))
			failures++
		}
		s.mu.Unlock()
	}
}

// send delivers one report. It gives up as soon as the settings change.
func (s *Sender) send(ctx context.Context, cfg config.TelemetryConfig) error {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		defer close(done)
		result <- s.deliver(ctx, cfg)
	}()
	for {
		select {
		case <-s.changed:
			if s.Settings() != cfg {
				cancel()
			}
		case <-done:
			cancel()
			return <-result
		}
	}
}

func (s *Sender) deliver(ctx context.Context, cfg config.TelemetryConfig) error {
	id, err := s.Identity()
	if err != nil {
		return err
	}
	opts, err := id.ClientOptions(cfg.MQTTServer, id.ID+"-t")
	if err != nil {
		return err
	}
	body, err := json.Marshal(s.Report(id.ID))
	if err != nil {
		return err
	}
	c := mqtt.NewClient(opts)
	if err := device.Connect(ctx, c); err != nil {
		return err
	}
	defer c.Disconnect(250)
	heard := s.listen(ctx, c)
	if err := device.Wait(ctx, c.Publish(securelink.TelemetryTopic(id.ID), 1, false, body), 30*time.Second); err != nil {
		return err
	}
	// The server normally answers in order, so the announcement is here already.
	select {
	case <-heard:
	case <-time.After(noticeWait):
	case <-ctx.Done():
	}
	return nil
}

// listen asks for the announced version. The channel is closed when it has arrived
// or will not come. Whatever goes wrong with it does not matter to the report.
func (s *Sender) listen(ctx context.Context, c mqtt.Client) <-chan struct{} {
	heard := make(chan struct{})
	if s.Notice == nil {
		close(heard)
		return heard
	}
	var once sync.Once
	end := func() { once.Do(func() { close(heard) }) }
	wait := device.SubscribeUpdates(c, func(p []byte) { s.Notice(p); end() })
	go func() {
		if err := wait(ctx); err != nil {
			if ctx.Err() == nil {
				s.Logf("DEBUG", "No announcements of new versions: %v", err)
			}
			end()
		}
	}()
	return heard
}

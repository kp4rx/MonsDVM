package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/device"
	"monsdvm/internal/mqtttest"
	"monsdvm/internal/securelink"
)

const (
	testID  = "00112233445566778899"
	testKey = "000102030405060708090a0b0c0d0e0f"
)

type fixture struct {
	*Service
	t      *testing.T
	b      *mqtttest.Broker
	link   *securelink.Link
	n      int
	cancel context.CancelFunc
	done   chan struct{}

	mu   sync.Mutex
	cfg  config.RemoteConfig
	logs []string
	news []string // announcements
}

func (f *fixture) set(change func(*config.RemoteConfig)) {
	f.mu.Lock()
	change(&f.cfg)
	f.mu.Unlock()
	f.Changed()
}

func (f *fixture) logged(text string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Count(strings.Join(f.logs, "\n"), text)
}

func start(t *testing.T, h http.HandlerFunc, session time.Duration) *fixture {
	return startWith(t, mqtttest.New(t), h, session)
}

func startWith(t *testing.T, b *mqtttest.Broker, h http.HandlerFunc, session time.Duration) *fixture {
	f := &fixture{t: t, b: b, done: make(chan struct{}),
		cfg: config.RemoteConfig{Enable: true, Key: testKey, MQTTServer: config.MQTTServer{Server: b.Addr}}}
	f.link, _ = securelink.New(testID, testKey)
	f.Service = &Service{
		retry: 20 * time.Millisecond, session: session, Handler: h,
		Settings: func() config.RemoteConfig { f.mu.Lock(); defer f.mu.Unlock(); return f.cfg },
		Identity: func() (device.Identity, error) {
			return device.Identity{ID: testID, Secret: strings.Repeat("ab", 32)}, nil
		},
		Notice: func(p []byte) { f.mu.Lock(); defer f.mu.Unlock(); f.news = append(f.news, string(p)) },
		Logf: func(level, format string, args ...any) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.logs = append(f.logs, level+" "+fmt.Sprintf(format, args...))
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	go func() { defer close(f.done); f.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-f.done })
	f.session2("")
	return f
}

type statusMsg struct {
	Online  bool
	Session string
}

func (f *fixture) lastStatus() (s statusMsg) {
	if m := f.b.Messages(securelink.StatusTopic(testID)); len(m) > 0 {
		json.Unmarshal([]byte(m[len(m)-1].Payload), &s)
	}
	return s
}

// session2 waits for a session other than old.
func (f *fixture) session2(old string) string {
	f.t.Helper()
	f.b.Wait(f.t, "session", func() bool { s := f.lastStatus(); return s.Online && s.Session != old })
	return f.lastStatus().Session
}

func (f *fixture) post(r request) {
	b, _ := json.Marshal(r)
	msg, err := f.link.SealRequest(b)
	if err != nil {
		f.t.Fatal(err)
	}
	f.b.Publish(securelink.RequestTopic(testID), msg)
}

func (f *fixture) answers(id string) (out []response) {
	for _, m := range f.b.Messages(securelink.ResponseTopic(testID)) {
		var r response
		if p, err := f.link.OpenResponse([]byte(m.Payload)); err == nil && json.Unmarshal(p, &r) == nil && r.ID == id {
			out = append(out, r)
		}
	}
	return out
}

func (f *fixture) ask(r request) response {
	f.t.Helper()
	if r.ID == "" {
		f.n++
		r.ID = fmt.Sprintf("%032x", f.n)
	}
	f.post(r)
	f.b.Wait(f.t, "answer to "+r.Method+" "+r.Path, func() bool { return len(f.answers(r.ID)) > 0 })
	return f.answers(r.ID)[0]
}

func echo(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/big":
		w.Write(make([]byte, 3<<20))
	case "/panic":
		panic("oops")
	case "/teapot":
		w.WriteHeader(http.StatusTeapot)
	default:
		fmt.Fprintf(w, `{"got":%q}`, r.Method+" "+r.URL.String()+" "+string(b))
	}
}

func TestRequests(t *testing.T) {
	f := start(t, echo, 0)
	s := f.session2("")
	if r := f.ask(request{Session: s, Method: "PUT", Path: "/api/x?limit=2", Body: json.RawMessage(`{"a":1}`)}); r.Status != 200 ||
		!strings.Contains(string(r.Body), `PUT /api/x?limit=2 {\"a\":1}`) || r.Session != "" {
		t.Errorf("answer %+v %s", r, r.Body)
	}
	if f.logged("INFO Remote: PUT /api/x: 200 OK") != 1 {
		t.Error("change not logged")
	}
	if f.Status().LastRequest.IsZero() || f.Status().State != "connected" {
		t.Errorf("status %+v", f.Status())
	}
	for path, want := range map[string]int{
		"/big": 500, "/panic": 500, "/teapot": 418,
		"http://other/api/x": 403, "relative": 403, "": 403, "*": 403,
	} {
		if r := f.ask(request{Session: s, Method: "GET", Path: path}); r.Status != want || !strings.Contains(string(r.Body), "error") {
			t.Errorf("%q: %d %s", path, r.Status, r.Body)
		}
	}
	if r := f.ask(request{Session: s, Method: "GET\nX", Path: "/api/x"}); r.Status != 403 {
		t.Errorf("odd method: %d", r.Status)
	}
	l := f.b.Messages(securelink.ResponseTopic(testID))
	for _, m := range l {
		if len(m.Payload) > maxMessage {
			t.Error("message too large")
		}
	}
}

func TestAnnouncements(t *testing.T) {
	b := mqtttest.New(t)
	b.Retain(securelink.UpdateTopic, "one")
	f := startWith(t, b, echo, time.Hour)
	got := func() string { f.mu.Lock(); defer f.mu.Unlock(); return strings.Join(f.news, " ") }
	b.Wait(t, "retained", func() bool { return got() == "one" })
	b.Publish(securelink.UpdateTopic, []byte("two"))
	b.Wait(t, "new", func() bool { return got() == "one two" })

	// A server that refuses them does not disturb anything else.
	b = mqtttest.New(t)
	b.RefuseTopic(securelink.UpdateTopic)
	f = startWith(t, b, echo, time.Hour)
	b.Wait(t, "refusal", func() bool { return f.logged("DEBUG Remote: no announcements") == 1 })
	if n := len(b.Logins()); n != 1 || b.Clients() != 1 {
		t.Errorf("%d logins, %d clients", n, b.Clients())
	}
}

func TestAnswerTooLargeForOneMessage(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `"`)
		x := uint64(1)
		for range 100000 {
			x = x*6364136223846793005 + 1442695040888963407
			fmt.Fprintf(w, "%016x", x)
		}
		io.WriteString(w, `"`)
	}, 0)
	r := f.ask(request{Session: f.session2(""), Method: "GET", Path: "/"})
	if r.Status != 500 || !strings.Contains(string(r.Body), "too large") {
		t.Errorf("%d %.80s", r.Status, r.Body)
	}
}

func TestReplayAndStaleSession(t *testing.T) {
	var calls atomic.Int32
	f := start(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); echo(w, r) }, 0)
	s := f.session2("")
	f.ask(request{ID: "a", Session: s, Method: "POST", Path: "/x"})
	first := f.b.Messages(securelink.RequestTopic(testID))[0]
	f.b.Publish(first.Topic, []byte(first.Payload))
	f.ask(request{ID: "b", Session: s, Method: "POST", Path: "/x"})
	if n := calls.Load(); n != 2 || len(f.answers("a")) != 1 {
		t.Errorf("replay was carried out: %d calls, %d answers", n, len(f.answers("a")))
	}

	r := f.ask(request{ID: "c", Session: "old", Method: "POST", Path: "/x"})
	if r.Status != 409 || r.Session != s || calls.Load() != 2 {
		t.Errorf("stale session: %+v, %d calls", r, calls.Load())
	}

	// After a reconnect the old message belongs to an old session.
	f.b.Drop()
	s2 := f.session2(s)
	f.b.Publish(first.Topic, []byte(first.Payload))
	f.b.Wait(t, "409", func() bool { return len(f.answers("a")) == 2 })
	if r := f.answers("a")[1]; r.Status != 409 || r.Session != s2 || calls.Load() != 2 {
		t.Errorf("replay after a reconnect: %+v", r)
	}
}

func TestOneAtATimeAndRotation(t *testing.T) {
	var running, most atomic.Int32
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		most.Store(max(most.Load(), running.Add(1)))
		time.Sleep(30 * time.Millisecond)
		running.Add(-1)
		io.WriteString(w, "{}")
	}, 300*time.Millisecond)
	s := f.session2("")
	for i := range 5 {
		f.post(request{ID: fmt.Sprint(i), Session: s, Method: "GET", Path: "/"})
	}
	f.b.Wait(t, "answers", func() bool { return len(f.answers("4")) == 1 })
	if most.Load() != 1 {
		t.Errorf("%d requests at once", most.Load())
	}
	f.session2(s)
	if n := len(f.b.Logins()); n != 1 {
		t.Errorf("%d logins, a new session does not need one", n)
	}
}

func TestSessionEndsAfterManyRequests(t *testing.T) {
	f := start(t, echo, 0)
	s := f.session2("")
	for i := 0; i < maxRequests; i++ {
		f.post(request{ID: fmt.Sprintf("n%d", i), Session: s, Method: "GET", Path: "/"})
		if i%queueLen == queueLen-1 {
			f.b.Wait(t, "answer", func() bool {
				return len(f.b.Messages(securelink.ResponseTopic(testID))) == i+1
			})
		}
	}
	f.session2(s)
}

func TestWrongKeyIsIgnored(t *testing.T) {
	f := start(t, echo, 0)
	s := f.session2("")
	good := f.link
	f.link, _ = securelink.New(testID, strings.Repeat("ff", 16))
	for i := range 25 {
		f.post(request{ID: fmt.Sprint("w", i), Session: s, Method: "GET", Path: "/"})
	}
	f.b.Publish(securelink.RequestTopic(testID), nil)
	f.b.Publish(securelink.RequestTopic(testID), make([]byte, maxMessage+1))
	f.link = good
	f.post(request{Session: s, Method: "GET", Path: "/"}) // no ID
	f.ask(request{Session: s, Method: "GET", Path: "/"})
	if n := len(f.b.Messages(securelink.ResponseTopic(testID))); n != 1 {
		t.Errorf("%d answers, want 1", n)
	}
	if n := f.logged("pairing code"); n != 1 {
		t.Errorf("logged %d times", n)
	}
}

func TestWillReconnectAndShutdown(t *testing.T) {
	f := start(t, echo, 0)
	s := f.session2("")
	topic := securelink.StatusTopic(testID)
	f.b.Drop()
	f.b.Wait(t, "will", func() bool {
		for _, m := range f.b.Messages(topic) {
			if m.Will && m.Retained && m.Payload == statusOffline {
				return true
			}
		}
		return false
	})
	f.session2(s)
	if f.logged("connection lost") != 1 {
		t.Error("lost connection not logged")
	}
	f.cancel()
	<-f.done
	m := f.b.Messages(topic)
	if last := m[len(m)-1]; last.Will || !last.Retained || last.Payload != statusOffline {
		t.Errorf("last status %+v", last)
	}
}

func TestNewKeyAndTurningOff(t *testing.T) {
	f := start(t, echo, 0)
	s := f.session2("")
	newKey := strings.Repeat("77", 16)
	old := f.link
	f.set(func(c *config.RemoteConfig) { c.Key = newKey })
	s2 := f.session2(s)
	f.post(request{ID: "old", Session: s2, Method: "GET", Path: "/"})
	f.link, _ = securelink.New(testID, newKey)
	f.ask(request{ID: "new", Session: s2, Method: "GET", Path: "/"})
	f.link = old
	if len(f.answers("old")) != 0 {
		t.Error("the old code still works")
	}
	f.set(func(c *config.RemoteConfig) { c.Enable = false })
	f.b.Wait(t, "off", func() bool { return f.Status().State == "off" && f.b.Clients() == 0 })
	if f.lastStatus().Online {
		t.Error("still shown as online")
	}
	f.set(func(c *config.RemoteConfig) { c.Enable, c.Server = true, "" })
	if config.DefaultMQTTServer == "" {
		f.b.Wait(t, "error", func() bool { return f.Status().Error == "no server is set up" })
	}
}

func TestRefusedLoginBacksOff(t *testing.T) {
	f := start(t, echo, 0)
	s := f.session2("")
	f.b.Refuse(true)
	f.b.Drop()
	f.b.Wait(t, "refusal", func() bool { return strings.Contains(f.Status().Error, "refused") })
	time.Sleep(500 * time.Millisecond)
	if n := len(f.b.Logins()); n > 8 { // 20, 40, 80 … ms, each up to half as long
		t.Errorf("%d attempts in half a second", n)
	}
	if n := f.logged("refused"); n != 1 {
		t.Errorf("logged %d times", n)
	}
	f.b.Refuse(false)
	f.session2(s)
}

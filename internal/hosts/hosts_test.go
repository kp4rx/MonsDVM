package hosts

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
	"monsdvm/internal/persist"
)

// console is a pretend server for lists.
type console struct {
	*httptest.Server
	files  map[string]string // by name
	status int               // instead of 200
	asked  []string          // "ysf 200", ...
	header http.Header
}

func newConsole(t *testing.T) *console {
	c := &console{files: map[string]string{}, status: 200}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/lists/"), ".json")
		body, ok := c.files[name]
		status := c.status
		tag := fmt.Sprintf(`"%s-%d-gz"`, name, len(body))
		if !ok {
			status = 404
		} else if status == 200 && r.Header.Get("If-None-Match") == tag {
			status = 304
		}
		c.asked, c.header = append(c.asked, fmt.Sprint(name, " ", status)), r.Header
		if status != 200 {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("ETag", tag)
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		z.Write([]byte(body))
		z.Close()
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *console) set(name string, kind mode.Kind, n int) {
	var l []mode.Reflector
	for i := range n {
		l = append(l, mode.Reflector{ID: fmt.Sprintf("%05d", i+1), Name: fmt.Sprintf("Test\n%d", i), Host: fmt.Sprintf("192.0.2.%d", i%250+1), Port: 42000})
	}
	b, _ := json.Marshal(document{Format: 1, Name: name, Kinds: map[mode.Kind][]mode.Reflector{kind: l}})
	c.files[name] = string(b)
}

// take returns the requests since the last call.
func (c *console) take() string {
	s := strings.Join(c.asked, ", ")
	c.asked = nil
	return s
}

func testConfig(server string) *config.Config {
	cfg := config.DefaultConfig()
	cfg.General.Callsign = "N0CALL"
	cfg.Update.Server = server
	return cfg
}

func quiet(string, string, ...any) {}

func (m *Manager) again() { // forgets the minute between two clicks
	for _, s := range m.states {
		s.tried = time.Time{}
	}
}

func TestBuiltin(t *testing.T) {
	m := New("", "test", testConfig(""))
	r, ok := m.Find(mode.KindFCS, "fcs00290")
	if !ok || r.Host != "fcs002.xreflector.net" || r.Port != 62500 {
		t.Errorf("FCS00290 = %+v, %v", r, ok)
	}
	if len(m.lists) != 1 {
		t.Error("reads lists that nobody needs:", len(m.lists))
	}
	if r, ok := m.Find(mode.KindREF, "REF030"); !ok || r.Host != "ref030.dstargateway.org" || r.Port != 20001 {
		t.Errorf("REF030 = %+v, %v", r, ok)
	}
	for _, s := range m.sources {
		for _, k := range s.kinds {
			l := m.List(k)
			if len(l) < s.min {
				t.Errorf("%s: only %d built in", k, len(l))
			}
			for _, r := range l {
				if r.ID == "" || r.Name == "" || !validHost(r.Host) || r.Port < 1 || r.Port > 65535 {
					t.Errorf("%s: %+v", k, r)
				}
			}
		}
	}
}

// Without a server there is no request at all, to nobody.
func TestNoServer(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	cfg := testConfig("")
	cfg.Modes.YSF.Enable = true
	m := New("", "test", cfg)
	m.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		t.Error("asked", r.URL)
		return nil, errors.New("no")
	})
	if err := m.Refresh(context.Background(), mode.KindYSF); !errors.Is(err, errNoServer) {
		t.Error(err)
	}
	m.Run(context.Background(), Wanted(cfg), quiet, nil) // ends at once
	if len(m.List(mode.KindYSF)) < 500 {
		t.Error("no list")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRefresh(t *testing.T) {
	c := newConsole(t)
	c.set("ysf", mode.KindYSF, 600)
	path := filepath.Join(t.TempDir(), "hosts.gz")
	cfg := testConfig(c.URL)
	cfg.Modes.Hosts = []config.HostConfig{{List: "YSF", ID: "mine", Host: "192.0.2.9"}, {List: "ysf", ID: "00002", Host: "192.0.2.77", Port: 5}}
	m := New(path, "1.0", cfg)
	var first []mode.Kind
	m.OnFirst = func(k mode.Kind) { first = append(first, k) }
	ctx := context.Background()

	if err := m.Refresh(ctx, mode.KindYSF); err != nil {
		t.Fatal(err)
	}
	for k := range c.header {
		if k != "User-Agent" && k != "Accept-Encoding" {
			t.Errorf("tells %s: %s", k, c.header.Get(k))
		}
	}
	if c.header.Get("User-Agent") != "MonsDVM/1.0" || len(first) != 1 || c.take() != "ysf 200" {
		t.Error(c.header, first)
	}
	if n := len(m.List(mode.KindYSF)); n != 601 {
		t.Errorf("%d entries, want 601", n)
	}
	if r, _ := m.Find(mode.KindYSF, "test 0"); r.ID != "00001" || r.Host != "192.0.2.1" {
		t.Errorf("by name: %+v", r)
	}
	if r, _ := m.Find(mode.KindYSF, "00002"); r.Host != "192.0.2.77" || r.Port != 5 {
		t.Errorf("own entry does not win: %+v", r)
	}
	if err := m.Refresh(ctx, mode.KindYSF); !errors.Is(err, ErrTooSoon) || c.take() != "" {
		t.Error("second request:", err)
	}

	saves := 0
	save := func(path string, src *os.File) error { saves++; return persist.SaveFile(path, src) }
	if err := m.saveIfDue(save); err != nil || saves != 1 {
		t.Fatal(err, saves)
	}

	// After a restart the list and its tag are there. A click without news writes nothing.
	m = New(path, "1.0", cfg)
	if len(m.List(mode.KindYSF)) != 601 || m.Status(mode.KindYSF).AgeSec == 0 {
		t.Error("list lost after a restart")
	}
	if err := m.Refresh(ctx, mode.KindYSF); err != nil || c.take() != "ysf 304" || len(m.List(mode.KindYSF)) != 601 {
		t.Error("not changed:", err)
	}
	if m.saveIfDue(save); saves != 1 {
		t.Error("wrote to the SD card without news")
	}

	// A changed list, and a second one: the first stays in the file.
	c.set("ysf", mode.KindYSF, 700)
	c.set("p25", mode.KindP25, 150)
	m.again()
	if err := m.Refresh(ctx, mode.KindYSF, mode.KindP25, mode.KindREF); err != nil || c.take() != "ysf 200, p25 200" {
		t.Error(err)
	}
	m.saveIfDue(save)
	m = New(path, "1.0", cfg)
	c.set("p25", mode.KindP25, 160)
	m.Refresh(ctx, mode.KindP25)
	m.saveIfDue(save) // YSF is not in memory now
	m = New(path, "1.0", cfg)
	if a, b := len(m.List(mode.KindYSF)), len(m.List(mode.KindP25)); a != 701 || b != 160 || saves != 3 {
		t.Error(a, b, saves)
	}
	c.take()

	for name, bad := range map[string]struct {
		status int
		body   string
	}{
		"html": {200, "<html>hello</html>"}, "error": {500, ""}, "other list": {200, c.files["p25"]}, "empty": {200, "{}"},
		"short": {200, `{"format":1,"name":"ysf","kinds":{"ysf":[{"id":"1","host":"192.0.2.1","port":1}]}}`}, "format": {200, `{"format":2,"name":"ysf"}`},
	} {
		c.status, c.files["ysf"] = bad.status, bad.body
		m.again()
		next := m.states["ysf"].next
		if err := m.Refresh(ctx, mode.KindYSF); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if st := m.Status(mode.KindYSF); st.Count != 701 || st.Error == "" || st.WaitSec == 0 {
			t.Errorf("%s: status %+v", name, st)
		}
		if m.states["ysf"].next != next {
			t.Errorf("%s: a click makes the next automatic check earlier", name)
		}
	}
	if m.saveIfDue(save); saves != 3 {
		t.Error("saved without a new download")
	}
}

// The addresses of servers must not get into the log, which consoles can read.
func TestUnreachable(t *testing.T) {
	c := newConsole(t)
	cfg := testConfig(c.URL)
	c.Close()
	m := New("", "test", cfg)
	var log strings.Builder
	logf := func(level, format string, args ...any) { fmt.Fprintf(&log, level+" "+format+"\n", args...) }
	srcs := m.sourcesOf([]mode.Kind{mode.KindYSF, mode.KindP25, mode.KindXLX})
	m.check(context.Background(), srcs, logf)
	if s := log.String(); strings.Count(s, "\n") != 1 || strings.Contains(s, "127.0.0.1") || !strings.Contains(s, "cannot be reached") {
		t.Error(s)
	}
	var waits []time.Duration
	for range 9 {
		s := m.states["p25"]
		waits = append(waits, time.Until(s.next).Round(time.Minute))
		s.next = time.Now()
		m.check(context.Background(), srcs[1:2], quiet)
	}
	for i, low := range []time.Duration{5 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		if waits[i] < low || waits[i] > low*5/4 {
			t.Errorf("wait %d is %s, want about %s", i, waits[i], low)
		}
	}
	// A closed page or a restart of the radio is not a failure.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Refresh(ctx, mode.KindM17)
	if s := m.states["m17"]; s.fails != 0 || s.err != "" || s.wait() != 0 {
		t.Errorf("%+v", s)
	}
}

// Automatic checks are at least 7 days apart, on Sundays after the console made its lists.
func TestNextCheck(t *testing.T) {
	hours := map[int]bool{}
	at := time.Date(2026, 12, 25, 1, 2, 3, 0, time.UTC)
	for i := range 3000 {
		last := at.Add(time.Duration(i) * 5 * time.Hour)
		next := nextCheck(last)
		if wait := next.Sub(last); wait < interval || wait > 15*24*time.Hour {
			t.Fatalf("%s to %s is %s", last, next, wait)
		}
		l := next.In(central)
		if open := weekStart(next).Add(settle); l.Weekday() != time.Sunday || next.Before(open) || next.After(open.Add(spread)) {
			t.Fatalf("%s is not in the hours for it", l)
		}
		hours[l.Hour()] = true
		if again := nextCheck(next); again.Sub(next) < interval || again.Sub(next) > 14*24*time.Hour {
			t.Fatalf("%s, then %s", next, again)
		}
	}
	if len(hours) < 12 {
		t.Error("not spread:", hours)
	}
	if week := nextCheck(time.Date(2027, 1, 3, 20, 0, 0, 0, time.UTC)); week != time.Date(2027, 1, 10, 20, 0, 0, 0, time.UTC) {
		t.Error("a hotspot should keep its hour:", week)
	}
}

func TestAutomatic(t *testing.T) {
	c := newConsole(t)
	c.set("ysf", mode.KindYSF, 600)
	c.set("fcs", mode.KindFCS, 1100)
	path := filepath.Join(t.TempDir(), "hosts.gz")
	cfg := testConfig(c.URL)
	ctx := context.Background()
	srcs := newSources()[:2]
	saves := 0
	var fail error
	save := func(path string, src *os.File) error {
		if fail != nil {
			return fail
		}
		saves++
		return persist.SaveFile(path, src)
	}

	m := New(path, "test", cfg)
	m.check(ctx, m.due(srcs, false), quiet)
	m.saveIfDue(save)
	if c.take() != "ysf 200, fcs 200" || saves != 1 {
		t.Error("first download", saves)
	}
	m = New(path, "test", cfg)
	if len(m.due(srcs, false)) != 0 {
		t.Error("a restart asks again")
	}
	// A week later nothing has changed. The date is worth one write for all lists.
	week := func(m *Manager) {
		for _, s := range srcs {
			st := m.states[s.name]
			st.checked = st.checked.Add(-20 * 24 * time.Hour)
			st.next = nextCheck(st.checked)
		}
	}
	week(m)
	m.check(ctx, srcs, quiet)
	m.saveIfDue(save)
	if c.take() != "ysf 304, fcs 304" || saves != 2 {
		t.Error("second week", saves)
	}
	if m = New(path, "test", cfg); len(m.due(srcs, false)) != 0 || len(m.List(mode.KindFCS)) != 1100 {
		t.Error("asks again after a restart")
	}
	// The card cannot be written: the date counts all the same.
	week(m)
	fail = errors.New("read-only")
	m.check(ctx, srcs, quiet)
	c.take()
	if err := m.saveIfDue(save); err == nil || len(m.due(srcs, false)) != 0 || !m.dirty {
		t.Error("saving failed:", err)
	}
	fail = nil
	if m.saveIfDue(save); saves != 2 {
		t.Error("tries to save again at once")
	}
	m.saveNext = time.Time{}
	if m.saveIfDue(save); saves != 3 {
		t.Error("not saved later")
	}
}

// The file of 0.11 has no tags.
func TestOldFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reflectors.json.gz")
	f, _ := os.Create(path)
	z := gzip.NewWriter(f)
	fmt.Fprintf(z, `{"lists":{"ysf":[{"id":"00001","name":"US-Old","host":"192.0.2.1","port":42000}],"xrf":[{"id":"XRF999","name":"XRF999","host":"192.0.2.2","port":30001}]},
		"fetched":{"ysf":%q,"xlx":"2026-01-01T00:00:00Z"}}`, time.Now().UTC().Format(time.RFC3339))
	z.Close()
	f.Close()
	c := newConsole(t)
	c.set("ysf", mode.KindYSF, 600)
	m := New(path, "test", testConfig(c.URL))
	if r, ok := m.Find(mode.KindYSF, "us-old"); !ok || r.Host != "192.0.2.1" || len(m.List(mode.KindYSF)) != 1 {
		t.Error(r)
	}
	if _, ok := m.Find(mode.KindXRF, "XRF999"); !ok || len(m.List(mode.KindXRF)) < 400 {
		t.Error("XRF999 is missing")
	}
	if d := m.due(m.sources, false); len(d) != len(m.sources)-1 || d[0].name == "ysf" {
		t.Error("only what is missing or old is due")
	}
	if err := m.Refresh(context.Background(), mode.KindYSF); err != nil || c.take() != "ysf 200" || len(m.List(mode.KindYSF)) != 600 {
		t.Error(err)
	}
	os.WriteFile(path, []byte("damaged"), 0o600)
	if m := New(path, "test", testConfig(c.URL)); len(m.List(mode.KindYSF)) < 500 {
		t.Error("a damaged file hides the built-in list")
	}
}

func TestDStar(t *testing.T) {
	m := New("", "test", testConfig(""))
	m.load(mode.KindXLX)
	m.mu.Lock()
	m.got[mode.KindDCS] = []mode.Reflector{{ID: "DCS001", Host: "192.0.2.1", Port: 30051}}
	m.got[mode.KindXLX] = []mode.Reflector{{ID: "XLX001", Host: "192.0.2.1", Port: 30051}}
	m.mergeLocked(mode.KindDCS)
	m.mergeLocked(mode.KindXLX)
	m.mu.Unlock()
	if r, _ := m.Find(mode.KindDCS, "DCS001"); r.Host != "dcs001.xreflector.net" {
		t.Errorf("the XLX registry replaced DCS001: %+v", r)
	}
	if r, _ := m.Find(mode.KindXLX, "XLX001"); r.Host != "192.0.2.1" {
		t.Errorf("XLX001 = %+v", r)
	}
}

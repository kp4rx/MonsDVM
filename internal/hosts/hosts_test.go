package hosts

import (
	"context"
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

func dvrefList(n int) string {
	var b strings.Builder
	b.WriteString(`{"data":{"reflectors":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"designator":"%05d","name":"Test\n%d","country":"US","use_xx_prefix":false,"description":null,"user_count":"000","ipv4":"192.0.2.%d","ipv6":null,"port":42000}`, i+1, i, i%250+1)
	}
	b.WriteString(`]}}`)
	return b.String()
}

func testConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.General.Callsign = "W1AW-5"
	return cfg
}

func TestBuiltin(t *testing.T) {
	m := New("", "test", testConfig())
	r, ok := m.Find(mode.KindFCS, "fcs00290")
	if !ok || r.Host != "fcs002.xreflector.net" || r.Port != 62500 {
		t.Errorf("FCS00290 = %+v, %v", r, ok)
	}
	if r, ok := m.Find(mode.KindREF, "REF030"); !ok || r.Host != "ref030.dstargateway.org" || r.Port != 20001 {
		t.Errorf("REF030 = %+v, %v", r, ok)
	}
	if len(m.List(mode.KindXRF)) < 400 || len(m.List(mode.KindDCS)) < 400 {
		t.Error("built-in D-Star lists are missing")
	}
}

func TestRefreshDVRef(t *testing.T) {
	body, status, calls := dvrefList(600), 200, 0
	var h http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		h = r.Header
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "hosts.gz")
	cfg := testConfig()
	cfg.Modes.Hosts = []config.HostConfig{{List: "YSF", ID: "mine", Host: "192.0.2.9"}, {List: "ysf", ID: "00002", Host: "192.0.2.77", Port: 5}}
	m := New(path, "test", cfg)
	src := m.sourceOf(mode.KindYSF)
	src.url = srv.URL
	ctx := context.Background()

	if err := m.Refresh(ctx, mode.KindYSF); err != nil {
		t.Fatal(err)
	}
	if h.Get("X-DVRef-Callsign") != "W1AW" || h.Get("X-DVRef-Contact") != "https://www.qrz.com/db/W1AW" || h.Get("User-Agent") != "MonsDVM/test" {
		t.Errorf("headers: %v", h)
	}
	if n := len(m.List(mode.KindYSF)); n != 601 {
		t.Errorf("%d entries, want 601", n)
	}
	if r, _ := m.Find(mode.KindYSF, "us-test 0"); r.ID != "00001" || r.Host != "192.0.2.1" {
		t.Errorf("by name: %+v", r)
	}
	if r, _ := m.Find(mode.KindYSF, "00002"); r.Host != "192.0.2.77" || r.Port != 5 {
		t.Errorf("own entry does not win: %+v", r)
	}
	if err := m.Refresh(ctx, mode.KindYSF); !errors.Is(err, ErrTooSoon) || calls != 1 {
		t.Errorf("second request: %v, %d calls", err, calls)
	}

	saves := 0
	save := func(path string, src *os.File) error { saves++; return persist.SaveFile(path, src) }
	if err := m.saveIfDue(save); err != nil || saves != 1 {
		t.Fatal(err, saves)
	}
	if m2 := New(path, "test", cfg); len(m2.List(mode.KindYSF)) != 601 {
		t.Error("list lost after a restart")
	}

	for name, bad := range map[string]struct {
		status int
		body   string
	}{
		"html": {200, "<html>hello</html>"}, "error": {403, body}, "limit": {429, ""}, "short": {200, dvrefList(200)}, "empty": {200, "{}"},
	} {
		status, body = bad.status, bad.body
		m.states["ysf"].tried = m.states["ysf"].tried.Add(-2 * minInterval)
		if err := m.Refresh(ctx, mode.KindYSF); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if len(m.List(mode.KindYSF)) != 601 {
			t.Fatalf("%s: list lost", name)
		}
		if st := m.Status(mode.KindYSF); st.Error == "" || st.WaitSec == 0 {
			t.Errorf("%s: status %+v", name, st)
		}
	}
	if m.saveIfDue(save); saves != 1 {
		t.Error("saved without a new download")
	}
	m3 := New(path, "test", cfg)
	m3.load()
	if m3.due(m3.sourceOf(mode.KindYSF)) || !m3.due(m3.sourceOf(mode.KindXLX)) {
		t.Error("a restart must download only what is missing")
	}
	m3.states["ysf"].next = m3.states["ysf"].next.Add(-interval - time.Second)
	if !m3.due(m3.sourceOf(mode.KindYSF)) {
		t.Error("not due after a week")
	}
}

func TestNoCallsignNoRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("request sent") }))
	defer srv.Close()
	m := New("", "test", config.DefaultConfig())
	m.sourceOf(mode.KindYSF).url = srv.URL
	for range 2 {
		if err := m.Refresh(context.Background(), mode.KindYSF); !errors.Is(err, errNoCallsign) {
			t.Error(err)
		}
	}
}

func TestXLX(t *testing.T) {
	m := New("", "test", testConfig())
	l, err := parseXLX([]byte("# c\nDCS001\t192.0.2.1\nXRF001\t192.0.2.1\nREF001\t192.0.2.1\nDCS007\t192.0.2.7\nDCS<br>\tx\n"))
	if err != nil || l[mode.KindREF] != nil || len(l[mode.KindXLX]) != 2 {
		t.Fatalf("%v %v", l, err)
	}
	m.mu.Lock()
	for k, v := range l {
		m.got[k] = v
		m.mergeLocked(k)
	}
	m.mu.Unlock()
	if r, _ := m.Find(mode.KindDCS, "DCS001"); r.Host != "dcs001.xreflector.net" {
		t.Errorf("the XLX registry replaced DCS001: %+v", r)
	}
	if r, _ := m.Find(mode.KindXLX, "XLX001"); r.Host != "192.0.2.1" {
		t.Errorf("XLX001 = %+v", r)
	}
}

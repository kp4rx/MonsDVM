package tglist

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/persist"
)

func TestListsSurviveARestart(t *testing.T) {
	var calls atomic.Int32
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(status)
		w.Write([]byte(`{"91":"World-wide"}`))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "sub", "talkgroups.json.gz")
	nets := []config.NetworkConfig{{Name: "A", Enabled: true, TGListURL: srv.URL + "/a"}, {Name: "B", Enabled: true, TGListURL: srv.URL + "/a"},
		{Name: "Off", TGListURL: srv.URL + "/off"}, {Name: "None", Enabled: true}}
	nolog := func(string, string, ...any) {}
	run := func(m *Manager, save func(string, *os.File) error) (changed int) { // one round of Run
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(300*time.Millisecond, cancel)
		m.Run(ctx, nolog, save, func() { changed++ })
		return changed
	}

	if n := run(NewManager(path, nets), persist.SaveFile); calls.Load() != 1 || n != 1 {
		t.Fatalf("first start: %d downloads, %d changes", calls.Load(), n)
	}
	m := NewManager(path, nets)
	if n := run(m, persist.SaveFile); calls.Load() != 1 || n != 1 || m.Resolve("B", 1, 91) != "World-wide" || m.Updated().IsZero() || m.Has("Off") {
		t.Fatalf("second start: %d downloads, %d changes, %q", calls.Load(), n, m.Resolve("B", 1, 91))
	}

	l := m.lists[srv.URL+"/a"]
	for age, want := range map[time.Duration]bool{-time.Hour: false, 6 * 24 * time.Hour: false, 7*24*time.Hour + time.Second: true} {
		if got := l.due(l.Fetched.Add(age), true); got != want {
			t.Errorf("age %v: due %v", age, got)
		}
	}
	if l.due(l.Fetched.Add(30*24*time.Hour), false) {
		t.Error("an old list must wait until the Pi has started")
	}

	status = http.StatusInternalServerError
	if _, err := m.RefreshNow(context.Background(), nolog, persist.SaveFile, func() {}); err == nil || calls.Load() != 2 {
		t.Errorf("on request: %v, %d downloads", err, calls.Load())
	}
	if m.Resolve("A", 1, 91) != "World-wide" {
		t.Error("a failed download lost the names")
	}

	// A card that cannot be written must not cause more downloads.
	status = http.StatusOK
	calls.Store(0)
	m = NewManager(filepath.Join(t.TempDir(), "x"), nets)
	for range 2 {
		run(m, func(string, *os.File) error { return errors.New("read-only") })
	}
	if calls.Load() != 1 {
		t.Errorf("%d downloads without saving", calls.Load())
	}

	// Another network's names must not stay under this name.
	m.UpdateNetworks([]config.NetworkConfig{{Name: "A", Enabled: true, TGListURL: srv.URL + "/new"}})
	if m.Has("A") {
		t.Error("names of the old address")
	}
}

func TestRetriesGetRare(t *testing.T) {
	var sum time.Duration
	for i := 1; i <= 20; i++ {
		d := retryAfter(i)
		if d <= 0 || d > 24*time.Hour {
			t.Errorf("%d: %v", i, d)
		}
		sum += d
	}
	if retryAfter(4) != time.Hour || sum < 10*24*time.Hour {
		t.Errorf("too often: %v for 20 tries", sum)
	}
}

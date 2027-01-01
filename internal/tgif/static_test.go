package tgif

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeStatic answers like https://tgif.network/api_helper.php describes it.
type fakeStatic struct {
	mu    sync.Mutex
	list  map[[2]uint32]bool
	seen  []string
	fail  int
	after string
}

func (f *fakeStatic) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, r.Method)
	fail := func(status int, code string) {
		w.Header().Set("Retry-After", f.after)
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"ok":false,"error":%q,"request_id":"x"}`, code)
	}
	if f.fail != 0 {
		fail(f.fail, "some_code")
		return
	}
	if r.Header.Get("Authorization") != "Bearer good" {
		fail(401, "invalid_token")
		return
	}
	if r.URL.Path != "/v1/100000102" {
		fail(403, "device_mismatch")
		return
	}
	changed := false
	if r.Method != http.MethodGet {
		var b struct{ Slot, Talkgroup uint32 }
		if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&b) != nil || b.Slot != 2 {
			fail(422, "unsupported_slot")
			return
		}
		k := [2]uint32{b.Slot, b.Talkgroup}
		changed = f.list[k] != (r.Method == http.MethodPost)
		if r.Method == http.MethodPost {
			f.list[k] = true
		} else {
			delete(f.list, k)
		}
	}
	m := []map[string]uint32{}
	for k := range f.list {
		m = append(m, map[string]uint32{"slot": k[0], "talkgroup": k[1]})
	}
	a := map[string]any{"ok": true, "device": 100000102, "memberships": m, "request_id": "x"}
	if r.Method == http.MethodGet {
		a["enabled"], a["limit"], a["supports_ts1"], a["supports_ts2"] = true, 5, false, true
	} else {
		a["changed"], a["runtime_seen"] = changed, true
	}
	_ = json.NewEncoder(w).Encode(a)
}

// direct calls a handler without a network, for tests with their own clock.
type direct struct{ h http.Handler }

func (d direct) RoundTrip(r *http.Request) (*http.Response, error) {
	if d.h == nil {
		return nil, errors.New("no network")
	}
	rec := httptest.NewRecorder()
	if r.Body == nil {
		r.Body = io.NopCloser(strings.NewReader(""))
	}
	d.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func staticClient(f http.Handler) *Client {
	c := NewClient(100000102, "")
	c.Names = func(tg uint32) string { return fmt.Sprint("name of ", tg) }
	c.SetStaticToken(" good\n")
	c.SetStaticURL("https://tgif.test/v1/", &http.Client{Transport: direct{f}})
	return c
}

func TestStaticTalkgroups(t *testing.T) {
	f := &fakeStatic{list: map[[2]uint32]bool{{2, 31665}: true}}
	c, ctx := staticClient(f), context.Background()
	get := func(want string) {
		t.Helper()
		st, err := c.Static(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(st.List, st.Slots, st.Limit, st.Enabled, st.HasToken); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	get("[{2 31665 name of 31665}] [2] 5 true true")
	st, _ := c.Static(ctx, false)
	if b, _ := json.Marshal(st); string(b) != `{"dmr_id":100000102,"has_token":true,"enabled":true,"limit":5,"slots":[2],"static":[{"slot":2,"talkgroup":31665,"name":"name of 31665"}]}` {
		t.Errorf("for the page: %s", b)
	}
	if err := c.AddStatic(ctx, 2, 101); err != nil {
		t.Fatal(err)
	}
	get("[{2 101 name of 101} {2 31665 name of 31665}] [2] 5 true true")
	if err := c.RemoveStatic(ctx, 2, 31665); err != nil {
		t.Fatal(err)
	}
	get("[{2 101 name of 101}] [2] 5 true true")
	if got := strings.Join(f.seen, " "); got != "GET POST DELETE" {
		t.Errorf("requests: %s", got)
	}
	// A refused change keeps what is known.
	var se *StaticError
	if err := c.AddStatic(ctx, 1, 101); !errors.As(err, &se) || se.Status != 422 || se.Code != "unsupported_slot" {
		t.Errorf("%v", err)
	}
	get("[{2 101 name of 101}] [2] 5 true true")
	for _, err := range []error{c.AddStatic(ctx, 3, 1), c.AddStatic(ctx, 2, 0), c.AddStatic(ctx, 2, 1<<24)} {
		if err == nil || errors.As(err, &se) {
			t.Errorf("sent or accepted: %v", err)
		}
	}
	// Another ID needs another token.
	c.UpdateDMRID(100000103)
	if _, err := c.Static(ctx, false); !errors.As(err, &se) || se.Status != 403 || !strings.Contains(err.Error(), "100000103") {
		t.Errorf("%v", err)
	}
}

func TestStaticWithoutToken(t *testing.T) {
	f := &fakeStatic{}
	c := staticClient(f)
	c.SetStaticToken("")
	st, err := c.Static(context.Background(), true)
	if err != nil || st.HasToken || st.List == nil || st.Slots == nil {
		t.Errorf("%+v %v", st, err)
	}
	if err := c.AddStatic(context.Background(), 2, 1); !errors.Is(err, ErrNoStaticToken) {
		t.Error(err)
	}
	if len(f.seen) != 0 {
		t.Errorf("requests without a token: %v", f.seen)
	}
}

// TGIF forbids regular requests, and open pages ask every minute.
func TestStaticIsNotPolled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeStatic{list: map[[2]uint32]bool{}}
		c, ctx := staticClient(f), context.Background()
		for range 3 * 24 * 60 {
			_, _ = c.Static(ctx, false)
			time.Sleep(time.Minute)
		}
		if len(f.seen) != 1 {
			t.Errorf("%d requests", len(f.seen))
		}
		for range 20 { // somebody hammers on the button
			_, _ = c.Static(ctx, true)
			time.Sleep(100 * time.Millisecond)
		}
		if len(f.seen) != 2 {
			t.Errorf("%d requests after the button", len(f.seen))
		}

		// An error stays as well, until the user asks again. Busy means to leave it alone longer.
		f.seen, f.fail, f.after = nil, 429, "300"
		time.Sleep(time.Minute)
		if _, err := c.Static(ctx, true); err == nil {
			t.Error("no error")
		}
		for range 4 {
			time.Sleep(time.Minute)
			if _, err := c.Static(ctx, true); err == nil || !strings.Contains(err.Error(), "busy") {
				t.Error(err)
			}
		}
		if len(f.seen) != 1 {
			t.Errorf("%d requests while TGIF is busy", len(f.seen))
		}
		f.fail = 0
		time.Sleep(10 * time.Minute)
		if _, err := c.Static(ctx, true); err != nil {
			t.Error(err)
		}

		c.SetStaticURL("https://tgif.test/v1/", &http.Client{Transport: direct{}})
		time.Sleep(time.Minute)
		if _, err := c.Static(ctx, true); err == nil || strings.Contains(err.Error(), "good") {
			t.Errorf("without a network: %v", err)
		}
	})
}

// The engine sets the token while it holds its own lock, so a slow request must not stop it.
func TestTokenCanChangeDuringARequest(t *testing.T) {
	in, out := make(chan struct{}), make(chan struct{})
	f := &fakeStatic{list: map[[2]uint32]bool{}}
	c := staticClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(in)
		<-out
		f.ServeHTTP(w, r)
	}))
	done := make(chan struct{})
	go func() { _, _ = c.Static(context.Background(), true); close(done) }()
	<-in
	c.SetStaticToken("")
	close(out)
	<-done
	if st, err := c.Static(context.Background(), false); err != nil || st.HasToken {
		t.Errorf("the old token's answer was kept: %+v %v", st, err)
	}
}

func TestStaticTokenStaysAtTGIF(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("followed the redirect") }))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer srv.Close()
	c := staticClient(nil)
	c.SetStaticURL(srv.URL+"/", nil)
	if _, err := c.Static(context.Background(), true); err == nil {
		t.Error("a redirect is no answer")
	}
}

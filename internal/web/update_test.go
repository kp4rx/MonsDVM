package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"monsdvm/internal/model"
)

type updateMock struct {
	*mockBackend
	calls []string
	set   model.UpdateSettings
	err   error
}

func (u *updateMock) UpdateStatus() model.UpdateStatus {
	return model.UpdateStatus{Supported: true, State: "idle", Version: "0.9", Settings: u.set}
}
func (u *updateMock) CheckUpdate(context.Context) error {
	u.calls = append(u.calls, "check")
	return u.err
}
func (u *updateMock) InstallUpdate(v string) error {
	u.calls = append(u.calls, "install "+v)
	return u.err
}
func (u *updateMock) SetUpdateSettings(s model.UpdateSettings) error {
	u.calls = append(u.calls, "settings")
	u.set = s
	return u.err
}

func TestUpdateRoutes(t *testing.T) {
	b := &updateMock{mockBackend: newMockBackend(), set: model.UpdateSettings{WaitIdle: true}}
	s := NewServer(b, ":0")
	const settings = `{"auto":true,"day":"daily","time":"05:00","time_zone":"UTC"}`
	for _, c := range []struct {
		method, path, body, call string
		want                     int
	}{
		{"GET", "/api/update", "", "", 200},
		{"POST", "/api/update/check", "", "check", 200},
		{"POST", "/api/update/install", `{"version":"0.9.1"}`, "install 0.9.1", 202},
		{"POST", "/api/update/install", `x`, "", 400},
		{"PUT", "/api/update/settings", settings, "settings", 200},
	} {
		req := func() *http.Request { return httptest.NewRequest(c.method, c.path, strings.NewReader(c.body)) }
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req())
		if rec.Code != http.StatusUnauthorized || b.calls != nil {
			t.Errorf("%s %s without a login = %d, calls %v", c.method, c.path, rec.Code, b.calls)
		}
		rec = httptest.NewRecorder()
		authed(s).ServeHTTP(rec, req())
		for from, rec := range map[string]*httptest.ResponseRecorder{"here": rec, "remote": remoteDo(s.RemoteHandler(), c.method, c.path, c.body)} {
			var st model.UpdateStatus
			if rec.Code != c.want || rec.Code < 300 && (json.Unmarshal(rec.Body.Bytes(), &st) != nil || st.Version != "0.9") {
				t.Errorf("%s %s from %s = %d %s", c.method, c.path, from, rec.Code, rec.Body)
			}
		}
		var want []string
		if c.call != "" {
			want = []string{c.call, c.call}
		}
		if !reflect.DeepEqual(b.calls, want) {
			t.Errorf("%s %s: calls %v", c.method, c.path, b.calls)
		}
		b.calls = nil
	}
	if !b.set.Auto || b.set.Time != "05:00" || !b.set.WaitIdle { // what is missing stays
		t.Errorf("settings %+v", b.set)
	}
	b.err = &StatusError{http.StatusBadGateway, "away"}
	if rec := remoteDo(s.RemoteHandler(), "POST", "/api/update/check", ""); rec.Code != 502 || !strings.Contains(rec.Body.String(), `"error":"away"`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// Only the updates page and the Advanced editor change these settings, and
// consoles do not learn or change the server.
func TestConfigKeepsUpdateSettings(t *testing.T) {
	mb := newMockBackend()
	mb.cfg.Update.Auto, mb.cfg.Update.Server = true, "https://mine.example"
	mine := mb.cfg.Update
	s := NewServer(mb, ":0")
	remote := func(method, path, body string) *httptest.ResponseRecorder {
		return remoteDo(s.RemoteHandler(), method, path, body)
	}
	local := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		authed(s).ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	for name, do := range map[string]func(string, string, string) *httptest.ResponseRecorder{"remote": remote, "here": local} {
		var c map[string]any
		body := do("GET", "/api/config", "").Body.String()
		if json.Unmarshal([]byte(body), &c); (name == "remote") == strings.Contains(body, "mine.example") {
			t.Errorf("%s: server shown: %v", name, name != "remote")
		}
		for _, u := range []any{nil, map[string]any{"wait_idle": false, "day": "monday", "server": "https://evil.example"}} {
			if c["update"] = u; u == nil {
				delete(c, "update")
			}
			b, _ := json.Marshal(c)
			rec := do("PUT", "/api/config", string(b))
			if rec.Code != 200 || mb.Config().Update != mine {
				t.Errorf("%s: %d, now %+v", name, rec.Code, mb.Config().Update)
			}
			if name == "remote" && strings.Contains(rec.Body.String(), "mine.example") {
				t.Error("the answer has the server")
			}
		}
		// strict=1 is the Advanced editor. A console cannot use it to get around this.
		for _, x := range []struct {
			u    map[string]any
			code int
		}{{nil, 200}, {map[string]any{"check": true}, 200}, {map[string]any{"server": "http://evil.example"}, 400}, {map[string]any{"server": "https://other.example"}, 200}} {
			if c["update"] = x.u; x.u == nil {
				delete(c, "update")
			}
			b, _ := json.Marshal(c)
			want, code := mine, x.code
			if name == "here" && x.code == 200 && x.u["server"] != nil {
				want.Server = "https://other.example"
			} else if name == "remote" {
				code = 200
			}
			if rec := do("PUT", "/api/config?strict=1", string(b)); rec.Code != code || mb.Config().Update != want {
				t.Errorf("%s strict %v: %d %s, now %+v", name, x.u, rec.Code, rec.Body, mb.Config().Update)
			}
		}
		mb.cfg.Update = mine
	}
}

func TestUpdateVersionInStatus(t *testing.T) {
	b := &statusMock{mockBackend: newMockBackend()}
	b.st.System = model.SystemStatus{Version: "0.9", UpdateVersion: "0.9.1"}
	s := NewServer(b, ":0")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/public/status", nil))
	for from, body := range map[string]string{"remote": remoteDo(s.RemoteHandler(), "GET", "/api/status", "").Body.String(),
		"public": rec.Body.String(), "here": authedGet(s, "/api/status")} {
		if !strings.Contains(body, `"update_version":"0.9.1"`) {
			t.Errorf("%s: %s", from, body)
		}
	}
}

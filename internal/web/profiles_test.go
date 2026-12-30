package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

type profileMock struct {
	*mockBackend
	calls []string
	err   error
}

func (p *profileMock) do(s ...string) error {
	p.calls = append(p.calls, strings.Join(s, " "))
	return p.err
}
func (p *profileMock) Profiles() []ProfileSummary {
	return []ProfileSummary{{ID: "basic", Name: "Default", Networks: []string{}}, {ID: "b", Name: "B", Networks: []string{}, Active: true}}
}
func (p *profileMock) CreateProfile(name, from string) (config.ProfileInfo, error) {
	return config.ProfileInfo{ID: "new", Name: name}, p.do("create", name, from)
}
func (p *profileMock) ActivateProfile(id string) error { return p.do("activate", id) }
func (p *profileMock) CreateProfileRemotely(name, from string) (config.ProfileInfo, error) {
	return config.ProfileInfo{ID: "new", Name: name}, p.do("remote create", name, from)
}
func (p *profileMock) ActivateProfileRemotely(id string) error {
	return p.do("remote activate", id)
}
func (p *profileMock) RenameProfile(id, name string) error { return p.do("rename", id, name) }
func (p *profileMock) DeleteProfile(id string) error       { return p.do("delete", id) }

func TestProfileRoutes(t *testing.T) {
	mb := &profileMock{mockBackend: newMockBackend()}
	s := NewServer(mb, ":0")
	h := authed(s)
	for _, tc := range []struct{ method, path, body, call, want string }{
		{"GET", "/api/profiles", "", "", `"active":"b"`},
		{"POST", "/api/profiles", `{"name":"Field day","copy":"b"}`, "create Field day b", `{"id":"new","name":"Field day"}`},
		{"POST", "/api/profiles/b/activate", "", "activate b", `{"active":"b","ok":true}`},
		{"POST", "/api/profiles/b/rename", `{"name":"C"}`, "rename b C", `{"ok":true}`},
		{"DELETE", "/api/profiles/b", "", "delete b", `{"ok":true}`},
	} {
		if rec := call(s.Handler(), tc.method, tc.path, tc.body); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a login = %d", tc.method, tc.path, rec.Code)
		}
		if len(mb.calls) != 0 {
			t.Fatalf("carried out without a login: %v", mb.calls)
		}
		rec := call(h, tc.method, tc.path, tc.body)
		want := http.StatusOK
		if tc.path == "/api/profiles" && tc.method == "POST" {
			want = http.StatusCreated
		}
		if rec.Code != want || !strings.Contains(rec.Body.String(), tc.want) || strings.Join(mb.calls, ";") != tc.call {
			t.Errorf("%s %s = %d %s, calls %v", tc.method, tc.path, rec.Code, rec.Body, mb.calls)
		}
		mb.calls = nil
		if tc.method == "GET" {
			continue
		}
		mb.err = &StatusError{http.StatusConflict, "in use"}
		if rec := call(h, tc.method, tc.path, tc.body); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `{"error":"in use"}`) {
			t.Errorf("%s %s with an error = %d %s", tc.method, tc.path, rec.Code, rec.Body)
		}
		mb.err = errors.New("card")
		if rec := call(h, tc.method, tc.path, tc.body); rec.Code != http.StatusInternalServerError {
			t.Errorf("%s %s with an error = %d", tc.method, tc.path, rec.Code)
		}
		mb.err, mb.calls = nil, nil
	}
	if rec := call(authed(NewServer(newMockBackend(), ":0")), "GET", "/api/profiles", ""); rec.Code != http.StatusNotImplemented {
		t.Errorf("without profiles = %d", rec.Code)
	}
}

func TestSettingsOfAnotherProfileConflict(t *testing.T) {
	mb := newMockBackend()
	mb.cfg.Profile = config.ProfileInfo{ID: "b", Name: "B"}
	h := authed(NewServer(mb, ":0"))
	cfg, _ := getConfig(t, h, "/api/config")
	cfg.Profile.ID, cfg.General.Callsign = "a", "N0CALL"
	cfg.Networks[0].Name, cfg.Networks[0].Port = "other", 1 // its password cannot be found either
	if rec := putConfig(h, cfg); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "another profile") {
		t.Errorf("PUT for another profile = %d %s", rec.Code, rec.Body)
	}
	if mb.Config().General.Callsign != "W1AW" {
		t.Fatal("the other profile was overwritten")
	}
	cfg, _ = getConfig(t, h, "/api/config")
	cfg.Profile = config.ProfileInfo{Name: "New name"} // no ID: the active one
	if rec := putConfig(h, cfg); rec.Code != http.StatusOK || mb.Config().Profile != (config.ProfileInfo{ID: "b", Name: "B"}) {
		t.Errorf("PUT without a profile = %d, saved %+v", rec.Code, mb.Config().Profile)
	}
}

func TestPublicStatusHasProfileNameOnly(t *testing.T) {
	raw, _ := json.Marshal(publicStatus(model.FullStatus{System: model.SystemStatus{Profile: "Field day", ProfileID: "the-id"}}))
	if s := string(raw); !strings.Contains(s, `"profile":"Field day"`) || strings.Contains(s, "the-id") {
		t.Errorf("public status: %s", s)
	}
}

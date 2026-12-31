package web

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"monsdvm/internal/hosts"
	"monsdvm/internal/mode"
	"monsdvm/internal/model"
)

type listsBackend struct {
	*mockBackend
	refreshed int
	err       error
}

func (b *listsBackend) Reflectors(context.Context, string, bool) ([]mode.Reflector, hosts.ListStatus, error) {
	return nil, hosts.ListStatus{}, nil
}
func (b *listsBackend) LinkMode(string, string) error { return nil }
func (b *listsBackend) Pages() []model.Page           { return nil }
func (b *listsBackend) Lists() []hosts.ListStatus {
	return []hosts.ListStatus{{Kind: mode.KindYSF, Count: 1234, AgeSec: 5}}
}
func (b *listsBackend) RefreshLists(ctx context.Context) ([]hosts.ListStatus, error) {
	b.refreshed++
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return b.Lists(), b.err
}

func TestListsAPI(t *testing.T) {
	b := &listsBackend{mockBackend: newMockBackend()}
	mux := NewServer(b, ":0").mux
	do := func(method, path, want string) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // the page was closed: the work goes on
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil).WithContext(ctx))
		if rec.Code != 200 || rec.Body.String() != want+"\n" {
			t.Errorf("%s %s = %d %s", method, path, rec.Code, rec.Body)
		}
	}
	const list = `{"credits":[{"text":"Reflector data provided by DVRef — https://dvref.com/ (shortened by MonsDVM)","url":"https://dvref.com/","license":"CC-BY-4.0"}],"lists":[{"kind":"ysf","count":1234,"age_sec":5}],"message":`
	do("GET", "/api/lists", list+`""}`)
	if b.refreshed != 0 {
		t.Error("GET downloads")
	}
	do("POST", "/api/lists/refresh", list+`""}`)
	b.err = errors.Join(errors.New("one"), errors.New("two"))
	do("POST", "/api/lists/refresh", list+`"one; two"}`)
}

package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Opening Self-Care must not ask BrandMeister and TGIF each time.
func TestSelfCareIsRemembered(t *testing.T) {
	s := NewServer(newFullMockBackend(), ":0")
	loads := 0
	var fail error
	get := func(query string) int {
		rec := httptest.NewRecorder()
		s.selfCare(rec, httptest.NewRequest("GET", "/api/bm/profile"+query, nil), &s.bmAnswer, func() (any, error) { loads++; return loads, fail })
		return rec.Code
	}
	want := func(what string, n int) {
		t.Helper()
		if loads != n {
			t.Errorf("%s: asked %d times, want %d", what, loads, n)
		}
	}
	get("")
	get("")
	want("opened twice", 1)
	get("?fresh=1")
	get("")
	want("Refresh button", 2)

	s.changesSelfCare(func(http.ResponseWriter, *http.Request) {})(nil, nil)
	get("")
	get("")
	want("right after a change", 4) // the networks may still tell the old state
	s.selfCareChanged.Store(time.Now().Add(-time.Minute).UnixNano())
	get("")
	want("a minute later", 4)

	s.bmAnswer.at = time.Now().Add(-selfCareKeep)
	fail = errors.New("no connection")
	if get("") != http.StatusBadGateway || get("") != http.StatusBadGateway {
		t.Error("an error was hidden")
	}
	want("errors are not remembered", 6)

	fail = nil
	get("")
	s.bmAnswer.key = "another profile"
	get("")
	want("another DMR ID or key", 8)
}

package web

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"monsdvm/internal/model"
)

func TestTitleOfEveryPage(t *testing.T) {
	mb := newFullMockBackend()
	s := quickServer(mb)
	open := func(path string) string {
		rec := httptest.NewRecorder()
		switch path {
		case "/dashboard", "/portal":
			return authedGet(s, path)
		}
		s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec.Body.String()
	}
	for _, c := range []struct{ version, callsign, title string }{
		{"1.0", "N0CALL", "MonsDVM v1.0 and N0CALL"},
		{"1.0", "", "MonsDVM v1.0"},
		{"1.0", `</title><b>"$1`, "MonsDVM v1.0 and &lt;/title&gt;&lt;b&gt;&#34;$1"},
	} {
		mb.status.System = model.SystemStatus{Version: c.version, Callsign: c.callsign}
		for _, path := range []string{"/", "/dashboard", "/login", "/portal"} {
			page := open(path)
			if want := "<title>" + c.title + "</title>"; strings.Count(page, "<title>") != 1 || !strings.Contains(page, want) {
				t.Errorf("%s: no %s in %.300s", path, want, page)
			}
			if !strings.Contains(page, `<meta name="monsdvm-version" content="1.0">`) {
				t.Errorf("%s does not say its version", path)
			}
		}
	}
}

// After an update a reload must bring the new files: the page is always asked for, and
// the addresses of its scripts and styles change with their content.
func TestPagesAreNeverStale(t *testing.T) {
	s := quickServer(newMockBackend())
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}
	page := get("/")
	if c := page.Header().Get("Cache-Control"); !strings.Contains(c, "no-cache") {
		t.Errorf("Cache-Control of the page: %q", c)
	}
	files := regexp.MustCompile(`(?:src|href)="(/static/[^"]*)"`).FindAllStringSubmatch(page.Body.String(), -1)
	if len(files) < 7 {
		t.Fatalf("only %d files", len(files))
	}
	for _, f := range files {
		if !regexp.MustCompile(`\?v=[0-9a-f]{8}$`).MatchString(f[1]) {
			t.Errorf("%s has no version", f[1])
		}
		if rec := get(f[1]); rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d, Cache-Control %q", f[1], rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
}

func TestOldBeaconIntervalIsAccepted(t *testing.T) {
	for _, query := range []string{"", "?strict=1"} {
		mb := newMockBackend()
		mb.cfg.Networks = nil
		mb.cfg.Info.RXFrequency, mb.cfg.Info.TXFrequency = 439450000, 434450000
		rec := call(authed(quickServer(mb)), "PUT", "/api/config"+query,
			`{"general":{"callsign":"N0CALL"},"beacon":{"enable":true,"minutes":15}}`)
		if rec.Code != http.StatusOK || !mb.Config().Beacon.Enable || strings.Contains(rec.Body.String(), "minutes\":15") {
			t.Errorf("%q: %d %s", query, rec.Code, rec.Body)
		}
	}
}

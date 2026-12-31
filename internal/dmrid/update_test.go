package dmrid

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"monsdvm/internal/persist"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func serve(t *testing.T, body string) {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = old })
}

const goodDB = "3101234\tW1AW\tHiram\n3101235\tK1ABC\tAnn\n"

func TestUpdateRejectsBadDownloads(t *testing.T) {
	html := "<!doctype html>\n<html>\n<head><title>Maintenance</title></head>\n<body>\n503 Service Unavailable\n</body>\n</html>\n"
	for name, body := range map[string]string{"html page": html, "empty": "", "header only": "RADIO_ID,CALLSIGN,FIRST_NAME\n"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "DMRIds.dat")
			if err := os.WriteFile(path, []byte(goodDB), 0o644); err != nil {
				t.Fatal(err)
			}
			l := NewLookup(path)
			if err := l.Load(); err != nil {
				t.Fatal(err)
			}
			serve(t, body)
			if _, err := l.UpdateFromURL(context.Background(), "http://ids.test/user.csv", direct); err == nil {
				t.Error("bad download was accepted")
			}
			if l.Count() != 2 || l.FindCallsign(3101234) != "W1AW" {
				t.Errorf("records in memory lost: count=%d", l.Count())
			}
			if b, _ := os.ReadFile(path); string(b) != goodDB {
				t.Errorf("file on disk was replaced: %q", b)
			}
			if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
				t.Error("temporary file left behind")
			}
		})
	}
}

func TestUpdateReplacesDatabase(t *testing.T) {
	for _, onDisk := range []bool{true, false} {
		path := ""
		if onDisk {
			path = filepath.Join(t.TempDir(), "sub", "DMRIds.dat")
		}
		body := "RADIO_ID,CALLSIGN,FIRST_NAME\n3101236,N1XYZ,Bob\n"
		serve(t, body)
		l := NewLookup(path)
		n, err := l.UpdateFromURL(context.Background(), "http://ids.test/user.csv", direct)
		if err != nil || n != 1 || l.FindCallsign(3101236) != "N1XYZ" {
			t.Fatalf("onDisk=%v: n=%d err=%v", onDisk, n, err)
		}
		if onDisk {
			if b, _ := os.ReadFile(path); string(b) != body {
				t.Fatalf("file = %q", b)
			}
		}
	}
}

func direct(path string, src *os.File) error { return persist.SaveFile(path, src) }

// The card must stay locked while the download is still in progress.
func TestUpdateUnlocksOnlyForTheFinalCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "DMRIds.dat")
	l := NewLookup(path)
	serve(t, goodDB)
	unlocked := false
	n, err := l.UpdateFromURL(context.Background(), "http://ids.test/user.csv", func(path string, src *os.File) error {
		if l.Count() != 2 {
			t.Error("card unlocked before the download was validated")
		}
		unlocked = true
		return direct(path, src)
	})
	if err != nil || n != 2 || !unlocked {
		t.Fatalf("n=%d err=%v unlocked=%v", n, err, unlocked)
	}
	if b, _ := os.ReadFile(path); string(b) != goodDB {
		t.Errorf("saved file = %q", b)
	}
}

func TestUpdateReportsUnsavedDatabase(t *testing.T) {
	l := NewLookup(filepath.Join(t.TempDir(), "DMRIds.dat"))
	serve(t, goodDB)
	n, err := l.UpdateFromURL(context.Background(), "http://ids.test/user.csv", func(string, *os.File) error { return os.ErrPermission })
	if !errors.Is(err, ErrNotSaved) || n != 2 || l.Count() != 2 {
		t.Fatalf("n=%d count=%d err=%v", n, l.Count(), err)
	}
}

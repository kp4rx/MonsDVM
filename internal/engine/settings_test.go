package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"monsdvm/internal/config"
)

func TestLogLevelFilters(t *testing.T) {
	for level, want := range map[string]int{"debug": 5, "info": 4, "warn": 2, "error": 1} {
		e := New(config.DefaultConfig(), Options{})
		e.logMin.Store(logRank(level))
		for _, l := range []string{"DEBUG", "INFO", "NET", "WARN", "ERROR"} {
			e.logf(l, "test", "x")
		}
		if got := len(e.RecentLogs(10)); got != want {
			t.Errorf("level %s logged %d entries, want %d", level, got, want)
		}
	}
}

func TestDMRIDsDue(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ids")
	now := time.Now()
	if !dmrIDsDue(p, 24, now) {
		t.Error("missing file should be due")
	}
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for age, want := range map[time.Duration]bool{2 * time.Hour: false, 25 * time.Hour: false, 7*24*time.Hour + time.Minute: true, -48 * time.Hour: false} {
		if got := dmrIDsDue(p, 1, now.Add(age)); got != want {
			t.Errorf("age %v: due=%v, want %v", age, got, want)
		}
	}
}

func TestListTries(t *testing.T) {
	var l listTries
	if !l.allow("dmr", 5) {
		t.Error("first download refused")
	}
	l.note("dmr", true) // perhaps not saved, so its file still looks old
	if l.allow("dmr", 5) || !l.allow("dmr", 0) || !l.allow("nxdn", 5) {
		t.Error("after a download")
	}
	for range 50 {
		l.note("dmr", false)
	}
	if l.allow("dmr", 0) {
		t.Error("a server that fails is asked again at once")
	}
	if w := time.Until(l.last["dmr"].next); w < 23*time.Hour || w > 24*time.Hour {
		t.Errorf("wait %v", w)
	}
}

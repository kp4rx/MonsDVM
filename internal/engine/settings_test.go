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
	for age, want := range map[time.Duration]bool{2 * time.Hour: false, 25 * time.Hour: true, -48 * time.Hour: false} {
		if got := dmrIDsDue(p, 1, now.Add(age)); got != want {
			t.Errorf("age %v: due=%v, want %v", age, got, want)
		}
	}
}

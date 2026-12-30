package engine

import (
	"runtime/debug"
	"testing"

	"monsdvm/internal/config"
)

func TestMemoryUse(t *testing.T) {
	before := debug.SetGCPercent(100)
	defer debug.SetGCPercent(before)
	for _, c := range []struct{ set, want int }{{0, 50}, {100, 100}, {80, 80}, {3, 20}, {-1, 50}, {900, 400}} {
		cfg := config.DefaultConfig()
		cfg.General.GCPercent = c.set
		cfg.Normalize()
		setMemoryUse(cfg)
		releaseMemory(cfg)
		if got := debug.SetGCPercent(100); got != c.want {
			t.Errorf("gc_percent %d: %d, want %d", c.set, got, c.want)
		}
	}
}

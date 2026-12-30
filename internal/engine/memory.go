package engine

import (
	"runtime/debug"

	"monsdvm/internal/config"
)

// defaultGCPercent is how much garbage, relative to the memory in use, may pile
// up before Go collects it. Go's own default is 100. See docs/memory.md.
const defaultGCPercent = 50

// setMemoryUse applies general.gc_percent. 100 turns all memory saving off.
func setMemoryUse(cfg *config.Config) {
	p := cfg.General.GCPercent
	if p == 0 {
		p = defaultGCPercent
	}
	debug.SetGCPercent(p)
}

// releaseMemory hands freed memory back to the system after a large list was
// read. It must not run on the modem loop: it takes a full collection.
func releaseMemory(cfg *config.Config) {
	if cfg.General.GCPercent < 100 {
		debug.FreeOSMemory()
	}
}

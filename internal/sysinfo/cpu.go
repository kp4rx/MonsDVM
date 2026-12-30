package sysinfo

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CPUMeter measures how busy the processor is between two readings.
type CPUMeter struct {
	mu         sync.Mutex
	at         time.Time
	busy, all  uint64
	percent    float64
	haveResult bool
}

// Percent returns the average use over the last few seconds. ok is false until
// two readings have been taken, and on systems without /proc/stat.
func (m *CPUMeter) Percent() (percent float64, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Since(m.at) >= 5*time.Second {
		if b, err := os.ReadFile("/proc/stat"); err == nil {
			m.update(string(b))
			m.at = time.Now()
		}
	}
	return m.percent, m.haveResult
}

func (m *CPUMeter) update(stat string) {
	line, _, _ := strings.Cut(stat, "\n")
	f := strings.Fields(line)
	if len(f) < 9 || f[0] != "cpu" {
		return
	}
	// user nice system idle iowait irq softirq steal; guest is part of user.
	var busy, all uint64
	for i, s := range f[1:9] {
		v, _ := strconv.ParseUint(s, 10, 64)
		all += v
		if i != 3 && i != 4 {
			busy += v
		}
	}
	if m.all > 0 && all > m.all && busy >= m.busy {
		m.percent = 100 * float64(busy-m.busy) / float64(all-m.all)
		m.haveResult = true
	}
	m.busy, m.all = busy, all
}

package sysinfo

import "testing"

func TestCPUMeter(t *testing.T) {
	var m CPUMeter
	m.update("cpu  100 0 100 800 0 0 0 0 0 0\ncpu0 1 2 3")
	if m.haveResult {
		t.Error("result after one reading")
	}
	m.update("cpu  120 0 105 870 0 0 5 0 0 0\n")
	if !m.haveResult || m.percent != 30 {
		t.Errorf("percent = %v, want 30", m.percent)
	}
	m.update("nonsense")
	if m.percent != 30 {
		t.Errorf("percent = %v after bad data", m.percent)
	}
}

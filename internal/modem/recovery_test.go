package modem

import (
	"testing"

	"monsdvm/internal/config"
)

func countCmd(tr *MockTransport, cmd uint8) int {
	n := 0
	for _, f := range tr.WrittenFrames() {
		if f[2] == cmd {
			n++
		}
	}
	return n
}

func TestSilentModemIsReportedAndReconfigured(t *testing.T) {
	tr := NewAutoMockTransport()
	m := New(config.DefaultConfig(), tr)
	if err := m.Open(); err != nil {
		t.Fatal(err)
	}
	tr.SetAutoRespond(false)
	var err error
	for i := 0; i < 80 && err == nil; i++ {
		err = m.Clock(100)
	}
	if err == nil {
		t.Fatal("Clock never reported a silent modem")
	}
	if m.Status().Connected {
		t.Error("silent modem still shown as connected")
	}

	if err := m.Reopen(); err == nil {
		t.Fatal("Reopen succeeded while the modem was silent")
	}

	m.WriteDMRData2(make([]byte, 34)) // stale audio must not be sent after recovery
	tr.SetAutoRespond(true)
	tr.ResetWritten()
	if err := m.Reopen(); err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	if countCmd(tr, CmdSetFreq) != 1 || countCmd(tr, CmdSetConfig) != 1 {
		t.Error("frequency or config was not sent again")
	}
	for i := 0; i < 20; i++ {
		if err := m.Clock(100); err != nil {
			t.Fatalf("Clock after Reopen: %v", err)
		}
	}
	if !m.Status().Connected {
		t.Error("not connected after Reopen")
	}
	if countCmd(tr, CmdDMRData2) != 0 {
		t.Error("stale DMR frame was transmitted after recovery")
	}
}

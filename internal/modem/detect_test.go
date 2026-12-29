package modem

import (
	"testing"

	"monsdvm/internal/config"
)

func TestSimplexAutoModeDMRAndProbeTransport(t *testing.T) {
	// 1. Verify ProbeTransport parses firmware description from mock modem.
	mt := NewAutoMockTransport()
	det, err := ProbeTransport(mt, "/dev/ttyAMA0", 115200)
	if err != nil {
		t.Fatalf("ProbeTransport failed: %v", err)
	}
	if det.ProtocolVersion != 1 || det.Port != "/dev/ttyAMA0" || det.Speed != 115200 || det.Firmware == "" {
		t.Fatalf("unexpected ProbeTransport result: %+v", det)
	}

	// 2. Verify Simplex TX automatically sends CMD_SET_MODE(ModeDMR) before CMD_DMR_DATA2
	//    when the modem is in ModeIdle.
	cfg := config.DefaultConfig()
	cfg.General.Duplex = false
	mt2 := NewAutoMockTransport()
	m := New(cfg, mt2)
	if err := m.Open(); err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer m.Close()

	// Populate dmrSpace2 > 1 while modem reports ModeIdle.
	mt2.InjectFrame(CmdGetStatus, Cap1DMR, ModeIdle, 0x00, 10, 10, 10, 10, 10)
	if err := m.Clock(5); err != nil {
		t.Fatalf("Clock status failed: %v", err)
	}
	if m.Mode() != ModeIdle {
		t.Fatalf("expected ModeIdle before TX, got %d", m.Mode())
	}

	raw := make([]byte, DMRWirePayloadLen)
	raw[0] = 0x00
	if !m.WriteDMRData2(raw) {
		t.Fatal("WriteDMRData2 failed")
	}

	mt2.ResetWritten()
	if err := m.Clock(15); err != nil {
		t.Fatalf("Clock TX failed: %v", err)
	}
	written := mt2.WrittenFrames()
	if len(written) < 2 {
		t.Fatalf("expected SET_MODE(DMR) + DMR_DATA2 frames, got %d", len(written))
	}
	if written[0][2] != CmdSetMode || written[0][3] != ModeDMR {
		t.Fatalf("expected first frame to be SET_MODE(ModeDMR), got % X", written[0])
	}
	if written[1][2] != CmdDMRData2 {
		t.Fatalf("expected second frame to be CMD_DMR_DATA2, got % X", written[1])
	}
}

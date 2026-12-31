package modem

import (
	"bytes"
	"context"
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
)

func TestBuildSetConfig1Frame(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.General.Duplex = true
	cfg.Modem.RXInvert = true
	cfg.Modem.TXInvert = true
	cfg.Modem.PTTInvert = false
	cfg.Modem.Debug = true
	cfg.Modem.UseCOSAsLockout = true
	cfg.Modem.TXDelay = 100
	cfg.Modem.RXLevel = 50
	cfg.Modem.TXLevel = 60
	cfg.Modem.DMRTXLevel = 75
	cfg.Modem.DMRDelay = 12
	cfg.Modem.TXDCOffset = -5
	cfg.Modem.RXDCOffset = 7
	cfg.DMR.Enable = true
	cfg.DMR.ColorCode = 3

	got := BuildSetConfig1Frame(cfg)
	if len(got) != 26 {
		t.Fatalf("expected 26-byte SET_CONFIG v1 frame, got %d", len(got))
	}

	want := []byte{
		0xE0,                      // [0] FrameStart
		26,                        // [1] Length
		0x02,                      // [2] CMD_SET_CONFIG
		0x01 | 0x02 | 0x10 | 0x20, // [3] rxInvert|txInvert|debug|useCOSAsLockout (duplex=true => bit7=0)
		0x02,                      // [4] DMR enabled
		10,                        // [5] txDelay / 10
		0x00,                      // [6] MODE_IDLE
		128,                       // [7] rxLevel 50% => floor(50*2.55+0.5) = 128
		153,                       // [8] cwIdTXLevel 60% => floor(60*2.55+0.5) = 153
		3,                         // [9] colorCode
		12,                        // [10] dmrDelay
		128,                       // [11] OscOffset constant 128
		0,                         // [12] dstarTXLevel
		191,                       // [13] dmrTXLevel 75% => floor(75*2.55+0.5) = 191
		0,                         // [14] ysfTXLevel
		0,                         // [15] p25TXLevel
		123,                       // [16] txDCOffset (-5 + 128)
		135,                       // [17] rxDCOffset (7 + 128)
		0, 0, 0, 0, 0, 0, 0, 0,    // [18..25]
	}

	if !bytes.Equal(got, want) {
		t.Fatalf("SET_CONFIG v1 mismatch:\ngot:  % X\nwant: % X", got, want)
	}

	// Simplex should set bit 7 (0x80) in flags byte [3].
	cfg.General.Duplex = false
	cfg.Modem.RXInvert = false
	cfg.Modem.TXInvert = false
	cfg.Modem.PTTInvert = true
	cfg.Modem.Debug = false
	cfg.Modem.UseCOSAsLockout = false
	gotSimplex := BuildSetConfig1Frame(cfg)
	if gotSimplex[3] != (0x04 | 0x80) {
		t.Fatalf("simplex flags byte mismatch: got 0x%02X, want 0x%02X", gotSimplex[3], 0x04|0x80)
	}
}

func TestBuildSetFrequencyFrame(t *testing.T) {
	rxFreq := uint32(439450000 - 475) // 439449525 = 0x1A3177B5
	txFreq := uint32(434450000 + 250) // 434450250 = 0x19E52F4A

	got := BuildSetFrequencyFrame(rxFreq, txFreq, 100.0, DefaultPOCSAGFreqHz, false)
	if len(got) != 17 {
		t.Fatalf("expected 17-byte SET_FREQ frame, got %d", len(got))
	}

	want := make([]byte, 17)
	want[0] = 0xE0
	want[1] = 17
	want[2] = 0x04
	want[3] = 0x00
	binary.LittleEndian.PutUint32(want[4:8], rxFreq)
	binary.LittleEndian.PutUint32(want[8:12], txFreq)
	want[12] = 255 // 100% RF level
	binary.LittleEndian.PutUint32(want[13:17], 433000000)

	if !bytes.Equal(got, want) {
		t.Fatalf("SET_FREQ mismatch:\ngot:  % X\nwant: % X", got, want)
	}

	// DVMEGA uses 12-byte SET_FREQ without RF level / POCSAG freq.
	dvm := BuildSetFrequencyFrame(rxFreq, txFreq, 100.0, DefaultPOCSAGFreqHz, true)
	if len(dvm) != 12 || dvm[1] != 12 || !bytes.Equal(dvm[4:12], want[4:12]) {
		t.Fatalf("DVMEGA SET_FREQ mismatch: % X", dvm)
	}
}

func TestParseVersionResponse(t *testing.T) {
	desc := "MMDVM_HS_Dual_Hat-v1.6.3 20240504 14.7456MHz dual ADF7021 FW by CA6JAU"
	frame := append([]byte{FrameStart, uint8(4 + len(desc)), CmdGetVersion, 1}, []byte(desc)...)

	info, err := ParseVersionResponse(frame)
	if err != nil {
		t.Fatalf("ParseVersionResponse v1 failed: %v", err)
	}
	if info.ProtocolVersion != 1 {
		t.Fatalf("expected protocol 1, got %d", info.ProtocolVersion)
	}
	if info.Description != desc {
		t.Fatalf("description mismatch: got %q, want %q", info.Description, desc)
	}
	if info.HWType != HWTypeMMDVMHSDualHat {
		t.Fatalf("expected HWTypeMMDVMHSDualHat, got %v", info.HWType)
	}
	if info.Capabilities1&Cap1DMR == 0 {
		t.Fatalf("expected DMR capability bit set")
	}

	// Protocol v1 with NUL-delimited hex UDID.
	v1WithUDID := append([]byte{FrameStart, 0, CmdGetVersion, 1}, []byte("ZUMspot_RPi-v1.5.2\x001a2b3c4d")...)
	v1WithUDID[1] = uint8(len(v1WithUDID))
	info2, err := ParseVersionResponse(v1WithUDID)
	if err != nil {
		t.Fatalf("ParseVersionResponse v1 UDID failed: %v", err)
	}
	if info2.Description != "ZUMspot_RPi-v1.5.2" || info2.UDID != "1A2B3C4D" || info2.HWType != HWTypeZUMspot {
		t.Fatalf("unexpected v1 UDID parse result: %+v", info2)
	}

	// Protocol v2 with ST-Micro ARM CPU.
	v2Desc := "MMDVM 20250101 STM32F4"
	v2 := make([]byte, 23+len(v2Desc))
	v2[0] = FrameStart
	v2[1] = uint8(len(v2))
	v2[2] = CmdGetVersion
	v2[3] = 2
	v2[4] = Cap1DMR | Cap1DStar
	v2[5] = Cap2POCSAG
	v2[6] = 2 // ST-Micro ARM (12-byte UDID)
	for i := 0; i < 12; i++ {
		v2[7+i] = byte(i + 1)
	}
	copy(v2[23:], v2Desc)

	infoV2, err := ParseVersionResponse(v2)
	if err != nil {
		t.Fatalf("ParseVersionResponse v2 failed: %v", err)
	}
	if infoV2.ProtocolVersion != 2 || infoV2.CPU != "ST-Micro ARM" || infoV2.UDID != "0102030405060708090A0B0C" || infoV2.HWType != HWTypeMMDVM {
		t.Fatalf("unexpected v2 parse result: %+v", infoV2)
	}
}

func TestParseStatusResponse(t *testing.T) {
	// Protocol v1 status frame.
	flags := StatusFlagTX | StatusFlagADCOverflow | StatusFlagLockout | StatusFlagCD
	frame := []byte{
		FrameStart, 11, CmdGetStatus,
		Cap1DMR, // enabled modes
		ModeDMR, // current mode
		flags,   // status flags
		5,       // dstarSpace
		8,       // dmrSpace1
		6,       // dmrSpace2
		4,       // ysfSpace
		3,       // p25Space
	}

	st, err := ParseStatusResponse(1, frame)
	if err != nil {
		t.Fatalf("ParseStatusResponse v1 failed: %v", err)
	}
	if st.Mode != ModeDMR || !st.TX || !st.ADCOverflow || st.RXOverflow || st.TXOverflow || !st.Lockout || !st.CD {
		t.Fatalf("unexpected v1 status flags: %+v", st)
	}
	if st.DMRSpace1 != 8 || st.DMRSpace2 != 6 || st.DStarSpace != 5 || st.YSFSpace != 4 || st.P25Space != 3 {
		t.Fatalf("unexpected v1 status spaces: %+v", st)
	}
}

func TestOpenHandshakeAndMockMode(t *testing.T) {
	// 1. Auto-mock mode when transport == nil and protocol == "mock".
	cfg := config.DefaultConfig()
	cfg.Modem.Protocol = "mock"
	cfg.Info.RXFrequency = 439450000
	cfg.Info.TXFrequency = 434450000
	cfg.Modem.RXOffset = -200
	cfg.Modem.TXOffset = 100

	m := New(cfg, nil)
	if err := m.Open(); err != nil {
		t.Fatalf("Open() in mock mode failed: %v", err)
	}
	defer m.Close()

	st := m.Status()
	if !st.Connected || st.ProtocolVersion != 1 || m.HWType() != HWTypeMMDVMHSDualHat {
		t.Fatalf("unexpected mock modem status after Open: %+v (hw=%v)", st, m.HWType())
	}
	// The offsets are a calibration: people see the configured frequencies.
	if st.RXFreqHz != 439450000 || st.TXFreqHz != 434450000 {
		t.Fatalf("expected configured freqs 439450000/434450000, got %d/%d", st.RXFreqHz, st.TXFreqHz)
	}

	// Trigger a 250ms status poll in mock mode and verify spaces & status update.
	if err := m.Clock(250); err != nil {
		t.Fatalf("Clock(250) failed: %v", err)
	}
	if m.DMRSpace1() != 10 || m.DMRSpace2() != 10 {
		t.Fatalf("expected dmrSpace1=10, dmrSpace2=10 after status poll, got %d/%d", m.DMRSpace1(), m.DMRSpace2())
	}

	// 2. Verify exact command order on manual MockTransport + NAK failure path.
	mt := NewMockTransport()
	fw := "MMDVM_HS_Dual_Hat-v1.6.3 20240504"
	mt.InjectFrame(CmdGetVersion, append([]byte{1}, []byte(fw)...)...)
	mt.InjectFrame(CmdAck, CmdSetFreq)
	mt.InjectFrame(CmdAck, CmdSetConfig)

	m2 := New(cfg, mt)
	if err := m2.Open(); err != nil {
		t.Fatalf("Open() with scripted MockTransport failed: %v", err)
	}
	frames := mt.WrittenFrames()
	if len(frames) != 3 {
		t.Fatalf("expected 3 handshake frames, got %d", len(frames))
	}
	if frames[0][2] != CmdGetVersion || frames[1][2] != CmdSetFreq || frames[2][2] != CmdSetConfig {
		t.Fatalf("unexpected handshake sequence: 0x%02X, 0x%02X, 0x%02X", frames[0][2], frames[1][2], frames[2][2])
	}

	// Only the modem gets the frequencies with the offsets.
	if rx, tx := binary.LittleEndian.Uint32(frames[1][4:8]), binary.LittleEndian.Uint32(frames[1][8:12]); rx != 439449800 || tx != 434450100 {
		t.Fatalf("expected the modem to be tuned to 439449800/434450100, got %d/%d", rx, tx)
	}
	if got, want := m2.Tuning(), "Modem tuned to RX 439.449800 MHz (offset -200 Hz), TX 434.450100 MHz (offset +100 Hz)"; got != want {
		t.Fatalf("Tuning() = %q, want %q", got, want)
	}

	// NAK on SET_CONFIG must fail Open().
	mtNak := NewMockTransport()
	mtNak.InjectFrame(CmdGetVersion, append([]byte{1}, []byte(fw)...)...)
	mtNak.InjectFrame(CmdAck, CmdSetFreq)
	mtNak.InjectFrame(CmdNak, CmdSetConfig, 0x04)

	m3 := New(cfg, mtNak)
	if err := m3.Open(); err == nil {
		t.Fatalf("expected Open() to fail when modem NAKs SET_CONFIG")
	}
}

func TestFramingFragmentationAndGarbageSync(t *testing.T) {
	cfg := config.DefaultConfig()
	mt := NewMockTransport()
	fw := "MMDVM_HS_Dual_Hat-v1.6.3"
	mt.InjectFrame(CmdGetVersion, append([]byte{1}, []byte(fw)...)...)
	mt.InjectFrame(CmdAck, CmdSetFreq)
	mt.InjectFrame(CmdAck, CmdSetConfig)

	m := New(cfg, mt)
	if err := m.Open(); err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Build a valid status frame preceded by garbage noise bytes and split across chunks.
	statusFrame := []byte{FrameStart, 11, CmdGetStatus, Cap1DMR, ModeDMR, StatusFlagTX, 4, 7, 9, 4, 4}
	mt.InjectRX([]byte{0x00, 0xFF, 0x42}) // garbage before 0xE0
	mt.InjectRX(statusFrame[:5])
	if err := m.Clock(5); err != nil {
		t.Fatalf("Clock part 1 failed: %v", err)
	}
	if m.DMRSpace1() != 0 {
		t.Fatalf("status should not be parsed before full frame arrives")
	}

	mt.InjectRX(statusFrame[5:])
	if err := m.Clock(5); err != nil {
		t.Fatalf("Clock part 2 failed: %v", err)
	}
	if m.Mode() != ModeDMR || !m.HasTX() || m.DMRSpace1() != 7 || m.DMRSpace2() != 9 {
		t.Fatalf("fragmented status frame not parsed correctly: mode=%d tx=%v s1=%d s2=%d",
			m.Mode(), m.HasTX(), m.DMRSpace1(), m.DMRSpace2())
	}
}

func TestDMRSlotRXWithRSSIAndLost(t *testing.T) {
	cfg := config.DefaultConfig()
	mt := NewAutoMockTransport()
	m := New(cfg, mt)
	if err := m.Open(); err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Slot 1 Voice LC Header (no RSSI): 34-byte wire payload -> 35-byte tagged output.
	payload1 := make([]byte, DMRWirePayloadLen)
	payload1[0] = DMRSyncData | 0x01 // Voice LC Header
	for i := 1; i < len(payload1); i++ {
		payload1[i] = byte(i)
	}
	mt.InjectFrame(CmdDMRData1, payload1...)

	// Slot 1 Terminator with LC -> TagEOT.
	termPayload := make([]byte, DMRWirePayloadLen)
	termPayload[0] = DMRSyncData | DTTerminatorWithLC
	mt.InjectFrame(CmdDMRData1, termPayload...)

	// Slot 1 Lost -> 1-byte [TagLost].
	mt.InjectFrame(CmdDMRLost1)

	// Slot 2 Voice Sync WITH 2-byte big-endian RSSI: 36-byte wire payload -> 37-byte tagged output.
	payload2 := make([]byte, DMRWireRSSILen)
	payload2[0] = DMRSyncAudio
	for i := 1; i <= DMRFrameLengthBytes; i++ {
		payload2[i] = byte(0xA0 + i)
	}
	payload2[34] = 0x03 // RSSI hi
	payload2[35] = 0xE8 // RSSI lo (1000)
	mt.InjectFrame(CmdDMRData2, payload2...)

	// Slot 2 Lost.
	mt.InjectFrame(CmdDMRLost2)

	if err := m.Clock(5); err != nil {
		t.Fatalf("Clock failed: %v", err)
	}

	// Check Slot 1 frames.
	f1, ok := m.ReadDMRData1()
	if !ok || len(f1) != DMRTaggedDataLen || f1[0] != TagData || f1[1] != (DMRSyncData|0x01) || !bytes.Equal(f1[2:], payload1[1:]) {
		t.Fatalf("slot 1 data frame mismatch: ok=%v len=%d frame=% X", ok, len(f1), f1)
	}

	f1Term, ok := m.ReadDMRData1()
	if !ok || len(f1Term) != DMRTaggedDataLen || f1Term[0] != TagEOT || f1Term[1] != (DMRSyncData|DTTerminatorWithLC) {
		t.Fatalf("slot 1 EOT frame mismatch: ok=%v len=%d tag=0x%02X", ok, len(f1Term), f1Term[0])
	}

	f1Lost, ok := m.ReadDMRData1()
	if !ok || len(f1Lost) != 1 || f1Lost[0] != TagLost {
		t.Fatalf("slot 1 lost frame mismatch: ok=%v frame=% X", ok, f1Lost)
	}

	if _, ok := m.ReadDMRData1(); ok {
		t.Fatalf("expected slot 1 queue to be empty")
	}

	// Check Slot 2 frames (with RSSI).
	f2, ok := m.ReadDMRData2()
	if !ok || len(f2) != DMRTaggedRSSILen || f2[0] != TagData || f2[1] != DMRSyncAudio {
		t.Fatalf("slot 2 RSSI frame mismatch: ok=%v len=%d", ok, len(f2))
	}
	rssi := binary.BigEndian.Uint16(f2[35:37])
	if rssi != 1000 {
		t.Fatalf("expected big-endian RSSI 1000, got %d", rssi)
	}

	f2Lost, ok := m.ReadDMRData2()
	if !ok || len(f2Lost) != 1 || f2Lost[0] != TagLost {
		t.Fatalf("slot 2 lost frame mismatch: ok=%v frame=% X", ok, f2Lost)
	}
}

func TestDMRTXFlowControlAndCommands(t *testing.T) {
	cfg := config.DefaultConfig()
	mt := NewMockTransport()
	mt.InjectFrame(CmdGetVersion, append([]byte{1}, []byte("MMDVM_HS_Dual_Hat-v1.6.3")...)...)
	mt.InjectFrame(CmdAck, CmdSetFreq)
	mt.InjectFrame(CmdAck, CmdSetConfig)

	m := New(cfg, mt)
	if err := m.Open(); err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	mt.ResetWritten()

	// Report dmrSpace1=3, dmrSpace2=2 (so slot 1 can send 2 frames before hitting reserve=1,
	// slot 2 can send 1 frame before hitting reserve=1).
	mt.InjectFrame(CmdGetStatus, Cap1DMR, ModeDMR, 0x00, 10, 3, 2, 10, 10)
	if err := m.Clock(5); err != nil {
		t.Fatalf("Clock status failed: %v", err)
	}

	if !m.HasDMRSpace1(2) || m.HasDMRSpace1(3) {
		t.Fatalf("expected HasDMRSpace1(2)==true and HasDMRSpace1(3)==false (space=3)")
	}
	if !m.HasDMRSpace2(1) || m.HasDMRSpace2(2) {
		t.Fatalf("expected HasDMRSpace2(1)==true and HasDMRSpace2(2)==false (space=2)")
	}

	// Queue 3 frames on slot 1 (using 35-byte tagged format) and 2 on slot 2 (using 34-byte raw format).
	taggedFrame := make([]byte, DMRTaggedDataLen)
	taggedFrame[0] = TagData
	taggedFrame[1] = 0x00
	for i := 0; i < DMRFrameLengthBytes; i++ {
		taggedFrame[2+i] = byte(i + 1)
	}
	rawFrame := make([]byte, DMRWirePayloadLen)
	rawFrame[0] = 0x00
	for i := 0; i < DMRFrameLengthBytes; i++ {
		rawFrame[1+i] = byte(0x80 + i)
	}

	for i := 0; i < 3; i++ {
		if !m.WriteDMRData1(taggedFrame) {
			t.Fatalf("WriteDMRData1 #%d failed", i)
		}
	}
	for i := 0; i < 2; i++ {
		if !m.WriteDMRData2(rawFrame) {
			t.Fatalf("WriteDMRData2 #%d failed", i)
		}
	}

	// After 5ms (playoutElapsed=5 < 10ms) nothing should be written yet!
	if len(mt.WrittenFrames()) != 0 {
		t.Fatalf("expected 0 TX frames before 10ms playout timer, got %d", len(mt.WrittenFrames()))
	}

	// Advance 5ms -> playoutElapsed=10ms -> sends 1 frame for slot 1 AND 1 frame for slot 2.
	if err := m.Clock(5); err != nil {
		t.Fatalf("Clock(5) failed: %v", err)
	}
	frames := mt.WrittenFrames()
	if len(frames) != 2 {
		t.Fatalf("expected 2 TX frames (slot1 + slot2), got %d", len(frames))
	}
	if len(frames[0]) != 37 || frames[0][0] != FrameStart || frames[0][1] != 37 || frames[0][2] != CmdDMRData1 || !bytes.Equal(frames[0][3:], taggedFrame[1:]) {
		t.Fatalf("slot 1 wire frame mismatch: % X", frames[0])
	}
	if len(frames[1]) != 37 || frames[1][0] != FrameStart || frames[1][1] != 37 || frames[1][2] != CmdDMRData2 || !bytes.Equal(frames[1][3:], rawFrame) {
		t.Fatalf("slot 2 wire frame mismatch: % X", frames[1])
	}
	if m.DMRSpace1() != 2 || m.DMRSpace2() != 1 {
		t.Fatalf("expected spaces 2/1 after first playout, got %d/%d", m.DMRSpace1(), m.DMRSpace2())
	}

	// Advance 10ms -> slot 1 sends 2nd frame (space 2->1); slot 2 is held because space==1!
	mt.ResetWritten()
	if err := m.Clock(10); err != nil {
		t.Fatalf("Clock(10) #2 failed: %v", err)
	}
	frames = mt.WrittenFrames()
	if len(frames) != 1 || frames[0][2] != CmdDMRData1 {
		t.Fatalf("expected only slot 1 frame on 2nd playout, got %d frames", len(frames))
	}

	// Advance 10ms -> both slots at space==1, neither should transmit!
	mt.ResetWritten()
	if err := m.Clock(10); err != nil {
		t.Fatalf("Clock(10) #3 failed: %v", err)
	}
	if len(mt.WrittenFrames()) != 0 {
		t.Fatalf("expected 0 TX frames when dmrSpace==1, got %d", len(mt.WrittenFrames()))
	}

	// Abort slot 1 clears its remaining 3rd queued frame and sends CMD_DMR_ABORT.
	if err := m.WriteDMRAbort(1); err != nil {
		t.Fatalf("WriteDMRAbort(1) failed: %v", err)
	}
	// Replenish spaces via status -> only slot 2's 2nd frame should transmit!
	mt.ResetWritten()
	mt.InjectFrame(CmdGetStatus, Cap1DMR, ModeDMR, 0x00, 10, 10, 10, 10, 10)
	if err := m.Clock(10); err != nil {
		t.Fatalf("Clock(10) after replenish failed: %v", err)
	}
	frames = mt.WrittenFrames()
	if len(frames) != 1 || frames[0][2] != CmdDMRData2 {
		t.Fatalf("expected only slot 2's remaining frame after slot 1 abort, got %d frames", len(frames))
	}

	// Test ShortLC, DMRStart, SetMode wire bytes.
	mt.ResetWritten()
	lc := []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99}
	if err := m.WriteDMRShortLC(lc); err != nil {
		t.Fatalf("WriteDMRShortLC failed: %v", err)
	}
	if err := m.WriteDMRStart(true); err != nil {
		t.Fatalf("WriteDMRStart(true) failed: %v", err)
	}
	if err := m.WriteDMRStart(false); err != nil {
		t.Fatalf("WriteDMRStart(false) failed: %v", err)
	}
	if err := m.SetMode(ModeDMR); err != nil {
		t.Fatalf("SetMode(ModeDMR) failed: %v", err)
	}

	cmdFrames := mt.WrittenFrames()
	if len(cmdFrames) != 4 {
		t.Fatalf("expected 4 control frames, got %d", len(cmdFrames))
	}
	wantLC := append([]byte{0xE0, 12, CmdDMRShortLC}, lc...)
	if !bytes.Equal(cmdFrames[0], wantLC) {
		t.Fatalf("ShortLC frame mismatch: got % X, want % X", cmdFrames[0], wantLC)
	}
	if !bytes.Equal(cmdFrames[1], []byte{0xE0, 4, CmdDMRStart, 0x01}) {
		t.Fatalf("DMRStart(true) mismatch: % X", cmdFrames[1])
	}
	if !bytes.Equal(cmdFrames[2], []byte{0xE0, 4, CmdDMRStart, 0x00}) {
		t.Fatalf("DMRStart(false) mismatch: % X", cmdFrames[2])
	}
	if !bytes.Equal(cmdFrames[3], []byte{0xE0, 4, CmdSetMode, ModeDMR}) {
		t.Fatalf("SetMode mismatch: % X", cmdFrames[3])
	}
}

func TestDebugFramesAndConcurrentRun(t *testing.T) {
	cfg := config.DefaultConfig()
	mt := NewAutoMockTransport()
	m := New(cfg, mt)

	var mu sync.Mutex
	var debugLogs []string
	m.SetDebugHandler(func(msg string) {
		mu.Lock()
		debugLogs = append(debugLogs, msg)
		mu.Unlock()
	})

	if err := m.Open(); err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Inject CMD_DEBUG2 with text "RSSI" and signed int16 -105 (0xFF97).
	dbg2 := append([]byte("RSSI"), 0xFF, 0x97)
	mt.InjectFrame(CmdDebug2, dbg2...)
	mt.InjectFrame(CmdNak, CmdSetMode, 0x02)

	if err := m.Clock(5); err != nil {
		t.Fatalf("Clock failed: %v", err)
	}

	mu.Lock()
	if len(debugLogs) != 2 || debugLogs[0] != "Debug: RSSI -105" {
		t.Fatalf("unexpected debug logs: %#v", debugLogs)
	}
	mu.Unlock()

	// Exercise Run(ctx) with concurrent Status(), WriteDMRData1/2, ReadDMRData1/2 under -race.
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- m.Run(ctx)
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		frame := make([]byte, DMRTaggedDataLen)
		frame[0] = TagData
		for i := 0; i < 10; i++ {
			_ = m.Status()
			_ = m.HasDMRSpace1(1)
			_ = m.WriteDMRData1(frame)
			time.Sleep(2 * time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			_, _ = m.ReadDMRData1()
			_, _ = m.ReadDMRData2()
			time.Sleep(2 * time.Millisecond)
		}
	}()

	wg.Wait()
	cancel()
	if err := <-runDone; err != context.Canceled {
		t.Fatalf("expected context.Canceled from Run, got %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
}

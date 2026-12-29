package dmr

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/dmrid"
	"monsdvm/internal/model"
	"monsdvm/internal/rssi"
)

// ---------------------------------------------------------------------------
// 1. FEC Primitives Unit Tests
// ---------------------------------------------------------------------------

func TestBPTC19696RoundTripAndErrorCorrection(t *testing.T) {
	var bptc BPTC19696
	payload := [12]byte{0x00, 0x00, 0x04, 0x00, 0x0C, 0x1E, 0x2F, 0x8A, 0x77, 0x55, 0xAA, 0x3C}

	var frame [FrameLengthBytes]byte
	// Pre-fill sync & slot type area with sentinel bytes to verify BPTC preserves them.
	for i := 13; i <= 19; i++ {
		frame[i] = 0xA5
	}
	bptc.Encode(payload[:], frame[:])

	for i := 13; i <= 19; i++ {
		if frame[i] != 0xA5 {
			t.Fatalf("BPTC Encode clobbered sync byte %d: got 0x%02X", i, frame[i])
		}
	}

	var decoded [12]byte
	bptc.Decode(frame[:], decoded[:])
	if decoded != payload {
		t.Fatalf("BPTC round-trip mismatch: got %X, want %X", decoded, payload)
	}

	// Single-bit error correction across every payload byte outside SlotType/Sync
	for _, byteIdx := range []int{0, 5, 11, 21, 27, 32} {
		for bit := uint(0); bit < 8; bit++ {
			corrupted := frame
			corrupted[byteIdx] ^= 1 << bit
			var fixed [12]byte
			bptc.Decode(corrupted[:], fixed[:])
			if fixed != payload {
				t.Fatalf("BPTC failed to fix single-bit error at byte %d bit %d: got %X, want %X", byteIdx, bit, fixed, payload)
			}
		}
	}
}

func TestGolay2087AndSlotType(t *testing.T) {
	for cc := uint8(0); cc < 16; cc++ {
		for dt := uint8(0); dt <= 0x0A; dt++ {
			var frame [FrameLengthBytes]byte
			enc := SlotType{ColorCode: cc, DataType: dt}
			enc.Encode(frame[:])

			var dec SlotType
			dec.Decode(frame[:])
			if dec.ColorCode != cc || dec.DataType != dt {
				t.Fatalf("SlotType mismatch for cc=%d dt=%d: got cc=%d dt=%d", cc, dt, dec.ColorCode, dec.DataType)
			}
		}
	}

	// Verify 1-bit error correction in SlotType
	var frame [FrameLengthBytes]byte
	st := SlotType{ColorCode: 7, DataType: uint8(model.DTVoiceLCHeader)}
	st.Encode(frame[:])
	frame[12] ^= 0x04 // flip a bit inside SlotType
	var dec SlotType
	dec.Decode(frame[:])
	if dec.ColorCode != 7 || dec.DataType != uint8(model.DTVoiceLCHeader) {
		t.Fatalf("SlotType failed 1-bit error correction: got cc=%d dt=%d", dec.ColorCode, dec.DataType)
	}
}

func TestQR1676AndEMB(t *testing.T) {
	for cc := uint8(0); cc < 16; cc++ {
		for _, pi := range []bool{false, true} {
			for lcss := uint8(0); lcss < 4; lcss++ {
				var frame [FrameLengthBytes]byte
				enc := EMB{ColorCode: cc, PI: pi, LCSS: lcss}
				enc.Encode(frame[:])

				var dec EMB
				dec.Decode(frame[:])
				if dec.ColorCode != cc || dec.PI != pi || dec.LCSS != lcss {
					t.Fatalf("EMB mismatch for cc=%d pi=%v lcss=%d: got %+v", cc, pi, lcss, dec)
				}
			}
		}
	}

	// Verify 1-bit error correction in EMB
	var frame [FrameLengthBytes]byte
	enc := EMB{ColorCode: 12, PI: true, LCSS: 2}
	enc.Encode(frame[:])
	frame[13] ^= 0x02 // flip 1 bit in EMB nibble
	var dec EMB
	dec.Decode(frame[:])
	if dec.ColorCode != 12 || !dec.PI || dec.LCSS != 2 {
		t.Fatalf("EMB failed 1-bit error correction: got %+v", dec)
	}
}

func TestRS129AndFullLC(t *testing.T) {
	lc := NewLC(model.FLCOGroup, 3101234, 3100)
	lc.SetOVCM(true)

	for _, dt := range []model.DataType{model.DTVoiceLCHeader, model.DTTerminatorWithLC} {
		var frame [FrameLengthBytes]byte
		if !EncodeFullLC(lc, frame[:], dt) {
			t.Fatalf("EncodeFullLC failed for dt=%v", dt)
		}
		dec, ok := DecodeFullLC(frame[:], dt)
		if !ok {
			t.Fatalf("DecodeFullLC failed for dt=%v", dt)
		}
		if dec.FLCO != lc.FLCO || dec.SrcID != lc.SrcID || dec.DstID != lc.DstID || !dec.OVCM() {
			t.Fatalf("FullLC mismatch: got %+v, want %+v", dec, lc)
		}

		// Decoding with wrong DataType mask must fail RS(12,9) check
		otherDT := model.DTTerminatorWithLC
		if dt == model.DTTerminatorWithLC {
			otherDT = model.DTVoiceLCHeader
		}
		if _, ok := DecodeFullLC(frame[:], otherDT); ok {
			t.Fatalf("DecodeFullLC unexpectedly succeeded with wrong data type mask")
		}
	}
}

func TestShortLCRoundTripAndErrorCorrection(t *testing.T) {
	var in [5]byte
	in[0] = 0x01 // upper nibble ignored (36-bit payload in bits 4..39)
	in[1] = 0x88 // Slot 1 & Slot 2 Group Voice
	in[2] = CRC8([]byte{0x00, 0x0C, 0x1C})
	in[3] = CRC8([]byte{0x00, 0x00, 0x09})
	in[4] = CRC8(in[:4])

	var encoded [9]byte
	EncodeShortLC(in[:], encoded[:])

	var decoded [5]byte
	if !DecodeShortLC(encoded[:], decoded[:]) {
		t.Fatalf("DecodeShortLC failed on clean codeword")
	}
	if decoded != in {
		t.Fatalf("ShortLC mismatch: got %X, want %X", decoded, in)
	}

	// Flip 1 bit in a data row (raw bit 0 -> deInter[0]) and verify Hamming(17,12,3) recovers it
	corrupted := encoded
	corrupted[0] ^= 0x80
	var fixed [5]byte
	if !DecodeShortLC(corrupted[:], fixed[:]) {
		t.Fatalf("DecodeShortLC failed to correct 1-bit error in data row")
	}
	if fixed != in {
		t.Fatalf("ShortLC corrected mismatch: got %X, want %X", fixed, in)
	}

	// Flip 1 bit in the column-parity row (raw bit 19 -> deInter[55]) -> detected and rejected
	badParity := encoded
	badParity[2] ^= 0x10
	if DecodeShortLC(badParity[:], fixed[:]) {
		t.Fatalf("DecodeShortLC should reject column-parity bit flip")
	}
}

func TestGolay24128AndAMBEFEC(t *testing.T) {
	// Verify generated tables match exact MMDVMHost C++ reference entries
	if got := Golay23127Encode(0x001); got != 0x0018EA {
		t.Fatalf("Golay23127Encode(1) = 0x%06X, want 0x0018EA", got)
	}
	if got := Golay23127Encode(0x002); got != 0x00293E {
		t.Fatalf("Golay23127Encode(2) = 0x%06X, want 0x00293E", got)
	}
	if got := Golay24128Encode(0xFFF); got != 0xFFFFFF {
		t.Fatalf("Golay24128Encode(0xFFF) = 0x%06X, want 0xFFFFFF", got)
	}
	if got := Golay24128Encode(0xF00); got != 0xF00292 {
		t.Fatalf("Golay24128Encode(0xF00) = 0x%06X, want 0xF00292", got)
	}
	if ambePRNGTable[0] != 0x42CC47 || ambePRNGTable[1] != 0x19D6FE || ambePRNGTable[4095] != 0x0B3F09 {
		t.Fatalf("AMBE PRNG table mismatch: [0]=0x%06X [1]=0x%06X [4095]=0x%06X",
			ambePRNGTable[0], ambePRNGTable[1], ambePRNGTable[4095])
	}

	// Verify Golay(24,12,8) corrects up to 3 bit errors
	cw := Golay24128Encode(0xABC)
	if out, valid := Golay24128Decode(cw ^ 0x001042); !valid || out != 0xABC {
		t.Fatalf("Golay24128Decode 3-bit error failed: out=0x%X valid=%v", out, valid)
	}

	// Verify AMBEFEC on canonical DMRSilenceData returns 0 errors
	var fec AMBEFEC
	var silence [FrameLengthBytes]byte
	copy(silence[:], DMRSilenceData[2:])
	if errs := fec.RegenerateDMR(silence[:]); errs != 0 {
		t.Fatalf("RegenerateDMR(silence) reported %d errors, want 0", errs)
	}

	// Flip 1 protected bit in AMBE frame 0 and confirm regeneration fixes it and counts 1 error
	corrupted := silence
	corrupted[0] ^= 0x80 // bit 0 is DMR_A_TABLE[0]
	errs := fec.RegenerateDMR(corrupted[:])
	if errs != 1 {
		t.Fatalf("RegenerateDMR(1-bit error) = %d errors, want 1", errs)
	}
	if corrupted != silence {
		t.Fatalf("RegenerateDMR did not restore original silence frame")
	}
}

func TestEmbeddedDataAndTalkerAlias(t *testing.T) {
	// 1. Embedded LC round-trip across bursts B..E (n=1..4)
	lc := NewLC(model.FLCOGroup, 3106543, 91)
	var enc EmbeddedData
	enc.SetLC(lc)

	var dec EmbeddedData
	for n := uint8(1); n <= 4; n++ {
		var burst [FrameLengthBytes]byte
		lcss := enc.GetData(burst[:], n)
		complete := dec.AddData(burst[:], lcss)
		if n < 4 && complete {
			t.Fatalf("EmbeddedData reported complete early at n=%d", n)
		}
		if n == 4 && !complete {
			t.Fatalf("EmbeddedData failed to complete at n=4")
		}
	}
	gotLC, ok := dec.GetLC()
	if !ok {
		t.Fatalf("EmbeddedData.GetLC returned false")
	}
	if gotLC.SrcID != 3106543 || gotLC.DstID != 91 || gotLC.FLCO != model.FLCOGroup {
		t.Fatalf("Embedded LC mismatch: got %+v, want %+v", gotLC, lc)
	}

	// 2. Talker Alias 7-bit encode + embedded transport + decode
	want7 := "W1AW Test Op"
	blocks7, count7 := EncodeTalkerAlias(want7)
	if count7 != 2 {
		t.Fatalf("EncodeTalkerAlias(7-bit) count = %d, want 2", count7)
	}
	var ta7 TalkerAlias
	for blk := 0; blk < count7; blk++ {
		// Transport each block through EmbeddedData to test full pipeline
		var rawLC [9]byte
		rawLC[0] = byte(model.FLCO(4 + blk))
		rawLC[1] = FIDETSI
		copy(rawLC[2:9], blocks7[blk*7:blk*7+7])
		var eEnc, eDec EmbeddedData
		eEnc.SetLC(LCFromBytes(rawLC[:]))
		for n := uint8(1); n <= 4; n++ {
			var burst [FrameLengthBytes]byte
			lcss := eEnc.GetData(burst[:], n)
			eDec.AddData(burst[:], lcss)
		}
		gotRaw, ok := eDec.RawData()
		if !ok {
			t.Fatalf("EmbeddedData TalkerAlias block %d failed", blk)
		}
		complete := ta7.Add(uint(blk), gotRaw[2:9])
		if blk == count7-1 && !complete {
			t.Fatalf("TalkerAlias 7-bit did not complete on final block")
		}
	}
	if got := ta7.Get(); got != want7 {
		t.Fatalf("TalkerAlias 7-bit = %q, want %q", got, want7)
	}

	// 3. Talker Alias ISO-8859-1 (8-bit)
	want8 := "DL1ABC Café"
	blocks8, count8 := EncodeTalkerAlias(want8)
	if count8 != 2 {
		t.Fatalf("EncodeTalkerAlias(8-bit) count = %d, want 2", count8)
	}
	var ta8 TalkerAlias
	for blk := 0; blk < count8; blk++ {
		ta8.Add(uint(blk), blocks8[blk*7:blk*7+7])
	}
	if got := ta8.Get(); got != want8 {
		t.Fatalf("TalkerAlias ISO-8 = %q, want %q", got, want8)
	}

	// 4. Talker Alias UTF-8 (format 2)
	var taUTF8 TalkerAlias
	utf8Str := "K1XYZ 日本"
	var uBuf [14]byte
	uBuf[0] = (2 << 6) | (byte(len(utf8Str)) << 1)
	copy(uBuf[1:], utf8Str)
	taUTF8.Add(0, uBuf[0:7])
	if !taUTF8.Add(1, uBuf[7:14]) {
		t.Fatalf("TalkerAlias UTF-8 did not complete")
	}
	if got := taUTF8.Get(); got != utf8Str {
		t.Fatalf("TalkerAlias UTF-8 = %q, want %q", got, utf8Str)
	}

	// 5. Talker Alias UTF-16LE (format 3)
	var taUTF16 TalkerAlias
	var u16 [14]byte
	u16[0] = (3 << 6) | (4 << 1) // 4 chars: "N0AA"
	copy(u16[1:], []byte{'N', 0x00, '0', 0x00, 'A', 0x00, 'A', 0x00})
	taUTF16.Add(0, u16[0:7])
	if !taUTF16.Add(1, u16[7:14]) {
		t.Fatalf("TalkerAlias UTF-16LE did not complete")
	}
	if got := taUTF16.Get(); got != "N0AA" {
		t.Fatalf("TalkerAlias UTF-16LE = %q, want %q", got, "N0AA")
	}
}

func TestCSBKBSDwnActAndPreamble(t *testing.T) {
	// Build a BSDWNACT CSBK
	c := NewCSBK()
	var payload [10]byte
	payload[0] = 0x80 | byte(CSBKOBSDwnAct)
	payload[1] = FIDETSI
	payload[4], payload[5], payload[6] = 0x12, 0x34, 0x56 // BSID
	payload[7], payload[8], payload[9] = 0x2F, 0x52, 0x92 // SrcID = 3101330
	c.SetCSBKData(payload[:])

	var frame [FrameLengthBytes]byte
	c.Encode(frame[:])

	dec := NewCSBK()
	if !dec.Decode(frame[:]) {
		t.Fatalf("CSBK Decode failed")
	}
	if dec.CSBKO != CSBKOBSDwnAct || dec.BSID != 0x123456 || dec.SrcID != 3101330 {
		t.Fatalf("CSBK mismatch: got CSBKO=0x%02X BSID=0x%X SrcID=%d", dec.CSBKO, dec.BSID, dec.SrcID)
	}
}

// ---------------------------------------------------------------------------
// 2. Mock ModemIO & End-to-End Controller Tests (RF -> Net & Net -> RF Duplex)
// ---------------------------------------------------------------------------

type mockModem struct {
	mu          sync.Mutex
	rx1         [][]byte
	rx2         [][]byte
	tx1         [][]byte
	tx2         [][]byte
	space1      uint8
	space2      uint8
	shortLCs    [][]byte
	startEvents []bool
	aborts      []uint8
}

func newMockModem() *mockModem {
	return &mockModem{space1: 10, space2: 10}
}

func (m *mockModem) pushRX1(frame []byte) {
	m.mu.Lock()
	cp := make([]byte, len(frame))
	copy(cp, frame)
	m.rx1 = append(m.rx1, cp)
	m.mu.Unlock()
}

func (m *mockModem) pushRX2(frame []byte) {
	m.mu.Lock()
	cp := make([]byte, len(frame))
	copy(cp, frame)
	m.rx2 = append(m.rx2, cp)
	m.mu.Unlock()
}

func (m *mockModem) ReadDMRData1() ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.rx1) == 0 {
		return nil, false
	}
	f := m.rx1[0]
	m.rx1 = m.rx1[1:]
	return f, true
}

func (m *mockModem) ReadDMRData2() ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.rx2) == 0 {
		return nil, false
	}
	f := m.rx2[0]
	m.rx2 = m.rx2[1:]
	return f, true
}

func (m *mockModem) WriteDMRData1(data []byte) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(data))
	copy(cp, data)
	m.tx1 = append(m.tx1, cp)
	return true
}

func (m *mockModem) WriteDMRData2(data []byte) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(data))
	copy(cp, data)
	m.tx2 = append(m.tx2, cp)
	return true
}

func (m *mockModem) HasDMRSpace1(space uint8) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.space1 >= space
}

func (m *mockModem) HasDMRSpace2(space uint8) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.space2 >= space
}

func (m *mockModem) WriteDMRShortLC(lc []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(lc))
	copy(cp, lc)
	m.shortLCs = append(m.shortLCs, cp)
	return nil
}

func (m *mockModem) WriteDMRStart(tx bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startEvents = append(m.startEvents, tx)
	return nil
}

func (m *mockModem) WriteDMRAbort(slot uint8) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.aborts = append(m.aborts, slot)
	return nil
}

func buildRFHeader(cc uint8, flco model.FLCO, srcID, dstID uint32, rawRSSI uint16) []byte {
	frame := make([]byte, FrameLengthBytes+4)
	frame[0] = TagData
	frame[1] = DMRSyncData | byte(model.DTVoiceLCHeader)
	EncodeFullLC(NewLC(flco, srcID, dstID), frame[2:35], model.DTVoiceLCHeader)
	st := SlotType{ColorCode: cc, DataType: uint8(model.DTVoiceLCHeader)}
	st.Encode(frame[2:35])
	AddDMRDataSync(frame[2:35], false)
	frame[35] = byte(rawRSSI >> 8)
	frame[36] = byte(rawRSSI)
	return frame
}

func buildRFVoiceSync(rawRSSI uint16) []byte {
	frame := make([]byte, FrameLengthBytes+4)
	frame[0] = TagData
	frame[1] = DMRSyncAudio
	copy(frame[2:35], DMRSilenceData[2:])
	AddDMRAudioSync(frame[2:35], false)
	frame[35] = byte(rawRSSI >> 8)
	frame[36] = byte(rawRSSI)
	return frame
}

func buildRFVoiceBurst(cc uint8, n uint8, embData *EmbeddedData, rawRSSI uint16) []byte {
	frame := make([]byte, FrameLengthBytes+4)
	frame[0] = TagData
	frame[1] = n & 0x0F
	copy(frame[2:35], DMRSilenceData[2:])
	var lcss uint8
	if embData != nil {
		lcss = embData.GetData(frame[2:35], n)
	}
	emb := EMB{ColorCode: cc, LCSS: lcss}
	emb.Encode(frame[2:35])
	frame[35] = byte(rawRSSI >> 8)
	frame[36] = byte(rawRSSI)
	return frame
}

func buildRFTerminator(cc uint8, flco model.FLCO, srcID, dstID uint32, rawRSSI uint16) []byte {
	frame := make([]byte, FrameLengthBytes+4)
	frame[0] = TagEOT
	frame[1] = DMRSyncData | byte(model.DTTerminatorWithLC)
	EncodeFullLC(NewLC(flco, srcID, dstID), frame[2:35], model.DTTerminatorWithLC)
	st := SlotType{ColorCode: cc, DataType: uint8(model.DTTerminatorWithLC)}
	st.Encode(frame[2:35])
	AddDMRDataSync(frame[2:35], false)
	frame[35] = byte(rawRSSI >> 8)
	frame[36] = byte(rawRSSI)
	return frame
}

func TestEndToEndRFToNetworkAndEventBus(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.General.Duplex = true
	cfg.General.ID = 3101234
	cfg.DMR.ID = 3101234
	cfg.DMR.ColorCode = 1
	cfg.DMR.SelfOnly = true
	cfg.DMR.CallHang = 1
	cfg.DMR.TXHang = 2
	cfg.DMR.Jitter = 0

	lookup := dmrid.NewLookup("")
	_ = lookup.LoadReader(strings.NewReader("3101234\tK1TEST\tAlice\n"))
	bus := model.NewEventBus()
	subID, evCh := bus.Subscribe(64)
	defer bus.Unsubscribe(subID)

	modem := newMockModem()
	var netFrames []*model.DMRFrame
	ctrl := NewController(cfg, modem, lookup, rssi.DefaultMMDVMHS(), bus, func(f *model.DMRFrame) {
		netFrames = append(netFrames, f)
	})

	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ctrl.SetNowFunc(func() time.Time { return now })

	// 1. Wrong ColorCode must be rejected
	modem.pushRX2(buildRFHeader(5, model.FLCOGroup, 3101234, 3100, 83))
	ctrl.Tick()
	if len(netFrames) != 0 || ctrl.IsBusy() {
		t.Fatalf("wrong ColorCode was not rejected")
	}

	// 2. Wrong SrcID under SelfOnly=true must be rejected
	modem.pushRX2(buildRFHeader(1, model.FLCOGroup, 3109999, 3100, 83))
	ctrl.Tick()
	if len(netFrames) != 0 || ctrl.IsBusy() {
		t.Fatalf("unauthorized SrcID was not rejected under SelfOnly")
	}

	// 3. Valid RF Voice Call on Slot 2 with embedded 7-bit Talker Alias ("K1TEST")
	blocks, _ := EncodeTalkerAlias("K1TEST")
	var taLC [9]byte
	taLC[0] = byte(model.FLCO(4)) // TALKER_ALIAS_HEADER (fits in 1 block for 6 chars!)
	taLC[1] = FIDETSI
	copy(taLC[2:9], blocks[0:7])
	var taEmb EmbeddedData
	taEmb.SetLC(LCFromBytes(taLC[:]))

	modem.pushRX2(buildRFHeader(1, model.FLCOGroup, 3101234, 3100, 83))
	modem.pushRX2(buildRFVoiceSync(83))
	for n := uint8(1); n <= 5; n++ {
		modem.pushRX2(buildRFVoiceBurst(1, n, &taEmb, 83))
	}
	ctrl.Tick()

	if !ctrl.IsBusy() {
		t.Fatalf("controller should be busy during active RF call")
	}
	if ctrl.SlotState(2) != RFSRelayingRFAudio {
		t.Fatalf("slot 2 state = %v, want RFSRelayingRFAudio", ctrl.SlotState(2))
	}
	slots := ctrl.Slots()
	if !slots[1].Active || slots[1].SrcCallsign != "K1TEST" || slots[1].DstID != 3100 || slots[1].RSSI != -83 {
		t.Fatalf("unexpected Slot 2 live activity: %+v", slots[1])
	}
	if slots[1].TalkerAlias != "K1TEST" {
		t.Fatalf("expected TalkerAlias 'K1TEST', got %q", slots[1].TalkerAlias)
	}

	// Send Terminator with LC
	modem.pushRX2(buildRFTerminator(1, model.FLCOGroup, 3101234, 3100, 83))
	ctrl.Tick()

	if ctrl.IsBusy() {
		t.Fatalf("controller should be idle after RF Terminator")
	}

	// Verify emitted network frames: Header + VoiceSync + 5 Voice + Terminator = 8 frames
	if len(netFrames) != 8 {
		t.Fatalf("emitted %d net frames, want 8", len(netFrames))
	}
	wantTypes := []model.DataType{
		model.DTVoiceLCHeader, model.DTVoiceSync,
		model.DTVoice, model.DTVoice, model.DTVoice, model.DTVoice, model.DTVoice,
		model.DTTerminatorWithLC,
	}
	streamID := netFrames[0].StreamID
	if streamID == 0 {
		t.Fatalf("expected non-zero StreamID")
	}
	for i, wt := range wantTypes {
		if netFrames[i].DataType != wt {
			t.Fatalf("netFrame[%d].DataType = %v, want %v", i, netFrames[i].DataType, wt)
		}
		if netFrames[i].StreamID != streamID {
			t.Fatalf("netFrame[%d].StreamID = %d, want %d", i, netFrames[i].StreamID, streamID)
		}
		if netFrames[i].SlotNo != 2 || netFrames[i].SrcID != 3101234 || netFrames[i].DstID != 3100 {
			t.Fatalf("netFrame[%d] routing mismatch: %+v", i, netFrames[i])
		}
	}

	// Verify LastHeard recorded and finalized
	lh := ctrl.LastHeard()
	if len(lh) != 1 || lh[0].Active || lh[0].SrcCallsign != "K1TEST" || lh[0].TalkerAlias != "K1TEST" || lh[0].RSSIdBm != -83 {
		t.Fatalf("unexpected LastHeard: %+v", lh)
	}

	// Verify EventBus received slot & last_heard events
	var gotSlotEv, gotLHEv bool
	for len(evCh) > 0 {
		ev := <-evCh
		if ev.Type == "slot" {
			gotSlotEv = true
		}
		if ev.Type == "last_heard" {
			gotLHEv = true
		}
	}
	if !gotSlotEv || !gotLHEv {
		t.Fatalf("expected both slot and last_heard events on EventBus (slot=%v, lh=%v)", gotSlotEv, gotLHEv)
	}

	// Verify Duplex TXHang keeps BS active until TXHang (2s) elapses
	if !ctrl.IsTX() {
		t.Fatalf("expected Duplex BS TX to remain active during TXHang")
	}
	now = now.Add(2500 * time.Millisecond)
	ctrl.Tick()
	if ctrl.IsTX() {
		t.Fatalf("expected Duplex BS TX to stop after TXHang expired")
	}
	if len(modem.startEvents) < 2 || !modem.startEvents[0] || modem.startEvents[len(modem.startEvents)-1] {
		t.Fatalf("unexpected WriteDMRStart sequence: %v", modem.startEvents)
	}
}

func TestEndToEndDuplexSimultaneousSlot1AndSlot2NetToModem(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.General.Duplex = true
	cfg.DMR.ColorCode = 3
	cfg.DMR.CallHang = 1 // 17 terminator frames
	cfg.DMR.TXHang = 3
	cfg.DMR.Jitter = 360 // 6 idle frames

	lookup := dmrid.NewLookup("")
	_ = lookup.LoadReader(strings.NewReader("3100001\tN1ONE\tBob\n3100002\tN2TWO\tCarol\n"))

	modem := newMockModem()
	modem.space1 = 100
	modem.space2 = 100

	ctrl := NewController(cfg, modem, lookup, rssi.DefaultMMDVMHS(), nil, nil)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ctrl.SetNowFunc(func() time.Time { return now })

	makeNetHeader := func(slot uint8, src, dst uint32, stream uint32) *model.DMRFrame {
		f := &model.DMRFrame{
			SlotNo:      slot,
			SrcID:       src,
			DstID:       dst,
			FLCO:        model.FLCOGroup,
			DataType:    model.DTVoiceLCHeader,
			StreamID:    stream,
			NetworkName: "BrandMeister",
		}
		EncodeFullLC(NewLC(model.FLCOGroup, src, dst), f.Data[:], model.DTVoiceLCHeader)
		return f
	}
	makeNetVoice := func(slot uint8, src, dst uint32, stream uint32, dt model.DataType, n uint8) *model.DMRFrame {
		f := &model.DMRFrame{
			SlotNo:      slot,
			SrcID:       src,
			DstID:       dst,
			FLCO:        model.FLCOGroup,
			DataType:    dt,
			N:           n,
			StreamID:    stream,
			NetworkName: "BrandMeister",
		}
		copy(f.Data[:], DMRSilenceData[2:])
		if dt == model.DTVoiceSync {
			AddDMRAudioSync(f.Data[:], false)
		} else {
			emb := EMB{ColorCode: 1, LCSS: 0}
			emb.Encode(f.Data[:])
		}
		return f
	}
	makeNetTerm := func(slot uint8, src, dst uint32, stream uint32) *model.DMRFrame {
		f := &model.DMRFrame{
			SlotNo:      slot,
			SrcID:       src,
			DstID:       dst,
			FLCO:        model.FLCOGroup,
			DataType:    model.DTTerminatorWithLC,
			StreamID:    stream,
			NetworkName: "BrandMeister",
		}
		EncodeFullLC(NewLC(model.FLCOGroup, src, dst), f.Data[:], model.DTTerminatorWithLC)
		return f
	}

	// Start simultaneous calls on Slot 1 (TG 91) and Slot 2 (TG 3100)
	ctrl.WriteNetFrame(makeNetHeader(1, 3100001, 91, 0xAAAA1111))
	ctrl.WriteNetFrame(makeNetHeader(2, 3100002, 3100, 0xBBBB2222))

	// Send VoiceSync + Voice B..F on both slots (with a deliberate missing N=2 on Slot 2 to test silence infill!)
	ctrl.WriteNetFrame(makeNetVoice(1, 3100001, 91, 0xAAAA1111, model.DTVoiceSync, 0))
	ctrl.WriteNetFrame(makeNetVoice(2, 3100002, 3100, 0xBBBB2222, model.DTVoiceSync, 0))
	for n := uint8(1); n <= 5; n++ {
		ctrl.WriteNetFrame(makeNetVoice(1, 3100001, 91, 0xAAAA1111, model.DTVoice, n))
		if n != 2 { // skip N=2 on Slot 2 -> insertSilence should fill it in!
			ctrl.WriteNetFrame(makeNetVoice(2, 3100002, 3100, 0xBBBB2222, model.DTVoice, n))
		}
	}

	ctrl.Tick()

	// Both slots must be active simultaneously!
	slots := ctrl.Slots()
	if !slots[0].Active || slots[0].SrcCallsign != "N1ONE" || slots[0].DstID != 91 {
		t.Fatalf("Slot 1 not active as expected: %+v", slots[0])
	}
	if !slots[1].Active || slots[1].SrcCallsign != "N2TWO" || slots[1].DstID != 3100 {
		t.Fatalf("Slot 2 not active as expected: %+v", slots[1])
	}
	if slots[1].Loss <= 0 {
		t.Fatalf("expected Slot 2 packet loss > 0 after skipped N=2, got %.2f", slots[1].Loss)
	}

	// Verify WriteDMRStart(true) was called for Duplex BS activation
	if !ctrl.IsTX() || len(modem.startEvents) == 0 || !modem.startEvents[0] {
		t.Fatalf("expected WriteDMRStart(true) on duplex TX start, events=%v", modem.startEvents)
	}

	// Verify ShortLC was written showing BOTH Slot 1 and Slot 2 active with Group Voice (0x88)
	if len(modem.shortLCs) < 2 {
		t.Fatalf("expected at least 2 ShortLC updates, got %d", len(modem.shortLCs))
	}
	var slcDecoded [5]byte
	if !DecodeShortLC(modem.shortLCs[len(modem.shortLCs)-1], slcDecoded[:]) {
		t.Fatalf("final ShortLC failed to decode")
	}
	if slcDecoded[0] != 0x01 || slcDecoded[1] != 0x88 {
		t.Fatalf("ShortLC expected both slots Group Voice (0x01, 0x88), got %X", slcDecoded)
	}

	// End both calls
	ctrl.WriteNetFrame(makeNetTerm(1, 3100001, 91, 0xAAAA1111))
	ctrl.WriteNetFrame(makeNetTerm(2, 3100002, 3100, 0xBBBB2222))
	ctrl.Tick()

	// Expected TX frame count on each slot:
	// 6 jitter idle + 3 duplex headers + 6 voice (Slot 2 has 5 rx + 1 infill = 6) + 17 callHang terminators = 32
	if len(modem.tx1) != 32 {
		t.Fatalf("Slot 1 TX frames = %d, want 32", len(modem.tx1))
	}
	if len(modem.tx2) != 32 {
		t.Fatalf("Slot 2 TX frames = %d, want 32", len(modem.tx2))
	}

	// Verify TX framing byte 0/1 convention, ColorCode=3 regeneration, and BS sync patterns
	hdr1 := modem.tx1[6] // first header after 6 idle frames
	if len(hdr1) != FrameLengthBytes+2 || hdr1[0] != TagData || hdr1[1] != 0x00 {
		t.Fatalf("unexpected TX header framing: len=%d byte0=0x%02X byte1=0x%02X", len(hdr1), hdr1[0], hdr1[1])
	}
	var st SlotType
	st.Decode(hdr1[2:])
	if st.ColorCode != 3 || st.DataType != uint8(model.DTVoiceLCHeader) {
		t.Fatalf("regenerated TX header SlotType mismatch: cc=%d dt=%d", st.ColorCode, st.DataType)
	}
	if lc, ok := DecodeFullLC(hdr1[2:], model.DTVoiceLCHeader); !ok || lc.SrcID != 3100001 || lc.DstID != 91 {
		t.Fatalf("regenerated TX header FullLC mismatch: ok=%v lc=%+v", ok, lc)
	}
	// Verify BS Data Sync pattern in header bytes [13..19] of 33-byte payload
	for i := 0; i < 7; i++ {
		if (hdr1[2+13+i] & SyncMask[i]) != BSSourcedDataSync[i] {
			t.Fatalf("TX header missing BS Data Sync at offset %d", i)
		}
	}

	// Verify voice burst B (index 6+3+1 = 10) has regenerated EMB ColorCode=3
	voiceB2 := modem.tx2[10]
	var emb EMB
	emb.Decode(voiceB2[2:])
	if emb.ColorCode != 3 || emb.LCSS != 1 {
		t.Fatalf("Slot 2 Voice burst B EMB mismatch: cc=%d lcss=%d", emb.ColorCode, emb.LCSS)
	}

	// Verify terminator has TagEOT (0x03) and valid Terminator FullLC
	term2 := modem.tx2[len(modem.tx2)-1]
	if term2[0] != TagEOT || term2[1] != 0x00 {
		t.Fatalf("TX terminator tag/ctrl mismatch: 0x%02X 0x%02X", term2[0], term2[1])
	}
	if lc, ok := DecodeFullLC(term2[2:], model.DTTerminatorWithLC); !ok || lc.SrcID != 3100002 || lc.DstID != 3100 {
		t.Fatalf("TX terminator FullLC mismatch: ok=%v lc=%+v", ok, lc)
	}

	// Advance past TXHang (3s) -> WriteDMRStart(false)
	now = now.Add(3500 * time.Millisecond)
	ctrl.Tick()
	if ctrl.IsTX() {
		t.Fatalf("expected Duplex BS TX to deactivate after TXHang")
	}
	if modem.startEvents[len(modem.startEvents)-1] != false {
		t.Fatalf("expected final WriteDMRStart(false), got %v", modem.startEvents)
	}
}

func TestLateEntryWakeupAndWatchdog(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.General.Duplex = true
	cfg.General.ID = 3101234
	cfg.DMR.ID = 3101234
	cfg.DMR.ColorCode = 2
	cfg.DMR.SelfOnly = true
	cfg.DMR.CallHang = 1
	cfg.DMR.TXHang = 2
	cfg.DMR.Jitter = 0

	modem := newMockModem()
	var netFrames []*model.DMRFrame
	ctrl := NewController(cfg, modem, nil, nil, nil, func(f *model.DMRFrame) {
		netFrames = append(netFrames, f)
	})
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ctrl.SetNowFunc(func() time.Time { return now })

	// 1. Test BS Outbound Activation wakeup CSBK on Slot 1
	csbk := NewCSBK()
	var payload [10]byte
	payload[0] = 0x80 | byte(CSBKOBSDwnAct)
	srcID := uint32(3101234)
	payload[7], payload[8], payload[9] = byte(srcID>>16), byte(srcID>>8), byte(srcID)
	csbk.SetCSBKData(payload[:])
	wakeup := make([]byte, FrameLengthBytes+2)
	wakeup[0] = TagData
	wakeup[1] = DMRIdleRX | DMRSyncData | byte(model.DTCSBK)
	csbk.Encode(wakeup[2:])

	modem.pushRX1(wakeup)
	ctrl.Tick()
	if !ctrl.IsTX() {
		t.Fatalf("valid BSDWNACT wakeup should activate Duplex BS TX")
	}

	// 2. Test RF Late Entry on Slot 1 (AudioSync followed by embedded LC in bursts B..E)
	var embLC EmbeddedData
	embLC.SetLC(NewLC(model.FLCOGroup, 3101234, 91))
	modem.pushRX1(buildRFVoiceSync(73))
	for n := uint8(1); n <= 4; n++ {
		modem.pushRX1(buildRFVoiceBurst(2, n, &embLC, 73))
	}
	ctrl.Tick()

	if ctrl.SlotState(1) != RFSRelayingRFAudio {
		t.Fatalf("Slot 1 state = %v after late entry, want RFSRelayingRFAudio", ctrl.SlotState(1))
	}
	if len(netFrames) != 2 || netFrames[0].DataType != model.DTVoiceLCHeader || netFrames[1].DataType != model.DTVoice {
		t.Fatalf("unexpected late entry net frames: %d", len(netFrames))
	}

	// End via TagLost
	modem.pushRX1([]byte{TagLost})
	ctrl.Tick()
	if ctrl.SlotState(1) != RFSListening {
		t.Fatalf("Slot 1 should return to LISTENING on TagLost")
	}

	// 3. Test Network Watchdog timeout (1500ms)
	hdr := &model.DMRFrame{
		SlotNo:   2,
		SrcID:    3101234,
		DstID:    3100,
		FLCO:     model.FLCOGroup,
		DataType: model.DTVoiceLCHeader,
		StreamID: 0x12345678,
	}
	EncodeFullLC(NewLC(model.FLCOGroup, 3101234, 3100), hdr.Data[:], model.DTVoiceLCHeader)
	ctrl.WriteNetFrame(hdr)
	ctrl.Tick()
	if ctrl.SlotState(2) != RFSRelayingNetAudio {
		t.Fatalf("Slot 2 state = %v, want RFSRelayingNetAudio", ctrl.SlotState(2))
	}

	now = now.Add(1600 * time.Millisecond)
	ctrl.Tick()
	if ctrl.SlotState(2) != RFSListening {
		t.Fatalf("Slot 2 should return to LISTENING after network watchdog expires, got %v", ctrl.SlotState(2))
	}

	// Verify watchdog generated synthetic EOT terminator on modem TX2
	if len(modem.tx2) == 0 || modem.tx2[len(modem.tx2)-1][0] != TagEOT {
		t.Fatalf("expected synthetic TagEOT after network watchdog expiration")
	}

	// Verify HasDMRSpace backpressure keeps frames queued until space returns
	modem.space2 = 0
	ctrl.WriteNetFrame(hdr)
	ctrl.Tick()
	txBefore := len(modem.tx2)
	ctrl.Tick()
	if len(modem.tx2) != txBefore {
		t.Fatalf("WriteDMRData2 called despite HasDMRSpace2=false")
	}
	modem.space2 = 10
	ctrl.Tick()
	if len(modem.tx2) <= txBefore {
		t.Fatalf("expected queued TX frames to drain once space returned")
	}

	// Verify Simplex mode uses MS sync patterns and does not call WriteDMRStart
	simplexCfg := config.DefaultConfig()
	simplexCfg.General.Duplex = false
	simplexCfg.DMR.Jitter = 0
	sModem := newMockModem()
	sCtrl := NewController(simplexCfg, sModem, nil, nil, nil, nil)
	sCtrl.WriteNetFrame(hdr)
	sCtrl.Tick()
	if len(sModem.startEvents) != 0 {
		t.Fatalf("simplex mode should not call WriteDMRStart, got %v", sModem.startEvents)
	}
	if len(sModem.tx2) != noHeadersSimplex {
		t.Fatalf("simplex header count = %d, want %d", len(sModem.tx2), noHeadersSimplex)
	}
	if !bytes.Equal(maskedSync(sModem.tx2[0][2:]), MSSourcedDataSync[:]) {
		t.Fatalf("simplex TX header did not use MS Data Sync")
	}
}

func maskedSync(frame33 []byte) []byte {
	out := make([]byte, 7)
	for i := 0; i < 7; i++ {
		out[i] = frame33[13+i] & SyncMask[i]
	}
	return out
}

func TestConcurrentControllerAccess(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.General.Duplex = true
	cfg.DMR.SelfOnly = false
	cfg.DMR.Jitter = 0
	modem := newMockModem()
	modem.space1 = 100
	modem.space2 = 100

	var ctrl *Controller
	ctrl = NewController(cfg, modem, nil, nil, model.NewEventBus(), func(f *model.DMRFrame) {
		// Verify calling back into Controller from onNetFrame does not deadlock!
		_ = ctrl.Slots()
		_ = ctrl.LastHeard()
	})

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			modem.pushRX1(buildRFHeader(1, model.FLCOGroup, 3101234, 91, 73))
			modem.pushRX1(buildRFVoiceSync(73))
			modem.pushRX1(buildRFTerminator(1, model.FLCOGroup, 3101234, 91, 73))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			hdr := &model.DMRFrame{
				SlotNo:   2,
				SrcID:    3102222,
				DstID:    3100,
				FLCO:     model.FLCOGroup,
				DataType: model.DTVoiceLCHeader,
				StreamID: uint32(i + 1),
			}
			EncodeFullLC(NewLC(model.FLCOGroup, 3102222, 3100), hdr.Data[:], model.DTVoiceLCHeader)
			ctrl.WriteNetFrame(hdr)
			term := *hdr
			term.DataType = model.DTTerminatorWithLC
			EncodeFullLC(NewLC(model.FLCOGroup, 3102222, 3100), term.Data[:], model.DTTerminatorWithLC)
			ctrl.WriteNetFrame(&term)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			ctrl.Tick()
			_ = ctrl.Slots()
			_ = ctrl.LastHeard()
			_ = ctrl.IsBusy()
			_ = ctrl.IsTX()
		}
	}()
	wg.Wait()
}

func TestDuplexRFPreemptsActiveNetCall(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.General.Duplex = true
	cfg.General.ID = 3188531
	cfg.DMR.ID = 3188531
	cfg.DMR.ColorCode = 10
	cfg.DMR.SelfOnly = true
	cfg.DMR.Jitter = 0

	modem := newMockModem()
	modem.space2 = 50
	var netOut []*model.DMRFrame
	ctrl := NewController(cfg, modem, nil, nil, nil, func(f *model.DMRFrame) {
		netOut = append(netOut, f)
	})
	now := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	ctrl.SetNowFunc(func() time.Time { return now })

	// 1. Incoming NET call is actively transmitting on Slot 2 (StreamID 0x1111)
	netHdr := &model.DMRFrame{
		SlotNo:      2,
		SrcID:       5151427,
		DstID:       5059659,
		FLCO:        model.FLCOGroup,
		DataType:    model.DTVoiceLCHeader,
		StreamID:    0x1111,
		NetworkName: "TGIF_Network",
	}
	EncodeFullLC(NewLC(model.FLCOGroup, 5151427, 5059659), netHdr.Data[:], model.DTVoiceLCHeader)
	ctrl.WriteNetFrame(netHdr)
	ctrl.Tick()
	slots := ctrl.Slots()
	if !slots[1].Active || slots[1].Direction != model.DirNet {
		t.Fatalf("expected active NET call on Slot 2, got %+v", slots[1])
	}

	// 2. Local operator keys up RF TG 5004000 disconnect on Slot 2 while NET is active
	modem.pushRX2(buildRFHeader(10, model.FLCOGroup, 3188531, 5004000, 60))
	modem.pushRX2(buildRFVoiceSync(60))
	modem.pushRX2(buildRFTerminator(10, model.FLCOGroup, 3188531, 5004000, 60))
	ctrl.Tick()

	if len(netOut) < 3 {
		t.Fatalf("expected RF disconnect frames to be sent to network during active NET call, got %d frames", len(netOut))
	}
	if netOut[0].DstID != 5004000 || netOut[0].SrcID != 3188531 {
		t.Fatalf("unexpected RF frame routed to network: %+v", netOut[0])
	}

	// 3. Trailing packets of preempted StreamID 0x1111 must stay muted
	now = now.Add(60 * time.Millisecond)
	trailing := &model.DMRFrame{
		SlotNo:      2,
		SrcID:       5151427,
		DstID:       5059659,
		FLCO:        model.FLCOGroup,
		DataType:    model.DTVoiceSync,
		StreamID:    0x1111,
		NetworkName: "TGIF_Network",
	}
	ctrl.WriteNetFrame(trailing)
	ctrl.Tick()
	if slots := ctrl.Slots(); slots[1].Active {
		t.Fatalf("expected trailing preempted NET stream 0x1111 to remain muted, got %+v", slots[1])
	}

	// 4. A brand-new NET stream (e.g. TG 9 "Not Linked" announcement, StreamID 0x2222) plays normally
	now = now.Add(100 * time.Millisecond)
	annHdr := &model.DMRFrame{
		SlotNo:      2,
		SrcID:       4000,
		DstID:       9,
		FLCO:        model.FLCOGroup,
		DataType:    model.DTVoiceLCHeader,
		StreamID:    0x2222,
		NetworkName: "BM_3102_United_States",
	}
	EncodeFullLC(NewLC(model.FLCOGroup, 4000, 9), annHdr.Data[:], model.DTVoiceLCHeader)
	ctrl.WriteNetFrame(annHdr)
	ctrl.Tick()
	if slots := ctrl.Slots(); !slots[1].Active || slots[1].DstID != 9 {
		t.Fatalf("expected new NET announcement stream 0x2222 to play on Slot 2, got %+v", slots[1])
	}
}

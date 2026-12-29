package display

import (
	"bytes"
	"encoding/base64"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

type mockBus struct {
	mu     sync.Mutex
	writes [][]byte
	closed bool
}

func (m *mockBus) Write(p []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(p))
	copy(cp, p)
	m.writes = append(m.writes, cp)
	return nil
}

func (m *mockBus) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}

func (m *mockBus) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.writes)
}

func (m *mockBus) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes = nil
}

func (m *mockBus) snapshotWrites() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]byte, len(m.writes))
	for i, w := range m.writes {
		cp := make([]byte, len(w))
		copy(cp, w)
		out[i] = cp
	}
	return out
}

func countLitPixelsInBand(buf [BufferSize]byte, yMin, yMax int) int {
	c := Canvas{Buf: buf}
	n := 0
	for y := yMin; y <= yMax; y++ {
		for x := 0; x < ScreenWidth; x++ {
			if c.GetPixel(x, y) {
				n++
			}
		}
	}
	return n
}

func containsSeq(haystack []byte, seq ...byte) bool {
	return bytes.Contains(haystack, seq)
}

func TestCanvasPrimitivesAndFont(t *testing.T) {
	var c Canvas
	c.SetPixel(10, 5, true)
	if !c.GetPixel(10, 5) {
		t.Fatal("expected pixel (10,5) to be lit")
	}
	// Verify native vertical-byte page encoding: page 0, col 10, bit 5
	if c.Buf[10] != (1 << 5) {
		t.Fatalf("unexpected byte at page 0 col 10: got 0x%02X, want 0x%02X", c.Buf[10], byte(1<<5))
	}

	// Out-of-bounds operations must not panic
	c.SetPixel(-1, -1, true)
	c.SetPixel(ScreenWidth, ScreenHeight, true)
	if c.GetPixel(-1, 0) || c.GetPixel(ScreenWidth, 0) {
		t.Fatal("out-of-bounds GetPixel should be false")
	}

	// Draw full printable ASCII range to verify every glyph exists
	c.Clear()
	for ch := byte(0x20); ch <= 0x7E; ch++ {
		c.Clear()
		adv := c.DrawChar(0, 0, ch, true)
		if adv != 6 {
			t.Fatalf("expected char advance 6, got %d", adv)
		}
		if ch != ' ' && countLitPixelsInBand(c.Buf, 0, 6) == 0 {
			t.Fatalf("expected non-empty glyph for ASCII 0x%02X (%q)", ch, ch)
		}
	}

	// 2x text should light pixels across 14 vertical rows
	c.Clear()
	c.DrawText2x(0, 0, "KP4RX", true)
	if countLitPixelsInBand(c.Buf, 0, 6) == 0 || countLitPixelsInBand(c.Buf, 7, 13) == 0 {
		t.Fatal("expected DrawText2x to span 14 rows")
	}

	// DrawScrollingText static vs scrolling
	c.Clear()
	if c.DrawScrollingText(0, 0, 60, "SHORT", 0, true) {
		t.Fatal("short text should not report scrolled=true")
	}
	c.Clear()
	if !c.DrawScrollingText(0, 0, 40, "VERY LONG CALLSIGN AND TALKER ALIAS", 0, true) {
		t.Fatal("long text should report scrolled=true")
	}
	snap0 := c.Buf
	c.Clear()
	c.DrawScrollingText(0, 0, 40, "VERY LONG CALLSIGN AND TALKER ALIAS", 6, true)
	if c.Buf == snap0 {
		t.Fatal("expected scrolling offset to change rendered pixels")
	}

	// DrawBitmap
	c.Clear()
	c.DrawBitmap(4, 4, radioWaveLogoWidth, radioWaveLogoHeight, radioWaveLogo, true)
	if countLitPixelsInBand(c.Buf, 4, 4+radioWaveLogoHeight-1) < 40 {
		t.Fatal("expected DrawBitmap to render MonsDVM radio logo")
	}
}

func TestSSD1306InitFlushAndRotate(t *testing.T) {
	tests := []struct {
		name     string
		rotate   bool
		invert   bool
		bright   uint8
		wantSeg  byte
		wantCom  byte
		wantInv  byte
		wantCont byte
	}{
		{
			name:     "rotated_180_default_contrast",
			rotate:   true,
			invert:   false,
			bright:   0,
			wantSeg:  0xA0,
			wantCom:  0xC0,
			wantInv:  0xA6,
			wantCont: defaultContrast,
		},
		{
			name:     "normal_orientation_inverted_custom_brightness",
			rotate:   false,
			invert:   true,
			bright:   0x90,
			wantSeg:  0xA1,
			wantCom:  0xC8,
			wantInv:  0xA7,
			wantCont: 0x90,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bus := &mockBus{}
			cfg := config.OLEDConfig{
				Enable:     true,
				Type:       TypeSSD1306,
				I2CBus:     "/dev/i2c-1",
				I2CAddress: 0x3C,
				Brightness: tc.bright,
				Invert:     tc.invert,
				Rotate:     tc.rotate,
				Scroll:     true,
			}
			oled := New(cfg, bus)
			oled.SetInfo("KP4RX", 439450000, 434450000, 10, true, "192.168.3.27", "v1.0")
			if err := oled.Open(); err != nil {
				t.Fatalf("Open() error: %v", err)
			}

			writes := bus.snapshotWrites()
			// Expected: 1 init cmd + 1 window cmd + 8 data pages = 10 writes
			if len(writes) != 10 {
				t.Fatalf("expected 10 I2C writes on SSD1306 Open(), got %d", len(writes))
			}

			initPkt := writes[0]
			if initPkt[0] != i2cCtrlCmd {
				t.Fatalf("init packet must begin with control byte 0x00, got 0x%02X", initPkt[0])
			}
			if !containsSeq(initPkt, 0xAE) {
				t.Error("init missing display OFF (0xAE)")
			}
			if !containsSeq(initPkt, 0x8D, 0x14) {
				t.Error("init missing SSD1306 charge pump (0x8D 0x14)")
			}
			if !containsSeq(initPkt, 0x20, 0x00) {
				t.Error("init missing horizontal addressing mode (0x20 0x00)")
			}
			if !containsSeq(initPkt, tc.wantSeg, tc.wantCom) {
				t.Errorf("init missing rotate sequence (0x%02X, 0x%02X): % X", tc.wantSeg, tc.wantCom, initPkt)
			}
			if !containsSeq(initPkt, 0x81, tc.wantCont) {
				t.Errorf("init missing contrast (0x81, 0x%02X)", tc.wantCont)
			}
			if !containsSeq(initPkt, tc.wantInv) {
				t.Errorf("init missing invert command 0x%02X", tc.wantInv)
			}
			if initPkt[len(initPkt)-1] != 0xAF {
				t.Errorf("init should end with display ON (0xAF), got 0x%02X", initPkt[len(initPkt)-1])
			}

			// Verify window command
			wantWin := []byte{i2cCtrlCmd, 0x21, 0x00, 0x7F, 0x22, 0x00, 0x07}
			if !bytes.Equal(writes[1], wantWin) {
				t.Fatalf("unexpected SSD1306 flush window cmd: got % X, want % X", writes[1], wantWin)
			}

			// Reconstruct framebuffer from the 8 data writes and compare with Snapshot()
			var reconstructed [BufferSize]byte
			for page := 0; page < ScreenPages; page++ {
				pkt := writes[2+page]
				if len(pkt) != 1+ScreenWidth || pkt[0] != i2cCtrlData {
					t.Fatalf("page %d packet invalid: len=%d ctrl=0x%02X", page, len(pkt), pkt[0])
				}
				copy(reconstructed[page*ScreenWidth:(page+1)*ScreenWidth], pkt[1:])
			}
			snap := oled.Snapshot()
			if reconstructed != snap {
				t.Fatal("SSD1306 flushed bytes do not match Snapshot()")
			}

			if err := oled.Close(); err != nil {
				t.Fatalf("Close() error: %v", err)
			}
			if !bus.closed {
				t.Fatal("expected Close() to close underlying bus")
			}
			allWrites := bus.snapshotWrites()
			last := allWrites[len(allWrites)-1]
			if !bytes.Equal(last, []byte{i2cCtrlCmd, 0xAE}) {
				t.Fatalf("expected Close() to send display OFF (0xAE), got % X", last)
			}
		})
	}
}

func TestSH1106InitAndPageFlush(t *testing.T) {
	bus := &mockBus{}
	cfg := config.OLEDConfig{
		Enable:     true,
		Type:       TypeSH1106,
		I2CBus:     "/dev/i2c-1",
		I2CAddress: 0x3C,
		Rotate:     false,
		Invert:     false,
	}
	oled := New(cfg, bus)
	oled.SetInfo("KP4RX", 439450000, 434450000, 10, true, "192.168.3.27", "v1.0")
	if err := oled.Open(); err != nil {
		t.Fatalf("Open() error: %v", err)
	}

	writes := bus.snapshotWrites()
	// Expected: 1 init cmd + 8 * (1 page-addr cmd + 1 data write) = 17 writes
	if len(writes) != 17 {
		t.Fatalf("expected 17 I2C writes on SH1106 Open(), got %d", len(writes))
	}

	initPkt := writes[0]
	if !containsSeq(initPkt, 0xAE) || !containsSeq(initPkt, 0xAD, 0x8B) || !containsSeq(initPkt, 0xA1, 0xC8) || !containsSeq(initPkt, 0xAF) {
		t.Fatalf("unexpected SH1106 init sequence: % X", initPkt)
	}

	var reconstructed [BufferSize]byte
	for page := 0; page < ScreenPages; page++ {
		cmdPkt := writes[1+page*2]
		wantCmd := []byte{i2cCtrlCmd, byte(0xB0 + page), 0x02, 0x10}
		if !bytes.Equal(cmdPkt, wantCmd) {
			t.Fatalf("SH1106 page %d cmd mismatch: got % X, want % X", page, cmdPkt, wantCmd)
		}
		dataPkt := writes[2+page*2]
		if len(dataPkt) != 1+ScreenWidth || dataPkt[0] != i2cCtrlData {
			t.Fatalf("SH1106 page %d data packet invalid: len=%d ctrl=0x%02X", page, len(dataPkt), dataPkt[0])
		}
		copy(reconstructed[page*ScreenWidth:(page+1)*ScreenWidth], dataPkt[1:])
	}

	if reconstructed != oled.Snapshot() {
		t.Fatal("SH1106 flushed bytes do not match Snapshot()")
	}
}

func TestIdleAndActiveDuplexRendering(t *testing.T) {
	bus := &mockBus{}
	cfg := config.OLEDConfig{
		Enable:          true,
		Type:            TypeSSD1306,
		Rotate:          true,
		Scroll:          true,
		LogoScreensaver: true,
	}
	oled := New(cfg, bus)
	if oled.Width() != 128 || oled.Height() != 64 {
		t.Fatalf("unexpected dimensions %dx%d", oled.Width(), oled.Height())
	}

	// Open before SetInfo -> startup splash screen
	if err := oled.Open(); err != nil {
		t.Fatalf("Open() error: %v", err)
	}
	splashSnap := oled.Snapshot()
	if countLitPixelsInBand(splashSnap, 0, 63) == 0 {
		t.Fatal("expected non-empty splash screen")
	}

	// Idle screen
	oled.SetInfo("KP4RX", 439450000, 434450000, 10, true, "192.168.3.27", "MMDVM_HS_Dual")
	oled.SetNetworks(2, 2)
	oled.SetCPUTemp(44.2)
	idleSnap := oled.Snapshot()
	if idleSnap == splashSnap {
		t.Fatal("expected idle screen to differ from splash screen")
	}
	// Verify all three idle bands have rendered pixels
	if countLitPixelsInBand(idleSnap, 0, 15) == 0 {
		t.Error("idle top bar (y=0..15) is empty")
	}
	if countLitPixelsInBand(idleSnap, 18, 45) == 0 {
		t.Error("idle middle band (y=18..45) is empty")
	}
	if countLitPixelsInBand(idleSnap, 48, 63) == 0 {
		t.Error("idle bottom bar (y=48..63) is empty")
	}

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	oled.now = func() time.Time { return now }

	// Activate Slot 1 only (RF) -> full-screen single-slot view
	oled.SetSlot(model.SlotActivity{
		Slot:        1,
		Active:      true,
		Direction:   model.DirRF,
		SrcID:       3172001,
		SrcCallsign: "KP4RX",
		SrcName:     "Carlos",
		DstID:       3100,
		DstName:     "USA Nationwide",
		FLCO:        "Group",
		Network:     "BrandMeister",
		BER:         0.2,
		RSSI:        -92,
	})
	s1Snap := oled.Snapshot()
	if s1Snap == idleSnap {
		t.Fatal("expected active Slot 1 screen to differ from idle screen")
	}
	if countLitPixelsInBand(s1Snap, 0, 10) == 0 {
		t.Error("active header (y=0..10) is empty")
	}
	if countLitPixelsInBand(s1Snap, 11, 11) != ScreenWidth {
		t.Error("expected full horizontal header divider at y=11")
	}
	if countLitPixelsInBand(s1Snap, 15, 28) == 0 {
		t.Error("active 2x callsign band (y=15..28) is empty")
	}
	if countLitPixelsInBand(s1Snap, 33, 39) == 0 {
		t.Error("active operator name band (y=33..39) is empty")
	}
	if countLitPixelsInBand(s1Snap, 45, 51) == 0 {
		t.Error("active TG number band (y=45..51) is empty")
	}
	if countLitPixelsInBand(s1Snap, 56, 62) == 0 {
		t.Error("active TG name band (y=56..62) is empty")
	}
	// Single-slot badge [TS1] fills (0,1), secondary dual box at (23,1) must be unlit
	c1 := Canvas{Buf: s1Snap}
	if !c1.GetPixel(0, 1) {
		t.Fatal("expected inverted TS1 badge at (0,1)")
	}
	if c1.GetPixel(23, 1) {
		t.Fatal("did not expect dual-slot indicator box at (23,1) when only Slot 1 is active")
	}

	// Activate Slot 2 simultaneously (Duplex NET) -> dual-slot indicator appears on Slot 1 view
	oled.SetSlot(model.SlotActivity{
		Slot:        2,
		Active:      true,
		Direction:   model.DirNet,
		SrcID:       3106002,
		SrcCallsign: "W1AW",
		SrcName:     "ARRL HQ",
		DstID:       5009050,
		DstName:     "Newington Net",
		FLCO:        "Group",
		Network:     "TGIF",
		TalkerAlias: "Newington HQ",
	})
	dualTS1Snap := oled.Snapshot()
	if dualTS1Snap == s1Snap {
		t.Fatal("expected dual-slot active screen to differ from single-slot screen")
	}
	cDual1 := Canvas{Buf: dualTS1Snap}
	if !cDual1.GetPixel(0, 1) || !cDual1.GetPixel(23, 1) {
		t.Fatal("expected inverted TS1 (0,1) + outlined slot-2 box (23,1) when both slots active")
	}

	// Before 3s elapse, Tick() stays on Slot 1
	now = now.Add(2 * time.Second)
	oled.Tick()
	if oled.activeDisplaySlot != 1 {
		t.Fatalf("expected display to stay on Slot 1 before 3s, got Slot %d", oled.activeDisplaySlot)
	}

	// After 3s total, Tick() alternates to Slot 2
	now = now.Add(1500 * time.Millisecond)
	oled.Tick()
	if oled.activeDisplaySlot != 2 {
		t.Fatalf("expected display to alternate to Slot 2 after 3s, got Slot %d", oled.activeDisplaySlot)
	}
	dualTS2Snap := oled.Snapshot()
	if dualTS2Snap == dualTS1Snap {
		t.Fatal("expected Slot 2 frame to differ from Slot 1 frame after alternation")
	}
	// When showing TS2 with both active: [1] outlined at (0,1), [TS2] inverted at (11,1)
	cDual2 := Canvas{Buf: dualTS2Snap}
	if !cDual2.GetPixel(0, 1) || !cDual2.GetPixel(11, 1) {
		t.Fatal("expected outlined slot-1 box (0,1) + inverted TS2 badge (11,1) on Slot 2 view")
	}

	// Another 3s alternates cleanly back to Slot 1
	now = now.Add(3 * time.Second)
	oled.Tick()
	if oled.activeDisplaySlot != 1 {
		t.Fatalf("expected display to alternate back to Slot 1 after another 3s, got Slot %d", oled.activeDisplaySlot)
	}

	// Ending Slot 1 immediately focuses Slot 2 without waiting 3s
	oled.SetSlot(model.SlotActivity{Slot: 1, Active: false})
	if oled.activeDisplaySlot != 2 {
		t.Fatalf("expected ending Slot 1 to immediately switch to Slot 2, got Slot %d", oled.activeDisplaySlot)
	}
	s2OnlySnap := oled.Snapshot()

	// Verify SnapshotBase64 matches raw Snapshot
	b64 := oled.SnapshotBase64()
	decoded, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("SnapshotBase64 invalid base64: %v", err)
	}
	if len(decoded) != BufferSize || !bytes.Equal(decoded, s2OnlySnap[:]) {
		t.Fatal("SnapshotBase64 decoded bytes do not match Snapshot()")
	}
}

func TestDirtyFlagOptimizationAndScrollAndScreensaver(t *testing.T) {
	bus := &mockBus{}
	cfg := config.OLEDConfig{
		Enable:          true,
		Type:            TypeSSD1306,
		Rotate:          true,
		Scroll:          true,
		LogoScreensaver: true,
	}
	oled := New(cfg, bus)

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	oled.now = func() time.Time { return now }
	oled.SetScreensaverTimeout(60 * time.Second)

	var changeCount int
	var lastFrame [BufferSize]byte
	oled.OnChange(func(f [BufferSize]byte) {
		changeCount++
		lastFrame = f
		// Verify calling Snapshot inside OnChange does not deadlock
		_ = oled.Snapshot()
	})

	oled.SetInfo("KP4RX", 439450000, 434450000, 10, true, "192.168.3.27", "v1.0")
	if err := oled.Open(); err != nil {
		t.Fatalf("Open() error: %v", err)
	}

	bus.reset()
	changeCount = 0

	// Repeated identical updates and idle Ticks must perform ZERO I2C writes
	oled.SetInfo("KP4RX", 439450000, 434450000, 10, true, "192.168.3.27", "v1.0")
	for i := 0; i < 10; i++ {
		oled.Tick()
	}
	if bus.count() != 0 {
		t.Fatalf("expected 0 redundant I2C writes when idle/unchanged, got %d", bus.count())
	}
	if changeCount != 0 {
		t.Fatalf("expected 0 OnChange callbacks when unchanged, got %d", changeCount)
	}

	// Advance past screensaver timeout -> screensaver activates & flushes once
	idleSnap := oled.Snapshot()
	now = now.Add(61 * time.Second)
	oled.Tick()
	if bus.count() == 0 {
		t.Fatal("expected I2C flush when logo screensaver activates")
	}
	ssSnap1 := oled.Snapshot()
	if ssSnap1 == idleSnap {
		t.Fatal("expected screensaver frame to differ from idle frame")
	}
	if lastFrame != ssSnap1 {
		t.Fatal("OnChange did not receive latest screensaver frame")
	}

	// Advance screensaver ticks until burn-in offset shifts
	bus.reset()
	for i := 0; i < screensaverStepTicks; i++ {
		oled.Tick()
	}
	ssSnap2 := oled.Snapshot()
	if ssSnap2 == ssSnap1 {
		t.Fatal("expected screensaver to shift position to prevent burn-in")
	}
	if bus.count() == 0 {
		t.Fatal("expected I2C flush when screensaver shifted")
	}

	// Active slot with long TalkerAlias wakes screensaver and scrolls on Tick()
	oled.SetSlot(model.SlotActivity{
		Slot:        1,
		Active:      true,
		Direction:   model.DirNet,
		SrcID:       3172001,
		SrcCallsign: "KP4RX",
		SrcName:     "VeryLongOperatorNameForScrolling",
		DstID:       5009050,
		FLCO:        "Group",
		Network:     "BrandMeister",
		TalkerAlias: "Puerto Rico Repeater Network Long Alias",
	})
	scrollSnap1 := oled.Snapshot()
	bus.reset()
	oled.Tick()
	scrollSnap2 := oled.Snapshot()
	if scrollSnap2 == scrollSnap1 {
		t.Fatal("expected Tick() to scroll long active DMR text")
	}
	if bus.count() == 0 {
		t.Fatal("expected I2C flush on scroll step")
	}

	// Message alert & expiry
	oled.SetSlot(model.SlotActivity{Slot: 1, Active: false})
	oled.SetMessage("Config Reloaded", "Applying settings")
	msgSnap := oled.Snapshot()
	if countLitPixelsInBand(msgSnap, 20, 50) == 0 {
		t.Fatal("expected message overlay text to render")
	}
	now = now.Add(6 * time.Second)
	oled.Tick()
	if oled.Snapshot() == msgSnap {
		t.Fatal("expected message overlay to expire after timeout")
	}
}

func TestUpdateConfigAndConcurrency(t *testing.T) {
	bus := &mockBus{}
	cfg := config.OLEDConfig{
		Enable:     true,
		Type:       TypeSSD1306,
		Rotate:     false,
		Invert:     false,
		Brightness: 0,
		Scroll:     true,
	}
	oled := New(cfg, bus)
	oled.SetInfo("KP4RX", 439450000, 434450000, 10, true, "192.168.3.27", "v1.0")
	if err := oled.Open(); err != nil {
		t.Fatalf("Open() error: %v", err)
	}

	bus.reset()
	cfg.Rotate = true
	cfg.Invert = true
	cfg.Brightness = 0x80
	oled.UpdateConfig(cfg)

	writes := bus.snapshotWrites()
	if len(writes) == 0 {
		t.Fatal("expected UpdateConfig to send hardware update commands")
	}
	wantCmd := []byte{i2cCtrlCmd, 0xA0, 0xC0, 0xA7, 0x81, 0x80}
	if !bytes.Equal(writes[0], wantCmd) {
		t.Fatalf("unexpected UpdateConfig commands: got % X, want % X", writes[0], wantCmd)
	}

	// Concurrent stress test for -race verification
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				oled.SetSlot(model.SlotActivity{
					Slot:        uint8((id % 2) + 1),
					Active:      j%2 == 0,
					Direction:   model.DirNet,
					SrcID:       uint32(3100000 + j),
					SrcCallsign: "KP4RX",
					DstID:       3100,
					Network:     "BrandMeister",
				})
				oled.Tick()
				_ = oled.Snapshot()
				_ = oled.SnapshotBase64()
			}
		}(i)
	}
	wg.Wait()
	_ = oled.Close()
}

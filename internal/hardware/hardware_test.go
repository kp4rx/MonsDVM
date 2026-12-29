package hardware

import (
	"encoding/json"
	"strings"
	"testing"

	"monsdvm/internal/config"
)

func TestCatalogIntegrity(t *testing.T) {
	all := All()
	if len(all) < 45 {
		t.Fatalf("expected at least 45 board presets, got %d", len(all))
	}

	validCategories := make(map[string]bool)
	cats := Categories()
	for _, c := range cats {
		if c == "" {
			t.Fatal("empty category name")
		}
		if validCategories[c] {
			t.Fatalf("duplicate category %q", c)
		}
		validCategories[c] = true
	}

	validFlashMethods := map[string]bool{
		FlashSTM32GPIO: true,
		FlashSTM32USB:  true,
		FlashDFU:       true,
		FlashAVRDUDE:   true,
		FlashManual:    true,
	}

	seenIDs := make(map[string]bool, len(all))
	categoryCounts := make(map[string]int)

	for _, p := range all {
		if p.ID == "" {
			t.Fatal("preset has empty ID")
		}
		if p.ID != strings.ToLower(p.ID) {
			t.Errorf("preset ID %q must be lowercase", p.ID)
		}
		if seenIDs[p.ID] {
			t.Fatalf("duplicate preset ID %q", p.ID)
		}
		seenIDs[p.ID] = true

		if p.Name == "" {
			t.Errorf("preset %q has empty Name", p.ID)
		}
		if p.Vendor == "" {
			t.Errorf("preset %q has empty Vendor", p.ID)
		}
		if p.Description == "" {
			t.Errorf("preset %q has empty Description", p.ID)
		}
		if !validCategories[p.Category] {
			t.Errorf("preset %q has invalid Category %q", p.ID, p.Category)
		}
		categoryCounts[p.Category]++

		if p.Protocol != "uart" && p.Protocol != "mock" {
			t.Errorf("preset %q has invalid Protocol %q", p.ID, p.Protocol)
		}
		if p.Port == "" {
			t.Errorf("preset %q has empty Port", p.ID)
		}
		if p.Protocol == "uart" && !strings.HasPrefix(p.Port, "/dev/") {
			t.Errorf("uart preset %q has invalid Port %q", p.ID, p.Port)
		}
		if p.Speed != 115200 && p.Speed != 460800 {
			t.Errorf("preset %q has unexpected Speed %d", p.ID, p.Speed)
		}
		if !validFlashMethods[p.FlashMethod] {
			t.Errorf("preset %q has invalid FlashMethod %q", p.ID, p.FlashMethod)
		}
		if p.FlashMethod == FlashSTM32GPIO && (p.Boot0Pin <= 0 || p.ResetPin <= 0) {
			t.Errorf("GPIO flash preset %q missing Boot0Pin/ResetPin", p.ID)
		}
		if p.Duplex && (!p.Slot1 || !p.Slot2) {
			t.Errorf("duplex preset %q should enable both Slot1 and Slot2", p.ID)
		}
		if !p.Duplex && (p.Slot1 || !p.Slot2) {
			t.Errorf("simplex preset %q should have Slot1=false and Slot2=true", p.ID)
		}
		if _, ok := DisplayByID(p.DefaultDisplay); !ok {
			t.Errorf("preset %q references unknown DefaultDisplay %q", p.ID, p.DefaultDisplay)
		}
	}

	for _, c := range cats {
		if categoryCounts[c] == 0 {
			t.Errorf("category %q has no presets", c)
		}
	}

	// Verify All() returns a defensive copy.
	all[0].Name = "mutated"
	if len(all[0].DetectPatterns) > 0 {
		all[0].DetectPatterns[0] = "mutated"
	}
	fresh, ok := ByID(all[0].ID)
	if !ok {
		t.Fatalf("ByID(%q) failed", all[0].ID)
	}
	if fresh.Name == "mutated" {
		t.Fatal("All() did not return a copy of BoardPreset")
	}
	if len(fresh.DetectPatterns) > 0 && fresh.DetectPatterns[0] == "mutated" {
		t.Fatal("All() did not clone DetectPatterns slice")
	}

	// Verify DetectPatterns is omitted from JSON serialization.
	b, err := json.Marshal(fresh)
	if err != nil {
		t.Fatalf("json.Marshal(BoardPreset): %v", err)
	}
	if strings.Contains(string(b), "DetectPatterns") || strings.Contains(string(b), "detect_patterns") {
		t.Errorf("DetectPatterns should be hidden from JSON: %s", string(b))
	}
}

func TestDisplayCatalogIntegrity(t *testing.T) {
	displays := AllDisplays()
	if len(displays) < 8 {
		t.Fatalf("expected at least 8 display presets, got %d", len(displays))
	}

	seen := make(map[string]bool, len(displays))
	for _, d := range displays {
		if d.ID == "" || d.Name == "" {
			t.Fatalf("display preset missing ID or Name: %+v", d)
		}
		if seen[d.ID] {
			t.Fatalf("duplicate display preset ID %q", d.ID)
		}
		seen[d.ID] = true
		if d.Enable && d.ID != "custom" {
			if d.Type != 3 && d.Type != 6 {
				t.Errorf("enabled display preset %q has unexpected Type %d", d.ID, d.Type)
			}
			if d.I2CBus == "" || d.I2CAddress == 0 {
				t.Errorf("enabled display preset %q missing I2C bus/address", d.ID)
			}
		}
	}

	// Verify lookup by canonical ID, case-insensitivity, and aliases.
	cases := []struct {
		query  string
		wantID string
	}{
		{"none", "none"},
		{"HEADLESS", "none"},
		{"oled-ssd1306-096", "oled-ssd1306-096"},
		{"OLED-SSD1306-096-ROT", "oled-ssd1306-096-rot"},
		{"oled-sh1106-130", "oled-sh1106-130"},
		{"oled-sh1106-130-rot", "oled-sh1106-130-rot"},
		{"oled-ssd1306-096-inv", "oled-ssd1306-096-inv"},
		{"oled-sh1106-130-inv", "oled-sh1106-130-inv"},
		{"ssd1306", "oled-ssd1306-096"},
		{"sh1106", "oled-sh1106-130"},
		{"custom", "custom"},
	}
	for _, tc := range cases {
		got, ok := DisplayByID(tc.query)
		if !ok {
			t.Errorf("DisplayByID(%q) not found", tc.query)
			continue
		}
		if got.ID != tc.wantID {
			t.Errorf("DisplayByID(%q) = %q, want %q", tc.query, got.ID, tc.wantID)
		}
	}
	if _, ok := DisplayByID("does-not-exist"); ok {
		t.Error("DisplayByID should return false for unknown ID")
	}
}

func TestByIDAndAliases(t *testing.T) {
	cases := []struct {
		query      string
		wantID     string
		wantDuplex bool
		wantSpeed  int
		wantPort   string
	}{
		{"lshsdualhatgpio", "lshsdualhatgpio", true, 115200, "/dev/ttyAMA0"},
		{"LSHSDUALHATGPIO", "lshsdualhatgpio", true, 115200, "/dev/ttyAMA0"},
		{"mmdvmhshat", "mmdvmhshat", false, 115200, "/dev/ttyAMA0"},
		{"hs_hat", "mmdvmhshat", false, 115200, "/dev/ttyAMA0"},
		{"zumspotgpio", "zumspotgpio", false, 115200, "/dev/ttyAMA0"},
		{"zumspot_rpi", "zumspotgpio", false, 115200, "/dev/ttyAMA0"},
		{"opengd77", "opengd77", false, 115200, "/dev/ttyACM0"},
		{"OpenDM1801", "opengd77", false, 115200, "/dev/ttyACM0"},
		{"dvmpid", "dvmpid", false, 115200, "/dev/ttyAMA0"},
		{"rptrbldrv3v4v5hsdup", "rptrbldrv3v4v5hsdup", true, 460800, "/dev/ttyAMA0"},
		{"sbhsdualbandgpio", "sbhsdualbandgpio", false, 115200, "/dev/ttyAMA0"},
		{"skybridge", "sbhsdualbandgpio", false, 115200, "/dev/ttyAMA0"},
		{"mmdvmhshatambe", "mmdvmhshatambe", false, 115200, "/dev/ttySC0"},
		{"custom", "custom", false, 115200, "/dev/ttyAMA0"},
		{"mock", "mock", true, 115200, "mock"},
	}

	for _, tc := range cases {
		p, ok := ByID(tc.query)
		if !ok {
			t.Errorf("ByID(%q) returned not found", tc.query)
			continue
		}
		if p.ID != tc.wantID {
			t.Errorf("ByID(%q).ID = %q, want %q", tc.query, p.ID, tc.wantID)
		}
		if p.Duplex != tc.wantDuplex {
			t.Errorf("ByID(%q).Duplex = %v, want %v", tc.query, p.Duplex, tc.wantDuplex)
		}
		if p.Speed != tc.wantSpeed {
			t.Errorf("ByID(%q).Speed = %d, want %d", tc.query, p.Speed, tc.wantSpeed)
		}
		if p.Port != tc.wantPort {
			t.Errorf("ByID(%q).Port = %q, want %q", tc.query, p.Port, tc.wantPort)
		}
	}

	if _, ok := ByID(""); ok {
		t.Error("ByID(\"\") should return false")
	}
	if _, ok := ByID("nonexistent-board-9000"); ok {
		t.Error("ByID(unknown) should return false")
	}
}

func TestMatchFirmware(t *testing.T) {
	tests := []struct {
		name   string
		desc   string
		port   string
		speed  int
		wantID string
		wantOK bool
	}{
		{
			name:   "MMDVM_HS_Dual_Hat GPIO",
			desc:   "MMDVM_HS_Dual_Hat-v1.6.3 20240501 14.7456MHz dual ADF7021 FW by CA6JAU GitID #abcdef",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "mmdvmhsdualhatgpio",
			wantOK: true,
		},
		{
			name:   "MMDVM_HS_Dual_Hat 12.288MHz GPIO",
			desc:   "MMDVM_HS_Dual_Hat-v1.5.2 20201108 12.288MHz dual ADF7021 FW by CA6JAU",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "mmdvmhsdualhat12",
			wantOK: true,
		},
		{
			name:   "MMDVM_HS_Dual_Hat USB",
			desc:   "MMDVM_HS_Dual_Hat-v1.6.3 20240501 14.7456MHz dual ADF7021 FW",
			port:   "/dev/ttyACM0",
			speed:  115200,
			wantID: "mmdvmhsdualhatusb",
			wantOK: true,
		},
		{
			name:   "MMDVM_HS_Hat 12.288MHz",
			desc:   "MMDVM_HS_Hat-v1.5.2 20201108 12.288MHz ADF7021 FW by CA6JAU",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "mmdvmhshat12",
			wantOK: true,
		},
		{
			name:   "MMDVM_HS_Hat 14.7456MHz GPIO",
			desc:   "MMDVM_HS_Hat-v1.5.2 20201108 14.7456MHz ADF7021 FW by CA6JAU",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "mmdvmhshat",
			wantOK: true,
		},
		{
			name:   "MMDVM_HS_Hat AMBE SC16IS752",
			desc:   "MMDVM_HS_Hat-v1.5.2 20201108 14.7456MHz ADF7021 FW",
			port:   "/dev/ttySC0",
			speed:  115200,
			wantID: "mmdvmhshatambe",
			wantOK: true,
		},
		{
			name:   "ZUMspot RPi Simplex",
			desc:   "ZUMspot_RPi-v1.5.2 20201108 14.7456MHz ADF7021 FW by CA6JAU",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "zumspotgpio",
			wantOK: true,
		},
		{
			name:   "ZUMspot RPi Duplex",
			desc:   "ZUMspot_RPi_Duplex-v1.5.2 20201108 14.7456MHz dual ADF7021",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "zumspotduplexgpio",
			wantOK: true,
		},
		{
			name:   "ZUMspot USB explicit",
			desc:   "ZUMspot_USB-v1.5.2 20201108 14.7456MHz ADF7021",
			port:   "/dev/ttyACM0",
			speed:  115200,
			wantID: "zumspotusb",
			wantOK: true,
		},
		{
			name:   "ZUMspot generic on ttyACM0",
			desc:   "ZUMspot-v1.5.2 20201108 14.7456MHz",
			port:   "/dev/ttyACM0",
			speed:  115200,
			wantID: "zumspotusb",
			wantOK: true,
		},
		{
			name:   "ZUMspot Libre",
			desc:   "ZUMspot_Libre-v1.5.2 20201108 14.7456MHz",
			port:   "/dev/ttyACM0",
			speed:  115200,
			wantID: "zumspotlibre",
			wantOK: true,
		},
		{
			name:   "SkyBridge",
			desc:   "SkyBridge-v1.6.1 20230101 14.7456MHz ADF7021",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "sbhsdualbandgpio",
			wantOK: true,
		},
		{
			name:   "Nano_hotSPOT",
			desc:   "Nano_hotSPOT-v1.5.2 20201108 14.7456MHz",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "mnnano-spot",
			wantOK: true,
		},
		{
			name:   "NanoDV GPIO",
			desc:   "NanoDV-v1.5.2 20201108 14.7456MHz",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "nanodv",
			wantOK: true,
		},
		{
			name:   "NanoDV USB",
			desc:   "NanoDV-v1.5.2 20201108 14.7456MHz",
			port:   "/dev/ttyACM0",
			speed:  115200,
			wantID: "nanodvusb",
			wantOK: true,
		},
		{
			name:   "OpenGD77",
			desc:   "OpenGD77 Hotspot v0.0.88 (20230915)",
			port:   "/dev/ttyACM0",
			speed:  115200,
			wantID: "opengd77",
			wantOK: true,
		},
		{
			name:   "OpenDM1801",
			desc:   "OpenDM1801 Hotspot v0.0.91",
			port:   "/dev/ttyACM0",
			speed:  115200,
			wantID: "opengd77",
			wantOK: true,
		},
		{
			name:   "OpenMD9600",
			desc:   "OpenMD9600 Hotspot v0.1.0",
			port:   "/dev/ttyACM0",
			speed:  115200,
			wantID: "opengd77",
			wantOK: true,
		},
		{
			name:   "DVMEGA GPIO",
			desc:   "DVMEGA HR_C7000 3.28",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "dvmpid",
			wantOK: true,
		},
		{
			name:   "DVMEGA USB FTDI",
			desc:   "DVMEGA HR_C7000 3.28",
			port:   "/dev/ttyUSB0",
			speed:  115200,
			wantID: "dvmuadu",
			wantOK: true,
		},
		{
			name:   "DVMEGA USB ACM",
			desc:   "DVMEGA HR_C7000 3.28",
			port:   "/dev/ttyACM0",
			speed:  115200,
			wantID: "dvmuada",
			wantOK: true,
		},
		{
			name:   "Analog MMDVM High-Speed 460800",
			desc:   "MMDVM 20230916 (D-Star/DMR/System Fusion/P25/NXDN/POCSAG/FM) 12.0000 MHz GitID #1234",
			port:   "/dev/ttyAMA0",
			speed:  460800,
			wantID: "rptrbldrv3v4v5hsdup",
			wantOK: true,
		},
		{
			name:   "Analog MMDVM USB",
			desc:   "MMDVM 20230916 (D-Star/DMR) 12.0000 MHz",
			port:   "/dev/ttyUSB0",
			speed:  115200,
			wantID: "stm32usb",
			wantOK: true,
		},
		{
			name:   "Analog MMDVM Arduino Due / ZUM ACM",
			desc:   "MMDVM 20210922 (D-Star/DMR/YSF)",
			port:   "/dev/ttyACM0",
			speed:  115200,
			wantID: "zum",
			wantOK: true,
		},
		{
			name:   "Analog MMDVM GPIO STM32-DVM",
			desc:   "MMDVM 20230916 (D-Star/DMR/YSF) 12.0000 MHz",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "stm32dvm",
			wantOK: true,
		},
		{
			name:   "Mock Modem",
			desc:   "MonsDVM Mock MMDVM_HS_Dual_Hat-v1.6.3",
			port:   "mock",
			speed:  115200,
			wantID: "mock",
			wantOK: true,
		},
		{
			name:   "Unknown Firmware",
			desc:   "SomeCompletelyUnknownRadio 1.0",
			port:   "/dev/ttyAMA0",
			speed:  115200,
			wantID: "",
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := MatchFirmware(tc.desc, tc.port, tc.speed)
			if ok != tc.wantOK {
				t.Fatalf("MatchFirmware(%q, %q, %d) ok=%v, want %v (got=%q)", tc.desc, tc.port, tc.speed, ok, tc.wantOK, got.ID)
			}
			if ok && got.ID != tc.wantID {
				t.Errorf("MatchFirmware(%q, %q, %d) = %q, want %q", tc.desc, tc.port, tc.speed, got.ID, tc.wantID)
			}
		})
	}
}

func TestMatchFirmwarePreserving(t *testing.T) {
	// LoneStar Dual HAT shares firmware signature with generic MMDVM_HS_Dual_Hat;
	// MatchFirmwarePreserving keeps lshsdualhatgpio when already configured.
	got, ok := MatchFirmwarePreserving(
		"lshsdualhatgpio",
		"MMDVM_HS_Dual_Hat-v1.6.3 20240501 14.7456MHz dual ADF7021",
		"/dev/ttyAMA0",
		115200,
	)
	if !ok || got.ID != "lshsdualhatgpio" {
		t.Fatalf("expected lshsdualhatgpio to be preserved, got %q (ok=%v)", got.ID, ok)
	}

	// If hardware physically changed to a simplex hat, do NOT preserve duplex preset!
	got, ok = MatchFirmwarePreserving(
		"lshsdualhatgpio",
		"MMDVM_HS_Hat-v1.5.2 20201108 14.7456MHz ADF7021",
		"/dev/ttyAMA0",
		115200,
	)
	if !ok || got.ID != "mmdvmhshat" {
		t.Fatalf("expected hardware switch to mmdvmhshat, got %q (ok=%v)", got.ID, ok)
	}
}

func TestApplyPresetSwitchDuplexSimplexAndDisplay(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Info.RXFrequency = 439450000
	cfg.Info.TXFrequency = 434450000
	cfg.Modem.RXOffset = -250
	cfg.Modem.TXOffset = 150
	cfg.General.Duplex = true
	cfg.DMR.Slot1 = true
	cfg.DMR.Slot2 = true

	// 1. Switch Duplex -> Simplex (mmdvmhshat), resetting offsets and applying default OLED.
	p, err := ApplyPreset(cfg, "mmdvmhshat", false)
	if err != nil {
		t.Fatalf("ApplyPreset(mmdvmhshat): %v", err)
	}
	if p.ID != "mmdvmhshat" || cfg.Modem.Hardware != "mmdvmhshat" {
		t.Fatalf("hardware ID mismatch: preset=%q cfg=%q", p.ID, cfg.Modem.Hardware)
	}
	if cfg.General.Duplex {
		t.Error("expected Duplex=false for mmdvmhshat")
	}
	if cfg.DMR.Slot1 || !cfg.DMR.Slot2 {
		t.Errorf("expected Slot1=false, Slot2=true for simplex; got Slot1=%v Slot2=%v", cfg.DMR.Slot1, cfg.DMR.Slot2)
	}
	if cfg.Info.TXFrequency != cfg.Info.RXFrequency || cfg.Info.TXFrequency != 439450000 {
		t.Errorf("expected simplex TXFrequency synced to RXFrequency (439450000), got TX=%d RX=%d", cfg.Info.TXFrequency, cfg.Info.RXFrequency)
	}
	if cfg.Modem.RXOffset != 0 || cfg.Modem.TXOffset != 0 {
		t.Errorf("expected offsets reset to 0, got RX=%d TX=%d", cfg.Modem.RXOffset, cfg.Modem.TXOffset)
	}
	if cfg.OLED.Preset != "oled-ssd1306-096" || !cfg.OLED.Enable || cfg.OLED.Type != 3 || cfg.OLED.Rotate {
		t.Errorf("expected default OLED oled-ssd1306-096 applied, got %+v", cfg.OLED)
	}

	// 2. Switch back to Duplex (lshsdualhatgpio), preserving offsets.
	cfg.Modem.RXOffset = -120
	cfg.Modem.TXOffset = 80
	p, err = ApplyPreset(cfg, "lshsdualhatgpio", true)
	if err != nil {
		t.Fatalf("ApplyPreset(lshsdualhatgpio): %v", err)
	}
	if p.ID != "lshsdualhatgpio" || !cfg.General.Duplex || !cfg.DMR.Slot1 || !cfg.DMR.Slot2 {
		t.Errorf("expected Duplex=true, Slot1=true, Slot2=true; got duplex=%v s1=%v s2=%v", cfg.General.Duplex, cfg.DMR.Slot1, cfg.DMR.Slot2)
	}
	if cfg.Modem.RXOffset != -120 || cfg.Modem.TXOffset != 80 {
		t.Errorf("expected offsets preserved (-120/80), got %d/%d", cfg.Modem.RXOffset, cfg.Modem.TXOffset)
	}
	if cfg.OLED.Preset != "oled-ssd1306-096-rot" || !cfg.OLED.Enable || !cfg.OLED.Rotate {
		t.Errorf("expected LoneStar default OLED oled-ssd1306-096-rot, got %+v", cfg.OLED)
	}
	if cfg.Flasher.Boot0Pin != 20 || cfg.Flasher.ResetPin != 21 || !cfg.Flasher.AutoSwapPolarity {
		t.Errorf("unexpected flasher pins: %+v", cfg.Flasher)
	}

	// 3. Apply custom LCD preset (SH1106 1.3" normal), then switch board with PreserveDisplay=true.
	dp, err := ApplyDisplayPreset(cfg, "oled-sh1106-130")
	if err != nil {
		t.Fatalf("ApplyDisplayPreset(oled-sh1106-130): %v", err)
	}
	if dp.ID != "oled-sh1106-130" || cfg.OLED.Type != 6 || cfg.OLED.Rotate || !cfg.OLED.Enable {
		t.Errorf("unexpected OLED config after ApplyDisplayPreset: %+v", cfg.OLED)
	}

	// Switching to a USB stick (default display "none") with PreserveDisplay=true keeps SH1106!
	if _, err := ApplyPresetWithOptions(cfg, "zumspotusb", ApplyOptions{
		PreserveOffsets: true,
		PreserveDisplay: true,
	}); err != nil {
		t.Fatalf("ApplyPresetWithOptions(zumspotusb): %v", err)
	}
	if cfg.Modem.Port != "/dev/ttyACM0" || cfg.General.Duplex {
		t.Errorf("expected zumspotusb port/simplex applied, got port=%q duplex=%v", cfg.Modem.Port, cfg.General.Duplex)
	}
	if cfg.OLED.Preset != "oled-sh1106-130" || cfg.OLED.Type != 6 || !cfg.OLED.Enable {
		t.Errorf("expected PreserveDisplay=true to keep SH1106 OLED, got %+v", cfg.OLED)
	}

	// Switching to zumspotusb with PreserveDisplay=false applies its default display ("none").
	if _, err := ApplyPreset(cfg, "zumspotusb", true); err != nil {
		t.Fatalf("ApplyPreset(zumspotusb): %v", err)
	}
	if cfg.OLED.Preset != "none" || cfg.OLED.Enable {
		t.Errorf("expected zumspotusb default display 'none' (Enable=false), got %+v", cfg.OLED)
	}
}

func TestApplyCustomBoardAndDisplayPreservesManualFields(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Modem.Port = "/dev/ttyUSB7"
	cfg.Modem.Speed = 230400
	cfg.Modem.TXInvert = false
	cfg.Modem.RXOffset = 333
	cfg.General.Duplex = true
	cfg.OLED.Enable = true
	cfg.OLED.Type = 6
	cfg.OLED.I2CAddress = 0x3D
	cfg.OLED.Brightness = 180
	cfg.OLED.Invert = true

	if _, err := ApplyPreset(cfg, "custom", false); err != nil {
		t.Fatalf("ApplyPreset(custom): %v", err)
	}
	if cfg.Modem.Hardware != "custom" {
		t.Errorf("expected Hardware=custom, got %q", cfg.Modem.Hardware)
	}
	if cfg.Modem.Port != "/dev/ttyUSB7" || cfg.Modem.Speed != 230400 || cfg.Modem.RXOffset != 333 || !cfg.General.Duplex {
		t.Errorf("custom board preset must not overwrite manual modem fields: %+v", cfg.Modem)
	}
	if !cfg.OLED.Enable || cfg.OLED.Type != 6 || cfg.OLED.I2CAddress != 0x3D || cfg.OLED.Brightness != 180 {
		t.Errorf("custom board preset must not overwrite manual OLED fields: %+v", cfg.OLED)
	}

	if _, err := ApplyDisplayPreset(cfg, "custom"); err != nil {
		t.Fatalf("ApplyDisplayPreset(custom): %v", err)
	}
	if cfg.OLED.Preset != "custom" || cfg.OLED.Type != 6 || cfg.OLED.I2CAddress != 0x3D || cfg.OLED.Brightness != 180 || !cfg.OLED.Invert {
		t.Errorf("custom display preset must not overwrite manual OLED fields: %+v", cfg.OLED)
	}
}

func TestApplyErrors(t *testing.T) {
	if _, err := ApplyPreset(nil, "mmdvmhshat", false); err == nil {
		t.Error("expected error for nil config in ApplyPreset")
	}
	if _, err := ApplyPreset(config.DefaultConfig(), "unknown-id", false); err == nil {
		t.Error("expected error for unknown board preset")
	}
	if _, err := ApplyDisplayPreset(nil, "none"); err == nil {
		t.Error("expected error for nil config in ApplyDisplayPreset")
	}
	if _, err := ApplyDisplayPreset(config.DefaultConfig(), "unknown-oled"); err == nil {
		t.Error("expected error for unknown display preset")
	}
}

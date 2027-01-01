package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportWPSD(t *testing.T) {
	dir := t.TempDir()
	mmdvmPath := filepath.Join(dir, "mmdvmhost")
	gwPath := filepath.Join(dir, "dmrgateway")

	mmdvmINI := `[General]
Callsign=N0CALL
Id=3110001
Timeout=240
Duplex=1
Display=OLED

[Info]
RXFrequency=439450000
TXFrequency=434450000
Power=1
Location="Forney, TX"

[Modem]
Protocol=uart
UARTPort=/dev/ttyAMA0
UARTSpeed=115200
TXInvert=1
RXInvert=0
TXDelay=100
RXLevel=50
DMRTXLevel=50
RFLevel=100

[DMR]
Enable=1
ColorCode=10
SelfOnly=1
CallHang=3
TXHang=4
ModeHang=20
Id=3110001

[DMR Network]
Enable=1
Slot1=1
Slot2=1
Jitter=360

[OLED]
Type=3
Brightness=0
Invert=0
Scroll=1
Rotate=1
LogoScreensaver=1
`
	gwINI := `[General]
RFTimeout=20
NetTimeout=20

[DMR Network 1]
Enabled=1
Name=BM_3102_United_States
Address=3102.master.brandmeister.network
Port=62031
Password="secret"
Id=3110001
Location=1
TGRewrite0=2,9,2,9,1
PCRewrite0=2,94000,2,4000,1001
TypeRewrite0=2,9990,2,9990
SrcRewrite0=2,4000,2,9,1001
PassAllPC0=1
PassAllTG0=1
PassAllPC1=2
PassAllTG1=2

[DMR Network 4]
Enabled=1
Name=TGIF_Network
Address=tgif.network
Port=62031
Password="tgif"
Id=3110001
TGRewrite1=1,5000001,1,1,999999
TGRewrite2=2,5000001,2,1,999999
SrcRewrite3=1,1,1,5000001,999999
`
	if err := os.WriteFile(mmdvmPath, []byte(mmdvmINI), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gwPath, []byte(gwINI), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := ImportWPSD(mmdvmPath, gwPath)
	if err != nil {
		t.Fatalf("ImportWPSD failed: %v", err)
	}
	if cfg.General.Callsign != "N0CALL" || cfg.General.ID != 3110001 || !cfg.General.Duplex {
		t.Fatalf("unexpected general config: %+v", cfg.General)
	}
	if cfg.Info.RXFrequency != 439450000 || cfg.Info.TXFrequency != 434450000 || cfg.Info.Location != "Forney, TX" {
		t.Fatalf("unexpected info config: %+v", cfg.Info)
	}
	if cfg.DMR.ColorCode != 10 || !cfg.DMR.SelfOnly || !cfg.DMR.Slot1 || !cfg.DMR.Slot2 {
		t.Fatalf("unexpected DMR config: %+v", cfg.DMR)
	}
	if !cfg.OLED.Enable || cfg.OLED.Type != 3 || !cfg.OLED.Rotate || !cfg.OLED.Scroll || !cfg.OLED.LogoScreensaver {
		t.Fatalf("unexpected OLED config: %+v", cfg.OLED)
	}
	if len(cfg.Networks) != 2 {
		t.Fatalf("expected 2 networks, got %d", len(cfg.Networks))
	}
	bm := cfg.Networks[0]
	if bm.Name != "BM_3102_United_States" || !bm.Enabled || len(bm.PassAllTG) != 2 || len(bm.PCRewrites) != 1 || bm.PCRewrites[0].Range != 1001 {
		t.Fatalf("unexpected BM network: %+v", bm)
	}
	tgif := cfg.Networks[1]
	if tgif.Name != "TGIF_Network" || len(tgif.TGRewrites) != 2 || tgif.TGRewrites[0].FromID != 5000001 {
		t.Fatalf("unexpected TGIF network: %+v", tgif)
	}

	jsonPath := filepath.Join(dir, "monsdvm.json")
	if err := SaveJSON(jsonPath, cfg); err != nil {
		t.Fatalf("SaveJSON failed: %v", err)
	}
	reloaded, err := LoadJSON(jsonPath)
	if err != nil {
		t.Fatalf("LoadJSON failed: %v", err)
	}
	if reloaded.General.Callsign != "N0CALL" || len(reloaded.Networks) != 2 {
		t.Fatalf("round-trip mismatch: %+v", reloaded)
	}
	if len(reloaded.Networks[0].PassAllTG) != 2 || reloaded.Networks[0].PassAllTG[0] != 1 || reloaded.Networks[0].PassAllTG[1] != 2 {
		t.Fatalf("PassAllTG round-trip mismatch: %+v", reloaded.Networks[0].PassAllTG)
	}

	// Verify PassAllTG marshals as JSON array [1, 2], NOT base64 "AQI="
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), `"AQI="`) {
		t.Fatalf("PassAllTG must marshal as JSON number array, not base64")
	}

	// Verify backwards compatibility with legacy base64 "AQI=" in existing configs
	legacy := []byte(`{"networks":[{"name":"BM","enabled":true,"pass_all_tg":"AQI=","pass_all_pc":[1,2]}]}`)
	legacyPath := filepath.Join(dir, "legacy.json")
	if err := os.WriteFile(legacyPath, legacy, 0o600); err != nil {
		t.Fatalf("WriteFile legacy: %v", err)
	}
	lc, err := LoadJSON(legacyPath)
	if err != nil {
		t.Fatalf("LoadJSON legacy: %v", err)
	}
	if len(lc.Networks) != 1 || len(lc.Networks[0].PassAllTG) != 2 || lc.Networks[0].PassAllTG[0] != 1 || lc.Networks[0].PassAllTG[1] != 2 {
		t.Fatalf("legacy base64 PassAllTG decode failed: %+v", lc.Networks)
	}
	if len(lc.Networks[0].PassAllPC) != 2 || lc.Networks[0].PassAllPC[0] != 1 || lc.Networks[0].PassAllPC[1] != 2 {
		t.Fatalf("array PassAllPC decode failed: %+v", lc.Networks)
	}
}

func TestScreenTheme(t *testing.T) {
	for in, want := range map[string]string{"": "dark", "dark": "dark", " Light ": "light", "pink": "dark"} {
		c := &Config{Screen: ScreenConfig{Theme: in}}
		c.Normalize()
		if c.Screen.Theme != want {
			t.Errorf("%q became %q, want %q", in, c.Screen.Theme, want)
		}
	}
}

func TestScreenSaverMinutes(t *testing.T) {
	for in, want := range map[int]int{-5: 0, 0: 0, 1: 1, 2: 3, 25: 25, 46: 60, 999: 60} {
		c := &Config{Screen: ScreenConfig{SaverMinutes: in}}
		c.Normalize()
		if c.Screen.SaverMinutes != want {
			t.Errorf("%d became %d, want %d", in, c.Screen.SaverMinutes, want)
		}
	}
	// Files written before the setting existed get the default; "off" stays off.
	for text, want := range map[string]int{`{"screen":{"enable":true}}`: 15, `{"screen":{"screensaver_minutes":0}}`: 0} {
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := LoadJSON(path)
		if err != nil || c.Screen.SaverMinutes != want {
			t.Errorf("%s: %+v, %v, want %d minutes", text, c, err, want)
		}
	}
}

func TestOldWebsiteIsReplaced(t *testing.T) {
	for in, want := range map[string]string{oldInfoURL: DefaultInfoURL, "": "", "https://example.org": "https://example.org"} {
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(`{"info":{"url":"`+in+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := LoadJSON(path)
		if err != nil || c.Info.URL != want {
			t.Errorf("%q became %q, want %q (%v)", in, c.Info.URL, want, err)
		}
	}
	if u := DefaultConfig().Info.URL; u != DefaultInfoURL {
		t.Error(u)
	}
}

package hardware

import (
	"errors"
	"fmt"
	"strings"

	"monsdvm/internal/config"
)

// DisplayPreset describes an OLED / LCD display hardware preset and its
// recommended driver parameters.
type DisplayPreset struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	Enable          bool   `json:"enable"`
	Type            int    `json:"type"` // 3 = SSD1306 0.96", 6 = SH1106 1.3"
	I2CBus          string `json:"i2c_bus,omitempty"`
	I2CAddress      uint8  `json:"i2c_address,omitempty"`
	Rotate          bool   `json:"rotate"`
	Invert          bool   `json:"invert"`
	Scroll          bool   `json:"scroll"`
	LogoScreensaver bool   `json:"logo_screensaver"`
}

var displayPresets = []DisplayPreset{
	{
		ID:          "none",
		Name:        "None / Headless (Virtual Web Mirror Only)",
		Description: "Disables physical I2C OLED output while keeping the virtual web dashboard mirror available.",
		Enable:      false,
	},
	{
		ID:              "oled-ssd1306-096",
		Name:            `OLED 0.96" 128×64 (SSD1306, Type 3, Normal)`,
		Description:     `Standard 0.96" 128×64 I2C SSD1306 OLED module in normal orientation.`,
		Enable:          true,
		Type:            3,
		I2CBus:          "/dev/i2c-1",
		I2CAddress:      0x3C,
		Rotate:          false,
		Invert:          false,
		Scroll:          true,
		LogoScreensaver: true,
	},
	{
		ID:              "oled-ssd1306-096-rot",
		Name:            `OLED 0.96" 128×64 (SSD1306, Type 3, Rotated 180°)`,
		Description:     `Standard 0.96" 128×64 I2C SSD1306 OLED module flipped 180° (common on JumboSpot, LoneStar, and MMDVM_HS Dual HATs).`,
		Enable:          true,
		Type:            3,
		I2CBus:          "/dev/i2c-1",
		I2CAddress:      0x3C,
		Rotate:          true,
		Invert:          false,
		Scroll:          true,
		LogoScreensaver: true,
	},
	{
		ID:              "oled-sh1106-130",
		Name:            `OLED 1.3" 128×64 (SH1106, Type 6, Normal)`,
		Description:     `Larger 1.3" 128×64 I2C SH1106 OLED module in normal orientation.`,
		Enable:          true,
		Type:            6,
		I2CBus:          "/dev/i2c-1",
		I2CAddress:      0x3C,
		Rotate:          false,
		Invert:          false,
		Scroll:          true,
		LogoScreensaver: true,
	},
	{
		ID:              "oled-sh1106-130-rot",
		Name:            `OLED 1.3" 128×64 (SH1106, Type 6, Rotated 180°)`,
		Description:     `Larger 1.3" 128×64 I2C SH1106 OLED module flipped 180°.`,
		Enable:          true,
		Type:            6,
		I2CBus:          "/dev/i2c-1",
		I2CAddress:      0x3C,
		Rotate:          true,
		Invert:          false,
		Scroll:          true,
		LogoScreensaver: true,
	},
	{
		ID:              "oled-ssd1306-096-inv",
		Name:            `OLED 0.96" 128×64 (SSD1306, Type 3, Inverted)`,
		Description:     `0.96" 128×64 I2C SSD1306 OLED module with inverted pixel polarity.`,
		Enable:          true,
		Type:            3,
		I2CBus:          "/dev/i2c-1",
		I2CAddress:      0x3C,
		Rotate:          false,
		Invert:          true,
		Scroll:          true,
		LogoScreensaver: true,
	},
	{
		ID:              "oled-sh1106-130-inv",
		Name:            `OLED 1.3" 128×64 (SH1106, Type 6, Inverted)`,
		Description:     `1.3" 128×64 I2C SH1106 OLED module with inverted pixel polarity.`,
		Enable:          true,
		Type:            6,
		I2CBus:          "/dev/i2c-1",
		I2CAddress:      0x3C,
		Rotate:          false,
		Invert:          true,
		Scroll:          true,
		LogoScreensaver: true,
	},
	{
		ID:          "custom",
		Name:        "Custom LCD / OLED Settings",
		Description: "Preserves manual OLED controller type, I2C bus/address, orientation, and brightness settings.",
		Enable:      true,
		Type:        3,
		I2CBus:      "/dev/i2c-1",
		I2CAddress:  0x3C,
	},
}

var displayByID map[string]int

var displayAliases = map[string]string{
	"headless":     "none",
	"off":          "none",
	"disabled":     "none",
	"ssd1306":      "oled-ssd1306-096",
	"oled3":        "oled-ssd1306-096",
	"oled-type3":   "oled-ssd1306-096",
	"ssd1306-rot":  "oled-ssd1306-096-rot",
	"sh1106":       "oled-sh1106-130",
	"oled6":        "oled-sh1106-130",
	"oled-type6":   "oled-sh1106-130",
	"sh1106-rot":   "oled-sh1106-130-rot",
	"ssd1306-inv":  "oled-ssd1306-096-inv",
	"sh1106-inv":   "oled-sh1106-130-inv",
	"manual":       "custom",
}

func initDisplayIndex() {
	displayByID = make(map[string]int, len(displayPresets))
	for i, d := range displayPresets {
		displayByID[strings.ToLower(d.ID)] = i
	}
}

// AllDisplays returns a copy of all display presets in UI display order.
func AllDisplays() []DisplayPreset {
	out := make([]DisplayPreset, len(displayPresets))
	copy(out, displayPresets)
	return out
}

// DisplayByID looks up a display preset by ID or common alias (case-insensitive).
func DisplayByID(id string) (DisplayPreset, bool) {
	key := strings.ToLower(strings.TrimSpace(id))
	if key == "" {
		return DisplayPreset{}, false
	}
	if canonical, ok := displayAliases[key]; ok {
		key = canonical
	}
	idx, ok := displayByID[key]
	if !ok {
		return DisplayPreset{}, false
	}
	return displayPresets[idx], true
}

// ApplyDisplayPreset applies the selected display preset to cfg.OLED.
// For "custom", only cfg.OLED.Preset is updated without overwriting existing
// manual OLED settings.
func ApplyDisplayPreset(cfg *config.Config, displayID string) (DisplayPreset, error) {
	if cfg == nil {
		return DisplayPreset{}, errors.New("config is nil")
	}
	dp, ok := DisplayByID(displayID)
	if !ok {
		return DisplayPreset{}, fmt.Errorf("unknown display preset %q", displayID)
	}
	if dp.ID == "custom" {
		cfg.OLED.Preset = "custom"
		return dp, nil
	}

	cfg.OLED.Preset = dp.ID
	cfg.OLED.Enable = dp.Enable
	if dp.Type > 0 {
		cfg.OLED.Type = dp.Type
	}
	if dp.I2CBus != "" {
		cfg.OLED.I2CBus = dp.I2CBus
	}
	if dp.I2CAddress != 0 {
		cfg.OLED.I2CAddress = dp.I2CAddress
	}
	cfg.OLED.Rotate = dp.Rotate
	cfg.OLED.Invert = dp.Invert
	cfg.OLED.Scroll = dp.Scroll
	cfg.OLED.LogoScreensaver = dp.LogoScreensaver
	return dp, nil
}

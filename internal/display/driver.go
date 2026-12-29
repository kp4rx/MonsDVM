package display

import (
	"fmt"

	"monsdvm/internal/config"
)

const (
	// TypeSSD1306 is a 0.96" 128x64 SSD1306 I2C OLED (MMDVM OLED Type=3).
	TypeSSD1306 = 3
	// TypeSH1106 is a 1.3" 128x64 SH1106 I2C OLED (MMDVM OLED Type=6).
	TypeSH1106 = 6

	i2cCtrlCmd  byte = 0x00 // Co=0, D/C#=0: command stream
	i2cCtrlData byte = 0x40 // Co=0, D/C#=1: GDDRAM data stream

	defaultContrast byte = 0xCF
	sh1106ColOffset byte = 0x02 // SH1106 132-col RAM starts visible window at col 2
)

func effectiveContrast(brightness uint8) byte {
	if brightness == 0 {
		return defaultContrast
	}
	return brightness
}

func sendCommands(bus Bus, cmds ...byte) error {
	if bus == nil || len(cmds) == 0 {
		return nil
	}
	pkt := make([]byte, 1+len(cmds))
	pkt[0] = i2cCtrlCmd
	copy(pkt[1:], cmds)
	return bus.Write(pkt)
}

func rotateCommands(rotate bool) (segRemap, comScan byte) {
	if rotate {
		// 180-degree rotated orientation
		return 0xA0, 0xC0
	}
	// Normal orientation
	return 0xA1, 0xC8
}

func invertCommand(invert bool) byte {
	if invert {
		return 0xA7
	}
	return 0xA6
}

// initPanel sends the full hardware initialization sequence for SSD1306 (Type=3)
// or SH1106 (Type=6) 128x64 monochrome OLED panels.
func initPanel(bus Bus, cfg config.OLEDConfig) error {
	if bus == nil {
		return nil
	}
	segRemap, comScan := rotateCommands(cfg.Rotate)
	invCmd := invertCommand(cfg.Invert)
	contrast := effectiveContrast(cfg.Brightness)

	switch cfg.Type {
	case TypeSH1106:
		cmds := []byte{
			0xAE,          // Display OFF
			0xD5, 0x80,    // Set display clock divide ratio / osc freq
			0xA8, 0x3F,    // Set multiplex ratio (1/64 duty)
			0xD3, 0x00,    // Set display offset = 0
			0x40,          // Set display start line = 0
			0xAD, 0x8B,    // Set DC-DC built-in charge pump ON
			0x32,          // Set pump voltage 8.0V
			segRemap,      // Segment remap (0xA1 normal, 0xA0 rotated 180)
			comScan,       // COM output scan dir (0xC8 normal, 0xC0 rotated 180)
			0xDA, 0x12,    // Set COM pins hardware configuration (128x64)
			0x81, contrast, // Set contrast
			0xD9, 0x22,    // Set pre-charge period
			0xDB, 0x35,    // Set VCOMH deselect level
			0xA4,          // Entire display ON (resume from RAM)
			invCmd,        // Normal (0xA6) or Inverse (0xA7)
			0xAF,          // Display ON
		}
		if err := sendCommands(bus, cmds...); err != nil {
			return fmt.Errorf("sh1106 init: %w", err)
		}
		return nil

	default: // TypeSSD1306 (3) and default fallback
		cmds := []byte{
			0xAE,          // Display OFF
			0xD5, 0x80,    // Set display clock divide ratio / osc freq
			0xA8, 0x3F,    // Set multiplex ratio (64 - 1)
			0xD3, 0x00,    // Set display offset = 0
			0x40,          // Set display start line = 0
			0x8D, 0x14,    // Enable internal charge pump
			0x20, 0x00,    // Horizontal addressing mode
			segRemap,      // Segment remap (0xA1 normal, 0xA0 rotated 180)
			comScan,       // COM output scan dir (0xC8 normal, 0xC0 rotated 180)
			0xDA, 0x12,    // Set COM pins hardware configuration (128x64)
			0x81, contrast, // Set contrast
			0xD9, 0xF1,    // Set pre-charge period (internal VCC)
			0xDB, 0x40,    // Set VCOMH deselect level
			0xA4,          // Entire display ON (resume from RAM)
			invCmd,        // Normal (0xA6) or Inverse (0xA7)
			0x2E,          // Deactivate hardware scroll
			0xAF,          // Display ON
		}
		if err := sendCommands(bus, cmds...); err != nil {
			return fmt.Errorf("ssd1306 init: %w", err)
		}
		return nil
	}
}

// flushPanel writes the 1024-byte framebuffer to the OLED panel over I2C.
func flushPanel(bus Bus, panelType int, buf *[BufferSize]byte) error {
	if bus == nil {
		return nil
	}
	var dataPkt [1 + ScreenWidth]byte
	dataPkt[0] = i2cCtrlData

	switch panelType {
	case TypeSH1106:
		// SH1106 uses page addressing mode with a 2-pixel column offset (0x02).
		for page := 0; page < ScreenPages; page++ {
			if err := sendCommands(bus, byte(0xB0+page), sh1106ColOffset, 0x10); err != nil {
				return fmt.Errorf("sh1106 set page %d: %w", page, err)
			}
			copy(dataPkt[1:], buf[page*ScreenWidth:(page+1)*ScreenWidth])
			if err := bus.Write(dataPkt[:]); err != nil {
				return fmt.Errorf("sh1106 write page %d: %w", page, err)
			}
		}
		return nil

	default: // TypeSSD1306
		// Set full column (0..127) and page (0..7) window in horizontal addressing mode.
		if err := sendCommands(bus, 0x21, 0x00, 0x7F, 0x22, 0x00, 0x07); err != nil {
			return fmt.Errorf("ssd1306 set window: %w", err)
		}
		// Write 8 pages of 128 bytes (129 bytes per I2C transaction) to stay well
		// within every Linux I2C controller's FIFO/transfer limit.
		for page := 0; page < ScreenPages; page++ {
			copy(dataPkt[1:], buf[page*ScreenWidth:(page+1)*ScreenWidth])
			if err := bus.Write(dataPkt[:]); err != nil {
				return fmt.Errorf("ssd1306 write page %d: %w", page, err)
			}
		}
		return nil
	}
}

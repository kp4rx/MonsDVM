package hardware

import (
	"errors"
	"fmt"
	"strings"

	"monsdvm/internal/config"
)

// Category constants define the UI dropdown grouping order for board presets.
const (
	CategoryHSSimplexGPIO = "MMDVM_HS Simplex HATs (GPIO)"
	CategoryHSDuplex      = "MMDVM_HS Duplex HATs (GPIO & USB)"
	CategoryHSUSB         = "MMDVM_HS USB Sticks & Radios"
	CategoryAnalogMMDVM   = "Repeater-Builder & Analog MMDVM Boards"
	CategoryDVMEGA        = "DVMEGA Boards"
	CategoryCustomVirtual = "Custom / Virtual"
)

// Flash method constants describe how a board's microcontroller firmware is updated.
const (
	FlashSTM32GPIO = "stm32flash-gpio"
	FlashSTM32USB  = "stm32flash-usb"
	FlashDFU       = "dfu"
	FlashAVRDUDE   = "avrdude"
	FlashManual    = "manual"
)

// BoardPreset defines the authoritative Pi-Star / WPSD hardware parameters for
// a supported MMDVM, MMDVM_HS, ZUMspot, OpenGD77, Repeater-Builder, or DVMEGA board.
type BoardPreset struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Category         string   `json:"category"`
	Vendor           string   `json:"vendor"`
	Description      string   `json:"description"`
	Protocol         string   `json:"protocol"` // "uart" or "mock"
	Port             string   `json:"port"`
	Speed            int      `json:"speed"`
	Duplex           bool     `json:"duplex"`
	Slot1            bool     `json:"slot1"`
	Slot2            bool     `json:"slot2"`
	TXInvert         bool     `json:"tx_invert"`
	RXInvert         bool     `json:"rx_invert"`
	PTTInvert        bool     `json:"ptt_invert"`
	TXDelay          int      `json:"tx_delay"`
	RXLevel          float64  `json:"rx_level"`
	TXLevel          float64  `json:"tx_level"`
	DMRTXLevel       float64  `json:"dmr_tx_level"`
	RFLevel          float64  `json:"rf_level"`
	DMRDelay         int      `json:"dmr_delay"`
	TCXO             string   `json:"tcxo,omitempty"`
	FlashMethod      string   `json:"flash_method"` // "stm32flash-gpio", "stm32flash-usb", "dfu", "avrdude", "manual"
	Boot0Pin         int      `json:"boot0_pin,omitempty"`
	ResetPin         int      `json:"reset_pin,omitempty"`
	AutoSwapPolarity bool     `json:"auto_swap_polarity,omitempty"`
	FirmwareTarget   string   `json:"firmware_target,omitempty"`
	DefaultDisplay   string   `json:"default_display"`
	DetectPatterns   []string `json:"-"`
}

// ApplyOptions controls optional preservation behavior when applying a board preset.
type ApplyOptions struct {
	PreserveOffsets bool
	PreserveDisplay bool
}

var categoryOrder = []string{
	CategoryHSSimplexGPIO,
	CategoryHSDuplex,
	CategoryHSUSB,
	CategoryAnalogMMDVM,
	CategoryDVMEGA,
	CategoryCustomVirtual,
}

var boardPresets = []BoardPreset{
	// =========================================================================
	// MMDVM_HS Simplex HATs (GPIO)
	// =========================================================================
	{
		ID:               "mmdvmhshat",
		Name:             "MMDVM_HS_Hat (DB9MAT & DF2ET) for Pi (GPIO, 14.7456 MHz)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "DB9MAT & DF2ET",
		Description:      "Original open-source ADF7021 simplex MMDVM_HS HAT with 14.7456 MHz TCXO on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_hat",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"mmdvm_hs_hat", "hs_hat"},
	},
	{
		ID:               "mmdvmhshat12",
		Name:             "MMDVM_HS_Hat (12.288 MHz TCXO) for Pi (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "DB9MAT & DF2ET",
		Description:      "Simplex MMDVM_HS HAT equipped with a 12.288 MHz TCXO on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.288 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_hat_12mhz",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"mmdvm_hs_hat", "12.288"},
	},
	{
		ID:               "jumbospot",
		Name:             "JumboSpot / Generic STM32_DVM_PiHat Simplex (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "JumboSpot / Generic",
		Description:      "Widely available JumboSpot and generic ADF7021 simplex MMDVM_HS GPIO HATs with 0.96\" OLED.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_hat",
		DefaultDisplay:   "oled-ssd1306-096-rot",
		DetectPatterns:   []string{"jumbospot", "mmdvm_hs_hat"},
	},
	{
		ID:               "lshshatgpio",
		Name:             "LoneStar - MMDVM_HS_Hat Simplex for Pi (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "LoneStar Electronics",
		Description:      "LoneStar Electronics simplex MMDVM_HS Raspberry Pi HAT with 14.7456 MHz TCXO.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_hat",
		DefaultDisplay:   "oled-ssd1306-096-rot",
		DetectPatterns:   []string{"mmdvm_hs_hat", "lonestar"},
	},
	{
		ID:               "zumspotgpio",
		Name:             "ZUMspot - Raspberry Pi Hat (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "ZUM Radio",
		Description:      "ZUMspot RPi single-band simplex ADF7021 Raspberry Pi HAT.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "zumspot_rpi",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"zumspot_rpi", "zumspot"},
	},
	{
		ID:               "zumspotdualgpio",
		Name:             "ZUMspot - Dual Band Raspberry Pi Hat (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "ZUM Radio",
		Description:      "ZUMspot Dual-Band VHF/UHF simplex Raspberry Pi HAT.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "zumspot_rpi",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"zumspot_rpi_dual", "zumspot_dual_band", "zumspot_rpi"},
	},
	{
		ID:               "mmdvmhsdualbandgpio",
		Name:             "MMDVM_HS_Dual_Band Hat for Pi (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "MMDVM_HS Community",
		Description:      "VHF/UHF dual-band simplex MMDVM_HS HAT on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_hat",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"mmdvm_hs_dual_band", "hs_dual_band"},
	},
	{
		ID:               "sbhsdualbandgpio",
		Name:             "SkyBridge / BridgeCom Dual-Band Hat (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "BridgeCom Systems",
		Description:      "BridgeCom SkyBridge / SkyBridge Plus dual-band simplex hotspot HAT.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "skybridge",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"skybridge"},
	},
	{
		ID:               "genesyshat",
		Name:             "Genesys - MMDVM_HS_Hat Simplex (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "Genesys",
		Description:      "Genesys simplex MMDVM_HS Raspberry Pi HAT.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_hat",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"mmdvm_hs_hat", "genesys"},
	},
	{
		ID:               "mmdvmmdohat",
		Name:             "MDO - MMDVM_HS_Hat Simplex (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "MDO",
		Description:      "MDO simplex MMDVM_HS HAT on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_hat",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"mmdvm_hs_hat", "mdo"},
	},
	{
		ID:               "mmdvmvyehat",
		Name:             "VYE - MMDVM_HS_Hat Simplex (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "VYE",
		Description:      "VYE simplex MMDVM_HS HAT on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_hat",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"mmdvm_hs_hat", "vye"},
	},
	{
		ID:               "mnnano-spot",
		Name:             "MicroNode Nano-Spot (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "MicroNode",
		Description:      "MicroNode Nano-Spot integrated Raspberry Pi simplex ADF7021 hotspot.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "nano_hotspot",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"nano_hotspot", "nanospot", "nano-spot"},
	},
	{
		ID:               "nanodv",
		Name:             "NanoDV NPi / Pi Hat (GPIO)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "NanoDV",
		Description:      "NanoDV NPi / Raspberry Pi GPIO simplex MMDVM_HS HAT.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "nanodv",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"nanodv"},
	},
	{
		ID:               "mmdvmhshatambe",
		Name:             "MMDVM_HS_Hat + AMBE (SC16IS752 /dev/ttySC0)",
		Category:         CategoryHSSimplexGPIO,
		Vendor:           "DB9MAT & DF2ET",
		Description:      "Simplex MMDVM_HS HAT paired with an AMBE3000 board routed through an SC16IS752 bridge UART (/dev/ttySC0).",
		Protocol:         "uart",
		Port:             "/dev/ttySC0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_hat",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"mmdvm_hs_hat", "hs_hat"},
	},

	// =========================================================================
	// MMDVM_HS Duplex HATs (GPIO & USB)
	// =========================================================================
	{
		ID:               "lshsdualhatgpio",
		Name:             "LoneStar - MMDVM_HS_Dual_Hat Duplex for Pi (GPIO)",
		Category:         CategoryHSDuplex,
		Vendor:           "LoneStar Electronics",
		Description:      "LoneStar Electronics full-duplex dual-ADF7021 MMDVM_HS HAT supporting simultaneous DMR TS1 + TS2.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_dual_hat",
		DefaultDisplay:   "oled-ssd1306-096-rot",
		DetectPatterns:   []string{"mmdvm_hs_dual_hat", "hs_dual_hat"},
	},
	{
		ID:               "mmdvmhsdualhatgpio",
		Name:             "MMDVM_HS_Dual_Hat (14.7456 MHz) for Pi (GPIO)",
		Category:         CategoryHSDuplex,
		Vendor:           "DB9MAT / Generic",
		Description:      "Full-duplex dual-ADF7021 MMDVM_HS HAT (14.7456 MHz TCXO) on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_dual_hat",
		DefaultDisplay:   "oled-ssd1306-096-rot",
		DetectPatterns:   []string{"mmdvm_hs_dual_hat", "hs_dual_hat"},
	},
	{
		ID:               "mmdvmhsdualhat12",
		Name:             "MMDVM_HS_Dual_Hat (12.288 MHz TCXO) for Pi (GPIO)",
		Category:         CategoryHSDuplex,
		Vendor:           "DB9MAT / Generic",
		Description:      "Full-duplex dual-ADF7021 MMDVM_HS HAT equipped with a 12.288 MHz TCXO on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.288 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_dual_hat_12mhz",
		DefaultDisplay:   "oled-ssd1306-096-rot",
		DetectPatterns:   []string{"mmdvm_hs_dual_hat", "12.288"},
	},
	{
		ID:               "zumspotduplexgpio",
		Name:             "ZUMspot - Duplex Raspberry Pi Hat (GPIO)",
		Category:         CategoryHSDuplex,
		Vendor:           "ZUM Radio",
		Description:      "ZUMspot full-duplex dual-transceiver Raspberry Pi HAT supporting TS1 + TS2.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "zumspot_duplex",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"zumspot_duplex", "zumspot_rpi_duplex"},
	},
	{
		ID:               "genesysdualhat",
		Name:             "Genesys - MMDVM_HS_Dual_Hat Duplex (GPIO)",
		Category:         CategoryHSDuplex,
		Vendor:           "Genesys",
		Description:      "Genesys full-duplex dual-ADF7021 MMDVM_HS HAT on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_dual_hat",
		DefaultDisplay:   "oled-ssd1306-096-rot",
		DetectPatterns:   []string{"mmdvm_hs_dual_hat", "genesys"},
	},
	{
		ID:               "mmdvmvyehatdual",
		Name:             "VYE - MMDVM_HS_Dual_Hat Duplex (GPIO)",
		Category:         CategoryHSDuplex,
		Vendor:           "VYE",
		Description:      "VYE full-duplex dual-ADF7021 MMDVM_HS HAT on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_dual_hat",
		DefaultDisplay:   "oled-ssd1306-096-rot",
		DetectPatterns:   []string{"mmdvm_hs_dual_hat", "vye"},
	},
	{
		ID:               "mmdvmrpthat",
		Name:             "MMDVM Repeater Hat Duplex (GPIO)",
		Category:         CategoryHSDuplex,
		Vendor:           "MMDVM_HS Community",
		Description:      "Duplex MMDVM_HS repeater HAT for Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "14.7456 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		FirmwareTarget:   "hs_dual_hat",
		DefaultDisplay:   "oled-ssd1306-096",
		DetectPatterns:   []string{"mmdvm_hs_dual_hat", "mmdvm_rpt"},
	},
	{
		ID:             "mmdvmhsdualhatusb",
		Name:           "MMDVM_HS_Dual_Hat (USB /dev/ttyACM0)",
		Category:       CategoryHSDuplex,
		Vendor:         "DB9MAT / Generic",
		Description:    "Full-duplex dual-ADF7021 MMDVM_HS board connected over USB CDC serial (/dev/ttyACM0).",
		Protocol:       "uart",
		Port:           "/dev/ttyACM0",
		Speed:          115200,
		Duplex:         true,
		Slot1:          true,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		TCXO:           "14.7456 MHz",
		FlashMethod:    FlashSTM32USB,
		FirmwareTarget: "hs_dual_hat",
		DefaultDisplay: "none",
		DetectPatterns: []string{"mmdvm_hs_dual_hat"},
	},

	// =========================================================================
	// MMDVM_HS USB Sticks & Radios
	// =========================================================================
	{
		ID:             "zumspotusb",
		Name:           "ZUMspot - USB Modem (/dev/ttyACM0)",
		Category:       CategoryHSUSB,
		Vendor:         "ZUM Radio",
		Description:    "ZUMspot USB simplex ADF7021 stick connected on /dev/ttyACM0.",
		Protocol:       "uart",
		Port:           "/dev/ttyACM0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		TCXO:           "14.7456 MHz",
		FlashMethod:    FlashDFU,
		FirmwareTarget: "zumspot_usb",
		DefaultDisplay: "none",
		DetectPatterns: []string{"zumspot_usb", "zumspot"},
	},
	{
		ID:             "zumspotlibre",
		Name:           "ZUMspot - Libre Kit / Generic USB (/dev/ttyACM0)",
		Category:       CategoryHSUSB,
		Vendor:         "ZUM Radio / Community",
		Description:    "ZUMspot Libre Kit and compatible generic USB MMDVM_HS dongles.",
		Protocol:       "uart",
		Port:           "/dev/ttyACM0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		TCXO:           "14.7456 MHz",
		FlashMethod:    FlashDFU,
		FirmwareTarget: "zumspot_libre",
		DefaultDisplay: "none",
		DetectPatterns: []string{"zumspot_libre", "libre_kit"},
	},
	{
		ID:             "lsusb",
		Name:           "LoneStar - USB MMDVM_HS (/dev/ttyACM0)",
		Category:       CategoryHSUSB,
		Vendor:         "LoneStar Electronics",
		Description:    "LoneStar Electronics USB simplex MMDVM_HS modem stick.",
		Protocol:       "uart",
		Port:           "/dev/ttyACM0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		TCXO:           "14.7456 MHz",
		FlashMethod:    FlashDFU,
		FirmwareTarget: "zumspot_usb",
		DefaultDisplay: "none",
		DetectPatterns: []string{"zumspot_usb", "lonestar"},
	},
	{
		ID:             "zumradiopiusb",
		Name:           "ZUM Radio MMDVM-Pi (USB /dev/ttyACM0)",
		Category:       CategoryHSUSB,
		Vendor:         "ZUM Radio",
		Description:    "ZUM Radio MMDVM-Pi board connected via USB serial (/dev/ttyACM0).",
		Protocol:       "uart",
		Port:           "/dev/ttyACM0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		TCXO:           "14.7456 MHz",
		FlashMethod:    FlashDFU,
		DefaultDisplay: "none",
		DetectPatterns: []string{"zumradio", "mmdvm-pi"},
	},
	{
		ID:             "nanodvusb",
		Name:           "NanoDV USB (/dev/ttyACM0)",
		Category:       CategoryHSUSB,
		Vendor:         "NanoDV",
		Description:    "NanoDV USB simplex MMDVM_HS stick on /dev/ttyACM0.",
		Protocol:       "uart",
		Port:           "/dev/ttyACM0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		TCXO:           "14.7456 MHz",
		FlashMethod:    FlashDFU,
		FirmwareTarget: "nanodv_usb",
		DefaultDisplay: "none",
		DetectPatterns: []string{"nanodv"},
	},
	{
		ID:             "opengd77",
		Name:           "OpenGD77 / OpenDM1801 / OpenMD9600 Hotspot (USB /dev/ttyACM0)",
		Category:       CategoryHSUSB,
		Vendor:         "OpenGD77 Community",
		Description:    "OpenGD77, OpenDM1801, OpenRD5R, OpenUV380, or OpenMD9600 handheld/mobile radio in USB MMDVM hotspot mode.",
		Protocol:       "uart",
		Port:           "/dev/ttyACM0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashManual,
		DefaultDisplay: "none",
		DetectPatterns: []string{"opengd77", "opendm1801", "openmd9600", "openrd5r", "openuv380"},
	},

	// =========================================================================
	// Repeater-Builder & Analog MMDVM Boards
	// =========================================================================
	{
		ID:               "rptrbldrv1v2",
		Name:             "STM32-DVM / MMDVM_HS - Repeater-Builder PiHat v1/v2 Simplex (GPIO 115200)",
		Category:         CategoryAnalogMMDVM,
		Vendor:           "Repeater-Builder",
		Description:      "Repeater-Builder STM32-DVM PiHat v1/v2 configured for simplex radio operation at 115200 baud.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.000 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		DefaultDisplay:   "none",
		DetectPatterns:   []string{"mmdvm", "stm32-dvm"},
	},
	{
		ID:               "rptrbldrv1v2dup",
		Name:             "STM32-DVM - Repeater-Builder PiHat v1/v2 Duplex (GPIO 115200)",
		Category:         CategoryAnalogMMDVM,
		Vendor:           "Repeater-Builder",
		Description:      "Repeater-Builder STM32-DVM PiHat v1/v2 configured for full-duplex repeater operation at 115200 baud.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.000 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		DefaultDisplay:   "none",
		DetectPatterns:   []string{"mmdvm", "stm32-dvm"},
	},
	{
		ID:               "rptrbldrv3v4v5",
		Name:             "STM32-DVM - Repeater-Builder PiHat v3/v4/v5 Simplex (GPIO 115200)",
		Category:         CategoryAnalogMMDVM,
		Vendor:           "Repeater-Builder",
		Description:      "Repeater-Builder STM32-DVM PiHat v3/v4/v5 configured for simplex operation at 115200 baud.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.000 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		DefaultDisplay:   "none",
		DetectPatterns:   []string{"mmdvm", "stm32-dvm"},
	},
	{
		ID:               "rptrbldrv3v4v5dup",
		Name:             "STM32-DVM - Repeater-Builder PiHat v3/v4/v5 Duplex (GPIO 115200)",
		Category:         CategoryAnalogMMDVM,
		Vendor:           "Repeater-Builder",
		Description:      "Repeater-Builder STM32-DVM PiHat v3/v4/v5 configured for full-duplex repeater operation at 115200 baud.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.000 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		DefaultDisplay:   "none",
		DetectPatterns:   []string{"mmdvm", "stm32-dvm"},
	},
	{
		ID:               "rptrbldrv3v4v5hs",
		Name:             "STM32-DVM - Repeater-Builder PiHat v3/v4/v5 High-Speed Simplex (GPIO 460800)",
		Category:         CategoryAnalogMMDVM,
		Vendor:           "Repeater-Builder",
		Description:      "Repeater-Builder STM32-DVM PiHat v3/v4/v5 simplex running high-speed MMDVM firmware at 460800 baud.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            460800,
		Duplex:           false,
		Slot1:            false,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.000 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		DefaultDisplay:   "none",
		DetectPatterns:   []string{"mmdvm", "stm32-dvm"},
	},
	{
		ID:               "rptrbldrv3v4v5hsdup",
		Name:             "STM32-DVM - Repeater-Builder PiHat v3/v4/v5 High-Speed Duplex (GPIO 460800)",
		Category:         CategoryAnalogMMDVM,
		Vendor:           "Repeater-Builder",
		Description:      "Repeater-Builder STM32-DVM PiHat v3/v4/v5 full-duplex repeater running high-speed MMDVM firmware at 460800 baud.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            460800,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.000 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		DefaultDisplay:   "none",
		DetectPatterns:   []string{"mmdvm", "stm32-dvm"},
	},
	{
		ID:               "stm32dvm",
		Name:             "STM32-DVM / MMDVM PiHat (GPIO /dev/ttyAMA0)",
		Category:         CategoryAnalogMMDVM,
		Vendor:           "Repeater-Builder / Generic",
		Description:      "Standard STM32-DVM or analog MMDVM repeater controller PiHat on /dev/ttyAMA0.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.000 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		DefaultDisplay:   "none",
		DetectPatterns:   []string{"mmdvm", "stm32-dvm"},
	},
	{
		ID:             "stm32usb",
		Name:           "STM32-DVM / MMDVM USB (/dev/ttyUSB0)",
		Category:       CategoryAnalogMMDVM,
		Vendor:         "Repeater-Builder / Generic",
		Description:    "STM32-DVM or analog MMDVM board connected via USB-to-serial adapter (/dev/ttyUSB0).",
		Protocol:       "uart",
		Port:           "/dev/ttyUSB0",
		Speed:          115200,
		Duplex:         true,
		Slot1:          true,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		TCXO:           "12.000 MHz",
		FlashMethod:    FlashSTM32USB,
		DefaultDisplay: "none",
		DetectPatterns: []string{"mmdvm", "stm32-dvm"},
	},
	{
		ID:               "f4mgpio",
		Name:             "MMDVM-F4M / STM32F4 PiHat (GPIO /dev/ttyAMA0)",
		Category:         CategoryAnalogMMDVM,
		Vendor:           "MMDVM Community",
		Description:      "STM32F4-based MMDVM-F4M repeater controller PiHat on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.000 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		DefaultDisplay:   "none",
		DetectPatterns:   []string{"f4m", "mmdvm"},
	},
	{
		ID:             "f4mf7m",
		Name:           "MMDVM-F4M / F7M (USB /dev/ttyUSB0)",
		Category:       CategoryAnalogMMDVM,
		Vendor:         "MMDVM Community",
		Description:    "STM32F4/F7-based MMDVM-F4M or F7M repeater board connected via USB (/dev/ttyUSB0).",
		Protocol:       "uart",
		Port:           "/dev/ttyUSB0",
		Speed:          115200,
		Duplex:         true,
		Slot1:          true,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		TCXO:           "12.000 MHz",
		FlashMethod:    FlashSTM32USB,
		DefaultDisplay: "none",
		DetectPatterns: []string{"f4m", "f7m", "mmdvm"},
	},
	{
		ID:               "zumradiopigpio",
		Name:             "ZUM Radio MMDVM-Pi (GPIO /dev/ttyAMA0)",
		Category:         CategoryAnalogMMDVM,
		Vendor:           "ZUM Radio",
		Description:      "ZUM Radio MMDVM-Pi analog transceiver interface board on Raspberry Pi GPIO UART.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.000 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		DefaultDisplay:   "none",
		DetectPatterns:   []string{"zumradio", "mmdvm-pi", "mmdvm"},
	},
	{
		ID:             "zum",
		Name:           "ZUM Radio v1.0 / Arduino Due MMDVM (USB /dev/ttyACM0)",
		Category:       CategoryAnalogMMDVM,
		Vendor:         "ZUM Radio / Arduino",
		Description:    "Classic ZUM Radio v1.0 shield or Arduino Due MMDVM modem connected on /dev/ttyACM0.",
		Protocol:       "uart",
		Port:           "/dev/ttyACM0",
		Speed:          115200,
		Duplex:         true,
		Slot1:          true,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashManual,
		DefaultDisplay: "none",
		DetectPatterns: []string{"mmdvm", "due", "zum"},
	},
	{
		ID:             "mnnano-teensy",
		Name:           "MicroNode Teensy MMDVM (USB /dev/ttyUSB0)",
		Category:       CategoryAnalogMMDVM,
		Vendor:         "MicroNode",
		Description:    "MicroNode Teensy-based analog MMDVM modem over USB serial.",
		Protocol:       "uart",
		Port:           "/dev/ttyUSB0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashManual,
		DefaultDisplay: "none",
		DetectPatterns: []string{"teensy", "mmdvm"},
	},
	{
		ID:               "bi7jta",
		Name:             "BI7JTA MMDVM Repeater Board (GPIO /dev/ttyAMA0)",
		Category:         CategoryAnalogMMDVM,
		Vendor:           "BI7JTA",
		Description:      "BI7JTA STM32 MMDVM duplex repeater interface HAT for Motorola/Kenwood/Yaesu radios.",
		Protocol:         "uart",
		Port:             "/dev/ttyAMA0",
		Speed:            115200,
		Duplex:           true,
		Slot1:            true,
		Slot2:            true,
		TXInvert:         true,
		RXInvert:         false,
		PTTInvert:        false,
		TXDelay:          100,
		RXLevel:          50,
		TXLevel:          50,
		DMRTXLevel:       50,
		RFLevel:          100,
		DMRDelay:         0,
		TCXO:             "12.000 MHz",
		FlashMethod:      FlashSTM32GPIO,
		Boot0Pin:         20,
		ResetPin:         21,
		AutoSwapPolarity: true,
		DefaultDisplay:   "none",
		DetectPatterns:   []string{"bi7jta", "mmdvm"},
	},

	// =========================================================================
	// DVMEGA Boards
	// =========================================================================
	{
		ID:             "dvmpis",
		Name:           "DVMEGA - Raspberry Pi Single Band (GPIO /dev/ttyAMA0)",
		Category:       CategoryDVMEGA,
		Vendor:         "DVMEGA",
		Description:    "DVMEGA single-band (UHF) Raspberry Pi radio module on GPIO UART.",
		Protocol:       "uart",
		Port:           "/dev/ttyAMA0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashAVRDUDE,
		DefaultDisplay: "none",
		DetectPatterns: []string{"dvmega"},
	},
	{
		ID:             "dvmpid",
		Name:           "DVMEGA - Raspberry Pi Dual Band (GPIO /dev/ttyAMA0)",
		Category:       CategoryDVMEGA,
		Vendor:         "DVMEGA",
		Description:    "DVMEGA dual-band (VHF/UHF) Raspberry Pi radio module on GPIO UART.",
		Protocol:       "uart",
		Port:           "/dev/ttyAMA0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashAVRDUDE,
		DefaultDisplay: "none",
		DetectPatterns: []string{"dvmega"},
	},
	{
		ID:             "dvmuadu",
		Name:           "DVMEGA - USB / Arduino (FTDI /dev/ttyUSB0)",
		Category:       CategoryDVMEGA,
		Vendor:         "DVMEGA",
		Description:    "DVMEGA module mounted on an FTDI USB/Arduino adapter (/dev/ttyUSB0).",
		Protocol:       "uart",
		Port:           "/dev/ttyUSB0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashAVRDUDE,
		DefaultDisplay: "none",
		DetectPatterns: []string{"dvmega"},
	},
	{
		ID:             "dvmuada",
		Name:           "DVMEGA - USB / Arduino (/dev/ttyACM0)",
		Category:       CategoryDVMEGA,
		Vendor:         "DVMEGA",
		Description:    "DVMEGA module mounted on an Arduino Uno/Mega USB CDC interface (/dev/ttyACM0).",
		Protocol:       "uart",
		Port:           "/dev/ttyACM0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashAVRDUDE,
		DefaultDisplay: "none",
		DetectPatterns: []string{"dvmega"},
	},
	{
		ID:             "dvmbss",
		Name:           "DVMEGA - Bluestack Single Band (/dev/ttyUSB0)",
		Category:       CategoryDVMEGA,
		Vendor:         "DVMEGA",
		Description:    "DVMEGA single-band radio mounted on a Bluestack Micro+ USB interface.",
		Protocol:       "uart",
		Port:           "/dev/ttyUSB0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashAVRDUDE,
		DefaultDisplay: "none",
		DetectPatterns: []string{"dvmega"},
	},
	{
		ID:             "dvmbsd",
		Name:           "DVMEGA - Bluestack Dual Band (/dev/ttyUSB0)",
		Category:       CategoryDVMEGA,
		Vendor:         "DVMEGA",
		Description:    "DVMEGA dual-band radio mounted on a Bluestack Micro+ USB interface.",
		Protocol:       "uart",
		Port:           "/dev/ttyUSB0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashAVRDUDE,
		DefaultDisplay: "none",
		DetectPatterns: []string{"dvmega"},
	},
	{
		ID:             "dvmpicast",
		Name:           "DVMEGA - Cast (GPIO /dev/ttyAMA0)",
		Category:       CategoryDVMEGA,
		Vendor:         "DVMEGA",
		Description:    "DVMEGA Cast multimode desktop radio connected on GPIO UART (/dev/ttyAMA0).",
		Protocol:       "uart",
		Port:           "/dev/ttyAMA0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashAVRDUDE,
		DefaultDisplay: "none",
		DetectPatterns: []string{"dvmega"},
	},
	{
		ID:             "dvmpicasths",
		Name:           "DVMEGA - Cast Hotspot (/dev/ttyS2)",
		Category:       CategoryDVMEGA,
		Vendor:         "DVMEGA",
		Description:    "DVMEGA Cast internal single-band hotspot module on /dev/ttyS2.",
		Protocol:       "uart",
		Port:           "/dev/ttyS2",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashAVRDUDE,
		DefaultDisplay: "none",
		DetectPatterns: []string{"dvmega"},
	},
	{
		ID:             "dvmpicasthd",
		Name:           "DVMEGA - Cast Dual (/dev/ttyS2)",
		Category:       CategoryDVMEGA,
		Vendor:         "DVMEGA",
		Description:    "DVMEGA Cast internal dual-band hotspot module on /dev/ttyS2.",
		Protocol:       "uart",
		Port:           "/dev/ttyS2",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashAVRDUDE,
		DefaultDisplay: "none",
		DetectPatterns: []string{"dvmega"},
	},

	// =========================================================================
	// Custom / Virtual
	// =========================================================================
	{
		ID:             "custom",
		Name:           "Custom / Manual Modem Configuration",
		Category:       CategoryCustomVirtual,
		Vendor:         "Custom",
		Description:    "Preserves all manual serial port, baud rate, polarity, level, slot, and display settings.",
		Protocol:       "uart",
		Port:           "/dev/ttyAMA0",
		Speed:          115200,
		Duplex:         false,
		Slot1:          false,
		Slot2:          true,
		TXInvert:       true,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashManual,
		DefaultDisplay: "none",
	},
	{
		ID:             "mock",
		Name:           "Virtual Mock Modem (No Hardware / Dev Mode)",
		Category:       CategoryCustomVirtual,
		Vendor:         "MonsDVM",
		Description:    "Built-in software-emulated full-duplex MMDVM_HS_Dual_Hat modem with virtual OLED mirror for development and testing.",
		Protocol:       "mock",
		Port:           "mock",
		Speed:          115200,
		Duplex:         true,
		Slot1:          true,
		Slot2:          true,
		TXInvert:       false,
		RXInvert:       false,
		PTTInvert:      false,
		TXDelay:        100,
		RXLevel:        50,
		TXLevel:        50,
		DMRTXLevel:     50,
		RFLevel:        100,
		DMRDelay:       0,
		FlashMethod:    FlashManual,
		DefaultDisplay: "oled-ssd1306-096",
		DetectPatterns: []string{"mock"},
	},
}

var boardByID map[string]int

var boardAliases = map[string]string{
	"mmdvm_hs_hat":           "mmdvmhshat",
	"hs_hat":                 "mmdvmhshat",
	"hs_hat_14mhz":           "mmdvmhshat",
	"hs_hat_12mhz":           "mmdvmhshat12",
	"mmdvm_hs_hat_12mhz":     "mmdvmhshat12",
	"mmdvm_hs_hat_ambe":      "mmdvmhshatambe",
	"mmdvm_hs_dual_hat":      "mmdvmhsdualhatgpio",
	"hs_dual_hat":            "mmdvmhsdualhatgpio",
	"hs_dual_hat_12mhz":      "mmdvmhsdualhat12",
	"mmdvm_hs_dual_hat_12":   "mmdvmhsdualhat12",
	"mmdvm_hs_dual_hat_usb":  "mmdvmhsdualhatusb",
	"lonestar":               "lshsdualhatgpio",
	"lonestar_dual":          "lshsdualhatgpio",
	"lonestar_simplex":       "lshshatgpio",
	"lonestar_usb":           "lsusb",
	"zumspot":                "zumspotgpio",
	"zumspot_rpi":            "zumspotgpio",
	"zumspot_rpi_dual":       "zumspotdualgpio",
	"zumspot_duplex":         "zumspotduplexgpio",
	"zumspot_usb":            "zumspotusb",
	"zumspot_libre":          "zumspotlibre",
	"skybridge":              "sbhsdualbandgpio",
	"nano_hotspot":           "mnnano-spot",
	"nanospot":               "mnnano-spot",
	"nanodv_usb":             "nanodvusb",
	"opendm1801":             "opengd77",
	"openmd9600":             "opengd77",
	"openrd5r":               "opengd77",
	"opengd77hs":             "opengd77",
	"rptrbldr":               "rptrbldrv3v4v5dup",
	"rptrbldr_hs":            "rptrbldrv3v4v5hsdup",
	"stm32_dvm":              "stm32dvm",
	"stm32dvm_gpio":          "stm32dvm",
	"stm32dvm_usb":           "stm32usb",
	"dvmega":                 "dvmpid",
	"dvmega_pi":              "dvmpid",
	"dvmega_usb":             "dvmuadu",
	"manual":                 "custom",
	"virtual":                "mock",
}

func init() {
	boardByID = make(map[string]int, len(boardPresets))
	for i, p := range boardPresets {
		boardByID[strings.ToLower(p.ID)] = i
	}
	initDisplayIndex()
}

func clonePreset(p BoardPreset) BoardPreset {
	if len(p.DetectPatterns) > 0 {
		cp := make([]string, len(p.DetectPatterns))
		copy(cp, p.DetectPatterns)
		p.DetectPatterns = cp
	}
	return p
}

// All returns a copy of all board presets in UI display order.
func All() []BoardPreset {
	out := make([]BoardPreset, len(boardPresets))
	for i, p := range boardPresets {
		out[i] = clonePreset(p)
	}
	return out
}

// Categories returns the ordered list of UI dropdown category names.
func Categories() []string {
	out := make([]string, len(categoryOrder))
	copy(out, categoryOrder)
	return out
}

// ByID looks up a board preset by its Pi-Star/WPSD ID or alias (case-insensitive).
func ByID(id string) (BoardPreset, bool) {
	key := strings.ToLower(strings.TrimSpace(id))
	if key == "" {
		return BoardPreset{}, false
	}
	if canonical, ok := boardAliases[key]; ok {
		key = canonical
	}
	idx, ok := boardByID[key]
	if !ok {
		return BoardPreset{}, false
	}
	return clonePreset(boardPresets[idx]), true
}

// MatchFirmware maps a real MMDVM CMD_GET_VERSION firmware description, serial
// port path, and UART baud rate to the best matching BoardPreset.
func MatchFirmware(description, port string, speed int) (BoardPreset, bool) {
	desc := strings.TrimSpace(description)
	lower := strings.ToLower(desc)
	portLower := strings.ToLower(strings.TrimSpace(port))

	if lower == "" {
		if portLower == "mock" {
			return ByID("mock")
		}
		return BoardPreset{}, false
	}

	isACM := strings.Contains(portLower, "ttyacm") || strings.Contains(portLower, "cu.usbmodem")
	isUSB := strings.Contains(portLower, "ttyusb") || strings.Contains(portLower, "cu.usbserial")
	isSC := strings.Contains(portLower, "ttysc")
	isS2 := strings.Contains(portLower, "ttys2")
	is12MHz := strings.Contains(lower, "12.288") || strings.Contains(lower, "12288") || strings.Contains(lower, "12mhz")
	isDuplex := strings.Contains(lower, "duplex") || strings.Contains(lower, "dual_hat") || strings.Contains(lower, "dualhat") || strings.Contains(lower, "dual hat")

	switch {
	// Virtual / Mock modem
	case strings.Contains(lower, "mock") || portLower == "mock":
		return ByID("mock")

	// OpenGD77 family radios in hotspot mode
	case strings.Contains(lower, "opengd77") ||
		strings.Contains(lower, "opendm1801") ||
		strings.Contains(lower, "openmd9600") ||
		strings.Contains(lower, "openrd5r") ||
		strings.Contains(lower, "openrt84") ||
		strings.Contains(lower, "openuv380") ||
		strings.Contains(lower, "openmd2017"):
		return ByID("opengd77")

	// SkyBridge / BridgeCom
	case strings.Contains(lower, "skybridge"):
		return ByID("sbhsdualbandgpio")

	// MicroNode Nano-Spot
	case strings.Contains(lower, "nano_hotspot") ||
		strings.Contains(lower, "nanohotspot") ||
		strings.Contains(lower, "nano-spot") ||
		strings.Contains(lower, "nanospot"):
		return ByID("mnnano-spot")

	// NanoDV (USB vs GPIO)
	case strings.Contains(lower, "nanodv"):
		if isACM || isUSB || strings.Contains(lower, "usb") {
			return ByID("nanodvusb")
		}
		return ByID("nanodv")

	// ZUMspot family
	case strings.Contains(lower, "zumspot"):
		if strings.Contains(lower, "libre") {
			return ByID("zumspotlibre")
		}
		if isDuplex {
			return ByID("zumspotduplexgpio")
		}
		if strings.Contains(lower, "usb") || isACM || isUSB {
			return ByID("zumspotusb")
		}
		if strings.Contains(lower, "dual_band") || strings.Contains(lower, "dualband") {
			return ByID("zumspotdualgpio")
		}
		return ByID("zumspotgpio")

	// ZUM Radio MMDVM-Pi
	case strings.Contains(lower, "zumradio") || strings.Contains(lower, "zum_radio") || strings.Contains(lower, "mmdvm-pi"):
		if isACM || isUSB || strings.Contains(lower, "usb") {
			return ByID("zumradiopiusb")
		}
		return ByID("zumradiopigpio")

	// MMDVM_HS Dual Hat (check before generic MMDVM_HS_Hat!)
	case strings.Contains(lower, "mmdvm_hs_dual_hat") ||
		strings.Contains(lower, "hs_dual_hat") ||
		(strings.Contains(lower, "mmdvm_hs") && isDuplex):
		if isACM || isUSB || strings.Contains(lower, "usb") {
			return ByID("mmdvmhsdualhatusb")
		}
		if is12MHz {
			return ByID("mmdvmhsdualhat12")
		}
		return ByID("mmdvmhsdualhatgpio")

	// MMDVM_HS Dual Band (simplex VHF/UHF HAT)
	case strings.Contains(lower, "mmdvm_hs_dual_band") || strings.Contains(lower, "hs_dual_band"):
		return ByID("mmdvmhsdualbandgpio")

	// MMDVM_HS Simplex HAT / JumboSpot
	case strings.Contains(lower, "mmdvm_hs_hat") ||
		strings.Contains(lower, "mmdvm_hs") ||
		strings.Contains(lower, "hs_hat") ||
		strings.Contains(lower, "jumbospot"):
		if isSC {
			return ByID("mmdvmhshatambe")
		}
		if isACM || isUSB {
			return ByID("zumspotusb")
		}
		if is12MHz {
			return ByID("mmdvmhshat12")
		}
		return ByID("mmdvmhshat")

	// DVMEGA boards
	case strings.Contains(lower, "dvmega"):
		if isS2 {
			return ByID("dvmpicasthd")
		}
		if isUSB {
			return ByID("dvmuadu")
		}
		if isACM {
			return ByID("dvmuada")
		}
		return ByID("dvmpid")

	// Classic / Analog MMDVM boards (Repeater-Builder, STM32-DVM, F4M/F7M, BI7JTA, Teensy, Due/ZUM)
	case strings.Contains(lower, "mmdvm"):
		if strings.Contains(lower, "f4m") || strings.Contains(lower, "f7m") {
			if isUSB || isACM {
				return ByID("f4mf7m")
			}
			return ByID("f4mgpio")
		}
		if strings.Contains(lower, "teensy") {
			return ByID("mnnano-teensy")
		}
		if strings.Contains(lower, "bi7jta") {
			return ByID("bi7jta")
		}
		if speed >= 460800 {
			return ByID("rptrbldrv3v4v5hsdup")
		}
		if isUSB {
			return ByID("stm32usb")
		}
		if isACM {
			return ByID("zum")
		}
		return ByID("stm32dvm")
	}

	return BoardPreset{}, false
}

// MatchFirmwarePreserving matches firmware like MatchFirmware, but if currentID
// is already configured to an equivalent vendor preset for the same detected
// hardware family, duplex mode, port, and TCXO/firmware target (for example
// keeping "lshsdualhatgpio" when an "MMDVM_HS_Dual_Hat" firmware responds on
// /dev/ttyAMA0), it preserves currentID.
func MatchFirmwarePreserving(currentID, description, port string, speed int) (BoardPreset, bool) {
	detected, ok := MatchFirmware(description, port, speed)
	if !ok {
		return BoardPreset{}, false
	}
	cur, curOK := ByID(currentID)
	if !curOK || cur.ID == "custom" || cur.ID == "mock" {
		return detected, true
	}
	if cur.ID == detected.ID {
		return cur, true
	}
	if cur.Duplex == detected.Duplex &&
		cur.Port == detected.Port &&
		cur.Speed == detected.Speed &&
		cur.TCXO == detected.TCXO &&
		cur.FirmwareTarget != "" &&
		cur.FirmwareTarget == detected.FirmwareTarget {
		return cur, true
	}
	return detected, true
}

// ApplyPreset applies the named board preset (and its associated default
// display preset) to cfg. If preserveOffsets is false, Modem.RXOffset and
// Modem.TXOffset are reset to 0.
func ApplyPreset(cfg *config.Config, id string, preserveOffsets bool) (BoardPreset, error) {
	return ApplyPresetWithOptions(cfg, id, ApplyOptions{
		PreserveOffsets: preserveOffsets,
		PreserveDisplay: false,
	})
}

// ApplyPresetWithOptions applies the named board preset to cfg with explicit
// control over whether calibration offsets and display settings are preserved.
// For id == "custom", only cfg.Modem.Hardware is updated without overwriting
// any manual fields.
func ApplyPresetWithOptions(cfg *config.Config, id string, opts ApplyOptions) (BoardPreset, error) {
	if cfg == nil {
		return BoardPreset{}, errors.New("config is nil")
	}
	p, ok := ByID(id)
	if !ok {
		return BoardPreset{}, fmt.Errorf("unknown hardware preset %q", id)
	}

	if p.ID == "custom" {
		cfg.Modem.Hardware = "custom"
		return p, nil
	}

	cfg.Modem.Hardware = p.ID
	cfg.Modem.Protocol = p.Protocol
	cfg.Modem.Port = p.Port
	cfg.Modem.Speed = p.Speed
	cfg.Modem.TXInvert = p.TXInvert
	cfg.Modem.RXInvert = p.RXInvert
	cfg.Modem.PTTInvert = p.PTTInvert
	cfg.Modem.TXDelay = p.TXDelay
	cfg.Modem.RXLevel = p.RXLevel
	cfg.Modem.TXLevel = p.TXLevel
	cfg.Modem.DMRTXLevel = p.DMRTXLevel
	cfg.Modem.RFLevel = p.RFLevel
	cfg.Modem.DMRDelay = p.DMRDelay

	if !opts.PreserveOffsets {
		cfg.Modem.RXOffset = 0
		cfg.Modem.TXOffset = 0
	}

	cfg.General.Duplex = p.Duplex
	cfg.DMR.Slot1 = p.Slot1
	cfg.DMR.Slot2 = p.Slot2

	if !p.Duplex && cfg.Info.RXFrequency > 0 && cfg.Info.TXFrequency != cfg.Info.RXFrequency {
		cfg.Info.TXFrequency = cfg.Info.RXFrequency
	}

	if p.Boot0Pin > 0 {
		cfg.Flasher.Boot0Pin = p.Boot0Pin
		cfg.Flasher.ResetPin = p.ResetPin
		cfg.Flasher.AutoSwapPolarity = p.AutoSwapPolarity
	}

	if !opts.PreserveDisplay && p.DefaultDisplay != "" {
		if _, err := ApplyDisplayPreset(cfg, p.DefaultDisplay); err != nil {
			return BoardPreset{}, err
		}
	}

	return p, nil
}

package flasher

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const defaultSysfsGPIODir = "/sys/class/gpio"

// DetectGPIOBase inspects sysfsDir (typically /sys/class/gpio) for gpiochip*
// entries to determine the Linux GPIO base offset for Raspberry Pi SoC GPIO
// controllers. On older kernels this is 0; on Linux 6.6+ (e.g. Raspberry Pi
// Zero W / Alpine Linux) the BCM2835 gpiochip base is typically 512.
//
// If sysfsDir does not exist or cannot be inspected (e.g. on macOS), it returns 0.
func DetectGPIOBase(sysfsDir string) int {
	if sysfsDir == "" {
		sysfsDir = defaultSysfsGPIODir
	}
	entries, err := os.ReadDir(sysfsDir)
	if err != nil {
		return 0
	}

	fallbackBase := -1
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "gpiochip") {
			continue
		}
		chipDir := filepath.Join(sysfsDir, name)
		baseBytes, err := os.ReadFile(filepath.Join(chipDir, "base"))
		if err != nil {
			continue
		}
		base, err := strconv.Atoi(strings.TrimSpace(string(baseBytes)))
		if err != nil || base < 0 {
			continue
		}

		labelBytes, _ := os.ReadFile(filepath.Join(chipDir, "label"))
		label := strings.ToLower(strings.TrimSpace(string(labelBytes)))
		if strings.Contains(label, "bcm2835") ||
			strings.Contains(label, "bcm2711") ||
			strings.Contains(label, "bcm2836") ||
			strings.Contains(label, "bcm2837") ||
			strings.Contains(label, "rp1") {
			return base
		}

		ngpioBytes, _ := os.ReadFile(filepath.Join(chipDir, "ngpio"))
		ngpio, _ := strconv.Atoi(strings.TrimSpace(string(ngpioBytes)))
		if ngpio >= 28 && (fallbackBase < 0 || base < fallbackBase) {
			fallbackBase = base
		}
	}

	if fallbackBase >= 0 {
		return fallbackBase
	}
	return 0
}

// FormatGPIOSequence formats the stm32flash `-i` GPIO bootloader entry/exit
// sequence string with the given gpiochip base offset applied:
//
//	<boot0>,-<reset>,<reset>:-<boot0>,<reset>
//
// For example, with boot0=20, reset=21, baseOffset=0 -> "20,-21,21:-20,21".
// With baseOffset=512 -> "532,-533,533:-532,533".
func FormatGPIOSequence(boot0Pin, resetPin, baseOffset int) string {
	b := boot0Pin + baseOffset
	r := resetPin + baseOffset
	return fmt.Sprintf("%d,-%d,%d:-%d,%d", b, r, r, b, r)
}

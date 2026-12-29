package flasher

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var (
	reVersion = regexp.MustCompile(`(?i)^Version\s*:\s*0x([0-9a-fA-F]+)`)
	reDevID   = regexp.MustCompile(`(?i)^Device ID\s*:\s*0x([0-9a-fA-F]+)(?:\s*\(([^)]+)\))?`)
	reWrote   = regexp.MustCompile(`(?i)^Wrote(?:\s+and\s+verified)?\s+address\s+0x([0-9a-fA-F]+)\s+\(([0-9]+(?:\.[0-9]+)?)%\)`)
)

// ChipName returns a human-friendly STM32 chip family description for a given
// AN3155 Product ID (PID).
func ChipName(id uint16) string {
	switch id {
	case 0x0410:
		return "STM32F103 Medium-density"
	case 0x0412:
		return "STM32F103 Low-density"
	case 0x0414:
		return "STM32F103 High-density"
	case 0x0418:
		return "STM32F105/F107 Connectivity"
	case 0x0430:
		return "STM32F103 XL-density"
	case 0x0413:
		return "STM32F405/F407/F415/F417"
	case 0x0419:
		return "STM32F42x/F43x"
	case 0x0421:
		return "STM32F446"
	case 0x0423:
		return "STM32F401xB/C"
	case 0x0431:
		return "STM32F411xC/E"
	case 0x0433:
		return "STM32F401xD/E"
	case 0x0440:
		return "STM32F05x"
	case 0x0442:
		return "STM32F09x"
	case 0x0444:
		return "STM32F03x"
	case 0x0445:
		return "STM32F04x"
	case 0x0448:
		return "STM32F07x"
	case 0x0449:
		return "STM32F74x/F75x"
	case 0x0450:
		return "STM32H74x/H75x"
	case 0x0460:
		return "STM32G07x/G08x"
	case 0x0468:
		return "STM32G431/G441"
	case 0x0469:
		return "STM32G47x/G48x"
	default:
		return fmt.Sprintf("STM32 (0x%04X)", id)
	}
}

type parseState struct {
	baseAddr      uint32
	totalBytes    int
	verify        bool
	chipID        uint16
	chipName      string
	bootloaderVer string
	bytesWritten  int
	lastErrorLine string
}

// parseLine parses a single line of stm32flash stdout/stderr output and
// returns an optional Progress update if the line signals a state transition
// or measurable progress change.
func (s *parseState) parseLine(raw string) *Progress {
	line := strings.TrimSpace(raw)
	if line == "" {
		return nil
	}

	// Bootloader version: "Version      : 0x22"
	if m := reVersion.FindStringSubmatch(line); m != nil {
		if v, err := strconv.ParseUint(m[1], 16, 8); err == nil {
			s.bootloaderVer = fmt.Sprintf("%d.%d", (v>>4)&0x0F, v&0x0F)
		} else {
			s.bootloaderVer = "0x" + m[1]
		}
		return s.progress("identifying", 14, fmt.Sprintf("Bootloader v%s detected", s.bootloaderVer))
	}

	// Device ID: "Device ID    : 0x0410 (STM32F10xxx Medium-density)"
	if m := reDevID.FindStringSubmatch(line); m != nil {
		if id, err := strconv.ParseUint(m[1], 16, 16); err == nil {
			s.chipID = uint16(id)
			if len(m) > 2 && strings.TrimSpace(m[2]) != "" {
				s.chipName = strings.TrimSpace(m[2])
			} else {
				s.chipName = ChipName(s.chipID)
			}
		}
		return s.progress("identifying", 18, fmt.Sprintf("Detected %s (0x%04X)", s.chipName, s.chipID))
	}

	lower := strings.ToLower(line)

	// Interface opened / syncing
	if strings.HasPrefix(lower, "interface ") {
		return s.progress("syncing", 10, line)
	}

	// Erasing memory
	if strings.Contains(lower, "erasing memory") || strings.Contains(lower, "erase") && strings.Contains(lower, "flash") {
		return s.progress("erasing", 22, "Erasing flash memory")
	}

	// Starting write
	if lower == "write to memory" {
		return s.progress("writing", 26, "Writing firmware to flash")
	}

	// Write / verify progress: "Wrote and verified address 0x08001200 (18.75%) Done."
	if m := reWrote.FindStringSubmatch(line); m != nil {
		pctFloat, err := strconv.ParseFloat(m[2], 64)
		if err == nil {
			if pctFloat < 0 {
				pctFloat = 0
			}
			if pctFloat > 100 {
				pctFloat = 100
			}
			if s.totalBytes > 0 {
				written := int(math.Round(pctFloat / 100.0 * float64(s.totalBytes)))
				if written > s.totalBytes {
					written = s.totalBytes
				}
				if written > s.bytesWritten {
					s.bytesWritten = written
				}
			} else if addr, errAddr := strconv.ParseUint(m[1], 16, 32); errAddr == nil && uint32(addr) >= s.baseAddr {
				s.bytesWritten = int(uint32(addr) - s.baseAddr)
			}

			// Map stm32flash 0..100% into overall 26..94%.
			overall := 26 + int(math.Round(pctFloat*0.68))
			if overall > 94 {
				overall = 94
			}

			if s.verify && pctFloat >= 100.0 {
				return s.progress("verifying", 94, fmt.Sprintf("Verified %d bytes (100%%)", s.bytesWritten))
			}
			return s.progress("writing", overall, line)
		}
	}

	// Starting execution / resetting device
	if strings.HasPrefix(lower, "starting execution") || strings.HasPrefix(lower, "resetting device") {
		return s.progress("rebooting", 97, line)
	}

	// Track diagnostic error lines for clear error reporting if command exits non-zero.
	if strings.Contains(lower, "failed") ||
		strings.Contains(lower, "error") ||
		strings.Contains(lower, "cannot") ||
		strings.Contains(lower, "can't") ||
		strings.Contains(lower, "no such file") ||
		strings.Contains(lower, "permission denied") {
		s.lastErrorLine = line
	}

	return nil
}

func (s *parseState) progress(stage string, percent int, msg string) *Progress {
	return &Progress{
		Stage:         stage,
		Percent:       percent,
		Message:       msg,
		ChipID:        s.chipID,
		ChipName:      s.chipName,
		BootloaderVer: s.bootloaderVer,
		BytesWritten:  s.bytesWritten,
		TotalBytes:    s.totalBytes,
	}
}

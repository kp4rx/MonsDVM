package flasher

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	// DefaultBaseAddr is the standard STM32 internal flash base address.
	DefaultBaseAddr uint32 = 0x08000000
	// MaxFirmwareSize is the maximum permitted firmware image size (512 KB).
	MaxFirmwareSize = 512 * 1024

	sramStartAddr  uint32 = 0x20000000
	sramEndAddr    uint32 = 0x200FFFFF
	flashStartAddr uint32 = 0x08000000
	flashEndAddr   uint32 = 0x080FFFFF
)

// ParseFirmware parses either an Intel HEX (.hex) image or a raw binary (.bin)
// firmware image, auto-detecting the format.
//
// Intel HEX files are detected when the first non-whitespace (and non-UTF-8 BOM)
// byte is ':'. Supported Intel HEX record types are:
//   - 00: Data
//   - 01: End of File
//   - 02: Extended Segment Address
//   - 04: Extended Linear Address
//   - 05: Start Linear Address
//
// Gaps between non-contiguous HEX records are filled with 0xFF (erased flash).
// Raw binary images default to DefaultBaseAddr (0x08000000).
func ParseFirmware(data []byte) (baseAddr uint32, bin []byte, format string, err error) {
	if len(data) == 0 {
		return 0, nil, "", errors.New("firmware image is empty")
	}

	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimLeft(trimmed, " \t\r\n")
	if len(trimmed) > 0 && trimmed[0] == ':' {
		baseAddr, bin, err = parseIntelHEX(trimmed)
		if err != nil {
			return 0, nil, "hex", err
		}
		return baseAddr, bin, "hex", nil
	}

	if len(data) > MaxFirmwareSize {
		return 0, nil, "bin", fmt.Errorf("firmware binary size %d bytes exceeds maximum %d bytes", len(data), MaxFirmwareSize)
	}

	out := make([]byte, len(data))
	copy(out, data)
	return DefaultBaseAddr, out, "bin", nil
}

type hexChunk struct {
	addr uint32
	data []byte
}

func parseIntelHEX(data []byte) (uint32, []byte, error) {
	lines := strings.Split(string(data), "\n")
	var (
		upperAddr uint32
		chunks    []hexChunk
		sawEOF    bool
	)

	for i, rawLine := range lines {
		lineNum := i + 1
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if line[0] != ':' {
			return 0, nil, fmt.Errorf("intel hex line %d: missing leading ':'", lineNum)
		}
		hexStr := line[1:]
		if len(hexStr) < 10 || len(hexStr)%2 != 0 {
			return 0, nil, fmt.Errorf("intel hex line %d: invalid record length %d", lineNum, len(line))
		}
		recBytes, err := hex.DecodeString(hexStr)
		if err != nil {
			return 0, nil, fmt.Errorf("intel hex line %d: invalid hex encoding: %w", lineNum, err)
		}

		byteCount := int(recBytes[0])
		if len(recBytes) != 4+byteCount+1 {
			return 0, nil, fmt.Errorf("intel hex line %d: byte count %d does not match record length %d", lineNum, byteCount, len(recBytes))
		}

		// Strict Intel HEX checksum: sum of all bytes in record (including checksum) & 0xFF == 0.
		var sum byte
		for _, b := range recBytes {
			sum += b
		}
		if sum != 0 {
			return 0, nil, fmt.Errorf("intel hex line %d: checksum mismatch (sum=0x%02X)", lineNum, sum)
		}

		addr16 := binary.BigEndian.Uint16(recBytes[1:3])
		recType := recBytes[3]
		payload := recBytes[4 : 4+byteCount]

		switch recType {
		case 0x00: // Data
			if byteCount > 0 {
				cp := make([]byte, byteCount)
				copy(cp, payload)
				chunks = append(chunks, hexChunk{
					addr: upperAddr + uint32(addr16),
					data: cp,
				})
			}
		case 0x01: // End of File
			if byteCount != 0 {
				return 0, nil, fmt.Errorf("intel hex line %d: EOF record has non-zero byte count %d", lineNum, byteCount)
			}
			sawEOF = true
		case 0x02: // Extended Segment Address
			if byteCount != 2 {
				return 0, nil, fmt.Errorf("intel hex line %d: extended segment address must be 2 bytes", lineNum)
			}
			upperAddr = uint32(binary.BigEndian.Uint16(payload)) << 4
		case 0x04: // Extended Linear Address
			if byteCount != 2 {
				return 0, nil, fmt.Errorf("intel hex line %d: extended linear address must be 2 bytes", lineNum)
			}
			upperAddr = uint32(binary.BigEndian.Uint16(payload)) << 16
		case 0x05: // Start Linear Address
			if byteCount != 4 {
				return 0, nil, fmt.Errorf("intel hex line %d: start linear address must be 4 bytes", lineNum)
			}
			// Entry point address is informational only; STM32 boots via vector table.
		default:
			return 0, nil, fmt.Errorf("intel hex line %d: unsupported record type 0x%02X", lineNum, recType)
		}

		if sawEOF {
			break
		}
	}

	if !sawEOF {
		return 0, nil, errors.New("intel hex: missing EOF (01) record")
	}
	if len(chunks) == 0 {
		return 0, nil, errors.New("intel hex: image contains no data records")
	}

	minAddr := chunks[0].addr
	maxEnd := chunks[0].addr + uint32(len(chunks[0].data))
	for _, c := range chunks[1:] {
		if c.addr < minAddr {
			minAddr = c.addr
		}
		end := c.addr + uint32(len(c.data))
		if end < c.addr {
			return 0, nil, errors.New("intel hex: address overflow")
		}
		if end > maxEnd {
			maxEnd = end
		}
	}

	totalSize := maxEnd - minAddr
	if totalSize == 0 {
		return 0, nil, errors.New("intel hex: resulting image is empty")
	}
	if totalSize > MaxFirmwareSize {
		return 0, nil, fmt.Errorf("intel hex: assembled image size %d bytes exceeds maximum %d bytes", totalSize, MaxFirmwareSize)
	}

	out := make([]byte, totalSize)
	for i := range out {
		out[i] = 0xFF
	}
	for _, c := range chunks {
		copy(out[c.addr-minAddr:], c.data)
	}

	return minAddr, out, nil
}

// ValidateVectorTable verifies that bin begins with a valid ARM Cortex-M vector
// table for an STM32 MCU: initial SP in SRAM (0x20000000..0x200FFFFF) and
// Reset_Handler in Flash (0x08000000..0x080FFFFF).
func ValidateVectorTable(baseAddr uint32, bin []byte) error {
	if len(bin) < 8 {
		return fmt.Errorf("firmware image too small (%d bytes) to contain ARM Cortex-M vector table", len(bin))
	}
	if baseAddr < flashStartAddr || baseAddr > flashEndAddr {
		return fmt.Errorf("firmware base address 0x%08X is outside STM32 flash range 0x%08X..0x%08X", baseAddr, flashStartAddr, flashEndAddr)
	}

	initialSP := binary.LittleEndian.Uint32(bin[0:4])
	resetHandler := binary.LittleEndian.Uint32(bin[4:8])

	if initialSP < sramStartAddr || initialSP > sramEndAddr {
		return fmt.Errorf("invalid Cortex-M initial stack pointer 0x%08X (expected SRAM 0x%08X..0x%08X; set SkipVectorCheck to bypass)", initialSP, sramStartAddr, sramEndAddr)
	}
	if resetHandler < flashStartAddr || resetHandler > flashEndAddr {
		return fmt.Errorf("invalid Cortex-M Reset_Handler 0x%08X (expected Flash 0x%08X..0x%08X; set SkipVectorCheck to bypass)", resetHandler, flashStartAddr, flashEndAddr)
	}
	return nil
}

// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   Modem.cpp, Defines.h, DMRDefines.h
//
// Copyright (C) 2011-2018,2020-2021,2023,2025-2026 Jonathan Naylor G4KLX
// Copyright (C) 2026 Adrian Musceac YO8RZZ
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package modem

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"

	"monsdvm/internal/config"
)

// MMDVM serial protocol v1/v2 framing and command constants (byte-for-byte
// compatible with MMDVMHost and MMDVM_HS_Dual_Hat-v1.6.3 firmware).
const (
	FrameStart uint8 = 0xE0

	CmdGetVersion uint8 = 0x00
	CmdGetStatus  uint8 = 0x01
	CmdSetConfig  uint8 = 0x02
	CmdSetMode    uint8 = 0x03
	CmdSetFreq    uint8 = 0x04
	CmdSendCWID   uint8 = 0x0A
	CmdSetOffsets uint8 = 0x0E
	CmdSetLights  uint8 = 0x0F

	CmdDMRAloha   uint8 = 0x17
	CmdDMRData1   uint8 = 0x18
	CmdDMRLost1   uint8 = 0x19
	CmdDMRData2   uint8 = 0x1A
	CmdDMRLost2   uint8 = 0x1B
	CmdDMRShortLC uint8 = 0x1C
	CmdDMRStart   uint8 = 0x1D
	CmdDMRAbort   uint8 = 0x1E

	CmdAck uint8 = 0x70
	CmdNak uint8 = 0x7F

	CmdSerialData  uint8 = 0x80
	CmdTransparent uint8 = 0x90
	CmdQSOInfo     uint8 = 0x91

	CmdDebug1    uint8 = 0xF1
	CmdDebug2    uint8 = 0xF2
	CmdDebug3    uint8 = 0xF3
	CmdDebug4    uint8 = 0xF4
	CmdDebug5    uint8 = 0xF5
	CmdDebugDump uint8 = 0xFA
)

// Modem operating modes (matches MMDVMHost Defines.h).
const (
	ModeIdle    uint8 = 0
	ModeDStar   uint8 = 1
	ModeDMR     uint8 = 2
	ModeYSF     uint8 = 3
	ModeP25     uint8 = 4
	ModeNXDN    uint8 = 5
	ModePOCSAG  uint8 = 6
	ModeM17     uint8 = 7
	ModeFM      uint8 = 10
	ModeCW      uint8 = 98
	ModeLockout uint8 = 99
	ModeError   uint8 = 100
	ModeQuit    uint8 = 110
)

// Frame tag bytes used by ReadDMRData1/2 and WriteDMRData1/2 (matches Defines.h).
const (
	TagHeader uint8 = 0x00
	TagData   uint8 = 0x01
	TagLost   uint8 = 0x02
	TagEOT    uint8 = 0x03
	TagRSSI   uint8 = 0x04
)

// DMR frame and control byte constants (matches DMRDefines.h).
const (
	DMRFrameLengthBytes = 33
	DMRWirePayloadLen   = 34 // [ctrl, 33-byte DMR burst]
	DMRWireRSSILen      = 36 // [ctrl, 33-byte DMR burst, rssiHi, rssiLo]
	DMRTaggedDataLen    = 35 // [tag, ctrl, 33-byte DMR burst]
	DMRTaggedRSSILen    = 37 // [tag, ctrl, 33-byte DMR burst, rssiHi, rssiLo]
	DMRShortLCLen       = 9

	DMRIdleRX          uint8 = 0x80
	DMRSyncData        uint8 = 0x40
	DMRSyncAudio       uint8 = 0x20
	DTTerminatorWithLC uint8 = 0x02
)

// Status response flag bits (CMD_GET_STATUS).
const (
	StatusFlagTX          uint8 = 0x01
	StatusFlagADCOverflow uint8 = 0x02
	StatusFlagRXOverflow  uint8 = 0x04
	StatusFlagTXOverflow  uint8 = 0x08
	StatusFlagLockout     uint8 = 0x10
	StatusFlagDACOverflow uint8 = 0x20
	StatusFlagCD          uint8 = 0x40
)

// Protocol capability flags (matches Modem.cpp).
const (
	Cap1DStar  uint8 = 0x01
	Cap1DMR    uint8 = 0x02
	Cap1YSF    uint8 = 0x04
	Cap1P25    uint8 = 0x08
	Cap1NXDN   uint8 = 0x10
	Cap1FM     uint8 = 0x40
	Cap2POCSAG uint8 = 0x01
)

// DefaultPOCSAGFreqHz matches MMDVMHost's default POCSAG frequency in SET_FREQ.
const DefaultPOCSAGFreqHz uint32 = 433000000

// HWType identifies the detected modem hardware platform from GET_VERSION.
type HWType int

const (
	HWTypeUnknown HWType = iota
	HWTypeMMDVM
	HWTypeDVMega
	HWTypeMMDVMHS
	HWTypeMMDVMHSHat
	HWTypeMMDVMHSDualHat
	HWTypeZUMspot
)

func (h HWType) String() string {
	switch h {
	case HWTypeMMDVM:
		return "MMDVM"
	case HWTypeDVMega:
		return "DVMEGA"
	case HWTypeMMDVMHS:
		return "MMDVM_HS"
	case HWTypeMMDVMHSHat:
		return "MMDVM_HS_Hat"
	case HWTypeMMDVMHSDualHat:
		return "MMDVM_HS_Dual_Hat"
	case HWTypeZUMspot:
		return "ZUMspot"
	default:
		return "Unknown"
	}
}

// DetectHWType inspects the firmware description returned by CMD_GET_VERSION.
func DetectHWType(description string) HWType {
	upper := strings.ToUpper(description)
	switch {
	case strings.HasPrefix(upper, "DVMEGA"):
		return HWTypeDVMega
	case strings.Contains(upper, "MMDVM_HS_DUAL"):
		return HWTypeMMDVMHSDualHat
	case strings.Contains(upper, "MMDVM_HS_HAT"):
		return HWTypeMMDVMHSHat
	case strings.Contains(upper, "ZUMSPOT"):
		return HWTypeZUMspot
	case strings.Contains(upper, "MMDVM_HS") || strings.Contains(upper, "NANO_HOTSPOT") || strings.Contains(upper, "NANODV") || strings.Contains(upper, "SKYBRIDGE"):
		return HWTypeMMDVMHS
	case strings.HasPrefix(upper, "MMDVM "):
		return HWTypeMMDVM
	default:
		return HWTypeUnknown
	}
}

// ModeName returns a human-readable label for an MMDVM mode byte.
func ModeName(mode uint8) string {
	switch mode {
	case ModeIdle:
		return "IDLE"
	case ModeDStar:
		return "D-Star"
	case ModeDMR:
		return "DMR"
	case ModeYSF:
		return "YSF"
	case ModeP25:
		return "P25"
	case ModeNXDN:
		return "NXDN"
	case ModePOCSAG:
		return "POCSAG"
	case ModeM17:
		return "M17"
	case ModeFM:
		return "FM"
	case ModeCW:
		return "CW"
	case ModeLockout:
		return "LOCKOUT"
	case ModeError:
		return "ERROR"
	case ModeQuit:
		return "QUIT"
	default:
		return fmt.Sprintf("MODE_%d", mode)
	}
}

// VersionInfo holds parsed fields from a CMD_GET_VERSION response frame.
type VersionInfo struct {
	ProtocolVersion uint8
	Description     string
	HWType          HWType
	CPU             string
	UDID            string
	Capabilities1   uint8
	Capabilities2   uint8
}

// StatusInfo holds parsed fields from a CMD_GET_STATUS response frame.
type StatusInfo struct {
	EnabledModes uint8
	Mode         uint8
	Flags        uint8
	TX           bool
	ADCOverflow  bool
	RXOverflow   bool
	TXOverflow   bool
	Lockout      bool
	DACOverflow  bool
	CD           bool
	DStarSpace   uint8
	DMRSpace1    uint8
	DMRSpace2    uint8
	YSFSpace     uint8
	P25Space     uint8
	NXDNSpace    uint8
	POCSAGSpace  uint8
	M17Space     uint8 // 0 if the firmware has no M17
	FMSpace      uint8
}

// LevelToByte converts a 0..100 percentage level to a 0..255 modem byte
// matching MMDVMHost's (unsigned char)(level * 2.55F + 0.5F).
func LevelToByte(pct float64) uint8 {
	if pct <= 0 {
		return 0
	}
	if pct >= 100 {
		return 255
	}
	v := math.Floor(pct*255.0/100.0 + 0.5)
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// BuildGetVersionFrame builds a 3-byte CMD_GET_VERSION request.
func BuildGetVersionFrame() []byte {
	return []byte{FrameStart, 3, CmdGetVersion}
}

// BuildGetStatusFrame builds a 3-byte CMD_GET_STATUS request.
func BuildGetStatusFrame() []byte {
	return []byte{FrameStart, 3, CmdGetStatus}
}

// BuildSetModeFrame builds a 4-byte CMD_SET_MODE request.
func BuildSetModeFrame(mode uint8) []byte {
	return []byte{FrameStart, 4, CmdSetMode, mode}
}

// BuildDMRStartFrame builds a 4-byte CMD_DMR_START request for duplex BS activation.
func BuildDMRStartFrame(tx bool) []byte {
	var v uint8
	if tx {
		v = 0x01
	}
	return []byte{FrameStart, 4, CmdDMRStart, v}
}

// BuildDMRAbortFrame builds a 4-byte CMD_DMR_ABORT request for slot 1 or 2.
func BuildDMRAbortFrame(slot uint8) ([]byte, error) {
	if slot != 1 && slot != 2 {
		return nil, fmt.Errorf("invalid DMR slot %d (must be 1 or 2)", slot)
	}
	return []byte{FrameStart, 4, CmdDMRAbort, slot}, nil
}

// BuildDMRShortLCFrame builds a 12-byte CMD_DMR_SHORTLC frame from 9 encoded Short LC bytes.
func BuildDMRShortLCFrame(lc []byte) ([]byte, error) {
	if len(lc) != DMRShortLCLen {
		return nil, fmt.Errorf("invalid DMR Short LC length %d (must be %d)", len(lc), DMRShortLCLen)
	}
	buf := make([]byte, 12)
	buf[0] = FrameStart
	buf[1] = 12
	buf[2] = CmdDMRShortLC
	copy(buf[3:], lc)
	return buf, nil
}

// BuildSendCWIDFrame builds a CMD_SEND_CWID frame (clamped to 200 characters).
func BuildSendCWIDFrame(callsign string) []byte {
	if len(callsign) > 200 {
		callsign = callsign[:200]
	}
	buf := make([]byte, len(callsign)+3)
	buf[0] = FrameStart
	buf[1] = uint8(len(buf))
	buf[2] = CmdSendCWID
	copy(buf[3:], callsign)
	return buf
}

// BuildDMRDataFrame builds a 37-byte CMD_DMR_DATA1 or CMD_DMR_DATA2 wire frame.
//
// It accepts either:
//   - 35-byte MMDVMHost tagged format: [tag (TagData or TagEOT), ctrl, 33-byte DMR burst]
//   - 34-byte raw wire payload format: [ctrl, 33-byte DMR burst]
//
// In both cases the resulting serial wire frame is byte-for-byte identical:
// [0xE0, 37, 0x18|0x1A, ctrl, 33-byte DMR burst].
func BuildDMRDataFrame(slot uint8, data []byte) ([]byte, bool) {
	var cmd uint8
	switch slot {
	case 1:
		cmd = CmdDMRData1
	case 2:
		cmd = CmdDMRData2
	default:
		return nil, false
	}

	var payload []byte
	switch len(data) {
	case DMRTaggedDataLen: // 35: [tag, ctrl, 33B]
		if data[0] != TagData && data[0] != TagEOT {
			return nil, false
		}
		payload = data[1:]
	case DMRWirePayloadLen: // 34: [ctrl, 33B]
		payload = data
	default:
		return nil, false
	}

	buf := make([]byte, 3+DMRWirePayloadLen) // 37 bytes
	buf[0] = FrameStart
	buf[1] = uint8(len(buf)) // 37
	buf[2] = cmd
	copy(buf[3:], payload)
	return buf, true
}

// BuildSetFrequencyFrame builds the CMD_SET_FREQ payload matching Modem.cpp::setFrequency().
// Standard MMDVM / MMDVM_HS boards receive 17 bytes; DVMEGA boards receive 12 bytes.
func BuildSetFrequencyFrame(rxFreq, txFreq uint32, rfLevel float64, pocsagFreq uint32, dvmega bool) []byte {
	if pocsagFreq == 0 {
		pocsagFreq = DefaultPOCSAGFreqHz
	}
	frameLen := 17
	if dvmega {
		frameLen = 12
	}
	buf := make([]byte, frameLen)
	buf[0] = FrameStart
	buf[1] = uint8(frameLen)
	buf[2] = CmdSetFreq
	buf[3] = 0x00
	binary.LittleEndian.PutUint32(buf[4:8], rxFreq)
	binary.LittleEndian.PutUint32(buf[8:12], txFreq)
	if !dvmega {
		buf[12] = LevelToByte(rfLevel)
		binary.LittleEndian.PutUint32(buf[13:17], pocsagFreq)
	}
	return buf
}

// BuildSetConfig1Frame builds the exact 26-byte protocol v1 CMD_SET_CONFIG frame
// matching Modem.cpp::setConfig1() byte-for-byte.
func BuildSetConfig1Frame(cfg *config.Config) []byte {
	buf := make([]byte, 26)
	buf[0] = FrameStart
	buf[1] = 26
	buf[2] = CmdSetConfig

	var flags uint8
	if cfg.Modem.RXInvert {
		flags |= 0x01
	}
	if cfg.Modem.TXInvert {
		flags |= 0x02
	}
	if cfg.Modem.PTTInvert {
		flags |= 0x04
	}
	if cfg.Modem.Debug {
		flags |= 0x10
	}
	if cfg.Modem.UseCOSAsLockout {
		flags |= 0x20
	}
	if !cfg.General.Duplex {
		flags |= 0x80
	}
	buf[3] = flags

	md := &cfg.Modes
	if md.YSF.Enable && md.YSF.LowDeviation {
		buf[3] |= 0x08
	}
	buf[4] = modeFlags(cfg)
	if md.POCSAG.Enable {
		buf[4] |= 0x20
	}
	if md.M17.Enable {
		buf[4] |= 0x40
	}

	txDelay := cfg.Modem.TXDelay / 10
	if txDelay < 0 {
		txDelay = 0
	} else if txDelay > 255 {
		txDelay = 255
	}
	buf[5] = uint8(txDelay)

	buf[6] = ModeIdle
	buf[7] = LevelToByte(cfg.Modem.RXLevel)
	buf[8] = LevelToByte(cfg.Modem.TXLevel) // cwIdTXLevel
	buf[9] = cfg.DMR.ColorCode & 0x0F

	dmrDelay := cfg.Modem.DMRDelay
	if dmrDelay < 0 {
		dmrDelay = 0
	} else if dmrDelay > 255 {
		dmrDelay = 255
	}
	buf[10] = uint8(dmrDelay)

	buf[11] = 128 // Was OscOffset
	buf[12] = txLevel(md.DStar.Enable, md.DStar.TXLevel)
	buf[13] = LevelToByte(cfg.Modem.DMRTXLevel)
	buf[14] = txLevel(md.YSF.Enable, md.YSF.TXLevel)
	buf[15] = txLevel(md.P25.Enable, md.P25.TXLevel)
	buf[16] = uint8(cfg.Modem.TXDCOffset + 128)
	buf[17] = uint8(cfg.Modem.RXDCOffset + 128)
	buf[18] = txLevel(md.NXDN.Enable, md.NXDN.TXLevel)
	buf[19] = txHang(md.YSF.Enable, md.YSF.TXHang)
	buf[20] = txLevel(md.POCSAG.Enable, md.POCSAG.TXLevel)
	// buf[21] is the FM level
	buf[22] = txHang(md.P25.Enable, md.P25.TXHang)
	buf[23] = txHang(md.NXDN.Enable, md.NXDN.TXHang)
	buf[24] = txLevel(md.M17.Enable, md.M17.TXLevel)
	buf[25] = txHang(md.M17.Enable, md.M17.TXHang)
	return buf
}

// BuildSetConfig2Frame builds the 40-byte protocol v2 CMD_SET_CONFIG frame
// matching Modem.cpp::setConfig2().
func BuildSetConfig2Frame(cfg *config.Config) []byte {
	buf := make([]byte, 40)
	buf[0] = FrameStart
	buf[1] = 40
	buf[2] = CmdSetConfig

	var flags uint8
	if cfg.Modem.RXInvert {
		flags |= 0x01
	}
	if cfg.Modem.TXInvert {
		flags |= 0x02
	}
	if cfg.Modem.PTTInvert {
		flags |= 0x04
	}
	if cfg.Modem.Debug {
		flags |= 0x10
	}
	if cfg.Modem.UseCOSAsLockout {
		flags |= 0x20
	}
	if !cfg.General.Duplex {
		flags |= 0x80
	}
	buf[3] = flags

	md := &cfg.Modes
	if md.YSF.Enable && md.YSF.LowDeviation {
		buf[3] |= 0x08
	}
	buf[4] = modeFlags(cfg)
	if md.M17.Enable {
		buf[4] |= 0x40
	}
	if md.POCSAG.Enable {
		buf[5] = 0x01
	}

	txDelay := cfg.Modem.TXDelay / 10
	if txDelay < 0 {
		txDelay = 0
	} else if txDelay > 255 {
		txDelay = 255
	}
	buf[6] = uint8(txDelay)
	buf[7] = ModeIdle
	buf[8] = uint8(cfg.Modem.TXDCOffset + 128)
	buf[9] = uint8(cfg.Modem.RXDCOffset + 128)
	buf[10] = LevelToByte(cfg.Modem.RXLevel)
	buf[11] = LevelToByte(cfg.Modem.TXLevel) // cwIdTXLevel
	buf[12] = txLevel(md.DStar.Enable, md.DStar.TXLevel)
	buf[13] = LevelToByte(cfg.Modem.DMRTXLevel)
	buf[14] = txLevel(md.YSF.Enable, md.YSF.TXLevel)
	buf[15] = txLevel(md.P25.Enable, md.P25.TXLevel)
	buf[16] = txLevel(md.NXDN.Enable, md.NXDN.TXLevel)
	buf[17] = txLevel(md.M17.Enable, md.M17.TXLevel)
	buf[18] = txLevel(md.POCSAG.Enable, md.POCSAG.TXLevel)
	buf[23] = txHang(md.YSF.Enable, md.YSF.TXHang)
	buf[24] = txHang(md.P25.Enable, md.P25.TXHang)
	buf[25] = txHang(md.NXDN.Enable, md.NXDN.TXHang)
	buf[26] = txHang(md.M17.Enable, md.M17.TXHang)
	buf[29] = cfg.DMR.ColorCode & 0x0F

	dmrDelay := cfg.Modem.DMRDelay
	if dmrDelay < 0 {
		dmrDelay = 0
	} else if dmrDelay > 255 {
		dmrDelay = 255
	}
	buf[30] = uint8(dmrDelay)
	buf[31] = 128
	return buf
}

// ParseVersionResponse parses a complete CMD_GET_VERSION frame (including the
// 3-byte [0xE0, len, 0x00] header).
func ParseVersionResponse(frame []byte) (VersionInfo, error) {
	if len(frame) < 4 {
		return VersionInfo{}, errors.New("version frame too short")
	}
	if frame[0] != FrameStart || frame[2] != CmdGetVersion {
		return VersionInfo{}, fmt.Errorf("unexpected version frame header: 0x%02X 0x%02X", frame[0], frame[2])
	}

	protoVer := frame[3]
	info := VersionInfo{
		ProtocolVersion: protoVer,
	}

	switch protoVer {
	case 1:
		rest := frame[4:]
		descEnd := len(rest)
		for i, b := range rest {
			if b == 0x00 {
				descEnd = i
				break
			}
		}
		info.Description = string(rest[:descEnd])
		if descEnd+1 < len(rest) {
			var udid strings.Builder
			for _, b := range rest[descEnd+1:] {
				if b == 0x00 {
					break
				}
				if (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') {
					udid.WriteByte(byte(strings.ToUpper(string(b))[0]))
				}
			}
			info.UDID = udid.String()
		}
		info.Capabilities1 = Cap1DStar | Cap1DMR | Cap1YSF | Cap1P25 | Cap1NXDN
		info.Capabilities2 = Cap2POCSAG
		info.HWType = DetectHWType(info.Description)
		return info, nil

	case 2:
		if len(frame) < 23 {
			return VersionInfo{}, fmt.Errorf("protocol v2 version frame too short (%d bytes)", len(frame))
		}
		info.Capabilities1 = frame[4]
		info.Capabilities2 = frame[5]
		var udidLen int
		switch frame[6] {
		case 0:
			info.CPU = "Atmel ARM"
			udidLen = 16
		case 1:
			info.CPU = "NXP ARM"
			udidLen = 16
		case 2:
			info.CPU = "ST-Micro ARM"
			udidLen = 12
		}
		if udidLen > 0 {
			var udid strings.Builder
			for i := 0; i < udidLen; i++ {
				fmt.Fprintf(&udid, "%02X", frame[7+i])
			}
			info.UDID = udid.String()
		}
		info.Description = string(frame[23:])
		info.HWType = DetectHWType(info.Description)
		return info, nil

	default:
		return VersionInfo{}, fmt.Errorf("unsupported MMDVM protocol version %d", protoVer)
	}
}

// ParseStatusResponse parses a complete CMD_GET_STATUS frame (including the
// 3-byte [0xE0, len, 0x01] header) for protocol v1 or v2.
func ParseStatusResponse(protoVer uint8, frame []byte) (StatusInfo, error) {
	if len(frame) < 9 {
		return StatusInfo{}, fmt.Errorf("status frame too short (%d bytes)", len(frame))
	}
	if frame[0] != FrameStart || frame[2] != CmdGetStatus {
		return StatusInfo{}, fmt.Errorf("unexpected status frame header: 0x%02X 0x%02X", frame[0], frame[2])
	}

	const offset = 3
	var st StatusInfo

	switch protoVer {
	case 1:
		st.EnabledModes = frame[offset+0]
		st.Mode = frame[offset+1]
		st.Flags = frame[offset+2]
		st.DStarSpace = frame[offset+3]
		st.DMRSpace1 = frame[offset+4]
		st.DMRSpace2 = frame[offset+5]
		if len(frame) > offset+6 {
			st.YSFSpace = frame[offset+6]
		}
		if len(frame) > offset+7 {
			st.P25Space = frame[offset+7]
		}
		if len(frame) > offset+8 {
			st.NXDNSpace = frame[offset+8]
		}
		if len(frame) > offset+9 {
			st.POCSAGSpace = frame[offset+9]
		}
		if len(frame) > offset+10 {
			st.M17Space = frame[offset+10]
		}
	case 2:
		if len(frame) < 12 {
			return StatusInfo{}, fmt.Errorf("protocol v2 status frame too short (%d bytes)", len(frame))
		}
		st.Mode = frame[offset+0]
		st.Flags = frame[offset+1]
		st.DStarSpace = frame[offset+3]
		st.DMRSpace1 = frame[offset+4]
		st.DMRSpace2 = frame[offset+5]
		st.YSFSpace = frame[offset+6]
		st.P25Space = frame[offset+7]
		st.NXDNSpace = frame[offset+8]
		if len(frame) > offset+9 {
			st.M17Space = frame[offset+9]
		}
		if len(frame) > offset+10 {
			st.FMSpace = frame[offset+10]
		}
		if len(frame) > offset+11 {
			st.POCSAGSpace = frame[offset+11]
		}
	default:
		return StatusInfo{}, fmt.Errorf("unsupported protocol version %d for status", protoVer)
	}

	st.TX = (st.Flags & StatusFlagTX) != 0
	st.ADCOverflow = (st.Flags & StatusFlagADCOverflow) != 0
	st.RXOverflow = (st.Flags & StatusFlagRXOverflow) != 0
	st.TXOverflow = (st.Flags & StatusFlagTXOverflow) != 0
	st.Lockout = (st.Flags & StatusFlagLockout) != 0
	st.DACOverflow = (st.Flags & StatusFlagDACOverflow) != 0
	st.CD = (st.Flags & StatusFlagCD) != 0
	return st, nil
}

// FormatDebugFrame formats a CMD_DEBUG1..5 or CMD_DEBUG_DUMP frame for logging.
func FormatDebugFrame(frame []byte) string {
	if len(frame) < 3 {
		return ""
	}
	cmd := frame[2]
	payload := frame[3:]
	switch cmd {
	case CmdDebug1:
		return fmt.Sprintf("Debug: %s", string(payload))
	case CmdDebug2:
		if len(payload) < 2 {
			return fmt.Sprintf("Debug: %s", string(payload))
		}
		v1 := int16(binary.BigEndian.Uint16(payload[len(payload)-2:]))
		return fmt.Sprintf("Debug: %s %d", string(payload[:len(payload)-2]), v1)
	case CmdDebug3:
		if len(payload) < 4 {
			return fmt.Sprintf("Debug: %s", string(payload))
		}
		v1 := int16(binary.BigEndian.Uint16(payload[len(payload)-4 : len(payload)-2]))
		v2 := int16(binary.BigEndian.Uint16(payload[len(payload)-2:]))
		return fmt.Sprintf("Debug: %s %d %d", string(payload[:len(payload)-4]), v1, v2)
	case CmdDebug4:
		if len(payload) < 6 {
			return fmt.Sprintf("Debug: %s", string(payload))
		}
		v1 := int16(binary.BigEndian.Uint16(payload[len(payload)-6 : len(payload)-4]))
		v2 := int16(binary.BigEndian.Uint16(payload[len(payload)-4 : len(payload)-2]))
		v3 := int16(binary.BigEndian.Uint16(payload[len(payload)-2:]))
		return fmt.Sprintf("Debug: %s %d %d %d", string(payload[:len(payload)-6]), v1, v2, v3)
	case CmdDebug5:
		if len(payload) < 8 {
			return fmt.Sprintf("Debug: %s", string(payload))
		}
		v1 := int16(binary.BigEndian.Uint16(payload[len(payload)-8 : len(payload)-6]))
		v2 := int16(binary.BigEndian.Uint16(payload[len(payload)-6 : len(payload)-4]))
		v3 := int16(binary.BigEndian.Uint16(payload[len(payload)-4 : len(payload)-2]))
		v4 := int16(binary.BigEndian.Uint16(payload[len(payload)-2:]))
		return fmt.Sprintf("Debug: %s %d %d %d %d", string(payload[:len(payload)-8]), v1, v2, v3, v4)
	case CmdDebugDump:
		return fmt.Sprintf("Debug Dump: % X", payload)
	default:
		return ""
	}
}

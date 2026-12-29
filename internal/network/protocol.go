// Portions of this file are a Go port of, or are derived from, DMRGateway
// (https://github.com/g4klx/DMRGateway):
//   DMRNetwork.cpp, DMRGateway.cpp
//
// Copyright (C) 2015-2021,2023-2026 Jonathan Naylor G4KLX
// Copyright (C) 2025-2026 Adrian Musceac YO8RZZ
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package network

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

// DMR Homebrew / MMDVM UDP protocol constants.
const (
	RPTLLen        = 8
	RPTKLen        = 40
	RPTCLen        = 302
	RPTPingLen     = 11
	RPTPongLen     = 11
	RPTCloseLen    = 9
	DMRDLen        = 55
	DMRDLegacyLen  = 53
	DMRPayloadLen  = 33
	DefaultSoftID  = "20261228_MonsDVM"
	DefaultPkgID   = "MMDVM"
)

var (
	ErrInvalidPacket = errors.New("network: invalid DMR Homebrew packet")
)

// RPTCConfig holds the station metadata serialized into a 302-byte RPTC packet.
type RPTCConfig struct {
	ID          uint32
	Callsign    string
	RXFrequency uint32
	TXFrequency uint32
	Power       uint32
	ColorCode   uint8
	Latitude    float64
	Longitude   float64
	Height      int
	Location    string
	Description string
	Duplex      bool
	Slot1       bool
	Slot2       bool
	URL         string
	SoftwareID  string
	PackageID   string
	SendLoc     bool // If false, overwrites lat/lon with "0.00000000.000000" (DMRGateway behavior)
}

// RPTCConfigFromApp builds an RPTCConfig from the unified application Config and a specific NetworkConfig.
func RPTCConfigFromApp(cfg *config.Config, netCfg config.NetworkConfig) RPTCConfig {
	id := netCfg.ID
	if id == 0 {
		id = cfg.DMR.ID
	}
	if id == 0 {
		id = cfg.General.ID
	}
	return RPTCConfig{
		ID:          id,
		Callsign:    cfg.General.Callsign,
		RXFrequency: cfg.Info.RXFrequency,
		TXFrequency: cfg.Info.TXFrequency,
		Power:       cfg.Info.Power,
		ColorCode:   cfg.DMR.ColorCode,
		Latitude:    cfg.Info.Latitude,
		Longitude:   cfg.Info.Longitude,
		Height:      cfg.Info.Height,
		Location:    cfg.Info.Location,
		Description: cfg.Info.Description,
		Duplex:      cfg.General.Duplex,
		Slot1:       cfg.DMR.Slot1,
		Slot2:       cfg.DMR.Slot2,
		URL:         cfg.Info.URL,
		SoftwareID:  DefaultSoftID,
		PackageID:   DefaultPkgID,
		SendLoc:     netCfg.Location,
	}
}

// BuildLogin constructs an 8-byte RPTL packet ("RPTL" + 4-byte BE DMR ID).
func BuildLogin(id uint32) [RPTLLen]byte {
	var pkt [RPTLLen]byte
	copy(pkt[0:4], "RPTL")
	binary.BigEndian.PutUint32(pkt[4:8], id)
	return pkt
}

// BuildAuth constructs a 40-byte RPTK packet ("RPTK" + 4-byte BE DMR ID + SHA256(salt || password)).
func BuildAuth(id uint32, salt [4]byte, password string) [RPTKLen]byte {
	var pkt [RPTKLen]byte
	copy(pkt[0:4], "RPTK")
	binary.BigEndian.PutUint32(pkt[4:8], id)

	h := sha256.New()
	h.Write(salt[:])
	h.Write([]byte(password))
	sum := h.Sum(nil)
	copy(pkt[8:40], sum)
	return pkt
}

// BuildOptions constructs an RPTO packet ("RPTO" + 4-byte BE DMR ID + options string).
func BuildOptions(id uint32, options string) []byte {
	pkt := make([]byte, 8+len(options))
	copy(pkt[0:4], "RPTO")
	binary.BigEndian.PutUint32(pkt[4:8], id)
	copy(pkt[8:], options)
	return pkt
}

// BuildPing constructs an 11-byte RPTPING packet ("RPTPING" + 4-byte BE DMR ID).
func BuildPing(id uint32) [RPTPingLen]byte {
	var pkt [RPTPingLen]byte
	copy(pkt[0:7], "RPTPING")
	binary.BigEndian.PutUint32(pkt[7:11], id)
	return pkt
}

// BuildPong constructs an 11-byte RPTPONG packet ("RPTPONG" + 4-byte BE DMR ID).
func BuildPong(id uint32) [RPTPongLen]byte {
	var pkt [RPTPongLen]byte
	copy(pkt[0:7], "RPTPONG")
	binary.BigEndian.PutUint32(pkt[7:11], id)
	return pkt
}

// BuildClose constructs a 9-byte RPTCL packet ("RPTCL" + 4-byte BE DMR ID).
func BuildClose(id uint32) [RPTCloseLen]byte {
	var pkt [RPTCloseLen]byte
	copy(pkt[0:5], "RPTCL")
	binary.BigEndian.PutUint32(pkt[5:9], id)
	return pkt
}

// BuildRPTC constructs the exact 302-byte RPTC configuration packet matching
// DMRGateway::getConfig() and CDMRNetwork::writeConfig():
//
//   Offset  Len  Field
//   0..3      4  "RPTC"
//   4..7      4  DMR ID (uint32 BE)
//   8..15     8  Callsign (left-aligned, space-padded)
//   16..24    9  RX Frequency Hz (%09u)
//   25..33    9  TX Frequency Hz (%09u)
//   34..35    2  Power Watts (%02u, clamped 0..99)
//   36..37    2  Color Code (%02u, clamped 0..15)
//   38..45    8  Latitude (%8.8s of %08f, or "0.000000" if !SendLoc)
//   46..54    9  Longitude (%9.9s of %09f, or "00.000000" if !SendLoc)
//   55..57    3  Height meters (%03d, clamped 0..999)
//   58..77   20  Location (left-aligned, space-padded)
//   78..96   19  Description (left-aligned, space-padded)
//   97        1  Slots ('3'=duplex S1+S2, '1'=S1, '2'=S2, '0'=none, '4'=simplex)
//   98..221 124  URL (left-aligned, space-padded)
//   222..261 40  Software ID (left-aligned, space-padded)
//   262..301 40  Package ID (left-aligned, space-padded)
//   Total:  302 bytes
func BuildRPTC(cfg RPTCConfig) [RPTCLen]byte {
	var pkt [RPTCLen]byte

	copy(pkt[0:4], "RPTC")
	binary.BigEndian.PutUint32(pkt[4:8], cfg.ID)

	lat := cfg.Latitude
	if math.IsNaN(lat) || math.IsInf(lat, 0) || lat > 90.0 || lat < -90.0 {
		lat = 0.0
	}
	lon := cfg.Longitude
	if math.IsNaN(lon) || math.IsInf(lon, 0) || lon > 180.0 || lon < -180.0 {
		lon = 0.0
	}

	height := cfg.Height
	if height > 999 {
		height = 999
	} else if height < 0 {
		height = 0
	}

	power := cfg.Power
	if power > 99 {
		power = 99
	}

	cc := cfg.ColorCode
	if cc > 15 {
		cc = 15
	}

	var slots byte = '0'
	if cfg.Duplex {
		switch {
		case cfg.Slot1 && cfg.Slot2:
			slots = '3'
		case cfg.Slot1 && !cfg.Slot2:
			slots = '1'
		case !cfg.Slot1 && cfg.Slot2:
			slots = '2'
		}
	} else {
		slots = '4'
	}

	rxFreq := cfg.RXFrequency
	if rxFreq > 999999999 {
		rxFreq = 999999999
	}
	txFreq := cfg.TXFrequency
	if txFreq > 999999999 {
		txFreq = 999999999
	}

	softID := cfg.SoftwareID
	if softID == "" {
		softID = DefaultSoftID
	}
	pkgID := cfg.PackageID
	if pkgID == "" {
		pkgID = DefaultPkgID
	}

	latStr := padLeftTrunc(fmt.Sprintf("%08f", lat), 8)
	lonStr := padLeftTrunc(fmt.Sprintf("%09f", lon), 9)
	if !cfg.SendLoc {
		// Exact 17-byte mask used in CDMRNetwork::writeConfig() at offset 38:
		// "0.00000000.000000" -> lat="0.000000", lon="00.000000"
		latStr = "0.000000"
		lonStr = "00.000000"
	}

	copy(pkt[8:16], padRightTrunc(cfg.Callsign, 8))
	copy(pkt[16:25], fmt.Sprintf("%09d", rxFreq))
	copy(pkt[25:34], fmt.Sprintf("%09d", txFreq))
	copy(pkt[34:36], fmt.Sprintf("%02d", power))
	copy(pkt[36:38], fmt.Sprintf("%02d", cc))
	copy(pkt[38:46], latStr)
	copy(pkt[46:55], lonStr)
	copy(pkt[55:58], fmt.Sprintf("%03d", height))
	copy(pkt[58:78], padRightTrunc(cfg.Location, 20))
	copy(pkt[78:97], padRightTrunc(cfg.Description, 19))
	pkt[97] = slots
	copy(pkt[98:222], padRightTrunc(cfg.URL, 124))
	copy(pkt[222:262], padRightTrunc(softID, 40))
	copy(pkt[262:302], padRightTrunc(pkgID, 40))

	return pkt
}

// padRightTrunc returns a string of exact byte length n, truncating or right-padding with spaces.
func padRightTrunc(s string, n int) string {
	b := []byte(s)
	if len(b) >= n {
		return string(b[:n])
	}
	out := make([]byte, n)
	copy(out, b)
	for i := len(b); i < n; i++ {
		out[i] = ' '
	}
	return string(out)
}

// padLeftTrunc returns a string of exact byte length n, truncating the right or left-padding with spaces.
func padLeftTrunc(s string, n int) string {
	b := []byte(s)
	if len(b) >= n {
		return string(b[:n])
	}
	out := make([]byte, n)
	pad := n - len(b)
	for i := 0; i < pad; i++ {
		out[i] = ' '
	}
	copy(out[pad:], b)
	return string(out)
}

// EncodeDMRD serializes a DMRFrame into a 55-byte DMR Homebrew DMRD packet.
// Layout matches DMRGateway/DMRNetwork.cpp::write() and MMDVMHost/DMRNetwork.cpp::write():
//   0..3:   "DMRD"
//   4:      SeqNo
//   5..7:   24-bit BE SrcID
//   8..10:  24-bit BE DstID
//   11..14: 32-bit BE Repeater ID
//   15:     Flags: bit7=slot(0=S1,1=S2) | bit6=callType(0=Group,1=Private) | bits5..4=frameType | bits3..0=dtype/N
//   16..19: 32-bit BE StreamID
//   20..52: 33-byte DMR burst payload
//   53:     BER
//   54:     RSSI
func EncodeDMRD(frame *model.DMRFrame, repeaterID uint32) [DMRDLen]byte {
	var buf [DMRDLen]byte
	buf[0] = 'D'
	buf[1] = 'M'
	buf[2] = 'R'
	buf[3] = 'D'

	buf[4] = frame.SeqNo

	buf[5] = byte(frame.SrcID >> 16)
	buf[6] = byte(frame.SrcID >> 8)
	buf[7] = byte(frame.SrcID)

	buf[8] = byte(frame.DstID >> 16)
	buf[9] = byte(frame.DstID >> 8)
	buf[10] = byte(frame.DstID)

	binary.BigEndian.PutUint32(buf[11:15], repeaterID)

	var flags byte
	if frame.SlotNo == 2 {
		flags |= 0x80
	}
	if frame.FLCO != model.FLCOGroup {
		flags |= 0x40
	}

	switch frame.DataType {
	case model.DTVoiceSync:
		flags |= 0x10
	case model.DTVoice:
		flags |= frame.N & 0x0F
	default:
		flags |= 0x20 | (byte(frame.DataType) & 0x0F)
	}
	buf[15] = flags

	binary.BigEndian.PutUint32(buf[16:20], frame.StreamID)
	copy(buf[20:53], frame.Data[:])
	buf[53] = frame.BER
	buf[54] = frame.RSSI

	return buf
}

// DecodeDMRD parses a 55-byte (or legacy 53-byte) DMRD packet into a model.DMRFrame and repeater ID.
func DecodeDMRD(pkt []byte) (*model.DMRFrame, uint32, error) {
	if len(pkt) != DMRDLen && len(pkt) != DMRDLegacyLen {
		return nil, 0, fmt.Errorf("%w: unexpected DMRD length %d", ErrInvalidPacket, len(pkt))
	}
	if pkt[0] != 'D' || pkt[1] != 'M' || pkt[2] != 'R' || pkt[3] != 'D' {
		return nil, 0, fmt.Errorf("%w: bad DMRD magic", ErrInvalidPacket)
	}

	f := &model.DMRFrame{
		SeqNo: pkt[4],
		SrcID: uint32(pkt[5])<<16 | uint32(pkt[6])<<8 | uint32(pkt[7]),
		DstID: uint32(pkt[8])<<16 | uint32(pkt[9])<<8 | uint32(pkt[10]),
	}

	repeaterID := binary.BigEndian.Uint32(pkt[11:15])

	flags := pkt[15]
	if flags&0x80 != 0 {
		f.SlotNo = 2
	} else {
		f.SlotNo = 1
	}

	if flags&0x40 != 0 {
		f.FLCO = model.FLCOUserUser
	} else {
		f.FLCO = model.FLCOGroup
	}

	dataSync := (flags & 0x20) != 0
	voiceSync := (flags & 0x10) != 0
	switch {
	case dataSync:
		f.DataType = model.DataType(flags & 0x0F)
		f.N = 0
	case voiceSync:
		f.DataType = model.DTVoiceSync
		f.N = 0
	default:
		f.DataType = model.DTVoice
		f.N = flags & 0x0F
	}

	f.StreamID = binary.BigEndian.Uint32(pkt[16:20])
	copy(f.Data[:], pkt[20:53])

	if len(pkt) == DMRDLen {
		f.BER = pkt[53]
		f.RSSI = pkt[54]
	}

	return f, repeaterID, nil
}

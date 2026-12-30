// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   DMRSlot.cpp
//
// Copyright (C) 2015-2021,2023,2025-2026 Jonathan Naylor G4KLX
// Copyright (C) 2026 Adrian Musceac YO8RZZ
//
// The original is licensed under the GNU General Public License, version 2 only.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package dmr

import (
	"math"
	"math/rand/v2"
	"time"

	"monsdvm/internal/model"
)

const (
	talkerIDNone   byte = 0x00
	talkerIDHeader byte = 0x01
	talkerIDBlock1 byte = 0x02
	talkerIDBlock2 byte = 0x04
	talkerIDBlock3 byte = 0x08

	noHeadersSimplex = 8
	noHeadersDuplex  = 3
	noPreambleCSBK   = 15

	maxTXQueueFrames = 256
	netWatchdogDur   = 1500 * time.Millisecond
	packetTimerDur   = 50 * time.Millisecond
)

type netSlotState uint8

const (
	netStateIdle netSlotState = iota
	netStateAudio
	netStateData
)

// Slot implements the per-timeslot DMR RF & Network state machine (port of MMDVMHost DMRSlot.cpp).
type Slot struct {
	ctrl   *Controller
	slotNo uint8

	enabled        bool
	duplex         bool
	colorCode      uint8
	selfOnly       bool
	dmrID          uint32
	embeddedLCOnly bool
	dumpTAData     bool
	callHangFrames int
	ovcm           uint8
	timeout        time.Duration
	jitterTime     time.Duration
	jitterSlots    int

	idleFrame [FrameLengthBytes + 2]byte
	txQueue   [][FrameLengthBytes + 2]byte

	rfState  RFState
	netState netSlotState

	// RF path state
	rfLC             *LC
	rfEmbeddedLC     EmbeddedData
	rfEmbeddedData   [2]EmbeddedData
	rfEmbeddedReadN  int
	rfEmbeddedWriteN int
	rfTalkerID       byte
	rfTalkerAlias    TalkerAlias
	rfSeqNo          uint8
	rfN              uint8
	lastRFN          uint8
	rfStreamID       uint32
	rfFrames         uint32
	rfBits           uint32
	rfErrs           uint32
	rfTimeout        bool
	rfTimeoutRunning bool
	rfTimeoutAt      time.Time
	rfStartTime      time.Time
	rfLHID           uint64

	// RSSI stats for active RF call
	rssi      int
	minRSSI   int
	maxRSSI   int
	sumRSSI   int
	rssiCount int

	// Network path state
	netLC             *LC
	netEmbeddedLC     EmbeddedData
	netEmbeddedData   [2]EmbeddedData
	netEmbeddedReadN  int
	netEmbeddedWriteN int
	netTalkerID       byte
	netTalkerAlias    TalkerAlias
	netN              uint8
	netStreamID       uint32
	netNetworkName    string
	netFrames         uint32
	netLost           uint32
	netBits           uint32
	netErrs           uint32
	netTimeout        bool
	netTimeoutRunning bool
	netTimeoutAt      time.Time
	netWatchdogAt     time.Time
	packetTimerActive bool
	packetTimerAt     time.Time
	netElapsedAt      time.Time
	netStartTime      time.Time
	netLHID           uint64
	preemptedStreamID uint32
	preemptedUntil    time.Time

	lastFrame      [FrameLengthBytes + 2]byte
	lastFrameValid bool

	fec AMBEFEC

	activity model.SlotActivity
}

func newSlot(ctrl *Controller, slotNo uint8) *Slot {
	cfg := ctrl.cfg
	timeoutSec := cfg.General.Timeout
	if timeoutSec <= 0 {
		timeoutSec = 240
	}
	callHang := cfg.DMR.CallHang
	if callHang <= 0 {
		callHang = 3
	}
	jitterMs := cfg.DMR.Jitter
	if jitterMs < 0 {
		jitterMs = 0
	}
	jitterSlots := 0
	if jitterMs > 0 {
		jitterSlots = int(math.Ceil(float64(jitterMs)/360.0)) * 6
	}

	enabled := cfg.DMR.Slot1
	if slotNo == 2 {
		enabled = cfg.DMR.Slot2
	}

	s := &Slot{
		ctrl:           ctrl,
		slotNo:         slotNo,
		enabled:        enabled,
		duplex:         cfg.General.Duplex,
		colorCode:      cfg.DMR.ColorCode,
		selfOnly:       cfg.DMR.SelfOnly,
		dmrID:          cfg.DMR.ID,
		embeddedLCOnly: cfg.DMR.EmbeddedLCOnly,
		dumpTAData:     cfg.DMR.DumpTAData,
		callHangFrames: callHang * 17,
		ovcm:           cfg.DMR.OVCM,
		timeout:        time.Duration(timeoutSec) * time.Second,
		jitterTime:     time.Duration(jitterMs) * time.Millisecond,
		jitterSlots:    jitterSlots,
		rfState:        RFSListening,
		netState:       netStateIdle,
		rfBits:         1,
		netBits:        1,
		activity: model.SlotActivity{
			Slot: slotNo,
		},
	}

	if s.dmrID == 0 {
		s.dmrID = cfg.General.ID
	}

	s.idleFrame = DMRIdleData
	st := SlotType{ColorCode: s.colorCode, DataType: uint8(model.DTIdle)}
	st.Encode(s.idleFrame[2:])

	return s
}

// State returns the unified slot state.
func (s *Slot) State() RFState {
	if s.rfState != RFSListening {
		return s.rfState
	}
	switch s.netState {
	case netStateAudio:
		return RFSRelayingNetAudio
	case netStateData:
		return RFSRelayingNetData
	default:
		return RFSListening
	}
}

func (s *Slot) isBusy() bool {
	return s.rfState != RFSListening || s.netState != netStateIdle
}

func (s *Slot) hasQueued() bool {
	return len(s.txQueue) > 0
}

func (s *Slot) popTXFrame() ([FrameLengthBytes + 2]byte, bool) {
	if len(s.txQueue) == 0 {
		return [FrameLengthBytes + 2]byte{}, false
	}
	f := s.txQueue[0]
	s.txQueue = s.txQueue[1:]
	if len(s.txQueue) == 0 {
		s.txQueue = s.txQueue[:0]
	}
	return f, true
}

func (s *Slot) setEnabled(enabled bool) {
	if !enabled && s.enabled {
		s.txQueue = s.txQueue[:0]
		s.writeEndRF(false)
		s.writeEndNet(false)
	}
	s.enabled = enabled
}

func (s *Slot) validateSrcID(srcID uint32) bool {
	if srcID == 0 {
		return false
	}
	if s.selfOnly {
		var own bool
		switch {
		case s.dmrID > 99999999:
			own = srcID == s.dmrID/100
		case s.dmrID > 9999999:
			own = srcID == s.dmrID/10
		default:
			own = srcID == s.dmrID
		}
		return own
	}
	prefix := srcID / 10000
	return prefix >= 1 && prefix <= 999
}

func (s *Slot) validateTGID(group bool, dstID uint32) bool {
	if !group {
		return true
	}
	return dstID != 0
}

func nextStreamID() uint32 {
	id := rand.Uint32()
	if id == 0 {
		id = 1
	}
	return id
}

func (s *Slot) writeQueueRF(frame []byte) {
	if s.netState != netStateIdle {
		return
	}
	if len(s.txQueue) >= maxTXQueueFrames {
		return
	}
	var item [FrameLengthBytes + 2]byte
	copy(item[:], frame)
	s.txQueue = append(s.txQueue, item)
}

func (s *Slot) writeQueueNet(frame []byte) {
	if len(s.txQueue) >= maxTXQueueFrames {
		return
	}
	var item [FrameLengthBytes + 2]byte
	copy(item[:], frame)
	s.txQueue = append(s.txQueue, item)
}

func (s *Slot) writeNetworkRF(frame []byte, dataType model.DataType, flco model.FLCO, srcID, dstID uint32, errors uint8, now time.Time) {
	if s.netState != netStateIdle {
		return
	}
	var rssiPos uint8
	if s.rssi < 0 {
		v := -s.rssi
		if v > 255 {
			v = 255
		}
		rssiPos = uint8(v)
	}

	out := &model.DMRFrame{
		SlotNo:    s.slotNo,
		SrcID:     srcID,
		DstID:     dstID,
		FLCO:      flco,
		DataType:  dataType,
		N:         s.rfN,
		SeqNo:     s.rfSeqNo,
		StreamID:  s.rfStreamID,
		BER:       errors,
		RSSI:      rssiPos,
		Timestamp: now,
	}
	copy(out.Data[:], frame[2:FrameLengthBytes+2])
	s.rfSeqNo++

	s.ctrl.emitNetFrame(out)
}

// writeModem processes a single RF burst received from the hardware modem.
// Expected input format matches MMDVMHost CModem::readDMRData1/2:
//   - [TagLost] (len 1)
//   - [TagData|TagEOT, control, 33-byte DMR payload] (len 35)
//   - [TagData|TagEOT, control, 33-byte DMR payload, rssiHi, rssiLo] (len 37)
func (s *Slot) writeModem(in []byte, now time.Time) bool {
	if !s.enabled || len(in) == 0 {
		return false
	}

	if in[0] == TagLost {
		switch s.rfState {
		case RFSRelayingRFAudio:
			s.finishRFCall(now)
			wasTimeout := s.rfTimeout
			s.writeEndRF(!wasTimeout)
			return !wasTimeout
		case RFSRelayingRFData:
			s.finishRFCall(now)
			s.writeEndRF(false)
			return false
		default:
			s.rfState = RFSListening
			return false
		}
	}

	if len(in) < FrameLengthBytes+2 {
		return false
	}

	// Parse optional 2-byte big-endian raw RSSI appended after the 33-byte payload.
	if len(in) >= FrameLengthBytes+4 {
		raw := uint16(in[35])<<8 | uint16(in[36])
		dbm := s.ctrl.interpolateRSSI(raw)
		if dbm != 0 {
			s.rssi = dbm
			if s.rssiCount == 0 {
				s.minRSSI = dbm
				s.maxRSSI = dbm
			} else {
				if dbm < s.minRSSI {
					s.minRSSI = dbm
				}
				if dbm > s.maxRSSI {
					s.maxRSSI = dbm
				}
			}
			s.sumRSSI += dbm
			s.rssiCount++
		}
	}

	var frame [FrameLengthBytes + 2]byte
	copy(frame[:], in[:FrameLengthBytes+2])

	control := frame[1]
	dataSync := (control & DMRSyncData) == DMRSyncData
	audioSync := (control & DMRSyncAudio) == DMRSyncAudio

	if dataSync {
		dataType := model.DataType(control & DTMask)
		slotType := SlotType{ColorCode: s.colorCode, DataType: uint8(dataType)}

		switch dataType {
		case model.DTVoiceLCHeader:
			if s.rfState == RFSRelayingRFAudio {
				return true
			}

			var rxST SlotType
			rxST.Decode(frame[2:])
			if rxST.ColorCode != s.colorCode {
				return false
			}

			lc, ok := DecodeFullLC(frame[2:], model.DTVoiceLCHeader)
			if !ok {
				return false
			}
			if lc.PF {
				s.rfState = RFSListening
				return false
			}
			if !s.validateSrcID(lc.SrcID) || !s.validateTGID(lc.FLCO == model.FLCOGroup, lc.DstID) {
				s.rfState = RFSListening
				return false
			}

			if s.ovcm == 2 || s.ovcm == 3 {
				lc.SetOVCM(true)
			}

			s.rfLC = lc
			s.rfStreamID = nextStreamID()
			s.rfEmbeddedLC.SetLC(s.rfLC)
			s.rfEmbeddedData[0].SetLC(s.rfLC)
			s.rfEmbeddedData[1].SetLC(s.rfLC)

			EncodeFullLC(s.rfLC, frame[2:], model.DTVoiceLCHeader)
			slotType.Encode(frame[2:])
			AddDMRDataSync(frame[2:], s.duplex)

			frame[0] = TagData
			frame[1] = 0x00

			s.rfTimeoutRunning = true
			s.rfTimeoutAt = now.Add(s.timeout)
			s.rfTimeout = false
			s.rfStartTime = now

			s.rfFrames = 0
			s.rfSeqNo = 0
			s.rfN = 0
			s.lastRFN = 0
			s.rfBits = 1
			s.rfErrs = 0

			s.rfEmbeddedReadN = 0
			s.rfEmbeddedWriteN = 1
			s.rfTalkerID = talkerIDNone
			s.rfTalkerAlias.Reset()

			if s.rssi != 0 {
				s.minRSSI = s.rssi
				s.maxRSSI = s.rssi
				s.sumRSSI = s.rssi
				s.rssiCount = 1
			} else {
				s.minRSSI = 0
				s.maxRSSI = 0
				s.sumRSSI = 0
				s.rssiCount = 0
			}

			if s.duplex {
				s.preemptNetForRF(now)
				s.txQueue = s.txQueue[:0]
				s.ctrl.abortModemSlot(s.slotNo)
				for i := 0; i < noHeadersDuplex; i++ {
					s.writeQueueRF(frame[:])
				}
			}

			s.writeNetworkRF(frame[:], model.DTVoiceLCHeader, s.rfLC.FLCO, s.rfLC.SrcID, s.rfLC.DstID, 0, now)
			s.rfState = RFSRelayingRFAudio

			if s.netState == netStateIdle {
				s.ctrl.setShortLC(s.slotNo, s.rfLC.DstID, s.rfLC.FLCO, ActivityVoice)
				s.startRFActivity(s.rfLC.SrcID, s.rfLC.DstID, s.rfLC.FLCO, now)
			}
			return true

		case model.DTPIHeader:
			if s.rfState != RFSRelayingRFAudio || s.rfLC == nil {
				return false
			}
			slotType.Encode(frame[2:])
			AddDMRDataSync(frame[2:], s.duplex)

			var bptc BPTC19696
			var payload [12]byte
			bptc.Decode(frame[2:], payload[:])
			bptc.Encode(payload[:], frame[2:])

			frame[0] = TagData
			frame[1] = 0x00
			return true

		case model.DTTerminatorWithLC:
			if s.rfState != RFSRelayingRFAudio || s.rfLC == nil {
				return false
			}

			EncodeFullLC(s.rfLC, frame[2:], model.DTTerminatorWithLC)
			slotType.Encode(frame[2:])
			AddDMRDataSync(frame[2:], s.duplex)

			wasTimeout := s.rfTimeout
			if !wasTimeout {
				frame[0] = TagEOT
				frame[1] = 0x00
				s.writeNetworkRF(frame[:], model.DTTerminatorWithLC, s.rfLC.FLCO, s.rfLC.SrcID, s.rfLC.DstID, 0, now)
				if s.duplex {
					for i := 0; i < s.callHangFrames; i++ {
						s.writeQueueRF(frame[:])
					}
				}
			}

			s.finishRFCall(now)
			s.writeEndRF(false)
			return !wasTimeout

		case model.DTDataHeader:
			if s.rfState == RFSRelayingRFData {
				return true
			}

			var rxST SlotType
			rxST.Decode(frame[2:])
			if rxST.ColorCode != s.colorCode {
				return false
			}

			var dh DataHeader
			if !dh.Decode(frame[2:]) {
				return false
			}
			if !s.validateSrcID(dh.SrcID) || !s.validateTGID(dh.GI, dh.DstID) {
				s.rfState = RFSListening
				return false
			}

			flco := model.FLCOUserUser
			if dh.GI {
				flco = model.FLCOGroup
			}
			s.rfFrames = dh.Blocks
			s.rfLC = NewLC(flco, dh.SrcID, dh.DstID)
			s.rfStreamID = nextStreamID()
			s.rfSeqNo = 0
			s.rfN = 0
			s.rfStartTime = now

			dh.Encode(frame[2:])
			slotType.Encode(frame[2:])
			AddDMRDataSync(frame[2:], s.duplex)

			if s.rfFrames == 0 {
				frame[0] = TagEOT
			} else {
				frame[0] = TagData
			}
			frame[1] = 0x00

			if s.duplex {
				s.writeQueueRF(frame[:])
			}
			s.writeNetworkRF(frame[:], model.DTDataHeader, flco, dh.SrcID, dh.DstID, 0, now)
			s.rfState = RFSRelayingRFData

			if s.netState == netStateIdle {
				s.ctrl.setShortLC(s.slotNo, dh.DstID, flco, ActivityData)
				s.startRFActivity(dh.SrcID, dh.DstID, flco, now)
			}
			if s.rfFrames == 0 {
				s.finishRFCall(now)
				s.writeEndRF(false)
			}
			return true

		case model.DTCSBK:
			var rxST SlotType
			rxST.Decode(frame[2:])
			if rxST.ColorCode != s.colorCode {
				return false
			}

			csbk := NewCSBK()
			if !csbk.Decode(frame[2:]) {
				return false
			}
			if csbk.CSBKO == CSBKOBSDwnAct {
				return false
			}
			if s.ovcm == 2 || s.ovcm == 3 {
				csbk.SetOVCM(true)
			}
			if csbk.SrcID != 0 || csbk.DstID != 0 {
				if !s.validateSrcID(csbk.SrcID) || !s.validateTGID(csbk.GI, csbk.DstID) {
					s.rfState = RFSListening
					return false
				}
			}

			csbk.Encode(frame[2:])
			slotType.Encode(frame[2:])
			AddDMRDataSync(frame[2:], s.duplex)

			frame[0] = TagData
			frame[1] = 0x00
			if s.duplex {
				s.writeQueueRF(frame[:])
			}

			flco := model.FLCOUserUser
			if csbk.GI {
				flco = model.FLCOGroup
			}
			if s.rfStreamID == 0 {
				s.rfStreamID = nextStreamID()
			}
			s.writeNetworkRF(frame[:], model.DTCSBK, flco, csbk.SrcID, csbk.DstID, 0, now)

			if s.netState == netStateIdle && csbk.CSBKO == CSBKOPrecCSBK && csbk.DataContent {
				s.ctrl.setShortLC(s.slotNo, csbk.DstID, flco, ActivityData)
			}
			return true

		case model.DTRate12Data, model.DTRate34Data, model.DTRate1Data:
			if s.rfState != RFSRelayingRFData || s.rfFrames == 0 || s.rfLC == nil {
				return false
			}
			if dataType == model.DTRate12Data {
				var bptc BPTC19696
				var payload [12]byte
				bptc.Decode(frame[2:], payload[:])
				bptc.Encode(payload[:], frame[2:])
			}
			slotType.Encode(frame[2:])
			AddDMRDataSync(frame[2:], s.duplex)

			s.rfFrames--
			if s.rfFrames == 0 {
				frame[0] = TagEOT
			} else {
				frame[0] = TagData
			}
			frame[1] = 0x00

			if s.duplex {
				s.writeQueueRF(frame[:])
			}
			s.writeNetworkRF(frame[:], dataType, s.rfLC.FLCO, s.rfLC.SrcID, s.rfLC.DstID, 0, now)
			if s.rfFrames == 0 {
				s.finishRFCall(now)
				s.writeEndRF(false)
			}
			return true
		}
		return false
	}

	if audioSync {
		switch s.rfState {
		case RFSRelayingRFAudio:
			if s.rfLC == nil {
				return false
			}
			s.lastRFN = 0
			s.rfN = 0
			AddDMRAudioSync(frame[2:], s.duplex)

			var errors uint
			if s.rfLC.FID == FIDETSI || s.rfLC.FID == FIDDMRA {
				errors = s.fec.RegenerateDMR(frame[2:])
				s.rfErrs += uint32(errors)
			}
			s.rfBits += 141
			s.rfFrames++

			s.rfEmbeddedReadN = (s.rfEmbeddedReadN + 1) % 2
			s.rfEmbeddedWriteN = (s.rfEmbeddedWriteN + 1) % 2
			s.rfEmbeddedData[s.rfEmbeddedWriteN].Reset()

			s.updateRFActivity(now)

			if !s.rfTimeout {
				frame[0] = TagData
				frame[1] = 0x00
				if s.duplex {
					s.writeQueueRF(frame[:])
				}
				s.writeNetworkRF(frame[:], model.DTVoiceSync, s.rfLC.FLCO, s.rfLC.SrcID, s.rfLC.DstID, uint8(errors), now)
				return true
			}
			return false

		case RFSListening:
			s.rfEmbeddedLC.Reset()
			s.rfState = RFSLateEntry
			return false
		}
		return false
	}

	// Non-sync voice bursts (B..F, N = 1..5)
	switch s.rfState {
	case RFSRelayingRFAudio:
		if s.rfLC == nil {
			return false
		}
		n := control & 0x0F
		if n > 5 || n == s.lastRFN || n != s.lastRFN+1 {
			return false
		}
		s.rfN = n
		s.lastRFN = n

		var errors uint
		if s.rfLC.FID == FIDETSI || s.rfLC.FID == FIDDMRA {
			errors = s.fec.RegenerateDMR(frame[2:])
			s.rfErrs += uint32(errors)
		}
		s.rfBits += 141
		s.rfFrames++

		var emb EMB
		emb.Decode(frame[2:])
		lcss := emb.LCSS

		if s.rfEmbeddedData[s.rfEmbeddedWriteN].AddData(frame[2:], lcss) {
			flco := s.rfEmbeddedData[s.rfEmbeddedWriteN].FLCO()
			if raw, ok := s.rfEmbeddedData[s.rfEmbeddedWriteN].RawData(); ok {
				s.handleEmbeddedTalkerAlias(true, flco, raw[:])
			}
		}

		if s.rfEmbeddedData[s.rfEmbeddedReadN].IsValid() {
			lcss = s.rfEmbeddedData[s.rfEmbeddedReadN].GetData(frame[2:], s.rfN)
		} else {
			lcss = s.rfEmbeddedLC.GetData(frame[2:], s.rfN)
		}

		emb.ColorCode = s.colorCode
		emb.LCSS = lcss
		emb.Encode(frame[2:])

		s.updateRFActivity(now)

		if !s.rfTimeout {
			frame[0] = TagData
			frame[1] = 0x00
			s.writeNetworkRF(frame[:], model.DTVoice, s.rfLC.FLCO, s.rfLC.SrcID, s.rfLC.DstID, uint8(errors), now)

			if s.embeddedLCOnly {
				lcss = s.rfEmbeddedLC.GetData(frame[2:], s.rfN)
				emb.ColorCode = s.colorCode
				emb.LCSS = lcss
				emb.Encode(frame[2:])
			}
			if s.duplex {
				s.writeQueueRF(frame[:])
			}
			return true
		}
		return false

	case RFSLateEntry:
		var emb EMB
		emb.Decode(frame[2:])
		if emb.ColorCode != s.colorCode {
			return false
		}
		s.rfEmbeddedLC.AddData(frame[2:], emb.LCSS)
		lc, ok := s.rfEmbeddedLC.GetLC()
		if !ok {
			return false
		}
		if lc.PF || !s.validateSrcID(lc.SrcID) || !s.validateTGID(lc.FLCO == model.FLCOGroup, lc.DstID) {
			s.rfState = RFSListening
			return false
		}
		if s.ovcm == 2 || s.ovcm == 3 {
			lc.SetOVCM(true)
		}

		s.rfLC = lc
		s.rfStreamID = nextStreamID()
		s.rfEmbeddedLC.SetLC(s.rfLC)
		s.rfEmbeddedData[0].SetLC(s.rfLC)
		s.rfEmbeddedData[1].SetLC(s.rfLC)

		// Synthesize Voice LC Header for late entry
		var start [FrameLengthBytes + 2]byte
		AddDMRDataSync(start[2:], s.duplex)
		EncodeFullLC(s.rfLC, start[2:], model.DTVoiceLCHeader)
		st := SlotType{ColorCode: s.colorCode, DataType: uint8(model.DTVoiceLCHeader)}
		st.Encode(start[2:])
		start[0] = TagData
		start[1] = 0x00

		s.rfTimeoutRunning = true
		s.rfTimeoutAt = now.Add(s.timeout)
		s.rfTimeout = false
		s.rfStartTime = now
		s.rfFrames = 0
		s.rfSeqNo = 0
		s.rfBits = 1
		s.rfErrs = 0
		s.rfEmbeddedReadN = 0
		s.rfEmbeddedWriteN = 1
		s.rfTalkerID = talkerIDNone
		s.rfTalkerAlias.Reset()

		if s.duplex {
			s.preemptNetForRF(now)
			s.txQueue = s.txQueue[:0]
			s.ctrl.abortModemSlot(s.slotNo)
			for i := 0; i < noHeadersDuplex; i++ {
				s.writeQueueRF(start[:])
			}
		}
		s.writeNetworkRF(start[:], model.DTVoiceLCHeader, s.rfLC.FLCO, s.rfLC.SrcID, s.rfLC.DstID, 0, now)

		n := control & 0x0F
		if n > 5 {
			return false
		}
		s.rfN = n
		s.lastRFN = n

		emb.ColorCode = s.colorCode
		emb.Encode(frame[2:])

		var errors uint
		if s.rfLC.FID == FIDETSI || s.rfLC.FID == FIDDMRA {
			errors = s.fec.RegenerateDMR(frame[2:])
			s.rfErrs += uint32(errors)
		}
		s.rfBits += 141
		s.rfFrames++

		frame[0] = TagData
		frame[1] = 0x00
		if s.duplex {
			s.writeQueueRF(frame[:])
		}
		s.writeNetworkRF(frame[:], model.DTVoice, s.rfLC.FLCO, s.rfLC.SrcID, s.rfLC.DstID, uint8(errors), now)

		s.rfState = RFSRelayingRFAudio
		if s.netState == netStateIdle {
			s.ctrl.setShortLC(s.slotNo, s.rfLC.DstID, s.rfLC.FLCO, ActivityVoice)
			s.startRFActivity(s.rfLC.SrcID, s.rfLC.DstID, s.rfLC.FLCO, now)
		}
		return true
	}

	return false
}

// writeNetwork processes an incoming DMR frame from the network gateway and queues
// regenerated RF bursts for transmission via the modem.
func (s *Slot) writeNetwork(f *model.DMRFrame, now time.Time) {
	if !s.enabled || f == nil {
		return
	}
	// RF has priority while actively transmitting on this slot.
	if s.rfState != RFSListening {
		return
	}
	// Ignore trailing packets from a network stream that was just preempted by local RF.
	if f.StreamID != 0 && f.StreamID == s.preemptedStreamID {
		if now.Before(s.preemptedUntil) {
			s.preemptedUntil = now.Add(3 * time.Second)
			return
		}
		s.preemptedStreamID = 0
	}

	s.netWatchdogAt = now.Add(netWatchdogDur)

	var frame [FrameLengthBytes + 2]byte
	copy(frame[2:], f.Data[:])

	switch f.DataType {
	case model.DTVoiceLCHeader:
		if s.netState == netStateAudio {
			return
		}
		lc, ok := DecodeFullLC(frame[2:], model.DTVoiceLCHeader)
		if !ok {
			lc = NewLC(f.FLCO, f.SrcID, f.DstID)
		}
		if s.ovcm == 1 || s.ovcm == 3 {
			lc.SetOVCM(true)
		}

		s.netLC = lc
		s.netStreamID = f.StreamID
		s.netNetworkName = f.NetworkName
		s.netEmbeddedLC.SetLC(s.netLC)
		s.netEmbeddedData[0].SetLC(s.netLC)
		s.netEmbeddedData[1].SetLC(s.netLC)

		EncodeFullLC(s.netLC, frame[2:], model.DTVoiceLCHeader)
		st := SlotType{ColorCode: s.colorCode, DataType: uint8(model.DTVoiceLCHeader)}
		st.Encode(frame[2:])
		AddDMRDataSync(frame[2:], s.duplex)

		frame[0] = TagData
		frame[1] = 0x00

		s.lastFrameValid = false
		s.netTimeoutRunning = true
		s.netTimeoutAt = now.Add(s.timeout)
		s.netTimeout = false
		s.netStartTime = now

		s.netFrames = 0
		s.netLost = 0
		s.netBits = 1
		s.netErrs = 0
		s.netEmbeddedReadN = 0
		s.netEmbeddedWriteN = 1
		s.netTalkerID = talkerIDNone
		s.netTalkerAlias.Reset()

		if s.duplex {
			s.txQueue = s.txQueue[:0]
			s.ctrl.abortModemSlot(s.slotNo)
		}
		for i := 0; i < s.jitterSlots; i++ {
			s.writeQueueNet(s.idleFrame[:])
		}
		headers := noHeadersSimplex
		if s.duplex {
			headers = noHeadersDuplex
		}
		for i := 0; i < headers; i++ {
			s.writeQueueNet(frame[:])
		}

		s.netState = netStateAudio
		s.ctrl.setShortLC(s.slotNo, s.netLC.DstID, s.netLC.FLCO, ActivityVoice)
		s.startNetActivity(s.netLC.SrcID, s.netLC.DstID, s.netLC.FLCO, f.NetworkName, now)

	case model.DTPIHeader:
		if s.netState != netStateAudio {
			s.beginNetLateEntry(f, now)
		}
		st := SlotType{ColorCode: s.colorCode, DataType: uint8(model.DTPIHeader)}
		st.Encode(frame[2:])
		AddDMRDataSync(frame[2:], s.duplex)

		var bptc BPTC19696
		var payload [12]byte
		bptc.Decode(frame[2:], payload[:])
		bptc.Encode(payload[:], frame[2:])

		frame[0] = TagData
		frame[1] = 0x00
		s.writeQueueNet(frame[:])

	case model.DTTerminatorWithLC:
		if s.netState != netStateAudio || s.netLC == nil {
			return
		}
		EncodeFullLC(s.netLC, frame[2:], model.DTTerminatorWithLC)
		st := SlotType{ColorCode: s.colorCode, DataType: uint8(model.DTTerminatorWithLC)}
		st.Encode(frame[2:])
		AddDMRDataSync(frame[2:], s.duplex)

		if !s.netTimeout {
			frame[0] = TagEOT
			frame[1] = 0x00
			copies := 3
			if s.duplex {
				copies = s.callHangFrames
			}
			for i := 0; i < copies; i++ {
				s.writeQueueNet(frame[:])
			}
		}

		s.netFrames += 2 // header + terminator
		s.finishNetCall(now)
		s.writeEndNet(false)

	case model.DTVoiceSync:
		if s.netState == netStateIdle {
			s.beginNetLateEntry(f, now)
		}
		if s.netState != netStateAudio || s.netLC == nil {
			return
		}

		if s.netLC.FID == FIDETSI || s.netLC.FID == FIDDMRA {
			s.netErrs += uint32(s.fec.RegenerateDMR(frame[2:]))
		}
		s.netBits += 141

		frame[0] = TagData
		frame[1] = 0x00
		AddDMRAudioSync(frame[2:], s.duplex)

		if s.netFrames == 0 {
			s.lastFrame = frame
			s.lastFrameValid = true
			s.netN = 5
			s.netLost = 0
		}

		if s.insertSilence(frame[:], f.N) {
			if !s.netTimeout {
				s.writeQueueNet(frame[:])
			}
		}

		s.netEmbeddedReadN = (s.netEmbeddedReadN + 1) % 2
		s.netEmbeddedWriteN = (s.netEmbeddedWriteN + 1) % 2
		s.netEmbeddedData[s.netEmbeddedWriteN].Reset()

		s.packetTimerActive = true
		s.packetTimerAt = now.Add(packetTimerDur)
		s.netElapsedAt = now
		s.netFrames++
		s.netN = f.N
		s.updateNetActivity(now)

	case model.DTVoice:
		if s.netState != netStateAudio || s.netLC == nil {
			return
		}

		if s.netLC.FID == FIDETSI || s.netLC.FID == FIDDMRA {
			s.netErrs += uint32(s.fec.RegenerateDMR(frame[2:]))
		}
		s.netBits += 141

		var emb EMB
		emb.Decode(frame[2:])
		lcss := emb.LCSS

		if s.netEmbeddedData[s.netEmbeddedWriteN].AddData(frame[2:], lcss) {
			flco := s.netEmbeddedData[s.netEmbeddedWriteN].FLCO()
			if raw, ok := s.netEmbeddedData[s.netEmbeddedWriteN].RawData(); ok {
				s.handleEmbeddedTalkerAlias(false, flco, raw[:])
			}
		}

		if s.embeddedLCOnly {
			lcss = s.netEmbeddedLC.GetData(frame[2:], f.N)
		} else if s.netEmbeddedData[s.netEmbeddedReadN].IsValid() {
			lcss = s.netEmbeddedData[s.netEmbeddedReadN].GetData(frame[2:], f.N)
		} else {
			lcss = s.netEmbeddedLC.GetData(frame[2:], f.N)
		}

		emb.ColorCode = s.colorCode
		emb.LCSS = lcss
		emb.Encode(frame[2:])

		frame[0] = TagData
		frame[1] = 0x00

		if s.netFrames == 0 {
			s.lastFrame = frame
			s.lastFrameValid = true
			s.netN = 5
			s.netLost = 0
		}

		if s.insertSilence(frame[:], f.N) {
			if !s.netTimeout {
				s.writeQueueNet(frame[:])
			}
		}

		s.packetTimerActive = true
		s.packetTimerAt = now.Add(packetTimerDur)
		s.netElapsedAt = now
		s.netFrames++
		s.netN = f.N
		s.updateNetActivity(now)

	case model.DTDataHeader:
		if s.netState == netStateData {
			return
		}
		var dh DataHeader
		if !dh.Decode(frame[2:]) {
			return
		}
		flco := model.FLCOUserUser
		if dh.GI {
			flco = model.FLCOGroup
		}
		s.netFrames = dh.Blocks
		s.netLC = NewLC(flco, dh.SrcID, dh.DstID)
		s.netNetworkName = f.NetworkName
		s.netStartTime = now

		dh.Encode(frame[2:])
		st := SlotType{ColorCode: s.colorCode, DataType: uint8(model.DTDataHeader)}
		st.Encode(frame[2:])
		AddDMRDataSync(frame[2:], s.duplex)

		if s.netFrames == 0 {
			frame[0] = TagEOT
		} else {
			frame[0] = TagData
		}
		frame[1] = 0x00

		s.writeQueueNet(s.idleFrame[:])
		s.writeQueueNet(s.idleFrame[:])
		s.writeQueueNet(frame[:])

		s.netState = netStateData
		s.ctrl.setShortLC(s.slotNo, dh.DstID, flco, ActivityData)
		s.startNetActivity(dh.SrcID, dh.DstID, flco, f.NetworkName, now)

		if s.netFrames == 0 {
			s.finishNetCall(now)
			s.writeEndNet(false)
		}

	case model.DTCSBK:
		csbk := NewCSBK()
		if !csbk.Decode(frame[2:]) {
			return
		}
		if csbk.CSBKO == CSBKOBSDwnAct {
			return
		}
		if s.ovcm == 1 || s.ovcm == 3 {
			csbk.SetOVCM(true)
		}

		csbk.Encode(frame[2:])
		var st SlotType
		st.Decode(frame[2:])
		st.ColorCode = s.colorCode
		st.DataType = uint8(model.DTCSBK)
		st.Encode(frame[2:])
		AddDMRDataSync(frame[2:], s.duplex)

		frame[0] = TagData
		frame[1] = 0x00

		if csbk.CSBKO == CSBKOPrecCSBK && csbk.DataContent {
			cbf := uint8(noPreambleCSBK) + csbk.CBF - 1
			for i := 0; i < noPreambleCSBK; i++ {
				csbk.SetCBF(cbf)
				csbk.Encode(frame[2:])
				st.Encode(frame[2:])
				AddDMRDataSync(frame[2:], s.duplex)
				s.writeQueueNet(frame[:])
				cbf--
			}
			flco := model.FLCOUserUser
			if csbk.GI {
				flco = model.FLCOGroup
			}
			s.ctrl.setShortLC(s.slotNo, csbk.DstID, flco, ActivityData)
		} else {
			s.writeQueueNet(frame[:])
		}

	case model.DTRate12Data, model.DTRate34Data, model.DTRate1Data:
		if s.netState != netStateData || s.netFrames == 0 {
			s.writeEndNet(false)
			return
		}
		if f.DataType == model.DTRate12Data {
			var bptc BPTC19696
			var payload [12]byte
			bptc.Decode(frame[2:], payload[:])
			bptc.Encode(payload[:], frame[2:])
		}
		st := SlotType{ColorCode: s.colorCode, DataType: uint8(f.DataType)}
		st.Encode(frame[2:])
		AddDMRDataSync(frame[2:], s.duplex)

		s.netFrames--
		if s.netFrames == 0 {
			frame[0] = TagEOT
		} else {
			frame[0] = TagData
		}
		frame[1] = 0x00
		s.writeQueueNet(frame[:])

		if s.netFrames == 0 {
			s.finishNetCall(now)
			s.writeEndNet(false)
		}
	}
}

func (s *Slot) beginNetLateEntry(f *model.DMRFrame, now time.Time) {
	lc := NewLC(f.FLCO, f.SrcID, f.DstID)
	if s.ovcm == 1 || s.ovcm == 3 {
		lc.SetOVCM(true)
	}
	s.netLC = lc
	s.netStreamID = f.StreamID
	s.netNetworkName = f.NetworkName
	s.netEmbeddedLC.SetLC(s.netLC)
	s.netEmbeddedData[0].SetLC(s.netLC)
	s.netEmbeddedData[1].SetLC(s.netLC)

	s.lastFrameValid = false
	s.netTimeoutRunning = true
	s.netTimeoutAt = now.Add(s.timeout)
	s.netTimeout = false
	s.netStartTime = now

	if s.duplex {
		s.txQueue = s.txQueue[:0]
		s.ctrl.abortModemSlot(s.slotNo)
	}
	for i := 0; i < s.jitterSlots; i++ {
		s.writeQueueNet(s.idleFrame[:])
	}

	var start [FrameLengthBytes + 2]byte
	AddDMRDataSync(start[2:], s.duplex)
	EncodeFullLC(s.netLC, start[2:], model.DTVoiceLCHeader)
	st := SlotType{ColorCode: s.colorCode, DataType: uint8(model.DTVoiceLCHeader)}
	st.Encode(start[2:])
	start[0] = TagData
	start[1] = 0x00

	headers := noHeadersSimplex
	if s.duplex {
		headers = noHeadersDuplex
	}
	for i := 0; i < headers; i++ {
		s.writeQueueNet(start[:])
	}

	s.netFrames = 0
	s.netLost = 0
	s.netBits = 1
	s.netErrs = 0
	s.netEmbeddedReadN = 0
	s.netEmbeddedWriteN = 1
	s.netTalkerID = talkerIDNone
	s.netTalkerAlias.Reset()

	s.netState = netStateAudio
	s.ctrl.setShortLC(s.slotNo, s.netLC.DstID, s.netLC.FLCO, ActivityVoice)
	s.startNetActivity(s.netLC.SrcID, s.netLC.DstID, s.netLC.FLCO, f.NetworkName, now)
}

func (s *Slot) insertSilence(frame []byte, seqNo uint8) bool {
	if seqNo == s.netN {
		return false
	}
	expected := (s.netN + 1) % 6
	if expected == seqNo {
		copy(s.lastFrame[:], frame)
		s.lastFrameValid = true
		return true
	}

	count := int((seqNo - expected + 6) % 6)
	s.insertSilenceCount(count)

	copy(s.lastFrame[:], frame)
	s.lastFrameValid = true
	return true
}

func (s *Slot) insertSilenceCount(count int) {
	if count <= 0 || s.netLC == nil {
		return
	}
	var data [FrameLengthBytes + 2]byte
	if s.lastFrameValid {
		copy(data[0:2], s.lastFrame[0:2])
		copy(data[2:11], s.lastFrame[26:35])
		copy(data[26:35], data[2:11])
		copy(data[11:16], data[2:7])
		copy(data[21:26], data[6:11])
	} else {
		data = DMRSilenceData
	}

	n := (s.netN + 1) % 6
	fid := s.netLC.FID
	emb := EMB{ColorCode: s.colorCode}

	for i := 0; i < count; i++ {
		if (fid == FIDETSI || fid == FIDDMRA) && i > 0 {
			data = DMRSilenceData
			s.lastFrameValid = false
		}
		if n == 0 {
			AddDMRAudioSync(data[2:], s.duplex)
		} else {
			lcss := s.netEmbeddedLC.GetData(data[2:], n)
			emb.LCSS = lcss
			emb.Encode(data[2:])
		}
		s.writeQueueNet(data[:])
		s.netN = n
		s.netFrames++
		s.netLost++
		n = (n + 1) % 6
	}
}

func (s *Slot) clock(now time.Time) {
	if s.rfTimeoutRunning && !now.Before(s.rfTimeoutAt) {
		s.rfTimeout = true
		s.rfTimeoutRunning = false
	}
	if s.netTimeoutRunning && !now.Before(s.netTimeoutAt) {
		s.netTimeout = true
		s.netTimeoutRunning = false
	}
	if !s.enabled {
		return
	}

	if s.netState == netStateAudio || s.netState == netStateData {
		if !now.Before(s.netWatchdogAt) {
			if s.netState == netStateAudio {
				s.netFrames++
				s.finishNetCall(now)
				s.writeEndNet(true)
			} else {
				s.finishNetCall(now)
				s.writeEndNet(false)
			}
		}
	}

	if s.netState == netStateAudio && s.packetTimerActive && !now.Before(s.packetTimerAt) {
		if s.jitterTime > 0 && now.Sub(s.netElapsedAt) >= s.jitterTime {
			s.insertSilenceCount(s.jitterSlots)
			s.netElapsedAt = now
		}
		s.packetTimerAt = now.Add(packetTimerDur)
	}
}

func (s *Slot) writeEndRF(writeEnd bool) {
	s.rfState = RFSListening
	if s.netState == netStateIdle {
		s.ctrl.setShortLC(s.slotNo, 0, model.FLCOGroup, ActivityNone)
	}
	if writeEnd && s.netState == netStateIdle && s.duplex && !s.rfTimeout && s.rfLC != nil {
		var data [FrameLengthBytes + 2]byte
		AddDMRDataSync(data[2:], s.duplex)
		EncodeFullLC(s.rfLC, data[2:], model.DTTerminatorWithLC)
		st := SlotType{ColorCode: s.colorCode, DataType: uint8(model.DTTerminatorWithLC)}
		st.Encode(data[2:])
		data[0] = TagEOT
		data[1] = 0x00
		for i := 0; i < s.callHangFrames; i++ {
			s.writeQueueRF(data[:])
		}
	}

	s.rfTimeoutRunning = false
	s.rfTimeout = false
	s.rfFrames = 0
	s.rfErrs = 0
	s.rfBits = 1
	s.rfSeqNo = 0
	s.rfN = 0
	s.lastRFN = 0
	s.rfStreamID = 0
	s.rfLC = nil
	s.rfLHID = 0
}

func (s *Slot) preemptNetForRF(now time.Time) {
	if s.netState == netStateIdle {
		return
	}
	if s.netStreamID != 0 {
		s.preemptedStreamID = s.netStreamID
		s.preemptedUntil = now.Add(5 * time.Second)
	}
	s.finishNetCall(now)
	s.writeEndNet(false)
}

func (s *Slot) writeEndNet(writeEnd bool) {
	s.netState = netStateIdle
	if s.rfState == RFSListening {
		s.ctrl.setShortLC(s.slotNo, 0, model.FLCOGroup, ActivityNone)
	}
	s.lastFrameValid = false

	if writeEnd && !s.netTimeout && s.netLC != nil {
		var data [FrameLengthBytes + 2]byte
		AddDMRDataSync(data[2:], s.duplex)
		EncodeFullLC(s.netLC, data[2:], model.DTTerminatorWithLC)
		st := SlotType{ColorCode: s.colorCode, DataType: uint8(model.DTTerminatorWithLC)}
		st.Encode(data[2:])
		data[0] = TagEOT
		data[1] = 0x00
		copies := 3
		if s.duplex {
			copies = s.callHangFrames
		}
		for i := 0; i < copies; i++ {
			s.writeQueueNet(data[:])
		}
	}

	s.netTimeoutRunning = false
	s.packetTimerActive = false
	s.netTimeout = false
	s.netFrames = 0
	s.netLost = 0
	s.netErrs = 0
	s.netBits = 1
	s.netN = 0
	s.netStreamID = 0
	s.netNetworkName = ""
	s.netLC = nil
	s.netLHID = 0
}

func (s *Slot) handleEmbeddedTalkerAlias(isRF bool, flco model.FLCO, raw []byte) {
	var blockID uint
	var bit byte
	switch flco {
	case model.FLCO(4):
		blockID, bit = 0, talkerIDHeader
	case model.FLCO(5):
		blockID, bit = 1, talkerIDBlock1
	case model.FLCO(6):
		blockID, bit = 2, talkerIDBlock2
	case model.FLCO(7):
		blockID, bit = 3, talkerIDBlock3
	default:
		return
	}

	if isRF {
		if (s.rfTalkerID & bit) != 0 {
			return
		}
		if s.rfTalkerID == talkerIDNone {
			s.rfTalkerAlias.Reset()
		}
		complete := s.rfTalkerAlias.Add(blockID, raw[2:9])
		s.rfTalkerID |= bit
		if complete {
			ta := s.rfTalkerAlias.Get()
			s.activity.TalkerAlias = ta
			s.ctrl.updateLastHeardAlias(s.rfLHID, ta)
			s.ctrl.publishSlotEvent(s.activity)
		}
	} else {
		if (s.netTalkerID & bit) != 0 {
			return
		}
		if s.netTalkerID == talkerIDNone {
			s.netTalkerAlias.Reset()
		}
		complete := s.netTalkerAlias.Add(blockID, raw[2:9])
		s.netTalkerID |= bit
		if complete {
			ta := s.netTalkerAlias.Get()
			s.activity.TalkerAlias = ta
			s.ctrl.updateLastHeardAlias(s.netLHID, ta)
			s.ctrl.publishSlotEvent(s.activity)
		}
	}
}

func (s *Slot) startRFActivity(srcID, dstID uint32, flco model.FLCO, now time.Time) {
	cs, name, country := s.ctrl.lookupID(srcID)
	place := s.ctrl.lookupPlace(srcID)
	netName := ""
	if s.ctrl.rfNetwork != nil {
		netName = s.ctrl.rfNetwork(s.slotNo, srcID, dstID, flco)
	}
	dstName := s.ctrl.resolveTGName(netName, s.slotNo, dstID)
	shown := s.ctrl.shownTarget("", s.slotNo, dstID, flco)
	s.activity = model.SlotActivity{
		Slot:        s.slotNo,
		Active:      true,
		Direction:   model.DirRF,
		SrcID:       srcID,
		SrcCallsign: cs,
		SrcName:     name,
		SrcCountry:  country,
		SrcPlace:    place,
		DstID:       dstID,
		DstShown:    shown,
		DstName:     dstName,
		FLCO:        flco.String(),
		Network:     netName,
		RSSI:        s.rssi,
		StartedAt:   now,
	}
	s.rfLHID = s.ctrl.recordLastHeardStart(model.LastHeardEntry{
		Timestamp:   now,
		Slot:        s.slotNo,
		Direction:   model.DirRF,
		SrcID:       srcID,
		SrcCallsign: cs,
		SrcName:     name,
		SrcCountry:  country,
		SrcPlace:    place,
		DstID:       dstID,
		DstShown:    shown,
		DstName:     dstName,
		FLCO:        flco.String(),
		Network:     netName,
		RSSIdBm:     s.rssi,
		Active:      true,
	})
	s.ctrl.publishSlotEvent(s.activity)
}

func (s *Slot) updateRFActivity(now time.Time) {
	if !s.activity.Active || s.activity.Direction != model.DirRF {
		return
	}
	s.activity.DurationSec = float64(s.rfFrames) * 0.06
	if s.rfBits > 0 {
		s.activity.BER = float64(s.rfErrs*100) / float64(s.rfBits)
	}
	if s.rssi != 0 {
		s.activity.RSSI = s.rssi
	}
}

func (s *Slot) finishRFCall(now time.Time) {
	dur := float64(s.rfFrames) * 0.06
	var ber float64
	if s.rfBits > 1 {
		ber = float64(s.rfErrs*100) / float64(s.rfBits)
	}
	avgRSSI := s.rssi
	if s.rssiCount > 0 {
		avgRSSI = s.sumRSSI / s.rssiCount
	}
	s.ctrl.recordLastHeardEnd(s.rfLHID, dur, 0, ber, avgRSSI, s.activity.TalkerAlias)
	s.activity = model.SlotActivity{Slot: s.slotNo}
	s.ctrl.publishSlotEvent(s.activity)
}

func (s *Slot) startNetActivity(srcID, dstID uint32, flco model.FLCO, netName string, now time.Time) {
	cs, name, country := s.ctrl.lookupID(srcID)
	place := s.ctrl.lookupPlace(srcID)
	dstName := s.ctrl.resolveTGName(netName, s.slotNo, dstID)
	shown := s.ctrl.shownTarget(netName, s.slotNo, dstID, flco)
	s.activity = model.SlotActivity{
		Slot:        s.slotNo,
		Active:      true,
		Direction:   model.DirNet,
		SrcID:       srcID,
		SrcCallsign: cs,
		SrcName:     name,
		SrcCountry:  country,
		SrcPlace:    place,
		DstID:       dstID,
		DstShown:    shown,
		DstName:     dstName,
		FLCO:        flco.String(),
		Network:     netName,
		StartedAt:   now,
	}
	s.netLHID = s.ctrl.recordLastHeardStart(model.LastHeardEntry{
		Timestamp:   now,
		Slot:        s.slotNo,
		Direction:   model.DirNet,
		SrcID:       srcID,
		SrcCallsign: cs,
		SrcName:     name,
		SrcCountry:  country,
		SrcPlace:    place,
		DstID:       dstID,
		DstShown:    shown,
		DstName:     dstName,
		FLCO:        flco.String(),
		Network:     netName,
		Active:      true,
	})
	s.ctrl.publishSlotEvent(s.activity)
}

func (s *Slot) updateNetActivity(now time.Time) {
	if !s.activity.Active || s.activity.Direction != model.DirNet {
		return
	}
	s.activity.DurationSec = float64(s.netFrames) * 0.06
	if s.netBits > 1 {
		s.activity.BER = float64(s.netErrs*100) / float64(s.netBits)
	}
	if s.netFrames > 0 {
		s.activity.Loss = float64(s.netLost*100) / float64(s.netFrames)
	}
}

func (s *Slot) finishNetCall(now time.Time) {
	dur := float64(s.netFrames) * 0.06
	var ber, loss float64
	if s.netBits > 1 {
		ber = float64(s.netErrs*100) / float64(s.netBits)
	}
	if s.netFrames > 0 {
		loss = float64(s.netLost*100) / float64(s.netFrames)
	}
	s.ctrl.recordLastHeardEnd(s.netLHID, dur, loss, ber, 0, s.activity.TalkerAlias)
	s.activity = model.SlotActivity{Slot: s.slotNo}
	s.ctrl.publishSlotEvent(s.activity)
}

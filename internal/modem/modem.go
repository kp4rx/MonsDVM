// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   Modem.cpp
//
// Copyright (C) 2011-2018,2020-2021,2023,2025-2026 Jonathan Naylor G4KLX
// Copyright (C) 2026 Adrian Musceac YO8RZZ
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package modem

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
	"monsdvm/internal/model"
)

const (
	maxFrameBufferLen = 2000
	maxResponses      = 30
	versionRetries    = 6
	txQueueCap        = 32
	rxQueueCap        = 64
	statusIntervalMs  = 250
	playoutIntervalMs = 10
	inactivityMs      = 5000
)

type serialState int

const (
	stateStart serialState = iota
	stateLength1
	stateLength2
	stateType
	stateData
)

type respType int

const (
	respOK respType = iota
	respTimeout
	respErr
)

// Modem manages communication with an MMDVM / MMDVM_HS hardware modem over
// serial UART (protocol v1/v2) or an injected/mock Transport.
//
// All exported methods are safe for concurrent use.
type Modem struct {
	mu  sync.Mutex
	cfg *config.Config

	transport     Transport
	ownsTransport bool
	injected      Transport // transport supplied to New, reused by Reopen

	// Timing knobs (shortened automatically for MockTransport so tests run fast).
	responsePollDelay time.Duration
	versionRetryDelay time.Duration

	// Serial RX framing state machine.
	rxState   serialState
	rxBuf     [maxFrameBufferLen]byte
	rxLen     int
	rxOffset  int
	rxType    uint8
	rxRawBuf  [512]byte
	rxRawHead int
	rxRawTail int

	// DMR RX/TX FIFO queues.
	rxDMR1 [][]byte
	rxDMR2 [][]byte
	txDMR1 [][]byte
	txDMR2 [][]byte

	// The other modes, and which modes the firmware has turned on.
	modes       [modeCount]modeQueue
	modesActive [modeCount]bool
	modesKnown  bool

	// Modem version & capabilities.
	connected       bool
	protocolVersion uint8
	firmware        string
	hwType          HWType
	cpu             string
	udid            string
	capabilities1   uint8
	capabilities2   uint8

	// Live status polled via CMD_GET_STATUS.
	mode        uint8
	tx          bool
	txInhibit   bool
	bsOn        bool     // the duplex transmitter was asked for
	repSpace    [2]uint8 // free places for DMR bursts, as last reported
	topSpace    [2]uint8 // the most ever reported: the buffers were empty
	steady      int      // status reports without a change of repSpace
	cd          bool
	lockout     bool
	adcOverflow bool
	dacOverflow bool
	rxOverflow  bool
	txOverflow  bool
	errState    bool
	dmrSpace1   uint8
	dmrSpace2   uint8
	tunedRX     uint32 // accepted by the modem, with the offsets
	tunedTX     uint32

	// Clocks and timers (in milliseconds).
	statusElapsed     uint32
	playoutElapsed    uint32
	inactivityElapsed uint32
	inactivityRunning bool
	lastPoll          time.Time

	debugFn func(string)
}

// New constructs a Modem for the given configuration and optional Transport.
// If transport is nil and cfg.Modem.Protocol is "mock", Open() automatically
// attaches an internal auto-responding MockTransport emulating an
// MMDVM_HS_Dual_Hat-v1.6.3 board.
func New(cfg *config.Config, transport Transport) *Modem {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	m := &Modem{
		cfg:               cfg,
		transport:         transport,
		injected:          transport,
		mode:              ModeIdle,
		responsePollDelay: 10 * time.Millisecond,
		versionRetryDelay: 250 * time.Millisecond,
	}
	if _, isMock := transport.(*MockTransport); isMock {
		m.responsePollDelay = 0
		m.versionRetryDelay = 0
	}
	return m
}

// SetDebugHandler registers an optional callback invoked when CMD_DEBUG1..5,
// CMD_DEBUG_DUMP, or unexpected CMD_NAK frames are received from the modem.
func (m *Modem) SetDebugHandler(fn func(string)) {
	m.mu.Lock()
	m.debugFn = fn
	m.mu.Unlock()
}

// Open opens the transport (if not injected), queries firmware version, sends
// SET_FREQ and SET_CONFIG, and readies the modem for DMR operation.
func (m *Modem) Open() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.transport == nil {
		if strings.EqualFold(m.cfg.Modem.Protocol, "mock") {
			m.transport = NewAutoMockTransport()
			m.ownsTransport = true
			m.responsePollDelay = 0
			m.versionRetryDelay = 0
		} else {
			t, err := OpenSerial(m.cfg.Modem.Port, m.cfg.Modem.Speed)
			if err != nil {
				return err
			}
			m.transport = t
			m.ownsTransport = true
		}
	}

	m.resetParserLocked()

	if err := m.readVersionLocked(); err != nil {
		m.closeTransportOnFailLocked()
		return err
	}

	if err := m.setFrequencyLocked(); err != nil {
		m.closeTransportOnFailLocked()
		return err
	}

	if err := m.writeConfigLocked(); err != nil {
		m.closeTransportOnFailLocked()
		return err
	}

	m.connected = true
	m.errState = false
	m.statusElapsed = 0
	m.playoutElapsed = 0
	m.inactivityElapsed = 0
	m.inactivityRunning = false
	m.lastPoll = time.Now()
	return nil
}

// Reopen re-establishes contact after Clock reports an error or Open failed. It
// runs the full handshake, so a modem that was reset gets its frequency and
// configuration again. The handshake runs on a separate Modem so that status
// readers and the network side are not blocked while a dead modem times out.
//
// Only the goroutine that calls Clock may call Reopen.
func (m *Modem) Reopen() error {
	m.mu.Lock()
	if m.ownsTransport && m.transport != nil {
		_ = m.transport.Close()
	}
	m.transport = nil
	m.ownsTransport = false
	m.connected = false
	m.tx, m.bsOn = false, false
	m.mode = ModeIdle
	next := New(m.cfg, m.injected)
	m.mu.Unlock()

	if err := next.Open(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.transport, m.ownsTransport = next.transport, next.ownsTransport
	m.responsePollDelay, m.versionRetryDelay = next.responsePollDelay, next.versionRetryDelay
	m.protocolVersion, m.firmware = next.protocolVersion, next.firmware
	m.hwType, m.cpu, m.udid = next.hwType, next.cpu, next.udid
	m.capabilities1, m.capabilities2 = next.capabilities1, next.capabilities2
	m.tunedRX, m.tunedTX = next.tunedRX, next.tunedTX
	m.resetParserLocked()
	m.rxDMR1, m.rxDMR2, m.txDMR1, m.txDMR2 = nil, nil, nil, nil
	m.dmrSpace1, m.dmrSpace2 = 0, 0
	m.modes, m.modesActive, m.modesKnown = [modeCount]modeQueue{}, [modeCount]bool{}, false
	m.connected = true
	m.errState = false
	m.statusElapsed, m.playoutElapsed, m.inactivityElapsed = 0, 0, 0
	m.inactivityRunning = false
	m.lastPoll = time.Now()
	return nil
}

// Close stops TX (best-effort), returns the modem to IDLE, and closes the transport.
func (m *Modem) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	var closeErr error
	if m.transport != nil {
		if m.connected {
			_, _ = m.transport.Write(BuildDMRStartFrame(false))
			_, _ = m.transport.Write(BuildSetModeFrame(ModeIdle))
		}
		closeErr = m.transport.Close()
		if m.ownsTransport {
			m.transport = nil
			m.ownsTransport = false
		}
	}
	m.connected = false
	m.tx = false
	m.mode = ModeIdle
	return closeErr
}

func (m *Modem) closeTransportOnFailLocked() {
	if m.ownsTransport && m.transport != nil {
		_ = m.transport.Close()
		m.transport = nil
		m.ownsTransport = false
	}
}

func (m *Modem) resetParserLocked() {
	m.rxState = stateStart
	m.rxLen = 0
	m.rxOffset = 0
	m.rxType = 0
	m.rxRawHead = 0
	m.rxRawTail = 0
}

func (m *Modem) readVersionLocked() error {
	req := BuildGetVersionFrame()
	for attempt := 0; attempt < versionRetries; attempt++ {
		if err := m.writeAllLocked(req); err != nil {
			return fmt.Errorf("write GET_VERSION: %w", err)
		}

		for i := 0; i < maxResponses; i++ {
			if m.responsePollDelay > 0 {
				time.Sleep(m.responsePollDelay)
			}
			rt := m.getResponseLocked()
			if rt == respErr {
				return errors.New("read error waiting for GET_VERSION")
			}
			if rt == respOK && m.rxType == CmdGetVersion {
				info, err := ParseVersionResponse(m.rxBuf[:m.rxLen])
				if err != nil {
					return err
				}
				m.protocolVersion = info.ProtocolVersion
				m.firmware = info.Description
				m.hwType = info.HWType
				m.cpu = info.CPU
				m.udid = info.UDID
				m.capabilities1 = info.Capabilities1
				m.capabilities2 = info.Capabilities2
				return nil
			}
		}

		if m.versionRetryDelay > 0 && attempt+1 < versionRetries {
			time.Sleep(m.versionRetryDelay)
		}
	}
	return errors.New("modem did not respond to GET_VERSION")
}

// setFrequencyLocked tunes the modem. The offsets correct its crystal, so only
// the modem gets the corrected values; Status reports the configured ones.
func (m *Modem) setFrequencyLocked() error {
	rx := uint32(int64(m.cfg.Info.RXFrequency) + int64(m.cfg.Modem.RXOffset))
	tx := uint32(int64(m.cfg.Info.TXFrequency) + int64(m.cfg.Modem.TXOffset))
	dvmega := m.hwType == HWTypeDVMega
	pocsagFreq := DefaultPOCSAGFreqHz
	if m.cfg.Modes.POCSAG.Enable {
		pocsagFreq = uint32(int64(m.cfg.Modes.POCSAG.Frequency) + int64(m.cfg.Modem.TXOffset))
	}
	frame := BuildSetFrequencyFrame(rx, tx, m.cfg.Modem.RFLevel, pocsagFreq, dvmega)
	if err := m.writeAllLocked(frame); err != nil {
		return fmt.Errorf("write SET_FREQ: %w", err)
	}
	if err := m.waitForAckLocked("SET_FREQ"); err != nil {
		if isSatelliteBand(rx) || isSatelliteBand(tx) {
			return fmt.Errorf("%w (MMDVM_HS firmware blocks satellite bands 145.8-146.0 MHz and 435.0-438.0 MHz)", err)
		}
		return err
	}
	m.tunedRX, m.tunedTX = rx, tx
	return nil
}

// Retune gives an open modem another configuration: frequencies, offsets, duplex
// or simplex and the modes. MMDVM_HS takes over a new frequency only with
// SET_CONFIG, which resets the radio chip, so what is being sent is cut off.
func (m *Modem) Retune(cfg *config.Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.transport == nil {
		return errors.New("modem not open")
	}
	other := cfg.General.Duplex != m.cfg.General.Duplex
	m.cfg = cfg
	m.txDMR1, m.txDMR2 = nil, nil
	if err := m.setFrequencyLocked(); err != nil {
		return err
	}
	if err := m.writeConfigLocked(); err != nil {
		return err
	}
	if other { // the firmware has other buffers for simplex
		m.topSpace = [2]uint8{}
	}
	// What was received until now belongs to the old frequency.
	m.rxDMR1, m.rxDMR2 = nil, nil
	m.dmrSpace1, m.dmrSpace2 = 0, 0
	m.mode, m.tx, m.bsOn = ModeIdle, false, false
	return nil
}

// watchTransmitterLocked keeps the transmitter of a duplex board as it was asked
// for. The firmware remembers that it was started, and the bursts it has not sent
// yet, through a new configuration and a restart of this program, and empties
// its buffers only while transmitting.
func (m *Modem) watchTransmitterLocked(st StatusInfo) {
	space := [2]uint8{st.DMRSpace1, st.DMRSpace2}
	if m.steady++; space != m.repSpace {
		m.steady = 0
	}
	m.repSpace = space
	for i, n := range space {
		m.topSpace[i] = max(m.topSpace[i], n)
	}
	if st.Mode != ModeDMR || !m.cfg.General.Duplex {
		return
	}
	switch {
	case m.bsOn && !st.TX:
		// A start is ignored while the last transmission is ending.
		_ = m.writeAllLocked(BuildDMRStartFrame(true))
	case !m.bsOn && st.TX && m.steady >= 3:
		// Nobody asked for it, and nothing is left to send.
		_ = m.writeAllLocked(BuildDMRStartFrame(false))
	}
}

// DMRSent reports whether the modem has sent all DMR bursts that it got.
func (m *Modem) DMRSent() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.txDMR1) == 0 && len(m.txDMR2) == 0 && m.topSpace[1] > 0 &&
		m.dmrSpace1 >= m.topSpace[0] && m.dmrSpace2 >= m.topSpace[1]
}

// HasOffsets reports whether the offsets do anything: only hotspot boards have a
// radio chip that the modem tunes.
func (m *Modem) HasOffsets() bool {
	return m.HWType() != HWTypeMMDVM
}

// Tuning describes what the modem was tuned to, for the log.
func (m *Modem) Tuning() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fmt.Sprintf("Modem tuned to RX %.6f MHz (offset %+d Hz), TX %.6f MHz (offset %+d Hz)",
		float64(m.tunedRX)/1e6, m.cfg.Modem.RXOffset, float64(m.tunedTX)/1e6, m.cfg.Modem.TXOffset)
}

func isSatelliteBand(hz uint32) bool {
	return (hz >= 145800000 && hz <= 146000000) || (hz >= 435000000 && hz <= 438000000)
}

func (m *Modem) writeConfigLocked() error {
	var frame []byte
	switch m.protocolVersion {
	case 1:
		frame = BuildSetConfig1Frame(m.cfg)
	case 2:
		frame = BuildSetConfig2Frame(m.cfg)
	default:
		return fmt.Errorf("unsupported MMDVM protocol version %d", m.protocolVersion)
	}
	if err := m.writeAllLocked(frame); err != nil {
		return fmt.Errorf("write SET_CONFIG: %w", err)
	}
	return m.waitForAckLocked("SET_CONFIG")
}

func (m *Modem) waitForAckLocked(op string) error {
	nonAckCount := 0
	for i := 0; i < maxResponses; i++ {
		if m.responsePollDelay > 0 {
			time.Sleep(m.responsePollDelay)
		}
		rt := m.getResponseLocked()
		if rt == respErr {
			return fmt.Errorf("read error waiting for %s ACK", op)
		}
		if rt == respTimeout {
			continue
		}
		if m.rxType == CmdAck {
			return nil
		}
		if m.rxType == CmdNak {
			var cmd, reason uint8
			if m.rxLen > m.rxOffset {
				cmd = m.rxBuf[m.rxOffset]
			}
			if m.rxLen > m.rxOffset+1 {
				reason = m.rxBuf[m.rxOffset+1]
			}
			return fmt.Errorf("modem NAK to %s (cmd=0x%02X reason=%d)", op, cmd, reason)
		}
		nonAckCount++
		if nonAckCount >= maxResponses {
			break
		}
	}
	return fmt.Errorf("timeout waiting for %s ACK", op)
}

// Clock advances internal timers by ms milliseconds, polls CMD_GET_STATUS every
// 250ms, processes incoming serial frames into DMR RX queues / status state,
// and drains queued DMR TX frames respecting playout pacing (10ms) and modem
// buffer flow control (dmrSpace1 > 1, dmrSpace2 > 1).
//
// An error means contact with the modem is lost; call Reopen to recover.
func (m *Modem) Clock(ms uint32) (err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer func() {
		if err != nil {
			m.errState = true
			m.connected = false
		}
	}()

	if m.transport == nil {
		return errors.New("modem not open")
	}

	// Poll modem status every 250ms.
	m.statusElapsed += ms
	if m.statusElapsed >= statusIntervalMs {
		m.statusElapsed = 0
		if err := m.writeAllLocked(BuildGetStatusFrame()); err != nil {
			return fmt.Errorf("write GET_STATUS: %w", err)
		}
		if !m.inactivityRunning {
			m.inactivityRunning = true
			m.inactivityElapsed = 0
		}
	}

	if m.inactivityRunning {
		step := ms
		if step > 250 {
			step = 250
		}
		m.inactivityElapsed += step
		if m.inactivityElapsed >= inactivityMs {
			return fmt.Errorf("no status from modem for %d s", inactivityMs/1000)
		}
	}

	// Drain available incoming frames from the transport (capped per tick).
	for i := 0; i < 32; i++ {
		rt := m.getResponseLocked()
		if rt == respTimeout {
			break
		}
		if rt == respErr {
			return errors.New("modem serial read error")
		}
		m.handleFrameLocked()
	}

	// Playout timer gates TX frame writes to 10ms intervals.
	if m.playoutElapsed < playoutIntervalMs {
		m.playoutElapsed += ms
	}
	if m.playoutElapsed < playoutIntervalMs {
		return nil
	}

	sent := false
	if m.dmrSpace1 > 1 && len(m.txDMR1) > 0 {
		if m.mode != ModeDMR {
			if err := m.writeAllLocked(BuildSetModeFrame(ModeDMR)); err != nil {
				return fmt.Errorf("write SET_MODE(DMR): %w", err)
			}
			m.mode = ModeDMR
		}
		frame := m.txDMR1[0]
		m.txDMR1 = m.txDMR1[1:]
		if err := m.writeAllLocked(frame); err != nil {
			return fmt.Errorf("write DMR slot 1: %w", err)
		}
		m.dmrSpace1--
		sent = true
	}

	if m.dmrSpace2 > 1 && len(m.txDMR2) > 0 {
		if m.mode != ModeDMR {
			if err := m.writeAllLocked(BuildSetModeFrame(ModeDMR)); err != nil {
				return fmt.Errorf("write SET_MODE(DMR): %w", err)
			}
			m.mode = ModeDMR
		}
		frame := m.txDMR2[0]
		m.txDMR2 = m.txDMR2[1:]
		if err := m.writeAllLocked(frame); err != nil {
			return fmt.Errorf("write DMR slot 2: %w", err)
		}
		m.dmrSpace2--
		sent = true
	}

	if s, err := m.sendModesLocked(); err != nil {
		return err
	} else if s {
		sent = true
	}

	if sent {
		m.playoutElapsed = 0
	}

	return nil
}

// Poll advances the modem using wall-clock elapsed milliseconds since the
// previous Poll call.
func (m *Modem) Poll() error {
	m.mu.Lock()
	now := time.Now()
	var elapsed uint32
	if !m.lastPoll.IsZero() {
		d := now.Sub(m.lastPoll)
		if d > 0 {
			elapsed = uint32(d / time.Millisecond)
		}
	}
	m.lastPoll = now
	m.mu.Unlock()

	return m.Clock(elapsed)
}

// Run drives Poll() on a 5ms cadence until ctx is cancelled.
func (m *Modem) Run(ctx context.Context) error {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := m.Poll(); err != nil {
				return err
			}
		}
	}
}

func (m *Modem) handleFrameLocked() {
	frame := m.rxBuf[:m.rxLen]
	payload := frame[m.rxOffset:m.rxLen]

	switch m.rxType {
	case CmdDMRData1:
		m.enqueueRXDMRLocked(&m.rxDMR1, payload)

	case CmdDMRData2:
		m.enqueueRXDMRLocked(&m.rxDMR2, payload)

	case CmdDMRLost1:
		m.enqueueRXFrameLocked(&m.rxDMR1, []byte{TagLost})

	case CmdDMRLost2:
		m.enqueueRXFrameLocked(&m.rxDMR2, []byte{TagLost})

	case CmdGetStatus:
		st, err := ParseStatusResponse(m.protocolVersion, frame)
		if err == nil {
			m.mode = st.Mode
			m.tx = st.TX
			m.adcOverflow = st.ADCOverflow
			m.rxOverflow = st.RXOverflow
			m.txOverflow = st.TXOverflow
			m.lockout = st.Lockout
			m.dacOverflow = st.DACOverflow
			m.cd = st.CD
			m.dmrSpace1 = st.DMRSpace1
			m.dmrSpace2 = st.DMRSpace2
			m.modes[mode.DStar].space = st.DStarSpace
			m.modes[mode.YSF].space = st.YSFSpace
			m.modes[mode.P25].space = st.P25Space
			m.modes[mode.NXDN].space = st.NXDNSpace
			m.modes[mode.POCSAG].space = st.POCSAGSpace
			m.modes[mode.M17].space = st.M17Space
			m.noteModesLocked(st)
			m.watchTransmitterLocked(st)
			m.inactivityElapsed = 0
			m.inactivityRunning = true
			m.connected = true
			m.errState = false
		}

	case CmdGetVersion, CmdAck:
		// Ignored during normal polling.

	case CmdNak:
		if m.debugFn != nil {
			var cmd, reason uint8
			if len(payload) > 0 {
				cmd = payload[0]
			}
			if len(payload) > 1 {
				reason = payload[1]
			}
			m.debugFn(fmt.Sprintf("MMDVM NAK cmd=0x%02X reason=%d", cmd, reason))
		}

	case CmdDebug1, CmdDebug2, CmdDebug3, CmdDebug4, CmdDebug5, CmdDebugDump:
		if m.debugFn != nil {
			if msg := FormatDebugFrame(frame); msg != "" {
				m.debugFn(msg)
			}
		}

	default:
		m.receiveModeLocked(payload)
	}
}

func (m *Modem) enqueueRXDMRLocked(q *[][]byte, payload []byte) {
	if len(payload) == 0 {
		return
	}
	// On Simplex boards, RF arrives directly without a Duplex BS wakeup CSBK;
	// ensure the modem enters ModeDMR if it was still in ModeIdle.
	// With other modes on, the engine chooses the mode.
	if !m.cfg.General.Duplex && !m.cfg.Modes.Any() && m.mode == ModeIdle && m.transport != nil {
		if err := m.writeAllLocked(BuildSetModeFrame(ModeDMR)); err == nil {
			m.mode = ModeDMR
		}
	}
	tag := TagData
	if payload[0] == (DMRSyncData | DTTerminatorWithLC) {
		tag = TagEOT
	}
	out := make([]byte, 1+len(payload))
	out[0] = tag
	copy(out[1:], payload)
	m.enqueueRXFrameLocked(q, out)
}

func (m *Modem) enqueueRXFrameLocked(q *[][]byte, frame []byte) {
	if len(*q) >= rxQueueCap {
		// Drop oldest frame on overflow to preserve freshest RF data.
		*q = (*q)[1:]
	}
	*q = append(*q, frame)
}

// ReadDMRData1 pops the next received DMR Slot 1 frame, or returns (nil, false)
// if the queue is empty.
//
// Returned slice layout (matching MMDVMHost CModem::readDMRData1):
//   - On CMD_DMR_LOST1: 1 byte [TagLost (0x02)].
//   - On CMD_DMR_DATA1 without RSSI: 35 bytes [tag (TagData=0x01 or TagEOT=0x03), ctrl, 33-byte DMR burst].
//   - On CMD_DMR_DATA1 with RSSI: 37 bytes [tag, ctrl, 33-byte DMR burst, rssiHi, rssiLo] (big-endian uint16 RSSI).
func (m *Modem) ReadDMRData1() ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.rxDMR1) == 0 {
		return nil, false
	}
	out := m.rxDMR1[0]
	m.rxDMR1 = m.rxDMR1[1:]
	return out, true
}

// ReadDMRData2 pops the next received DMR Slot 2 frame, or returns (nil, false)
// if the queue is empty. Uses the identical byte layout documented on ReadDMRData1.
func (m *Modem) ReadDMRData2() ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.rxDMR2) == 0 {
		return nil, false
	}
	out := m.rxDMR2[0]
	m.rxDMR2 = m.rxDMR2[1:]
	return out, true
}

// WriteDMRData1 queues a DMR Slot 1 frame for transmission.
//
// Accepts either:
//   - 35-byte MMDVMHost tagged format: [TagData|TagEOT, ctrl, 33-byte DMR burst]
//   - 34-byte raw wire payload format: [ctrl, 33-byte DMR burst]
//
// Returns false if the frame is malformed or the local TX queue is full.
// Actual serial transmission is paced by Clock() respecting dmrSpace1 > 1.
func (m *Modem) WriteDMRData1(data []byte) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.txInhibit {
		return true
	}
	if len(m.txDMR1) >= txQueueCap {
		return false
	}
	frame, ok := BuildDMRDataFrame(1, data)
	if !ok {
		return false
	}
	m.txDMR1 = append(m.txDMR1, frame)
	return true
}

// WriteDMRData2 queues a DMR Slot 2 frame for transmission. See WriteDMRData1
// for accepted formats and flow-control behavior.
func (m *Modem) WriteDMRData2(data []byte) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.txInhibit {
		return true
	}
	if len(m.txDMR2) >= txQueueCap {
		return false
	}
	frame, ok := BuildDMRDataFrame(2, data)
	if !ok {
		return false
	}
	m.txDMR2 = append(m.txDMR2, frame)
	return true
}

// HasDMRSpace1 reports whether slot 1 can accept at least space DMR TX frames,
// checking both the modem's reported FIFO headroom (keeping 1 reserve slot,
// matching MMDVMHost's m_dmrSpace1 > 1 check) minus locally queued frames and
// the local TX queue capacity.
func (m *Modem) HasDMRSpace1(space uint8) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return hasDMRSpace(m.dmrSpace1, len(m.txDMR1), space)
}

// HasDMRSpace2 reports whether slot 2 can accept at least space DMR TX frames.
func (m *Modem) HasDMRSpace2(space uint8) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return hasDMRSpace(m.dmrSpace2, len(m.txDMR2), space)
}

func hasDMRSpace(modemSpace uint8, queued int, want uint8) bool {
	need := int(want)
	if need <= 0 {
		need = 1
	}
	if txQueueCap-queued < need {
		return false
	}
	usableModem := int(modemSpace) - 1 - queued
	return usableModem >= need
}

// WriteDMRShortLC sends the 9-byte encoded DMR Short LC (CACH) for duplex BS operation.
func (m *Modem) WriteDMRShortLC(lc []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.txInhibit {
		return nil
	}
	if m.transport == nil {
		return errors.New("modem not open")
	}
	frame, err := BuildDMRShortLCFrame(lc)
	if err != nil {
		return err
	}
	return m.writeAllLocked(frame)
}

// WriteDMRStart sends CMD_DMR_START (0x01 to start duplex BS TX, 0x00 to stop).
// When starting TX (tx=true), it automatically ensures the modem is in ModeDMR
// first (matching CMMDVMHost::setMode(MODE_DMR)) so MMDVM_HS boards never NAK
// with ERR_INCORRECT_MODE (reason=4).
func (m *Modem) WriteDMRStart(tx bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.txInhibit {
		tx = false
	}
	if m.transport == nil {
		return errors.New("modem not open")
	}
	if tx {
		if m.mode != ModeDMR {
			if err := m.writeAllLocked(BuildSetModeFrame(ModeDMR)); err != nil {
				return err
			}
			m.mode = ModeDMR
		}
		m.bsOn = true
		return m.writeAllLocked(BuildDMRStartFrame(true))
	}
	m.bsOn = false
	if m.mode != ModeDMR {
		return nil
	}
	return m.writeAllLocked(BuildDMRStartFrame(false))
}

// WriteDMRAbort clears the local TX queue for slot (1 or 2) and sends CMD_DMR_ABORT.
func (m *Modem) WriteDMRAbort(slot uint8) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if slot == 1 {
		m.txDMR1 = nil
	} else if slot == 2 {
		m.txDMR2 = nil
	}
	if m.transport == nil {
		return errors.New("modem not open")
	}
	frame, err := BuildDMRAbortFrame(slot)
	if err != nil {
		return err
	}
	return m.writeAllLocked(frame)
}

// SetMode sends CMD_SET_MODE (e.g. ModeIdle, ModeDMR, ModeLockout).
func (m *Modem) SetMode(mode uint8) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.transport == nil {
		return errors.New("modem not open")
	}
	if err := m.writeAllLocked(BuildSetModeFrame(mode)); err != nil {
		return err
	}
	m.mode = mode
	return nil
}

// SendCWID sends CMD_SEND_CWID with the given callsign.
func (m *Modem) SendCWID(callsign string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.txInhibit {
		return nil
	}
	if m.transport == nil {
		return errors.New("modem not open")
	}
	return m.writeAllLocked(BuildSendCWIDFrame(callsign))
}

// SetTXInhibit enables or disables transmit inhibit (listen-only mode).
func (m *Modem) SetTXInhibit(inhibit bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.txInhibit = inhibit
	if inhibit {
		m.txDMR1 = nil
		m.txDMR2 = nil
		if m.transport != nil && m.connected {
			_ = m.writeAllLocked(BuildDMRStartFrame(false))
		}
	}
}

// Status returns a snapshot of the modem's current telemetry for the dashboard/OLED.
func (m *Modem) Status() model.ModemStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	return model.ModemStatus{
		Connected:       m.connected,
		Port:            m.cfg.Modem.Port,
		ProtocolVersion: m.protocolVersion,
		Firmware:        m.firmware,
		Mode:            ModeName(m.mode),
		TX:              m.tx,
		ADC:             m.adcOverflow,
		RXOverflow:      m.rxOverflow,
		TXOverflow:      m.txOverflow,
		Lockout:         m.lockout,
		DMRSpace1:       m.dmrSpace1,
		DMRSpace2:       m.dmrSpace2,
		RXFreqHz:        m.cfg.Info.RXFrequency,
		TXFreqHz:        m.cfg.Info.TXFrequency,
		Duplex:          m.cfg.General.Duplex,
		ColorCode:       m.cfg.DMR.ColorCode,
	}
}

// IsOpen reports whether the modem transport is currently open.
func (m *Modem) IsOpen() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.transport != nil
}

// Mode returns the current MMDVM mode byte.
func (m *Modem) Mode() uint8 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mode
}

// HWType returns the detected modem hardware type.
func (m *Modem) HWType() HWType {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hwType
}

// ProtocolVersion returns the detected MMDVM serial protocol version (1 or 2).
func (m *Modem) ProtocolVersion() uint8 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.protocolVersion
}

// Firmware returns the ASCII firmware description reported by CMD_GET_VERSION.
func (m *Modem) Firmware() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.firmware
}

// DMRSpace1 returns the last reported free TX FIFO slots on DMR Slot 1.
func (m *Modem) DMRSpace1() uint8 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dmrSpace1
}

// DMRSpace2 returns the last reported free TX FIFO slots on DMR Slot 2.
func (m *Modem) DMRSpace2() uint8 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dmrSpace2
}

// HasTX reports whether the modem transmitter is currently keyed.
func (m *Modem) HasTX() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tx
}

// HasCD reports whether carrier detect is active.
func (m *Modem) HasCD() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cd
}

// HasLockout reports whether COS lockout is active.
func (m *Modem) HasLockout() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lockout
}

// HasError reports whether the modem encountered a communications or timeout error.
func (m *Modem) HasError() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.errState
}

func (m *Modem) writeAllLocked(buf []byte) error {
	n, err := m.transport.Write(buf)
	if err != nil {
		return err
	}
	if n != len(buf) {
		return fmt.Errorf("short write: %d of %d bytes", n, len(buf))
	}
	return nil
}

func (m *Modem) readByteLocked() (byte, bool, error) {
	if m.rxRawHead >= m.rxRawTail {
		n, err := m.transport.Read(m.rxRawBuf[:])
		if err != nil {
			return 0, false, err
		}
		if n == 0 {
			return 0, false, nil
		}
		m.rxRawHead = 0
		m.rxRawTail = n
	}
	b := m.rxRawBuf[m.rxRawHead]
	m.rxRawHead++
	return b, true, nil
}

// getResponseLocked implements the exact MMDVM serial framing state machine
// from Modem.cpp::getResponse().
func (m *Modem) getResponseLocked() respType {
	if m.rxState == stateStart {
		for {
			b, ok, err := m.readByteLocked()
			if err != nil {
				return respErr
			}
			if !ok {
				return respTimeout
			}
			if b == FrameStart {
				m.rxBuf[0] = b
				m.rxLen = 1
				m.rxState = stateLength1
				break
			}
		}
	}

	if m.rxState == stateLength1 {
		b, ok, err := m.readByteLocked()
		if err != nil {
			m.rxState = stateStart
			return respErr
		}
		if !ok {
			return respTimeout
		}
		m.rxBuf[1] = b
		m.rxLen = int(b)
		m.rxOffset = 2
		if m.rxLen == 0 {
			m.rxState = stateLength2
		} else {
			if m.rxLen < 3 || m.rxLen > maxFrameBufferLen {
				m.rxState = stateStart
				return respTimeout
			}
			m.rxState = stateType
		}
	}

	if m.rxState == stateLength2 {
		b, ok, err := m.readByteLocked()
		if err != nil {
			m.rxState = stateStart
			return respErr
		}
		if !ok {
			return respTimeout
		}
		m.rxBuf[2] = b
		m.rxLen = int(b) + 255
		m.rxOffset = 3
		if m.rxLen > maxFrameBufferLen {
			m.rxState = stateStart
			return respTimeout
		}
		m.rxState = stateType
	}

	if m.rxState == stateType {
		b, ok, err := m.readByteLocked()
		if err != nil {
			m.rxState = stateStart
			return respErr
		}
		if !ok {
			return respTimeout
		}
		m.rxType = b
		m.rxBuf[m.rxOffset] = b
		m.rxOffset++
		m.rxState = stateData
	}

	if m.rxState == stateData {
		for m.rxOffset < m.rxLen {
			b, ok, err := m.readByteLocked()
			if err != nil {
				m.rxState = stateStart
				return respErr
			}
			if !ok {
				return respTimeout
			}
			m.rxBuf[m.rxOffset] = b
			m.rxOffset++
		}
	}

	if m.rxLen > 255 {
		m.rxOffset = 4
	} else {
		m.rxOffset = 3
	}
	m.rxState = stateStart
	return respOK
}

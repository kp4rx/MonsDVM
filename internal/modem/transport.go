package modem

import (
	"errors"
	"sync"
)

// Transport abstracts the underlying serial connection to the MMDVM modem.
// Read must be non-blocking (returning 0, nil when no bytes are currently
// available) so Modem.Clock and Modem.Poll never stall the DMR engine loop.
type Transport interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	Close() error
}

// DefaultMockFirmware is the simulated firmware description returned by
// MockTransport in auto-respond mode.
const DefaultMockFirmware = "MMDVM_HS_Dual_Hat-v1.6.3 20240504 14.7456MHz dual ADF7021 FW by CA6JAU (Mock)"

// MockTransport is a thread-safe in-memory Transport for unit tests and
// --mock-modem dry-run mode on hosts without MMDVM hardware.
type MockTransport struct {
	enabled     uint8 // modes turned on by the last configuration, 0 = DMR only
	mu          sync.Mutex
	closed      bool
	rxBuf       []byte
	txBuf       []byte
	txFrames    [][]byte
	parseBuf    []byte
	autoRespond bool

	// Simulated modem state used when autoRespond is true.
	Firmware   string
	Mode       uint8
	TX         bool
	DMRSpace1  uint8
	DMRSpace2  uint8
	StatusFlag uint8
}

// NewMockTransport returns a manual/scripted MockTransport with autoRespond disabled.
func NewMockTransport() *MockTransport {
	return &MockTransport{
		Firmware:  DefaultMockFirmware,
		Mode:      ModeIdle,
		DMRSpace1: 10,
		DMRSpace2: 10,
	}
}

// NewAutoMockTransport returns a MockTransport that automatically responds to
// MMDVM protocol v1 commands (GET_VERSION, GET_STATUS, SET_CONFIG, SET_FREQ,
// SET_MODE, DMR_START, DMR_SHORTLC, DMR_ABORT, SEND_CWID) with realistic replies.
func NewAutoMockTransport() *MockTransport {
	m := NewMockTransport()
	m.autoRespond = true
	return m
}

// SetAutoRespond enables or disables automatic MMDVM v1 firmware emulation.
func (m *MockTransport) SetAutoRespond(enabled bool) {
	m.mu.Lock()
	m.autoRespond = enabled
	m.mu.Unlock()
}

// InjectRX appends raw bytes to the modem->host receive buffer.
func (m *MockTransport) InjectRX(data []byte) {
	m.mu.Lock()
	m.rxBuf = append(m.rxBuf, data...)
	m.mu.Unlock()
}

// InjectFrame builds a standard [0xE0, len, cmd, payload...] frame and appends
// it to the modem->host receive buffer.
func (m *MockTransport) InjectFrame(cmd uint8, payload ...byte) {
	frame := make([]byte, 3+len(payload))
	frame[0] = FrameStart
	frame[1] = uint8(len(frame))
	frame[2] = cmd
	copy(frame[3:], payload)
	m.InjectRX(frame)
}

// Read returns currently buffered RX bytes without blocking (0, nil if empty).
func (m *MockTransport) Read(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return 0, errors.New("mock transport closed")
	}
	if len(m.rxBuf) == 0 {
		return 0, nil
	}
	n := copy(p, m.rxBuf)
	m.rxBuf = m.rxBuf[n:]
	return n, nil
}

// Write records bytes written by the host and, when autoRespond is enabled,
// parses complete MMDVM frames and enqueues matching responses.
func (m *MockTransport) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return 0, errors.New("mock transport closed")
	}
	m.txBuf = append(m.txBuf, p...)
	m.parseBuf = append(m.parseBuf, p...)

	for {
		frame, ok := m.popParsedFrameLocked()
		if !ok {
			break
		}
		m.txFrames = append(m.txFrames, frame)
		if m.autoRespond {
			m.handleAutoFrameLocked(frame)
		}
	}
	return len(p), nil
}

// Close marks the mock transport closed.
func (m *MockTransport) Close() error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	return nil
}

// Closed reports whether Close has been called.
func (m *MockTransport) Closed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// WrittenBytes returns a copy of all raw bytes written so far.
func (m *MockTransport) WrittenBytes() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]byte, len(m.txBuf))
	copy(out, m.txBuf)
	return out
}

// WrittenFrames returns copies of all complete MMDVM frames written so far.
func (m *MockTransport) WrittenFrames() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]byte, len(m.txFrames))
	for i, f := range m.txFrames {
		cp := make([]byte, len(f))
		copy(cp, f)
		out[i] = cp
	}
	return out
}

// ResetWritten clears recorded TX bytes and frames.
func (m *MockTransport) ResetWritten() {
	m.mu.Lock()
	m.txBuf = nil
	m.txFrames = nil
	m.mu.Unlock()
}

func (m *MockTransport) popParsedFrameLocked() ([]byte, bool) {
	// Drop any non-sync leading bytes.
	for len(m.parseBuf) > 0 && m.parseBuf[0] != FrameStart {
		m.parseBuf = m.parseBuf[1:]
	}
	if len(m.parseBuf) < 3 {
		return nil, false
	}
	frameLen := int(m.parseBuf[1])
	if frameLen == 0 {
		if len(m.parseBuf) < 4 {
			return nil, false
		}
		frameLen = int(m.parseBuf[2]) + 255
	}
	if frameLen < 3 || len(m.parseBuf) < frameLen {
		return nil, false
	}
	frame := make([]byte, frameLen)
	copy(frame, m.parseBuf[:frameLen])
	m.parseBuf = m.parseBuf[frameLen:]
	return frame, true
}

func (m *MockTransport) handleAutoFrameLocked(frame []byte) {
	if len(frame) < 3 {
		return
	}
	cmd := frame[2]
	switch cmd {
	case CmdGetVersion:
		fw := m.Firmware
		if fw == "" {
			fw = DefaultMockFirmware
		}
		resp := make([]byte, 4+len(fw))
		resp[0] = FrameStart
		resp[1] = uint8(len(resp))
		resp[2] = CmdGetVersion
		resp[3] = 1 // protocol v1
		copy(resp[4:], fw)
		m.rxBuf = append(m.rxBuf, resp...)

	case CmdGetStatus:
		flags := m.StatusFlag
		if m.TX {
			flags |= StatusFlagTX
		}
		enabled := m.enabled
		if enabled == 0 {
			enabled = Cap1DMR
		}
		var nxdnSpace uint8
		if enabled&Cap1NXDN != 0 {
			nxdnSpace = 10
		}
		resp := []byte{
			FrameStart,
			14,
			CmdGetStatus,
			enabled,
			m.Mode,
			flags,
			10,          // dstarSpace
			m.DMRSpace1, // dmrSpace1
			m.DMRSpace2, // dmrSpace2
			10,          // ysfSpace
			10,          // p25Space
			nxdnSpace,
			10, // pocsagSpace
			10, // m17Space
		}
		m.rxBuf = append(m.rxBuf, resp...)

	case CmdSetConfig:
		if len(frame) >= 5 {
			m.enabled = frame[4] &^ 0x40
			if frame[4]&0x40 != 0 {
				m.enabled |= 0x80 // MMDVM_HS reports M17 with another bit than it takes
			}
		}
		m.rxBuf = append(m.rxBuf, FrameStart, 4, CmdAck, cmd)

	case CmdSetFreq, CmdDMRShortLC, CmdDMRAbort, CmdSendCWID:
		m.rxBuf = append(m.rxBuf, FrameStart, 4, CmdAck, cmd)

	case CmdSetMode:
		if len(frame) >= 4 {
			m.Mode = frame[3]
		}
		m.rxBuf = append(m.rxBuf, FrameStart, 4, CmdAck, cmd)

	case CmdDMRStart:
		if len(frame) >= 4 {
			m.TX = frame[3] == 0x01
		}
		m.rxBuf = append(m.rxBuf, FrameStart, 4, CmdAck, cmd)

	case CmdDMRData1, CmdDMRData2:
		// Real MMDVM_HS firmware does not ACK individual DMR data frames.
	}
}

package modem

import (
	"os"
	"path/filepath"
	"sort"
	"time"
)

// DetectedModem describes an MMDVM board discovered by probing a serial port.
type DetectedModem struct {
	Port            string `json:"port"`
	Speed           int    `json:"speed"`
	ProtocolVersion uint8  `json:"protocol_version"`
	Firmware        string `json:"firmware"`
	HWType          string `json:"hw_type"`
}

// DefaultProbePorts returns candidate Linux serial devices used by Pi-Star/WPSD boards.
func DefaultProbePorts() []string {
	fixed := []string{
		"/dev/ttyAMA0",
		"/dev/ttySC0",
		"/dev/ttyS0",
		"/dev/ttyS2",
	}
	var out []string
	seen := make(map[string]bool)
	for _, p := range fixed {
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
			seen[p] = true
		}
	}
	for _, glob := range []string{"/dev/ttyACM*", "/dev/ttyUSB*"} {
		matches, _ := filepath.Glob(glob)
		sort.Strings(matches)
		for _, m := range matches {
			if !seen[m] {
				out = append(out, m)
				seen[m] = true
			}
		}
	}
	return out
}

// DefaultProbeSpeeds returns the standard MMDVM baud rates in probe priority order.
func DefaultProbeSpeeds() []int {
	return []int{115200, 460800, 230400}
}

// ProbePort attempts a quick CMD_GET_VERSION handshake on port at speed.
func ProbePort(port string, speed int) (*DetectedModem, error) {
	t, err := OpenSerial(port, speed)
	if err != nil {
		return nil, err
	}
	defer t.Close()

	return ProbeTransport(t, port, speed)
}

// ProbeTransport performs CMD_GET_VERSION probing on an open Transport (unit-testable).
func ProbeTransport(t Transport, port string, speed int) (*DetectedModem, error) {
	m := &Modem{
		transport:         t,
		responsePollDelay: 15 * time.Millisecond,
		versionRetryDelay: 50 * time.Millisecond,
	}
	if _, isMock := t.(*MockTransport); isMock {
		m.responsePollDelay = 0
		m.versionRetryDelay = 0
	}
	m.resetParserLocked()

	req := BuildGetVersionFrame()
	for attempt := 0; attempt < 2; attempt++ {
		if err := m.writeAllLocked(req); err != nil {
			return nil, err
		}
		for i := 0; i < 12; i++ {
			if m.responsePollDelay > 0 {
				time.Sleep(m.responsePollDelay)
			}
			rt := m.getResponseLocked()
			if rt == respErr {
				return nil, os.ErrClosed
			}
			if rt == respOK && m.rxType == CmdGetVersion {
				info, err := ParseVersionResponse(m.rxBuf[:m.rxLen])
				if err != nil {
					return nil, err
				}
				return &DetectedModem{
					Port:            port,
					Speed:           speed,
					ProtocolVersion: info.ProtocolVersion,
					Firmware:        info.Description,
					HWType:          info.HWType.String(),
				}, nil
			}
		}
	}
	return nil, os.ErrDeadlineExceeded
}

// DetectModems scans available serial ports across standard MMDVM baud rates and
// returns every responding MMDVM board.
func DetectModems(ports []string, speeds []int) []DetectedModem {
	if len(ports) == 0 {
		ports = DefaultProbePorts()
	}
	if len(speeds) == 0 {
		speeds = DefaultProbeSpeeds()
	}
	var found []DetectedModem
	for _, port := range ports {
		for _, speed := range speeds {
			if d, err := ProbePort(port, speed); err == nil && d != nil {
				found = append(found, *d)
				break // move to next port once this port responded
			}
		}
	}
	return found
}

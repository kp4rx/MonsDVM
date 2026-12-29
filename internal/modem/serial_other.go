//go:build !linux

package modem

import "fmt"

// OpenSerial is a non-Linux fallback stub. On macOS and other non-Linux hosts,
// configure modem.protocol = "mock" or inject a Transport (e.g. MockTransport).
func OpenSerial(port string, speed int) (Transport, error) {
	return nil, fmt.Errorf("native UART serial (%s @ %d) is only supported on Linux; use protocol \"mock\" or inject a Transport", port, speed)
}

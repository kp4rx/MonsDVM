//go:build !linux

package display

// OpenI2C returns a no-op Bus on non-Linux operating systems (e.g. macOS) so
// development and unit testing work without Linux i2c-dev hardware.
func OpenI2C(_ string, _ uint8) (Bus, error) {
	return NopBus{}, nil
}

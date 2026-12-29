package display

const (
	// DefaultI2CBus is the standard Raspberry Pi I2C bus device path.
	DefaultI2CBus = "/dev/i2c-1"
	// DefaultI2CAddr is the standard 7-bit I2C address for 0.96"/1.3" OLEDs.
	DefaultI2CAddr uint8 = 0x3C
)

// Bus abstracts an I2C device connection so OLED drivers can be tested without
// Linux hardware.
type Bus interface {
	Write(p []byte) error
	Close() error
}

// NopBus is a no-op Bus implementation for non-Linux environments or headless
// virtual-only operation.
type NopBus struct{}

func (NopBus) Write(_ []byte) error { return nil }
func (NopBus) Close() error         { return nil }

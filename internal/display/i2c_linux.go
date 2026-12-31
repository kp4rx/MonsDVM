//go:build linux

package display

import (
	"fmt"
	"io"
	"os"
	"syscall"

	"monsdvm/internal/devfile"
)

const i2cSlave = 0x0703 // Linux I2C_SLAVE ioctl request code

type linuxI2CBus struct {
	f *os.File
}

// OpenI2C opens a Linux i2c-dev bus device (e.g. "/dev/i2c-1") and selects the
// 7-bit target slave address via the I2C_SLAVE ioctl.
func OpenI2C(device string, addr uint8) (Bus, error) {
	if device == "" {
		device = DefaultI2CBus
	}
	if addr == 0 {
		addr = DefaultI2CAddr
	}
	fd, err := devfile.Open(device, false)
	if err != nil {
		return nil, fmt.Errorf("open i2c %s: %w", device, err)
	}
	f := os.NewFile(uintptr(fd), device)
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(i2cSlave), uintptr(addr))
	if errno != 0 {
		_ = f.Close()
		return nil, fmt.Errorf("ioctl I2C_SLAVE 0x%02X on %s: %w", addr, device, errno)
	}
	return &linuxI2CBus{f: f}, nil
}

func (b *linuxI2CBus) Write(p []byte) error {
	if b == nil || b.f == nil {
		return fmt.Errorf("i2c bus is closed")
	}
	n, err := b.f.Write(p)
	if err != nil {
		return err
	}
	if n != len(p) {
		return io.ErrShortWrite
	}
	return nil
}

func (b *linuxI2CBus) Close() error {
	if b == nil || b.f == nil {
		return nil
	}
	err := b.f.Close()
	b.f = nil
	return err
}

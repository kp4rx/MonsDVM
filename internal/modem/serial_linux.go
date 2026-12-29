// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   UARTController.cpp
//
// Copyright (C) 2002-2004,2007-2011,2013-2017,2019-2021,2025-2026 Jonathan Naylor G4KLX
// Copyright (C) 1999-2001 Thomas Sailor HB9JNX
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

//go:build linux

package modem

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	linuxPARMRK    uint32 = 0x00000008
	linuxCRTSCTS   uint32 = 0x80000000
	linuxCBAUD     uint32 = 0x0000100F
	linuxTCFLSH           = 0x540B
	linuxTCIOFLUSH        = 2
)

type linuxSerial struct {
	mu sync.Mutex
	fd int
}

// OpenSerial opens a Linux UART serial device (e.g. /dev/ttyAMA0) in raw 8N1
// non-blocking mode using TCGETS/TCSETS ioctls with zero external dependencies.
func OpenSerial(port string, speed int) (Transport, error) {
	if port == "" {
		return nil, errors.New("serial port path is empty")
	}
	baud, err := linuxBaudConstant(speed)
	if err != nil {
		return nil, err
	}

	fd, err := syscall.Open(port, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open serial %s: %w", port, err)
	}

	var t syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&t))); errno != 0 {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("tcgets %s: %w", port, errno)
	}

	// Raw 8N1 matching MMDVMHost UARTController.cpp.
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.IGNPAR | linuxPARMRK | syscall.INPCK
	t.Iflag &^= syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL
	t.Iflag &^= syscall.IXON | syscall.IXOFF | syscall.IXANY

	t.Oflag &^= syscall.OPOST

	t.Cflag &^= syscall.CSIZE | syscall.CSTOPB | syscall.PARENB | linuxCRTSCTS
	t.Cflag |= syscall.CS8 | syscall.CLOCAL | syscall.CREAD
	t.Cflag &^= linuxCBAUD
	t.Cflag |= baud

	t.Lflag &^= syscall.ISIG | syscall.ICANON | syscall.IEXTEN
	t.Lflag &^= syscall.ECHO | syscall.ECHOE | syscall.ECHOK | syscall.ECHONL

	t.Cc[syscall.VMIN] = 0
	t.Cc[syscall.VTIME] = 0

	t.Ispeed = baud
	t.Ospeed = baud

	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&t))); errno != 0 {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("tcsets %s: %w", port, errno)
	}

	// Flush stale RX/TX bytes on open.
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(linuxTCFLSH), uintptr(linuxTCIOFLUSH))

	return &linuxSerial{fd: fd}, nil
}

func linuxBaudConstant(speed int) (uint32, error) {
	switch speed {
	case 9600:
		return syscall.B9600, nil
	case 19200:
		return syscall.B19200, nil
	case 38400:
		return syscall.B38400, nil
	case 57600:
		return syscall.B57600, nil
	case 115200:
		return syscall.B115200, nil
	case 230400:
		return syscall.B230400, nil
	case 460800:
		return syscall.B460800, nil
	case 500000:
		return syscall.B500000, nil
	default:
		return 0, fmt.Errorf("unsupported serial baud rate %d", speed)
	}
}

func (s *linuxSerial) Read(p []byte) (int, error) {
	s.mu.Lock()
	fd := s.fd
	s.mu.Unlock()

	if fd < 0 {
		return 0, errors.New("serial port closed")
	}
	if len(p) == 0 {
		return 0, nil
	}

	n, err := syscall.Read(fd, p)
	if err != nil {
		if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK || err == syscall.EINTR {
			return 0, nil
		}
		return 0, err
	}
	return n, nil
}

func (s *linuxSerial) Write(p []byte) (int, error) {
	s.mu.Lock()
	fd := s.fd
	s.mu.Unlock()

	if fd < 0 {
		return 0, errors.New("serial port closed")
	}

	written := 0
	deadline := time.Now().Add(500 * time.Millisecond)
	for written < len(p) {
		n, err := syscall.Write(fd, p[written:])
		if n > 0 {
			written += n
		}
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK {
				if time.Now().After(deadline) {
					return written, err
				}
				time.Sleep(time.Millisecond)
				continue
			}
			return written, err
		}
	}
	return written, nil
}

func (s *linuxSerial) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.fd < 0 {
		return nil
	}
	err := syscall.Close(s.fd)
	s.fd = -1
	return err
}

// Package devfile opens device files: serial ports, the I2C bus, the graphics device.
package devfile

import "syscall"

// Open opens a device for reading and writing and returns its descriptor, which the
// caller closes. The unprivileged process replaces it with a request to the root part.
var Open = OpenHere

// OpenHere opens the device with the rights of this process.
func OpenHere(path string, nonblock bool) (int, error) {
	flags := syscall.O_RDWR | syscall.O_NOCTTY | syscall.O_CLOEXEC
	if nonblock {
		flags |= syscall.O_NONBLOCK
	}
	for {
		fd, err := syscall.Open(path, flags, 0)
		if err != syscall.EINTR {
			return fd, err
		}
	}
}

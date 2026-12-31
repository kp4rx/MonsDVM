//go:build linux

package rootpart

import (
	"errors"
	"net"
	"os"
	"syscall"

	"monsdvm/internal/wifi"
)

type statusReply struct {
	Status wifi.Status `json:"status"`
	Error  string      `json:"error,omitempty"`
}

// pair returns the two ends of a socket that keeps messages apart.
func pair() (root *net.UnixConn, worker *os.File, err error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	for _, fd := range fds { // room for the longest message
		_ = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_SNDBUF, 2*maxMessage)
	}
	worker = os.NewFile(uintptr(fds[1]), "worker")
	if root, err = unixConn(fds[0]); err != nil {
		worker.Close()
	}
	return root, worker, err
}

func unixConn(fd int) (*net.UnixConn, error) {
	f := os.NewFile(uintptr(fd), "root part")
	defer f.Close() // FileConn makes its own copy
	c, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	u, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, errors.New("not a Unix socket")
	}
	return u, nil
}

// send transmits one message, with open files if there are any.
func send(c *net.UnixConn, b []byte, fds ...int) error {
	var rights []byte
	if len(fds) > 0 && fds[0] >= 0 {
		rights = syscall.UnixRights(fds...)
	}
	_, _, err := c.WriteMsgUnix(b, rights, nil)
	return err
}

// receive uses buf for the message that it returns.
func receive(c *net.UnixConn, buf []byte) ([]byte, []*os.File, error) {
	oob := make([]byte, syscall.CmsgSpace(4*4))
	n, on, _, _, err := c.ReadMsgUnix(buf, oob)
	var files []*os.File
	if on > 0 {
		if msgs, perr := syscall.ParseSocketControlMessage(oob[:on]); perr == nil {
			for _, m := range msgs {
				fds, _ := syscall.ParseUnixRights(&m)
				for _, fd := range fds {
					files = append(files, os.NewFile(uintptr(fd), "received"))
				}
			}
		}
	}
	if err != nil {
		closeAll(files)
		return nil, nil, err
	}
	return buf[:n], files, nil
}

func closeAll(files []*os.File) {
	for _, f := range files {
		f.Close()
	}
}

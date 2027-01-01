package wifi

import "syscall"

// bindTo ties a socket to an interface. The setup network has no default route, and
// without one Linux sends broadcasts only from such a socket ("network is unreachable"
// otherwise), so no DHCP offer would go out. It needs no root rights since Linux 5.7.
func bindTo(iface string) func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var err error
		if e := c.Control(func(fd uintptr) {
			err = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, iface)
		}); e != nil {
			return e
		}
		return err
	}
}

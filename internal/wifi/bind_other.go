//go:build !linux

package wifi

import "syscall"

// bindTo does nothing: access points exist only on Linux.
func bindTo(string) func(network, address string, c syscall.RawConn) error { return nil }

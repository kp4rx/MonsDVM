package wifi

import (
	"context"
	"net"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The setup network has no default route. The offer must go out nevertheless.
// Needs root, like the tests of internal/rootpart.
func TestOfferWithoutDefaultRoute(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	// A network of its own with nothing but a loopback interface. This thread is not
	// unlocked, so that it ends with the test.
	runtime.LockOSThread()
	if err := syscall.Unshare(syscall.CLONE_NEWNET); err != nil {
		t.Skip("needs a privileged container: ", err)
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	var ifr struct {
		name  [16]byte
		flags uint16
		_     [22]byte
	}
	copy(ifr.name[:], "lo")
	ifr.flags = syscall.IFF_UP
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&ifr))); e != 0 {
		t.Fatal(e)
	}

	s, err := NewDHCPServer(net.IPv4(127, 0, 0, 1), "")
	if err != nil {
		t.Fatal(err)
	}
	s.iface = "lo"
	s.onError = func(err error) { t.Errorf("not sent: %v", err) }
	if err := s.Start(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: dhcpClientPort})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	discover := make([]byte, 240, 244)
	discover[0], discover[1], discover[2] = dhcpOpRequest, 1, 6
	copy(discover[28:], []byte{2, 0, 0, 0, 0, 1})
	copy(discover[236:], dhcpMagicCookie[:])
	discover = append(discover, dhcpOptMessageType, 1, dhcpMsgDiscover, dhcpOptEnd)
	if _, err := c.WriteToUDP(discover, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: dhcpServerPort}); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	b := make([]byte, 1500)
	n, _, err := c.ReadFromUDP(b)
	if err != nil {
		t.Fatalf("no offer: %v", err)
	}
	if n < 243 || b[0] != dhcpOpReply || b[242] != dhcpMsgOffer {
		t.Errorf("% x", b[:n])
	}
}

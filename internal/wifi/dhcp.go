package wifi

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

const (
	dhcpServerPort = 67
	dhcpClientPort = 68

	dhcpOpRequest = 1
	dhcpOpReply   = 2

	dhcpMsgDiscover = 1
	dhcpMsgOffer    = 2
	dhcpMsgRequest  = 3
	dhcpMsgDecline  = 4
	dhcpMsgAck      = 5
	dhcpMsgNak      = 6
	dhcpMsgRelease  = 7

	dhcpOptSubnetMask    = 1
	dhcpOptRouter        = 3
	dhcpOptDNS           = 6
	dhcpOptRequestedIP   = 50
	dhcpOptLeaseTime     = 51
	dhcpOptMessageType   = 53
	dhcpOptServerID      = 54
	dhcpOptCaptivePortal = 114 // RFC 8910 Captive Portal Identification
	dhcpOptEnd           = 255
)

var dhcpMagicCookie = [4]byte{99, 130, 83, 99}

type dhcpLease struct {
	mac     string
	ip      net.IP
	expires time.Time
}

// DHCPServer is a lightweight pure-Go RFC 2131 DHCPv4 server designed strictly
// for the MonsDVM Setup AP (/24 subnet). It advertises RFC 8910 Option 114
// (Captive Portal URI) alongside gateway and DNS pointing to the AP IP.
type DHCPServer struct {
	serverIP  net.IP // 4-byte IPv4 (e.g. 192.168.50.1)
	portalURL string // e.g. "http://192.168.50.1/portal"
	leaseDur  time.Duration
	poolStart byte // last octet start (default 10)
	poolEnd   byte // last octet end (default 60)

	mu     sync.Mutex
	leases map[string]dhcpLease // mac -> lease

	iface   string      // serve only this interface, see bindTo; "" for all
	onError func(error) // an answer could not be sent; may be nil

	conn *net.UDPConn
	done chan struct{}
}

// NewDHCPServer creates a DHCP server for the /24 subnet of serverIP.
func NewDHCPServer(serverIP net.IP, portalURL string) (*DHCPServer, error) {
	ip4 := serverIP.To4()
	if ip4 == nil {
		return nil, fmt.Errorf("invalid AP IPv4 address: %v", serverIP)
	}
	cp := make(net.IP, 4)
	copy(cp, ip4)
	if portalURL == "" {
		portalURL = fmt.Sprintf("http://%s/portal", cp.String())
	}
	return &DHCPServer{
		serverIP:  cp,
		portalURL: portalURL,
		leaseDur:  10 * time.Minute,
		poolStart: 10,
		poolEnd:   60,
		leases:    make(map[string]dhcpLease),
	}, nil
}

// Start binds UDP :67 (or listenAddr if non-empty, useful for tests) and serves
// DHCP requests until ctx is cancelled or Stop is called.
func (s *DHCPServer) Start(ctx context.Context, listenAddr string) error {
	if listenAddr == "" {
		listenAddr = fmt.Sprintf(":%d", dhcpServerPort)
	}
	addr, err := net.ResolveUDPAddr("udp4", listenAddr)
	if err != nil {
		return err
	}
	var lc net.ListenConfig
	if s.iface != "" {
		lc.Control = bindTo(s.iface)
	}
	pc, err := lc.ListenPacket(ctx, "udp4", addr.String())
	if err != nil {
		return err
	}
	conn := pc.(*net.UDPConn)
	s.mu.Lock()
	s.conn = conn
	s.done = make(chan struct{})
	s.mu.Unlock()

	go func() {
		defer close(s.done)
		defer conn.Close()
		go func() {
			<-ctx.Done()
			_ = conn.Close()
		}()
		buf := make([]byte, 1500)
		for {
			n, remote, err := conn.ReadFromUDP(buf)
			if err != nil {
				if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
					return
				}
				continue
			}
			reply, bcast := s.HandlePacket(buf[:n])
			if len(reply) == 0 {
				continue
			}
			dst := &net.UDPAddr{IP: net.IPv4bcast, Port: dhcpClientPort}
			if !bcast && remote != nil && remote.IP != nil && !remote.IP.Equal(net.IPv4zero) {
				dst = &net.UDPAddr{IP: remote.IP, Port: remote.Port}
			}
			if _, err := conn.WriteToUDP(reply, dst); err != nil && s.onError != nil && ctx.Err() == nil {
				s.onError(err)
			}
		}
	}()
	return nil
}

// Stop shuts down the DHCP server and waits for its goroutine to exit.
func (s *DHCPServer) Stop() {
	s.mu.Lock()
	conn := s.conn
	done := s.done
	s.conn = nil
	s.done = nil
	s.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	if done != nil {
		<-done
	}
}

// LeaseCount returns the number of active non-expired DHCP leases.
func (s *DHCPServer) LeaseCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	n := 0
	for k, l := range s.leases {
		if now.After(l.expires) {
			delete(s.leases, k)
			continue
		}
		n++
	}
	return n
}

// HandlePacket parses a DHCPv4 request packet and returns the reply packet (or nil)
// and whether the reply should be broadcast to 255.255.255.255:68.
func (s *DHCPServer) HandlePacket(pkt []byte) ([]byte, bool) {
	// Minimum BOOTP header (236) + magic cookie (4) = 240 bytes
	if len(pkt) < 240 || pkt[0] != dhcpOpRequest {
		return nil, false
	}
	if pkt[236] != dhcpMagicCookie[0] || pkt[237] != dhcpMagicCookie[1] ||
		pkt[238] != dhcpMagicCookie[2] || pkt[239] != dhcpMagicCookie[3] {
		return nil, false
	}

	hlen := int(pkt[2])
	if hlen == 0 || hlen > 16 {
		return nil, false
	}
	mac := net.HardwareAddr(pkt[28 : 28+hlen]).String()
	xid := pkt[4:8]
	flags := binary.BigEndian.Uint16(pkt[10:12])
	ciaddr := net.IPv4(pkt[12], pkt[13], pkt[14], pkt[15])

	var msgType byte
	var reqIP net.IP
	var serverID net.IP

	// Parse DHCP options starting at offset 240
	for i := 240; i < len(pkt); {
		opt := pkt[i]
		if opt == 0 {
			i++
			continue
		}
		if opt == dhcpOptEnd {
			break
		}
		if i+1 >= len(pkt) {
			break
		}
		optLen := int(pkt[i+1])
		if i+2+optLen > len(pkt) {
			break
		}
		val := pkt[i+2 : i+2+optLen]
		switch opt {
		case dhcpOptMessageType:
			if optLen == 1 {
				msgType = val[0]
			}
		case dhcpOptRequestedIP:
			if optLen == 4 {
				reqIP = net.IPv4(val[0], val[1], val[2], val[3]).To4()
			}
		case dhcpOptServerID:
			if optLen == 4 {
				serverID = net.IPv4(val[0], val[1], val[2], val[3]).To4()
			}
		}
		i += 2 + optLen
	}

	if serverID != nil && !serverID.Equal(s.serverIP) {
		return nil, false
	}

	switch msgType {
	case dhcpMsgDiscover:
		ip := s.allocateIP(mac, reqIP)
		if ip == nil {
			return nil, false
		}
		return s.buildReply(dhcpMsgOffer, xid, flags, pkt[28:28+hlen], ip), true

	case dhcpMsgRequest:
		desired := reqIP
		if desired == nil && !ciaddr.Equal(net.IPv4zero) {
			desired = ciaddr.To4()
		}
		// If client explicitly requested a different subnet, NAK immediately without allocating a lease.
		if desired != nil && !s.inSubnet(desired) {
			return s.buildReply(dhcpMsgNak, xid, flags, pkt[28:28+hlen], net.IPv4zero), true
		}
		ip := s.allocateIP(mac, desired)
		if ip == nil {
			return s.buildReply(dhcpMsgNak, xid, flags, pkt[28:28+hlen], net.IPv4zero), true
		}
		return s.buildReply(dhcpMsgAck, xid, flags, pkt[28:28+hlen], ip), true

	case dhcpMsgRelease, dhcpMsgDecline:
		s.mu.Lock()
		delete(s.leases, mac)
		s.mu.Unlock()
		return nil, false
	}

	return nil, false
}

func (s *DHCPServer) inSubnet(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	return ip4[0] == s.serverIP[0] && ip4[1] == s.serverIP[1] && ip4[2] == s.serverIP[2]
}

func (s *DHCPServer) allocateIP(mac string, preferred net.IP) net.IP {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()

	// Prune expired leases
	for k, l := range s.leases {
		if now.After(l.expires) {
			delete(s.leases, k)
		}
	}

	// Return existing lease for this MAC
	if existing, ok := s.leases[mac]; ok {
		existing.expires = now.Add(s.leaseDur)
		s.leases[mac] = existing
		return existing.ip
	}

	inUse := func(lastOctet byte) bool {
		if lastOctet == s.serverIP[3] {
			return true
		}
		for _, l := range s.leases {
			if l.ip[3] == lastOctet {
				return true
			}
		}
		return false
	}

	// Honor preferred IP if it is in our pool and free
	if preferred != nil && s.inSubnet(preferred) {
		last := preferred.To4()[3]
		if last >= s.poolStart && last <= s.poolEnd && !inUse(last) {
			ip := net.IPv4(s.serverIP[0], s.serverIP[1], s.serverIP[2], last).To4()
			s.leases[mac] = dhcpLease{mac: mac, ip: ip, expires: now.Add(s.leaseDur)}
			return ip
		}
	}

	for host := s.poolStart; host <= s.poolEnd; host++ {
		if !inUse(host) {
			ip := net.IPv4(s.serverIP[0], s.serverIP[1], s.serverIP[2], host).To4()
			s.leases[mac] = dhcpLease{mac: mac, ip: ip, expires: now.Add(s.leaseDur)}
			return ip
		}
	}
	return nil
}

func (s *DHCPServer) buildReply(msgType byte, xid []byte, flags uint16, chaddr []byte, yiaddr net.IP) []byte {
	pkt := make([]byte, 240, 320)
	pkt[0] = dhcpOpReply
	pkt[1] = 1 // Ethernet
	pkt[2] = byte(len(chaddr))
	copy(pkt[4:8], xid)
	binary.BigEndian.PutUint16(pkt[10:12], flags)
	if ip4 := yiaddr.To4(); ip4 != nil {
		copy(pkt[16:20], ip4)
	}
	copy(pkt[20:24], s.serverIP) // siaddr
	copy(pkt[28:28+len(chaddr)], chaddr)
	copy(pkt[236:240], dhcpMagicCookie[:])

	// Options
	pkt = append(pkt, dhcpOptMessageType, 1, msgType)
	pkt = append(pkt, dhcpOptServerID, 4)
	pkt = append(pkt, s.serverIP...)

	if msgType == dhcpMsgOffer || msgType == dhcpMsgAck {
		pkt = append(pkt, dhcpOptSubnetMask, 4, 255, 255, 255, 0)
		pkt = append(pkt, dhcpOptRouter, 4)
		pkt = append(pkt, s.serverIP...)
		pkt = append(pkt, dhcpOptDNS, 4)
		pkt = append(pkt, s.serverIP...)

		var leaseBuf [4]byte
		binary.BigEndian.PutUint32(leaseBuf[:], uint32(s.leaseDur.Seconds()))
		pkt = append(pkt, dhcpOptLeaseTime, 4)
		pkt = append(pkt, leaseBuf[:]...)

		if len(s.portalURL) > 0 && len(s.portalURL) <= 255 {
			pkt = append(pkt, dhcpOptCaptivePortal, byte(len(s.portalURL)))
			pkt = append(pkt, s.portalURL...)
		}
	}

	pkt = append(pkt, dhcpOptEnd)
	return pkt
}

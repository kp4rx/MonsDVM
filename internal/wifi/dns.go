package wifi

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
)

const (
	dnsPort    = 53
	dnsTypeA   = 1
	dnsTypeAny = 255
	dnsClassIN = 1
)

// CaptiveDNS is a minimal pure-Go UDP wildcard DNS responder for Captive Portal
// AP mode. Every IPv4 A query resolves to the Setup AP IP so phones and laptops
// automatically trigger their OS captive portal sheet.
type CaptiveDNS struct {
	targetIP net.IP // 4-byte IPv4

	mu   sync.Mutex
	conn *net.UDPConn
	done chan struct{}
}

// NewCaptiveDNS creates a wildcard DNS responder resolving all A queries to targetIP.
func NewCaptiveDNS(targetIP net.IP) (*CaptiveDNS, error) {
	ip4 := targetIP.To4()
	if ip4 == nil {
		return nil, fmt.Errorf("invalid DNS target IPv4: %v", targetIP)
	}
	cp := make(net.IP, 4)
	copy(cp, ip4)
	return &CaptiveDNS{targetIP: cp}, nil
}

// Start binds UDP :53 (or listenAddr if non-empty, useful for tests) and answers
// queries until ctx is cancelled or Stop is called.
func (d *CaptiveDNS) Start(ctx context.Context, listenAddr string) error {
	if listenAddr == "" {
		listenAddr = fmt.Sprintf(":%d", dnsPort)
	}
	addr, err := net.ResolveUDPAddr("udp4", listenAddr)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return err
	}

	d.mu.Lock()
	d.conn = conn
	d.done = make(chan struct{})
	d.mu.Unlock()

	go func() {
		defer close(d.done)
		defer conn.Close()
		go func() {
			<-ctx.Done()
			_ = conn.Close()
		}()
		buf := make([]byte, 512)
		for {
			n, remote, err := conn.ReadFromUDP(buf)
			if err != nil {
				if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
					return
				}
				continue
			}
			resp := d.HandleQuery(buf[:n])
			if len(resp) > 0 && remote != nil {
				_, _ = conn.WriteToUDP(resp, remote)
			}
		}
	}()
	return nil
}

// Stop closes the DNS socket and waits for its goroutine to exit.
func (d *CaptiveDNS) Stop() {
	d.mu.Lock()
	conn := d.conn
	done := d.done
	d.conn = nil
	d.done = nil
	d.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	if done != nil {
		<-done
	}
}

// HandleQuery constructs a valid RFC 1035 DNS response for a single-question query.
func (d *CaptiveDNS) HandleQuery(req []byte) []byte {
	if len(req) < 12 {
		return nil
	}
	// Ignore responses (QR bit set)
	if req[2]&0x80 != 0 {
		return nil
	}
	qdCount := binary.BigEndian.Uint16(req[4:6])
	if qdCount == 0 {
		return nil
	}

	// Walk the QNAME labels to find the end of the first question
	pos := 12
	for pos < len(req) {
		l := int(req[pos])
		if l == 0 {
			pos++
			break
		}
		if l&0xC0 != 0 { // Reject compressed queries
			return nil
		}
		pos += 1 + l
		if pos >= len(req) {
			return nil
		}
	}
	if pos+4 > len(req) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(req[pos : pos+2])
	qclass := binary.BigEndian.Uint16(req[pos+2 : pos+4])
	questionEnd := pos + 4

	answerA := (qtype == dnsTypeA || qtype == dnsTypeAny) && qclass == dnsClassIN

	out := make([]byte, 0, questionEnd+16)
	out = append(out, req[:12]...)
	// Flags: QR=1 (response), AA=1 (authoritative), preserve RD, RA=1, RCODE=0
	out[2] = 0x84 | (req[2] & 0x01)
	out[3] = 0x80
	// QDCOUNT=1, ANCOUNT=1 (if A) else 0, NSCOUNT=0, ARCOUNT=0
	binary.BigEndian.PutUint16(out[4:6], 1)
	if answerA {
		binary.BigEndian.PutUint16(out[6:8], 1)
	} else {
		binary.BigEndian.PutUint16(out[6:8], 0)
	}
	binary.BigEndian.PutUint16(out[8:10], 0)
	binary.BigEndian.PutUint16(out[10:12], 0)

	// Echo exact question section
	out = append(out, req[12:questionEnd]...)

	if answerA {
		// Pointer to QNAME at offset 12 (0xC00C)
		out = append(out,
			0xC0, 0x0C,
			0x00, 0x01, // TYPE A
			0x00, 0x01, // CLASS IN
			0x00, 0x00, 0x00, 0x1E, // TTL 30s
			0x00, 0x04, // RDLENGTH 4
		)
		out = append(out, d.targetIP...)
	}
	return out
}

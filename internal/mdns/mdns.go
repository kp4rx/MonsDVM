// Package mdns answers for the hotspot's name on the local network (RFC 6762), so that
// http://monsdvm.local opens its page without knowing the address. It knows only its own
// IPv4 address and looks nothing else up.
package mdns

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	typeA   = 1
	typeAny = 255
	classIN = 1
	unique  = 0x8000 // in an answer: replaces older ones; in a question: answer only me
	ttl     = 120
	maxName = 9 // monsdvm to monsdvm-9
)

var group = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

// Responder answers for one name.
type Responder struct {
	Host    func() string                  // e.g. "monsdvm"; asked every few seconds
	Address func() (iface, address string) // of the hotspot; asked every few seconds

	mu   sync.Mutex
	name string
}

// Name returns the full name while it is in use, e.g. "monsdvm.local", else "".
func (r *Responder) Name() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.name
}

func (r *Responder) setName(s string) {
	r.mu.Lock()
	r.name = s
	r.mu.Unlock()
}

// Label makes a valid name out of the host name of the system.
func Label(host string) string {
	host, _, _ = strings.Cut(strings.ToLower(host), ".")
	host = strings.Trim(strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			return c
		}
		return -1
	}, host), "-")
	if host == "" || host == "localhost" {
		return "monsdvm"
	}
	return host[:min(len(host), 40)]
}

// Run answers until ctx ends. It starts again when the address or the host name changes.
func (r *Responder) Run(ctx context.Context) {
	for ctx.Err() == nil {
		iface, addr := r.Address()
		ip := net.ParseIP(addr).To4()
		if ip != nil && !ip.IsLoopback() && iface != "" {
			if ifi, err := net.InterfaceByName(iface); err == nil {
				if conn, err := net.ListenMulticastUDP("udp4", ifi, group); err == nil {
					r.serve(ctx, conn, ip, addr)
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// serve returns when the address is not addr any more or the host name has changed.
func (r *Responder) serve(ctx context.Context, conn *net.UDPConn, ip net.IP, addr string) {
	defer conn.Close()
	defer r.setName("")
	if c, err := conn.SyscallConn(); err == nil {
		_ = c.Control(func(fd uintptr) {
			_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 255)
		})
	}
	name, host := "", r.Host()
	for i := 1; i <= maxName && ctx.Err() == nil; i++ {
		try := Label(host)
		if i > 1 {
			try = fmt.Sprintf("%s-%d", try, i)
		}
		if !taken(conn, try+".local", ip) {
			name = try + ".local"
			break
		}
	}
	if name == "" {
		return
	}
	r.setName(name)
	_, _ = conn.WriteToUDP(answer(name, ip, 0, nil), group) // others forget an old address

	buf := make([]byte, 1500)
	check := time.Now().Add(5 * time.Second)
	for ctx.Err() == nil {
		if now := time.Now(); now.After(check) {
			if _, a := r.Address(); a != addr || r.Host() != host {
				return
			}
			check = now.Add(5 * time.Second)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		q, ok := asked(buf[:n], name)
		if !ok {
			continue
		}
		if from.Port != group.Port { // a simple resolver, which expects a usual DNS answer
			_, _ = conn.WriteToUDP(answer(name, ip, q.id, q.raw), from)
		} else if q.direct {
			_, _ = conn.WriteToUDP(answer(name, ip, 0, nil), from)
		} else {
			_, _ = conn.WriteToUDP(answer(name, ip, 0, nil), group)
		}
	}
}

// taken asks whether another device has the name.
func taken(conn *net.UDPConn, name string, own net.IP) bool {
	q := append(make([]byte, 12), encode(name)...)
	q[5] = 1
	q = binary.BigEndian.AppendUint16(q, typeA)
	q = binary.BigEndian.AppendUint16(q, classIN)
	buf := make([]byte, 1500)
	for range 2 {
		_, _ = conn.WriteToUDP(q, group)
		_ = conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
		for {
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				break
			}
			if ip := owner(buf[:n], name); ip != nil && !ip.Equal(own) {
				return true
			}
		}
	}
	return false
}

func encode(name string) (b []byte) {
	for _, l := range strings.Split(name, ".") {
		b = append(append(b, byte(len(l))), l...)
	}
	return append(b, 0)
}

// decode reads the name at pos and returns the position after it, or -1.
func decode(p []byte, pos int) (string, int) {
	var labels []string
	end := -1
	for jumps, size := 0, 0; ; {
		if pos >= len(p) {
			return "", -1
		}
		l := int(p[pos])
		switch {
		case l == 0:
			if end < 0 {
				end = pos + 1
			}
			return strings.Join(labels, "."), end
		case l&0xC0 == 0xC0:
			if jumps++; pos+1 >= len(p) || jumps > 10 {
				return "", -1
			}
			if end < 0 {
				end = pos + 2
			}
			pos = (l&0x3F)<<8 | int(p[pos+1])
		case l&0xC0 != 0 || pos+1+l > len(p):
			return "", -1
		default:
			if size += l + 1; size > 255 {
				return "", -1
			}
			labels = append(labels, string(p[pos+1:pos+1+l]))
			pos += 1 + l
		}
	}
}

type question struct {
	id     uint16
	raw    []byte
	direct bool
}

// asked reports whether the packet asks for the address of name.
func asked(p []byte, name string) (question, bool) {
	if len(p) < 12 || p[2]&0xF8 != 0 { // an answer, or no usual query
		return question{}, false
	}
	pos := 12
	for range min(binary.BigEndian.Uint16(p[4:]), 50) {
		n, end := decode(p, pos)
		if end < 0 || end+4 > len(p) {
			break
		}
		typ, class := binary.BigEndian.Uint16(p[end:]), binary.BigEndian.Uint16(p[end+2:])
		pos = end + 4
		if strings.EqualFold(n, name) && (typ == typeA || typ == typeAny) && class&^unique == classIN {
			raw := binary.BigEndian.AppendUint16(encode(name), typ)
			return question{binary.BigEndian.Uint16(p), binary.BigEndian.AppendUint16(raw, classIN), class&unique != 0}, true
		}
	}
	return question{}, false
}

// owner returns the address that an answer gives for name, or nil.
func owner(p []byte, name string) net.IP {
	if len(p) < 12 || p[2]&0x80 == 0 {
		return nil
	}
	pos := 12
	for range min(binary.BigEndian.Uint16(p[4:]), 50) {
		_, end := decode(p, pos)
		if end < 0 {
			return nil
		}
		pos = end + 4
	}
	for range min(binary.BigEndian.Uint16(p[6:]), 50) {
		n, end := decode(p, pos)
		if end < 0 || end+10 > len(p) {
			return nil
		}
		size := int(binary.BigEndian.Uint16(p[end+8:]))
		pos = end + 10 + size
		if pos > len(p) {
			return nil
		}
		if binary.BigEndian.Uint16(p[end:]) == typeA && size == 4 && strings.EqualFold(n, name) {
			return net.IP(append([]byte(nil), p[end+10:pos]...))
		}
	}
	return nil
}

// answer gives the address of name. A usual DNS client also gets its ID and question back.
func answer(name string, ip net.IP, id uint16, question []byte) []byte {
	p := make([]byte, 12, 128)
	binary.BigEndian.PutUint16(p, id)
	p[2], p[7] = 0x84, 1
	class, life := uint16(classIN|unique), uint32(ttl)
	if question != nil {
		p[5], class, life = 1, classIN, 10
		p = append(p, question...)
	}
	p = append(p, encode(name)...)
	p = binary.BigEndian.AppendUint16(p, typeA)
	p = binary.BigEndian.AppendUint16(p, class)
	p = binary.BigEndian.AppendUint32(p, life)
	p = binary.BigEndian.AppendUint16(p, 4)
	return append(p, ip.To4()...)
}

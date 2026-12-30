package dstar

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math/rand/v2"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"monsdvm/internal/mode"
)

// reflector is a UDP listener on this computer.
type reflector struct {
	t    *testing.T
	conn *net.UDPConn
	peer *net.UDPAddr
}

func newReflector(t *testing.T) *reflector {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skipf("no UDP on this computer: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return &reflector{t: t, conn: conn}
}

func (r *reflector) port() int { return r.conn.LocalAddr().(*net.UDPAddr).Port }

// expect reads until a packet of this length and start arrives.
func (r *reflector) expect(size int, prefix string) []byte {
	r.t.Helper()
	buf := make([]byte, 2000)
	r.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		n, peer, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			r.t.Fatalf("waiting for %d bytes %q: %v", size, prefix, err)
		}
		if n == size && strings.HasPrefix(string(buf[:n]), prefix) {
			r.peer = peer
			return bytes.Clone(buf[:n])
		}
	}
}

func (r *reflector) send(b []byte) {
	r.t.Helper()
	if _, err := r.conn.WriteToUDP(b, r.peer); err != nil {
		r.t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("%s: not in time", what)
}

// newLinked returns a running station that knows only this reflector.
func newLinked(t *testing.T, r *reflector, kind mode.Kind, id, host string) *Handler {
	d := testDeps()
	d.Config.Modes.DStar.Reflector = id + " C"
	d.Find = func(k mode.Kind, want string) (mode.Reflector, bool) {
		return mode.Reflector{ID: id, Name: "Test", Host: host, Port: r.port()}, k == kind && want == id
	}
	h := New(d)
	h.link.retry = 50 * time.Millisecond
	return h
}

func start(t *testing.T, h *Handler) {
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Stop)
}

// talk checks a call in both directions. toNet reads a packet of the kind the
// reflector gets, fromNet makes the packets that it sends.
func talk(t *testing.T, h *Handler, r *reflector, reads func(), stream [][]byte) {
	t.Helper()
	eventually(t, "link", func() bool { return h.Status().Connected })
	h.WriteModem(rfHeader("CQCQCQ", "W1AW"))
	sendVoice(h, 3, "")
	h.WriteModem([]byte{mode.TagEOT})
	reads()

	// Somebody else sends the same to our port: it must not get through.
	other := newReflector(t)
	other.peer = r.peer
	for _, b := range stream {
		other.send(b)
	}
	time.Sleep(50 * time.Millisecond)
	if len(h.link.rx) != 0 {
		t.Fatal("packets from another address are accepted")
	}

	for _, b := range stream {
		r.send(b)
	}
	var out [][]byte
	eventually(t, "call from the reflector", func() bool {
		out = append(out, clock(h, 1)...)
		return count(out, mode.TagEOT) == 1
	})
	if count(out, mode.TagHeader) != 1 || count(out, mode.TagData) != 3 {
		t.Errorf("%d frames for the modem", len(out))
	}
	var hd header
	copy(hd[:], out[0][1:])
	if hd.my1() != "W1AW    " || hd.rpt2() != "N0CALL B" {
		t.Errorf("header %q", hd[:])
	}
}

// stream makes the packets of a short call from the reflector.
func stream(p protocol, hd header) (out [][]byte) {
	f := netFrame{tag: mode.TagData, id: 0x4321}
	if b := p.header(hd, f.id); b != nil {
		out = append(out, b, b)
	}
	for ; f.seq < 3; f.seq++ {
		f.data = nullFrame(f.seq)
		out = append(out, p.voice(&f))
	}
	f.tag, f.data = mode.TagEOT, endFrame()
	return append(out, p.voice(&f))
}

func TestDExtraLink(t *testing.T) {
	r := newReflector(t)
	h := newLinked(t, r, mode.KindXRF, "XRF012", "127.0.0.1")
	start(t, h)
	if b := r.expect(11, "N0CALL "); b[8] != 'B' || b[9] != 'C' {
		t.Errorf("request %q", b)
	}
	r.send([]byte("N0CALL  BCACK\x00"))
	tg, _ := parseTarget("XRF012 C")
	hd := newHeader("XRF012 G", "XRF012 C", "CQCQCQ", "W1AW", "TEST")
	talk(t, h, r, func() {
		b := r.expect(56, "DSVT")
		if string(b[18:42]) != "XRF012 CXRF012 GCQCQCQ  " {
			t.Errorf("header %q", b)
		}
		r.expect(27, "DSVT")
	}, stream(&dextra{t: tg, s: h.link.st}, hd))

	h.Link("")
	if b := r.expect(11, "N0CALL "); b[9] != ' ' {
		t.Errorf("unlink %q", b)
	}
	if h.Status() != (mode.Status{}) {
		t.Errorf("%+v", h.Status())
	}
}

func TestDCSAndXLXLink(t *testing.T) {
	for _, c := range []struct {
		kind mode.Kind
		id   string
	}{{mode.KindDCS, "DCS001"}, {mode.KindXLX, "XLX001"}} {
		r := newReflector(t)
		h := newLinked(t, r, c.kind, c.id, "127.0.0.1")
		start(t, h)
		if b := r.expect(519, "N0CALL "); string(b[8:19]) != "BC\x00DCS001  " {
			t.Errorf("request %q", b[:19])
		}
		r.send([]byte("N0CALL  BCACK\x00"))
		tg, _ := parseTarget("DCS001 C")
		p := &dcs{t: tg, s: h.link.st}
		hd := newHeader("W1AW   B", "DCS001 C", "CQCQCQ", "W1AW", "TEST")
		s := stream(p, hd)
		for _, b := range s {
			copy(b[31:39], "W1AW    ")
		}
		talk(t, h, r, func() {
			b := r.expect(100, "0001")
			if string(b[7:23]) != c.id+" CN0CALL B" {
				t.Errorf("frame %q", b)
			}
		}, s)

		r.send([]byte("DCS001 C\x00N0CALL  B\x0a\x00  ")[:22])
		if b := r.expect(17, "N0CALL B"); string(b[9:]) != "DCS001 C" {
			t.Errorf("poll answer %q", b)
		}
		h.Stop()
		r.expect(19, "N0CALL ")
	}
}

// authServerFor answers logins with the address of REF030.
func authServerFor(t *testing.T, fails int32, logins *atomic.Int32) string {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no TCP on this computer: %v", err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			req := make([]byte, 56)
			io.ReadFull(c, req)
			if logins.Add(1) > fails && string(req[4:12]) == "N0CALL  " {
				pk := make([]byte, 8, 100)
				rec := func(addr, name string, flag byte) {
					b := make([]byte, 26)
					pad(b[:16], addr)
					pad(b[16:24], name)
					b[25] = flag
					pk = append(pk, b...)
				}
				rec("127.0.0.1", "REF030", 0x80)
				rec("192.0.2.1", "REF031", 0x00) // not active
				rec("not an address", "REF032", 0x80)
				rec("192.0.2.2", "XRF001", 0x80)
				binary.LittleEndian.PutUint16(pk, uint16(len(pk))|0xC000)
				pk[2] = 0x01
				c.Write(pk[:20])
				time.Sleep(10 * time.Millisecond)
				c.Write(pk[20:])
			}
			c.Close()
		}
	}()
	return l.Addr().String()
}

func TestDPlusLink(t *testing.T) {
	r := newReflector(t)
	// The list has an address that does not work; the one of the server does.
	h := newLinked(t, r, mode.KindREF, "REF030", "192.0.2.9")
	var logins atomic.Int32
	h.link.auth.addr = authServerFor(t, 0, &logins)
	start(t, h)
	r.expect(5, "\x05\x00\x18\x00\x01")
	r.send([]byte{5, 0, 0x18, 0, 1})
	if b := r.expect(28, "\x1c\xc0"); !bytes.HasPrefix(b[4:], []byte("N0CALL\x00")) {
		t.Errorf("login %q", b)
	}
	r.send([]byte("\x08\xc0\x04\x00OKRW"))
	tg, _ := parseTarget("REF030 C")
	st := h.link.st
	st.login = "REF030 G"
	hd := newHeader("", "", "CQCQCQ", "W1AW", "TEST")
	talk(t, h, r, func() {
		b := r.expect(58, "\x3a\x80DSVT")
		if string(b[20:36]) != "REF030 CN0CALL  " {
			t.Errorf("header %q", b)
		}
		r.expect(29, "\x1d\x80DSVT")
		r.expect(32, "\x20\x80DSVT")
	}, stream(&dplus{t: tg, s: st}, hd))
	r.expect(3, "\x03\x60\x00")

	h.link.auth.mu.Lock()
	n := len(h.link.auth.hosts)
	h.link.auth.mu.Unlock()
	if n != 1 || logins.Load() != 1 {
		t.Errorf("%d addresses, %d logins", n, logins.Load())
	}
	h.Stop()
	r.expect(5, "\x05\x00\x18\x00\x00")
}

func TestAuthRetryAndRequest(t *testing.T) {
	if b := authRequest("N0CALL"); len(b) != 56 || string(b[4:20]) != "N0CALL  DV019999" ||
		string(b[28:33]) != "W7IB2" || string(b[40:47]) != "DHS0257" {
		t.Errorf("%q", b)
	}
	var logins atomic.Int32
	a := newAuthenticator("N0CALL", func(string, string, ...any) {})
	a.addr = authServerFor(t, 1, &logins)
	a.retry = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.run(ctx); close(done) }()
	<-a.tried
	eventually(t, "second login", func() bool { return a.host("REF030") != "" })
	cancel()
	<-done
}

func TestRefusedAndReconnect(t *testing.T) {
	r := newReflector(t)
	h := newLinked(t, r, mode.KindXRF, "XRF012", "127.0.0.1")
	start(t, h)
	r.expect(11, "N0CALL ")
	r.send([]byte("N0CALL  BCACK\x00"))
	eventually(t, "link", func() bool { return h.Status().Connected })
	old := r.peer.Port

	// The reflector ends the link during a call: the radio gets an end, and
	// the link is made again.
	tg, _ := parseTarget("XRF012 C")
	s := stream(&dextra{t: tg, s: h.link.st}, newHeader("", "", "CQCQCQ", "W1AW", ""))
	r.send(s[0])
	r.send(s[2])
	r.send([]byte("N0CALL  B \x00"))
	eventually(t, "end of the link", func() bool { return !h.Status().Connected })
	eventually(t, "end of the call", func() bool { return count(clock(h, 1), mode.TagEOT) == 1 })
	for {
		if b := r.expect(11, "N0CALL "); b[9] == 'C' && r.peer.Port != old {
			break
		}
	}
	r.send([]byte("N0CALL  BCNAK\x00"))
	eventually(t, "refusal", func() bool { return strings.Contains(h.Status().Detail, "refused") })

	// Asking again does not wait.
	if err := h.Link("xrf012c"); err != nil {
		t.Fatal(err)
	}
	for old = r.peer.Port; r.peer.Port == old; {
		r.expect(11, "N0CALL ")
	}
	r.send([]byte("N0CALL  BCACK\x00"))
	eventually(t, "new link", func() bool { return h.Status().Connected })
	if err := h.Link("XRF999 A"); err == nil || !h.Status().Connected {
		t.Error("unknown reflector")
	}
	begin := time.Now()
	h.Stop()
	if time.Since(begin) > time.Second {
		t.Error("Stop is slow")
	}
	if h.Status().Connected {
		t.Error("still linked after Stop")
	}
}

func TestSessionTimers(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	var sent atomic.Int32
	go func() {
		buf := make([]byte, 600)
		for {
			if _, err := b.Read(buf); err != nil {
				return
			}
			sent.Add(1)
		}
	}()
	tg, _ := parseTarget("DCS001 C")
	st := station{login: "N0CALL  ", repeat: "N0CALL B"}
	l := newLinker(testDeps(), st)
	now := time.Now()
	s := &session{l: l, t: tg, p: newProtocol(tg, st), conn: a, alive: now, tryAt: now.Add(time.Second)}
	for ms := 0; ms < 59900; ms += 100 {
		if err := s.clock(now.Add(time.Duration(ms) * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	if n := sent.Load(); n < 5 || n > 7 { // after 1, 2, 4, 8, 16 and 32 s
		t.Errorf("%d requests in a minute", n)
	}
	if err := s.clock(now.Add(time.Minute)); err != errSilent {
		t.Errorf("silent reflector: %v", err)
	}
	s.linked, s.rxOn, s.rxAt, s.alive = true, true, now, now
	s.clock(now.Add(2 * time.Second))
	if s.rxOn {
		t.Error("a stream without frames goes on")
	}
}

func TestParseHostilePackets(t *testing.T) {
	st := station{login: "N0CALL  ", repeat: "N0CALL B"}
	starts := []string{"", "DSVT", "0001", "EEEE", "\x3a\x80DSVT", "\x1d\x80DSVT", "\x20\x80DSVT", "N0CALL  B"}
	for _, name := range []string{"REF030 C", "XRF012 C", "DCS001 C"} {
		tg, _ := parseTarget(name)
		s := &session{l: newLinker(testDeps(), st), t: tg, p: newProtocol(tg, st), conn: discard{}, linked: true}
		for i := 0; i < 60000; i++ {
			b := make([]byte, rand.IntN(120))
			for j := range b {
				b[j] = byte(rand.Uint32())
			}
			copy(b, starts[i%len(starts)])
			s.packet(b, time.Now())
			for len(s.l.rx) > 0 {
				if f := <-s.l.rx; f.seq >= syncEvery {
					t.Fatalf("sequence %d", f.seq)
				}
			}
		}
	}
	for i := 0; i < 1000; i++ {
		b := make([]byte, rand.IntN(200))
		for j := range b {
			b[j] = byte(rand.Uint32())
		}
		parseAuthHosts(b, map[string]string{})
	}
}

type discard struct{ net.Conn }

func (discard) Write(b []byte) (int, error) { return len(b), nil }

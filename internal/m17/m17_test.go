package m17

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

type rig struct {
	*Handler
	mu    sync.Mutex
	calls []mode.Call
	list  map[string]mode.Reflector
}

func newRig(edit func(*config.Config)) *rig {
	c := &config.Config{}
	c.General.Callsign = "N0CALL"
	c.General.Timeout = 180
	c.Modes.M17.CAN = 5
	c.Modes.M17.Module = "D"
	if edit != nil {
		edit(c)
	}
	r := &rig{list: map[string]mode.Reflector{}}
	r.Handler = New(mode.Deps{
		Config: c,
		Report: func(c mode.Call) { r.mu.Lock(); r.calls = append(r.calls, c); r.mu.Unlock() },
		Logf:   func(string, string, ...any) {},
		RSSI:   func(raw uint16) int { return -int(raw) },
		Find: func(kind mode.Kind, id string) (mode.Reflector, bool) {
			r.mu.Lock()
			defer r.mu.Unlock()
			f, ok := r.list[id]
			return f, ok && kind == mode.KindM17
		},
	})
	return r
}

func (r *rig) taken() []mode.Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.calls
	r.calls = nil
	return c
}

func (r *rig) sent() (out [][]byte) {
	for f := r.ReadModem(); f != nil; f = r.ReadModem() {
		out = append(out, f)
	}
	return out
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The vectors were recorded from upstream's M17Control.cpp and the codecs it uses,
// compiled: frames in (N from the network, R from the modem) and out (O to the
// modem, T to the network), with injected bit errors, and the decoders alone.
func TestMatchesUpstream(t *testing.T) {
	f, err := os.Open("testdata/upstream.txt.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var r *rig
	var decoded []byte
	var errs, n int
	var ret, rejects bool
	var toModem, toNet [][]byte
	in := bufio.NewScanner(z)
	for line := 1; in.Scan(); line++ {
		n++
		w := strings.Fields(in.Text())
		if w[0] != "O" && len(toModem) > 0 && w[0] != "=" || w[0] != "T" && w[0] != "O" && w[0] != "=" && len(toNet) > 0 {
			t.Fatalf("line %d: more frames than upstream", line)
		}
		switch w[0] {
		case "S":
			rejects = w[4] == "1" // see below
			r = newRig(func(c *config.Config) {
				c.Modes.M17.SelfOnly = w[4] == "1"
				c.General.Duplex = w[5] == "1"
			})
		case "N":
			var p netPacket
			copy(p.data[6:], unhex(t, w[1]))
			p.data[5] = 1
			r.fromNet <- p
			r.Clock(5)
			toModem = r.sent()
		case "R":
			ret = r.WriteModem(unhex(t, w[1]))
			toModem = r.sent()
			for len(r.toNet) > 0 {
				p := <-r.toNet
				toNet = append(toNet, bytes.Clone(p[6:52]))
			}
		case "O", "T":
			q := &toModem
			if w[0] == "T" {
				q = &toNet
			}
			if len(*q) == 0 || !bytes.Equal((*q)[0], unhex(t, w[1])) {
				t.Fatalf("line %d %s:\n got %x\nwant %s", line, w[0], *q, w[1])
			}
			*q = (*q)[1:]
		case "L":
			decoded = make([]byte, 30)
			errs = decodeConv(unhex(t, w[1]), decoded, 240, puncturedLSF)
		case "D":
			decoded = make([]byte, 30)
			errs = decodeConv(unhex(t, w[1]), decoded, 144, puncturedData)
		case "E":
			if w[1] != fmt.Sprint(errs) {
				t.Fatalf("line %d: %d errors, want %s", line, errs, w[1])
			}
		case "=":
			if len(w) == 2 {
				if !bytes.Equal(decoded, unhex(t, w[1])) {
					t.Fatalf("line %d: got %x, want %s", line, decoded, w[1])
				}
				continue
			}
			var ber float64
			fmt.Sscan(w[2], &ber)
			// Upstream also returns true for the header of a rejected call.
			if want := w[1] == "1"; ret != want && !(rejects && !ret && !r.rfActive()) {
				t.Fatalf("line %d: returned %v", line, ret)
			}
			if r.rfActive() && r.rf.frames > 0 {
				if got := float64(r.rf.errs) / float64(r.rf.bits); math.Abs(got-ber) > 0.0005 {
					t.Fatalf("line %d: BER %f, want %f", line, got, ber)
				}
			}
		}
	}
	if n < 800 {
		t.Fatalf("only %d lines", n)
	}
}

func TestInterleaverAndCRC(t *testing.T) {
	for i, want := range []int{0, 137, 90, 227, 180, 317, 270, 39, 360, 129, 82} {
		if got := (45*i + 92*i*i) % interleaved; got != want {
			t.Errorf("%d: %d, want %d", i, got, want)
		}
	}
	var in, mid, out [46]byte
	for i := range in {
		in[i] = byte(i*37 + 1)
	}
	interleave(in[:], mid[:])
	interleave(mid[:], out[:])
	if in != out {
		t.Error("not its own inverse")
	}
	// From the M17 specification.
	if crc16(nil) != 0xFFFF || crc16([]byte("A")) != 0x206E || crc16([]byte("123456789")) != 0x772B {
		t.Error("wrong CRC")
	}
	if crcTable[1] != 0x5935 || crcTable[255] != 0xB314 {
		t.Error("wrong table")
	}
}

func TestCallsigns(t *testing.T) {
	for _, s := range []string{"N0CALL", "N0CALL  D", "M17-M17 C", "#W1AW", "W1AW/P", "ALL", "A.-/9"} {
		var b [6]byte
		encodeCallsign(s, b[:])
		if got := decodeCallsign(b[:]); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
	if got := decodeCallsign([]byte{0xF8, 0, 0, 0, 0, 0}); got != "Invalid" {
		t.Error(got)
	}
	var b [6]byte
	encodeCallsign("AB1CD", b[:]) // the example of the specification
	if hex.EncodeToString(b[:]) != "0000009fdd51" {
		t.Errorf("%x", b)
	}
}

func TestDecoderCorrects(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 200 {
		var data, got [dataBytes]byte
		for i := range data {
			data[i] = byte(rng.Uint32())
		}
		var coded [34]byte
		encodeConv(data[:], coded[:], 144, puncturedData)
		for i := 5; i < 272; i += 45 {
			setBit(coded[:], i, bit(coded[:], i)^1)
		}
		if n := decodeConv(coded[:], got[:], 144, puncturedData); got != data || n != 6 {
			t.Fatalf("%d errors, got %x, want %x", n, got, data)
		}
	}
}

func testLSF(src, dst string) *lsf {
	l := &lsf{}
	encodeCallsign(dst, l[0:])
	encodeCallsign(src, l[6:])
	l[13] = 1 | typeVoice<<1
	l.setCAN(5)
	return l
}

// radio returns the frames of a transmission as the modem hands them over.
func radio(l *lsf, frames int) [][]byte {
	out := [][]byte{headerFrame(l)}
	for i := 0; i < frames; i++ {
		data := [dataBytes]byte{byte(i >> 8), byte(i), 0xAA, byte(i)}
		out = append(out, streamFrame(l, i%6, data[:]))
	}
	return append(out, []byte{mode.TagEOT})
}

func network(l *lsf, id uint16, frames int) (out [][]byte) {
	for i := 0; i < frames; i++ {
		p := make([]byte, netFrame)
		copy(p, "M17 ")
		binary.BigEndian.PutUint16(p[4:], id)
		copy(p[6:34], l[:])
		binary.BigEndian.PutUint16(p[34:], uint16(i))
		out = append(out, p)
	}
	out[frames-1][34] |= 0x80
	return out
}

func (r *rig) fromReflector(p []byte) {
	n := netPacket{from: "M17-M17 C"}
	copy(n.data[:], p)
	r.fromNet <- n
	r.Clock(40)
}

func TestRadioCall(t *testing.T) {
	r := newRig(nil)
	f := radio(testLSF("W1AW   H", "ALL"), 30)
	for i, b := range f {
		if b[0] != mode.TagEOT {
			b = append(b, 0, 90)
		}
		if !r.WriteModem(b) {
			t.Fatalf("frame %d refused", i)
		}
		if i == 0 && !r.Busy() {
			t.Fatal("not busy")
		}
		r.Clock(40)
	}
	c := r.taken()
	last := c[len(c)-1]
	if len(c) != 3 || !c[0].Active || !c[0].FromRF || c[0].Callsign != "W1AW" || c[0].Dst != "ALL" || c[0].RSSI != -90 ||
		last.Active || last.Seconds != 1.2 || last.BER != 0 || r.Busy() {
		t.Fatalf("%+v", c)
	}
	if r.ReadModem() != nil {
		t.Fatal("simplex must not repeat")
	}
	if len(r.toNet) != 31 {
		t.Fatalf("%d network frames", len(r.toNet))
	}

	// Lost signal, then a header at once: upstream needs the state to be clean.
	r.WriteModem(f[0])
	r.WriteModem(f[1])
	r.WriteModem([]byte{mode.TagLost})
	if c = r.taken(); len(c) != 2 || c[1].Active || r.Busy() {
		t.Fatalf("%+v", c)
	}
}

func TestRejectedCalls(t *testing.T) {
	wrongCAN := testLSF("N0CALL", "ALL")
	wrongCAN.setCAN(1)
	encrypted := testLSF("N0CALL", "ALL")
	encrypted[13] |= 0x08
	packet := testLSF("N0CALL", "ALL")
	packet[13] &^= 1
	data := testLSF("N0CALL", "ALL")
	data[13] = data[13]&^6 | typeData<<1
	for name, l := range map[string]*lsf{"other": testLSF("W1AW", "ALL"), "CAN": wrongCAN, "encrypted": encrypted, "packet": packet, "data": data} {
		r := newRig(func(c *config.Config) { c.Modes.M17.SelfOnly = true; c.General.Duplex = true })
		for _, f := range radio(l, 14) {
			if r.WriteModem(f) {
				t.Fatalf("%s: accepted", name)
			}
		}
		if len(r.taken()) != 0 || len(r.toNet) != 0 || r.ReadModem() != nil {
			t.Fatalf("%s: passed on", name)
		}
		// The next one is not affected.
		if !r.WriteModem(radio(testLSF("N0CALL", "ALL"), 1)[0]) {
			t.Fatalf("%s: next call refused", name)
		}
	}
}

func TestRadioTimeout(t *testing.T) {
	r := newRig(func(c *config.Config) { c.General.Timeout = 1; c.General.Duplex = true })
	for _, f := range radio(testLSF("N0CALL", "ALL"), 40) {
		r.WriteModem(f)
		r.Clock(40)
	}
	if n := len(r.toNet); n != 24 {
		t.Errorf("%d network frames", n)
	}
	if n := len(r.sent()); n != 25 {
		t.Errorf("%d modem frames", n)
	}
}

func TestNetworkCall(t *testing.T) {
	r := newRig(nil)
	l := testLSF("W1AW   H", "ALL")
	copy(l.meta(), "\x11Hello M17")
	p := network(l, 7, 20)
	other := network(testLSF("N0CALL", "ALL"), 8, 2)
	for i, b := range p {
		if i == 5 || i == 6 {
			continue // lost
		}
		r.fromReflector(b)
		if i == 8 {
			r.fromReflector(other[1]) // another stream, and its end
		}
	}
	out := r.sent()
	if len(out) != 20 || out[0][0] != mode.TagHeader || out[1][0] != mode.TagData || out[19][0] != mode.TagEOT {
		t.Fatalf("%d frames", len(out))
	}
	body := openFrame(out[0])
	var got lsf
	if n := decodeConv(body[:], got[:], 240, puncturedLSF); n != 0 || !got.valid() || got.source() != "N0CALL" || got.can() != 5 {
		t.Fatalf("header: %d errors, %x", n, got)
	}
	c := r.taken()
	last := c[len(c)-1]
	if !c[0].Active || c[0].FromRF || c[0].Callsign != "W1AW" || c[0].Network != "M17-M17 C" || last.Active ||
		last.Text != "Hello M17" || last.Loss != 10 || r.Busy() {
		t.Fatalf("%+v", c)
	}

	// Without an end.
	r.fromReflector(p[0])
	r.Clock(1400)
	if len(r.sent()) != 2 || !r.Busy() {
		t.Fatal("ended too early")
	}
	r.Clock(200)
	if c = r.taken(); r.Busy() || c[len(c)-1].Active {
		t.Fatalf("%+v", c)
	}
}

func TestDisable(t *testing.T) {
	r := newRig(nil)
	p := network(testLSF("W1AW", "ALL"), 7, 20)
	r.fromReflector(p[0])
	r.Enable(false)
	if c := r.taken(); r.Busy() || r.ReadModem() != nil || len(c) != 2 || c[1].Active {
		t.Fatalf("%+v", c)
	}
	r.fromReflector(p[1])
	if r.WriteModem(radio(testLSF("N0CALL", "ALL"), 1)[0]) || len(r.taken()) != 0 {
		t.Fatal("active while disabled")
	}
	r.fromNet <- netPacket{} // left over
	r.Enable(true)
	if len(r.fromNet) != 0 {
		t.Fatal("old frames kept")
	}
	r.fromReflector(p[2])
	if !r.Busy() {
		t.Fatal("not joined again")
	}
}

func TestLongText(t *testing.T) {
	var c textCollector
	l := testLSF("W1AW", "ALL")
	add := func(meta string) (string, bool) {
		clear(l.meta())
		copy(l.meta(), meta)
		return c.add(l)
	}
	if _, ok := add("\x32" + "second\x01part"); ok {
		t.Fatal("complete too early")
	}
	if s, ok := add("\x31" + "First part-->"); !ok || s != "First part-->second part" {
		t.Fatalf("%q", s)
	}
	if s, ok := add("\x11" + "Short"); !ok || s != "Short" {
		t.Fatalf("%q", s)
	}
}

func TestGarbage(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	r := newRig(func(c *config.Config) { c.General.Duplex = true })
	for i := 0; i < 20000; i++ {
		b := make([]byte, rng.IntN(56))
		for j := range b {
			b[j] = byte(rng.Uint32())
		}
		if len(b) > 0 {
			b[0] %= 5
		}
		r.WriteModem(b)
		p := netPacket{}
		copy(p.data[:], b)
		p.data[4], p.data[5] = 0, 1
		r.fromNet <- p
		r.Clock(5)
		r.sent()
		for len(r.toNet) > 0 {
			<-r.toNet
		}
	}
}

func TestParseTarget(t *testing.T) {
	for in, want := range map[string]string{"m17-m17 c": "M17-M17 C", " M17-ABC  D ": "M17-ABC D", "M17-M17_C": "M17-M17 C", "": ""} {
		if got, err := parseTarget(in); err != nil || got.String() != want {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"M17-M17", "M17-M17 1", "M17-M17 CC", "M17-TOOLONG C", "a b c"} {
		if _, err := parseTarget(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	if s := (target{"M17-M17", 'C'}).callsign(); s != "M17-M17 C" {
		t.Error(s)
	}
}

// reflector is a small mrefd on the loopback interface.
type reflector struct {
	t    *testing.T
	conn *net.UDPConn
	peer *net.UDPAddr
}

func newReflector(t *testing.T, r *rig, name string) *reflector {
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { conn.Close() })
	r.mu.Lock()
	r.list[name] = mode.Reflector{ID: name, Name: name, Host: "127.0.0.1", Port: conn.LocalAddr().(*net.UDPAddr).Port}
	r.mu.Unlock()
	return &reflector{t: t, conn: conn}
}

func (f *reflector) expect(what string) []byte {
	f.t.Helper()
	b := make([]byte, 100)
	f.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		n, peer, err := f.conn.ReadFromUDP(b)
		if err != nil {
			f.t.Fatalf("waiting for %s: %v", what, err)
		}
		f.peer = peer
		if string(b[:4]) == what {
			return b[:n]
		}
		if string(b[:4]) == "M17 " {
			f.t.Fatalf("got %x instead of %s", b[:n], what)
		}
	}
}

func (f *reflector) send(b []byte) { f.conn.WriteToUDP(b, f.peer) }

func own(s string) string {
	var b [6]byte
	encodeCallsign(s, b[:])
	return string(b[:])
}

func fastTimers(t *testing.T) {
	old := []time.Duration{resendTime, linkTimeout, retryMin, echoDelay}
	resendTime, linkTimeout, retryMin, echoDelay = 50*time.Millisecond, 700*time.Millisecond, 20*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { resendTime, linkTimeout, retryMin, echoDelay = old[0], old[1], old[2], old[3] })
}

func TestReflector(t *testing.T) {
	fastTimers(t)
	r := newRig(func(c *config.Config) { c.Modes.M17.Reflector = "M17-M17 C" })
	r.Start(context.Background()) // before the host list is there
	defer r.Stop()
	waitFor(t, "status", func() bool { return strings.Contains(r.Status().Detail, "list") })
	a := newReflector(t, r, "M17-M17")
	b := newReflector(t, r, "M17-TST")

	want := "CONN" + own("N0CALL  D") + "C"
	if got := a.expect("CONN"); string(got) != want {
		t.Fatalf("%q", got)
	}
	a.expect("CONN") // repeated until answered
	a.send([]byte("ACKN"))
	waitFor(t, "link", func() bool { return r.Status().Connected })
	a.send([]byte("PING" + own("M17-M17 C")))
	if got := a.expect("PONG"); string(got) != "PONG"+own("N0CALL  D") {
		t.Fatalf("%q", got)
	}

	// Radio to reflector.
	for _, f := range radio(testLSF("N0CALL", "ALL"), 3) {
		r.WriteModem(f)
	}
	for i := range 4 {
		p := a.expect("M17 ")
		if len(p) != netFrame || decodeCallsign(p[6:]) != "M17-M17 C" || decodeCallsign(p[12:]) != "N0CALL" ||
			crc16(p) != 0 || p[34] != map[bool]byte{true: 0x80}[i == 3] {
			t.Fatalf("frame %d: %x", i, p)
		}
	}
	if c := r.taken(); c[0].Network != "M17-M17 C" {
		t.Fatalf("%+v", c)
	}

	// Reflector to radio; short and foreign packets are ignored.
	a.send([]byte("M17 short"))
	stranger, _ := net.DialUDP("udp", nil, a.peer)
	defer stranger.Close()
	n := network(testLSF("W1AW", "M17-M17 C"), 9, 3)
	stranger.Write(n[0])
	time.Sleep(20 * time.Millisecond)
	if len(r.fromNet) != 0 {
		t.Fatal("accepted a packet it must not")
	}
	for _, p := range n {
		a.send(p)
	}
	waitFor(t, "network frames", func() bool { return len(r.fromNet) == 3 })
	r.Clock(5)
	if c := r.taken(); len(r.sent()) != 5 || c[0].Dst != "ALL" || c[0].Callsign != "W1AW" || c[0].Network != "M17-M17 C" {
		t.Fatalf("%+v", c)
	}

	// The radio links to another one by calling it, and unlinks.
	for _, f := range radio(testLSF("N0CALL", "M17-TST A"), 2) {
		r.WriteModem(f)
	}
	a.expect("DISC")
	if got := b.expect("CONN"); got[10] != 'A' {
		t.Fatalf("%q", got)
	}
	b.send([]byte("ACKN"))
	waitFor(t, "second link", func() bool { s := r.Status(); return s.Connected && s.Target == "M17-TST A" && s.Name == "M17-TST" })
	for _, f := range radio(testLSF("N0CALL", "UNLINK"), 1) {
		r.WriteModem(f)
	}
	b.expect("DISC")
	b.expect("DISC")
	b.send([]byte("DISC"))
	if s := r.Status(); s.Target != "" || s.Connected {
		t.Fatalf("%+v", s)
	}

	// Refused, silent, disconnected: it tries again.
	if r.Link("M17-NIL A") == nil {
		t.Fatal("unknown reflector accepted")
	}
	if err := r.Link("m17-tst b"); err != nil {
		t.Fatal(err)
	}
	b.expect("CONN")
	b.send([]byte("NACK"))
	waitFor(t, "refusal", func() bool { return strings.Contains(r.Status().Detail, "Rejected") })
	b.expect("CONN")
	waitFor(t, "no answer", func() bool { return strings.Contains(r.Status().Detail, "No answer") })
	for !r.Status().Connected {
		b.expect("CONN")
		b.send([]byte("ACKN"))
		time.Sleep(10 * time.Millisecond)
	}
	waitFor(t, "lost link", func() bool { return !r.Status().Connected })
	for !r.Status().Connected {
		b.expect("CONN")
		b.send([]byte("ACKN"))
		time.Sleep(10 * time.Millisecond)
	}
	r.Stop()
	b.expect("DISC")
}

func TestEcho(t *testing.T) {
	fastTimers(t)
	r := newRig(nil)
	r.Start(context.Background())
	defer r.Stop()
	for _, f := range radio(testLSF("W1AW", "ECHO"), 5) {
		r.WriteModem(f)
	}
	r.taken()
	var out [][]byte
	waitFor(t, "echo", func() bool {
		r.Clock(2)
		out = append(out, r.sent()...)
		return len(out) > 0 && out[len(out)-1][0] == mode.TagEOT
	})
	c := r.taken()
	if len(out) != 8 || c[0].FromRF || c[0].Callsign != "W1AW" || c[0].Dst != "ECHO" || c[0].Network != "" {
		t.Fatalf("%d frames, %+v", len(out), c)
	}
}

func TestCallsignsInMeta(t *testing.T) {
	g := &gateway{}
	n := 0
	for _, b := range network(testLSF("W1AW   H", "ALL"), 3, 100) {
		var p [netFrame]byte
		copy(p[:], b)
		g.addCallsigns(&p, "M17-M17 C")
		var l lsf
		copy(l[:28], p[6:])
		if l.subType() == subTypeCallsigns {
			n++
			if decodeCallsign(l.meta()) != "W1AW   H" || decodeCallsign(l.meta()[6:]) != "M17-M17 C" {
				t.Fatalf("%x", l)
			}
		}
	}
	if n != 12 { // frames 41 to 46 and so on
		t.Fatalf("%d frames", n)
	}
}

func BenchmarkStreamFrame(b *testing.B) {
	f := radio(testLSF("N0CALL", "ALL"), 1)[1]
	var data [dataBytes]byte
	for range b.N {
		body := openFrame(f)
		decodeConv(body[lichFECBytes:], data[:], 144, puncturedData)
	}
}

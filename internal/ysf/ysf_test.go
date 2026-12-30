package ysf

import (
	"bytes"
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

func TestCodecsCorrectErrors(t *testing.T) {
	r := rng(5)
	for range 200 {
		b := make([]byte, frameLen)
		r.fill(b)
		f := fich{byte(r.next()), byte(r.next()), byte(r.next()), byte(r.next())}
		f.encode(b)
		data := make([]byte, 20)
		r.fill(data)
		writeBlock(b, half1, 9, data)
		writeBlock(b, half2, 9, data)
		for _, i := range []int{45, 90, 135, 180, 300, 345, 500, 700, 900} { // far apart
			b[i>>3] ^= 1 << uint(i&7)
		}
		var g fich
		if !g.decode(b) || g != f {
			t.Fatalf("FICH %x, want %x", g, f)
		}
		for _, off := range []int{half1, half2} {
			if got, ok := readBlock(b, off, 9); !ok || !bytes.Equal(got[:], data) {
				t.Fatalf("block %x, want %x", got, data)
			}
		}
	}
	for data := range uint32(4096) {
		code := encode24128(data)
		for i := range 22 {
			if got, ok := decode24128(code ^ 7<<uint(i)); !ok || got != data {
				t.Fatalf("Golay %03x bit %d: %03x %v", data, i, got, ok)
			}
		}
	}
}

func TestVoiceFECCorrectsErrors(t *testing.T) {
	r := rng(9)
	for range 200 {
		ambe, imbe := r.ambe(), make([]byte, 18)
		r.fill(imbe)
		regenerateIMBE(imbe)
		a, i := bytes.Clone(ambe), bytes.Clone(imbe)
		setBit(a, ambeBit(3), getBit(a, ambeBit(3))^1)
		setBit(a, ambeBit(30), getBit(a, ambeBit(30))^1)
		// Three errors in each Golay block and one in each Hamming block, which
		// upstream does not correct (see regenerateIMBE).
		n := 0
		for _, bit := range []int{0, 9, 22, 24, 30, 45, 47, 55, 68, 70, 80, 91, 95, 110, 130} {
			setBit(i, imbeBit(bit), getBit(i, imbeBit(bit))^1)
			n++
		}
		if errs := regenerateAMBE(a); errs != 2 || !bytes.Equal(a, ambe) {
			t.Fatalf("AMBE %x (%d errors), want %x", a, errs, ambe)
		}
		if errs := regenerateIMBE(i); errs != n || !bytes.Equal(i, imbe) {
			t.Fatalf("IMBE %x (%d errors), want %x", i, errs, imbe)
		}
	}
}

func TestLocator(t *testing.T) {
	for _, c := range []struct {
		lat, lon float64
		want     string
	}{{51.01, 0.01, "JO01AA"}, {48.147, 11.608, "JN58TD"}, {-34.91, -56.212, "GF15VC"}, {0, 0, "JJ00AA"}, {90, 180, "AR09AX"}, {91, 0, "AA00AA"}} {
		if got := locator(c.lat, c.lon); got != c.want {
			t.Errorf("%v %v: %s, want %s", c.lat, c.lon, got, c.want)
		}
	}
}

// ---------------------------------------------------------------------------
// The whole path, against a reflector on this machine
// ---------------------------------------------------------------------------

type reflector struct {
	conn    *net.UDPConn
	packets chan []byte
	mu      sync.Mutex
	peer    *net.UDPAddr
}

func newReflector(t *testing.T) *reflector {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip("no loopback network: ", err)
	}
	r := &reflector{conn: conn, packets: make(chan []byte, 200)}
	t.Cleanup(func() { conn.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			r.mu.Lock()
			r.peer = from
			r.mu.Unlock()
			select {
			case r.packets <- bytes.Clone(buf[:n]):
			default:
			}
		}
	}()
	return r
}

func (r *reflector) port() int { return r.conn.LocalAddr().(*net.UDPAddr).Port }

func (r *reflector) peerAddr() *net.UDPAddr {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peer
}

func (r *reflector) send(b []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conn.WriteToUDP(b, r.peer)
}

// next returns the next packet that starts with prefix.
func (r *reflector) next(t *testing.T, prefix string) []byte {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case b := <-r.packets:
			if strings.HasPrefix(string(b), prefix) {
				return b
			}
		case <-timeout:
			t.Fatalf("no %q packet", prefix)
		}
	}
}

type fixture struct {
	*Handler
	t     *testing.T
	mu    sync.Mutex
	calls []mode.Call
	ysf   []mode.Reflector
	fcs   []mode.Reflector
}

func newFixture(t *testing.T, change func(*config.Config)) *fixture {
	x := &fixture{t: t}
	c := testConfig()
	if change != nil {
		change(c)
	}
	d := testDeps(c)
	list := func(k mode.Kind) []mode.Reflector {
		x.mu.Lock()
		defer x.mu.Unlock()
		if k == mode.KindFCS {
			return x.fcs
		}
		return x.ysf
	}
	d.List = list
	d.Find = func(k mode.Kind, id string) (mode.Reflector, bool) {
		for _, r := range list(k) {
			if strings.EqualFold(r.ID, id) {
				return r, true
			}
		}
		return mode.Reflector{}, false
	}
	d.Report = func(c mode.Call) {
		x.Handler.Status() // must not deadlock
		x.mu.Lock()
		x.calls = append(x.calls, c)
		x.mu.Unlock()
	}
	x.Handler = New(d)
	x.retryMin, x.retryMax = 20*time.Millisecond, 50*time.Millisecond
	x.wiresDelay = 10 * time.Millisecond
	return x
}

func (x *fixture) start() {
	if err := x.Start(context.Background()); err != nil {
		x.t.Fatal(err)
	}
	x.t.Cleanup(x.Stop)
}

func (x *fixture) lastCall() mode.Call {
	x.t.Helper()
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.calls) == 0 {
		x.t.Fatal("no call reported")
	}
	return x.calls[len(x.calls)-1]
}

func (x *fixture) wait(what string, ok func() bool) {
	x.t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	x.t.Fatal("timed out: ", what)
}

func (x *fixture) connected() bool { return x.Status().Connected }

// modem collects n frames for the modem while the clock runs.
func (x *fixture) modem(n int) (out [][]byte) {
	x.t.Helper()
	x.wait("frames for the modem", func() bool {
		x.Clock(5)
		for b := x.ReadModem(); b != nil; b = x.ReadModem() {
			out = append(out, b)
		}
		return len(out) >= n
	})
	return out
}

func ysfData(f []byte, n int, end bool) []byte {
	b := append([]byte("YSFDW1AW-RPT  W1AW      ALL       "), byte(n&0x7F)<<1)
	if end {
		b[offCounter] |= 1
	}
	return append(b, f...)
}

func TestYSFReflector(t *testing.T) {
	r := newReflector(t)
	x := newFixture(t, func(c *config.Config) { c.Modes.YSF.Reflector = "xx-test" })
	x.start()

	// The list arrives after the start.
	time.Sleep(30 * time.Millisecond)
	if s := x.Status(); s.Connected || s.Detail != "not in the host list" || s.Target != "xx-test" {
		t.Fatalf("status %+v", s)
	}
	x.mu.Lock()
	x.ysf = []mode.Reflector{{ID: "12345", Name: "XX-TEST", Host: "127.0.0.1", Port: r.port()}}
	x.mu.Unlock()

	if b := r.next(t, "YSF"); string(b) != "YSFPN0CALL    " {
		t.Fatalf("poll %q", b)
	}
	r.send([]byte("YSF"))
	r.send([]byte("YSFPREFLECTOR "))
	x.wait("link", x.connected)
	if s := x.Status(); s.Name != "XX-TEST" || s.Detail != "" {
		t.Fatalf("status %+v", s)
	}

	// From the radio to the network.
	rg := rng(3)
	call := callSpec{dt: dtVDMode2, dgID: 7, source: "W1AW", dest: "**********", frames: 12}
	frames := call.build(&rg)
	for i, f := range frames {
		tag := mode.TagData
		if i == len(frames)-1 {
			tag = mode.TagEOT
		}
		in := append(append([]byte{tag, 0}, f...), 0, 90)
		if got := x.WriteModem(in); got != (i < len(frames)-1) {
			t.Fatalf("frame %d: %v", i, got)
		}
		b := r.next(t, "YSFD")
		if len(b) != packetLen || string(b[4:34]) != "N0CALL    W1AW      ALL       " || b[34]>>1 != byte(i) || b[34]&1 == 1 != (i == len(frames)-1) {
			t.Fatalf("packet %d: %q", i, b[:35])
		}
		if x.ReadModem() != nil {
			t.Fatal("simplex must not repeat")
		}
	}
	c := x.lastCall()
	if !c.FromRF || c.Active || c.Callsign != "W1AW" || c.Dst != "ALL" || c.Text != "DG-ID 7" || c.Network != "XX-TEST" ||
		c.Seconds != 1.4 || c.BER != 0 || c.RSSI != -90 || x.Busy() {
		t.Fatalf("call %+v", c)
	}

	// From the network to the radio, with two lost packets and one stranger.
	frames = call.build(&rg)
	stranger, err := net.DialUDP("udp", nil, r.peerAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer stranger.Close()
	stranger.Write(ysfData(frames[0], 99, false))
	for i, f := range frames {
		if i == 5 || i == 6 {
			continue
		}
		r.send(ysfData(f, i, i == len(frames)-1))
		out := x.modem(1)
		if len(out) != 1 || len(out[0]) != modemLen || out[0][1] != 0 {
			t.Fatalf("frame %d: %x", i, out)
		}
		if want := map[bool]byte{false: mode.TagData, true: mode.TagEOT}[i == len(frames)-1]; out[0][0] != want {
			t.Fatalf("frame %d: tag %d", i, out[0][0])
		}
	}
	c = x.lastCall()
	if c.FromRF || c.Active || c.Callsign != "W1AW" || c.Dst != "ALL" || c.Seconds != 1.2 || c.Loss < 14 || c.Loss > 15 || c.Network != "XX-TEST" {
		t.Fatalf("call %+v", c)
	}

	// No end: the call stops after 1.5 s of silence.
	r.send(ysfData(frames[0], 0, false))
	x.modem(1)
	if !x.Busy() || !x.lastCall().Active {
		t.Fatal("call not active")
	}
	for range 301 {
		x.Clock(5)
	}
	if x.Busy() || x.lastCall().Active {
		t.Fatal("call still active")
	}

	// Another mode takes the modem in a call.
	r.send(ysfData(frames[0], 0, false))
	x.modem(1)
	x.Enable(false)
	if x.Busy() || x.lastCall().Active || x.ReadModem() != nil {
		t.Fatal("call still active")
	}
	r.send(ysfData(frames[1], 1, false))
	time.Sleep(20 * time.Millisecond)
	x.Clock(5)
	if x.ReadModem() != nil || x.WriteModem(append([]byte{mode.TagData, 0}, frames[0]...)) {
		t.Fatal("active while disabled")
	}
	x.Enable(true)

	if err := x.Link("nowhere"); err == nil || !x.connected() {
		t.Fatal("unknown target must fail and keep the link")
	}
	if err := x.Link(""); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if b := r.next(t, "YSFU"); string(b) != "YSFUN0CALL    " {
			t.Fatalf("unlink %q", b)
		}
	}
	if s := x.Status(); s != (mode.Status{}) {
		t.Fatalf("status %+v", s)
	}
}

func TestReconnect(t *testing.T) {
	r := newReflector(t)
	x := newFixture(t, nil)
	x.lostAfter = 60 * time.Millisecond
	x.pollYSF = 20 * time.Millisecond
	x.ysf = []mode.Reflector{{ID: "12345", Name: "XX-TEST", Host: "127.0.0.1", Port: r.port()}}
	x.start()
	if err := x.Link("12345"); err != nil {
		t.Fatal(err)
	}
	r.next(t, "YSFP")
	first := r.peerAddr().Port
	r.send([]byte("YSFPREFLECTOR "))
	x.wait("link", x.connected)
	x.wait("loss", func() bool { return !x.connected() })
	x.wait("new connection", func() bool {
		r.next(t, "YSFP")
		return r.peerAddr().Port != first
	})
	r.send([]byte("YSFPREFLECTOR "))
	x.wait("link", x.connected)
}

func TestFCSRoom(t *testing.T) {
	r := newReflector(t)
	x := newFixture(t, nil)
	x.fcs = []mode.Reflector{{ID: "FCS00290", Name: "Test Room", Host: "127.0.0.1", Port: r.port()}}
	x.start()
	if err := x.Link("fcs002-90"); err != nil {
		t.Fatal(err)
	}
	if b := r.next(t, "PING"); string(b) != "PINGN0CALLFCS00290\x00\x00\x00\x00\x00\x00\x00" {
		t.Fatalf("ping %q", b)
	}
	r.send([]byte("0123456789"))
	if b := r.next(t, "439450000434450000JO01AAMMDVM       1234567 "); len(b) != 100 {
		t.Fatalf("info %q", b)
	}
	x.wait("link", x.connected)

	rg := rng(4)
	frames := callSpec{dt: dtVoiceFR, source: "W1AW", dest: "**********", frames: 5}.build(&rg)
	for _, f := range frames {
		r.send(append(bytes.Clone(f), "          "...))
	}
	out := x.modem(len(frames))
	if out[len(out)-1][0] != mode.TagEOT || x.Busy() {
		t.Fatal("the terminator must end the call")
	}
	if c := x.lastCall(); c.Active || c.Callsign != "W1AW" || c.Dst != "ALL" || c.Network != "FCS00290 Test Room" || c.Loss != 0 {
		t.Fatalf("call %+v", c)
	}
	x.WriteModem(append([]byte{mode.TagData, 0}, frames[0]...))
	x.wait("data", func() bool { b := <-r.packets; return len(b) == 130 && string(b[120:]) == "\x00FCS00290 " })
	x.Stop()
	r.next(t, "CLOSE      ")
}

func TestFCSHostFallback(t *testing.T) {
	x := newFixture(t, nil)
	ref, room, ok := x.resolve("FCS003-12")
	if !ok || !room || ref.ID != "FCS00312" || ref.Host != "fcs003.xreflector.net" || ref.Port != 62500 {
		t.Fatalf("%+v %v %v", ref, room, ok)
	}
	for _, bad := range []string{"FCS", "FCS0031", "FCS00x12", "FCS003.12"} {
		if _, _, ok := x.resolve(bad); ok {
			t.Errorf("%s accepted", bad)
		}
	}
}

func (x *fixture) sendCommand(text string) {
	for _, b := range command(text) {
		x.WriteModem(append([]byte{mode.TagData, 0}, b...))
	}
}

// reply returns the message of a Wires-X reply for the modem.
func (x *fixture) reply() string {
	x.t.Helper()
	var msg []byte
	done := false
	x.wait("Wires-X reply", func() bool {
		x.Clock(5)
		for b := x.ReadModem(); b != nil; b = x.ReadModem() {
			var f fich
			if !f.decode(b[2:]) {
				x.t.Fatal("bad FICH")
			}
			if f.fi() == fiTerminator {
				done = true
				continue
			}
			if f.fi() != fiCommunications || f.fn() == 0 {
				continue
			}
			d1, ok1 := readBlock(b[2:], half1, 9)
			d2, ok2 := readBlock(b[2:], half2, 9)
			if !ok1 || !ok2 {
				x.t.Fatal("bad data")
			}
			if f.fn() > 1 {
				msg = append(msg, d1[:]...)
			}
			if f.fn() == 1 && f.bn() > 0 {
				msg = append(msg, d2[1:]...)
			} else {
				msg = append(msg, d2[:]...)
			}
		}
		return done
	})
	return string(msg)
}

func TestWiresX(t *testing.T) {
	r := newReflector(t)
	x := newFixture(t, nil)
	x.ysf, x.fcs = testList(30)
	for i := range x.ysf {
		x.ysf[i].Port = r.port()
	}
	x.ysf = append(x.ysf, mode.Reflector{ID: "US-NONUMBER", Host: "127.0.0.1", Port: r.port()})
	x.start()

	x.sendCommand(cmdDX)
	if s := x.reply(); s[5:36] != x.wires.id+"N0CALL-ND Test Place    12" {
		t.Fatalf("DX %q", s)
	}
	if len(x.calls) == 0 || !x.lastCall().FromRF {
		t.Fatal("the reply must not be reported as a call")
	}
	x.sendCommand(cmdAll + "01001")
	s := x.reply()
	if s[22:28] != "020036" || s[29:51] != "520000AA-REFLECTOR 0  " {
		t.Fatalf("ALL %q", s)
	}
	x.sendCommand(cmdAll + "11001" + pad("nonumber", 16))
	s = x.reply()
	if s[5:7] != "02" || s[22:28] != "120001" || s[35:51] != "US-NONUMBER     " {
		t.Fatalf("SEARCH %q", s)
	}
	number := s[30:35]

	x.sendCommand(cmdConnect + number)
	s = x.reply()
	if s[34:36] != "13" || s[36:41] != number || s[41:52] != "US-NONUMBER" {
		t.Fatalf("CONNECT %q", s)
	}
	r.next(t, "YSFP")
	r.send([]byte("YSFPREFLECTOR "))
	x.wait("link", x.connected)
	if s := x.Status(); s.Target != "US-NONUMBER" {
		t.Fatalf("status %+v", s)
	}
	x.sendCommand(cmdDX)
	if s := x.reply(); s[35:41] != "3"+number {
		t.Fatalf("DX %q", s)
	}
	x.sendCommand(cmdDisconnect)
	if s := x.reply(); s[34:36] != "12" {
		t.Fatalf("DISCONNECT %q", s)
	}
	r.next(t, "YSFU")
	if s := x.Status(); s.Target != "" || s.Connected {
		t.Fatalf("status %+v", s)
	}
}

func TestWiresXOff(t *testing.T) {
	x := newFixture(t, func(c *config.Config) { c.Modes.YSF.WiresX = false })
	x.sendCommand(cmdDX)
	if len(x.wires.requests) != 0 {
		t.Fatal("command taken")
	}
}

func TestCommandsFromStrangers(t *testing.T) {
	x := newFixture(t, func(c *config.Config) { c.Modes.YSF.SelfOnly = true })
	x.sendCommand(cmdDisconnect) // from W1AW
	if len(x.wires.requests) != 0 {
		t.Fatal("command taken")
	}
}

func TestOwnCallsign(t *testing.T) {
	x := newFixture(t, nil)
	for s, want := range map[string]bool{"N0CALL    ": true, "N0CALL-JO ": true, "N0CALL/P  ": true, "N0CALLX   ": false, "W1AW      ": false, "": false} {
		if x.ownCallsign(s) != want {
			t.Errorf("%q: %v", s, !want)
		}
	}
	x.own = ""
	if x.ownCallsign("W1AW      ") {
		t.Error("no callsign set: nobody is own")
	}
}

// Anything may arrive from the network, and from the modem in noise.
func TestGarbage(t *testing.T) {
	r := rng(11)
	x := newFixture(t, func(c *config.Config) { c.General.Duplex = true })
	x.setLink("TEST")
	fcs := newFCSProtocol(x.d.Config, "N0CALL    ", "FCS00290")
	ysf := newYSFProtocol("N0CALL    ")
	for i := range 3000 {
		b := make([]byte, r.next()%300)
		r.fill(b)
		if len(b) > 4 && i%2 == 0 {
			copy(b, "YSFD")
		}
		for _, p := range []protocol{ysf, fcs} {
			if in := p.decode(b, i%3 == 0); in.data != nil {
				x.rx <- packet{gen: x.link.gen, data: *in.data}
			}
		}
		if len(b) > 0 {
			b[0] = byte(i % 5)
		}
		x.WriteModem(b)
		x.Clock(5)
		x.ReadModem()
		for len(x.tx) > 0 {
			<-x.tx
		}
		x.ReadModem()
		for len(x.rx) > 0 {
			x.Clock(5)
		}
		parseWires(append(b, make([]byte, 300)...)[:300])
	}
	for _, kind := range []string{cmdAll, cmdCategory, cmdConnect, "?_)"} {
		for range 300 {
			b := make([]byte, 60)
			r.fill(b)
			for _, f := range command(kind + string(b)) {
				x.WriteModem(append([]byte{mode.TagData, 0}, f...))
			}
			for len(x.wires.requests) > 0 {
				if reply := x.wiresRequest(<-x.wires.requests); reply != nil {
					reply()
				}
			}
			for len(x.tx) > 0 {
				<-x.tx
			}
			for x.ReadModem() != nil {
			}
		}
	}
	if len(x.queue) > maxQueue {
		t.Fatal("queue too long")
	}
}

func BenchmarkNetFrame(b *testing.B) {
	r := rng(1)
	frames := callSpec{dt: dtVDMode2, source: "W1AW", dest: "**********", frames: 7}.build(&r)
	h := New(testDeps(testConfig()))
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		h.netPacket(ysfData(frames[1+i%7], i, false), false)
		h.ReadModem()
	}
}

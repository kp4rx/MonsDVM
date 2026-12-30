package nxdn

import (
	"bytes"
	"context"
	"math/rand"
	"net"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

func TestMain(m *testing.M) {
	pollInterval = 50 * time.Millisecond
	silentAfter = 400 * time.Millisecond
	retryMin = 20 * time.Millisecond
	os.Exit(m.Run())
}

// reflector is a local UDP listener that answers polls.
type reflector struct {
	t     *testing.T
	tg    uint16
	conn  *net.UDPConn
	pkts  chan []byte
	mu    sync.Mutex
	mute  bool
	peer  *net.UDPAddr
	polls int
}

func newReflector(t *testing.T, tg uint16) *reflector {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	r := &reflector{t: t, tg: tg, conn: c, pkts: make(chan []byte, 1000)}
	t.Cleanup(func() { c.Close() })
	go func() {
		b := make([]byte, 200)
		for {
			n, addr, err := c.ReadFromUDP(b)
			if err != nil {
				return
			}
			r.mu.Lock()
			r.peer = addr
			mute := r.mute
			if n == pollLen && b[4] == 'P' {
				r.polls++
				if !mute {
					c.WriteToUDP(b[:n], addr)
				}
			} else {
				r.pkts <- bytes.Clone(b[:n])
			}
			r.mu.Unlock()
		}
	}()
	return r
}

func (r *reflector) entry() mode.Reflector {
	return mode.Reflector{ID: strconv.Itoa(int(r.tg)), Name: "Test " + strconv.Itoa(int(r.tg)),
		Host: "127.0.0.1", Port: r.conn.LocalAddr().(*net.UDPAddr).Port}
}

func (r *reflector) next() []byte {
	r.t.Helper()
	select {
	case b := <-r.pkts:
		return b
	case <-time.After(5 * time.Second):
		r.t.Fatal("no packet from the hotspot")
		return nil
	}
}

func (r *reflector) quiet() {
	r.t.Helper()
	select {
	case b := <-r.pkts:
		r.t.Fatalf("unexpected packet %x", b)
	case <-time.After(60 * time.Millisecond):
	}
}

// packet wraps a frame as the reflector sends it.
func packet(n []byte, dst uint16) []byte {
	b := []byte{'N', 'X', 'D', 'N', 'D', testSrc >> 8, testSrc & 0xFF, byte(dst >> 8), byte(dst), 1}
	return append(b, n...)
}

func (r *reflector) send(b []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conn.WriteToUDP(b, r.peer)
}

type fixture struct {
	*Handler
	mu    sync.Mutex
	calls []mode.Call
	warns int
	finds int
}

func (f *fixture) reports() []mode.Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

func setup(t *testing.T, refl []*reflector, edit func(*config.Config)) *fixture {
	f := &fixture{}
	d := testDeps(edit)
	d.Report = func(c mode.Call) {
		if f.Handler != nil { // must be allowed
			f.Busy()
			f.Status()
		}
		f.mu.Lock()
		f.calls = append(f.calls, c)
		f.mu.Unlock()
	}
	d.Logf = func(level, _ string, _ ...any) {
		f.mu.Lock()
		if level == "WARN" {
			f.warns++
		}
		f.mu.Unlock()
	}
	d.Find = func(kind mode.Kind, id string) (mode.Reflector, bool) {
		f.mu.Lock()
		f.finds++
		f.mu.Unlock()
		for _, r := range refl {
			if kind == mode.KindNXDN && id == strconv.Itoa(int(r.tg)) {
				return r.entry(), true
			}
		}
		return mode.Reflector{}, false
	}
	f.Handler = New(d)
	return f
}

func (f *fixture) run(t *testing.T) {
	if err := f.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Stop)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

func (f *fixture) linked(t *testing.T, tg uint16) {
	t.Helper()
	waitFor(t, "link", func() bool {
		s := f.Status()
		return s.Connected && s.Target == strconv.Itoa(int(tg)) && s.Name != ""
	})
}

// frames runs the clock and returns what is transmitted.
func (f *fixture) frames(ms int) (out [][]byte) {
	for ; ms > 0; ms -= 5 {
		f.Clock(5)
		for b := f.ReadModem(); b != nil; b = f.ReadModem() {
			out = append(out, b)
		}
	}
	return
}

func startTG(tg uint16) func(*config.Config) {
	return func(c *config.Config) { c.Modes.NXDN.Talkgroup = tg }
}

func TestRadioToNetwork(t *testing.T) {
	r := newReflector(t, testDst)
	f := setup(t, []*reflector{r}, startTG(testDst))
	f.run(t)
	f.linked(t, testDst)

	rnd := rand.New(rand.NewSource(2))
	sent := [][]byte{netHeaderFrame(msgVCall, testSrc, testDst)}
	if !f.WriteModem(append(rfHeaderFrame(msgVCall, testSrc, testDst), 0, 90)) {
		t.Fatal("header not accepted")
	}
	if !f.Busy() {
		t.Error("not busy during a call")
	}
	for i := 0; i < 25; i++ {
		n := netVoiceFrame(rnd, i, testSrc, testDst, stealNone)
		sent = append(sent, n)
		air := toAir(n)
		pos := 16 + audioStart*8 + ambePos(i%24)
		setBit(air, pos, 1-getBit(air, pos)) // one bit error each, where it can be corrected
		if !f.WriteModem(append(air, 0, 100)) {
			t.Fatal("voice not accepted")
		}
	}
	f.WriteModem(rfHeaderFrame(msgTXRel, testSrc, testDst))
	sent = append(sent, netHeaderFrame(msgTXRel, testSrc, testDst))

	for i, n := range sent {
		want := packet(n, testDst)
		switch i {
		case 0:
			want[9] = 0x05
		case len(sent) - 1:
			want[9] = 0x09
		}
		if got := r.next(); !bytes.Equal(got, want) {
			t.Fatalf("packet %d\n got %x\nwant %x", i, got, want)
		}
	}
	if n := len(f.frames(5)); n != 27 {
		t.Errorf("%d frames repeated, want 27", n)
	}
	if f.Busy() {
		t.Error("busy after the call")
	}

	c := f.reports()
	last := c[len(c)-1]
	if len(c) != 4 || !c[0].Active || last.Active {
		t.Fatalf("reports %+v", c)
	}
	if last.SrcID != testSrc || last.DstID != testDst || !last.FromRF || last.Private || last.Network != "Test 10200" ||
		last.Seconds != 26*0.08 || last.RSSI > -99 || last.RSSI < -100 || last.BER < 0.4 || last.BER > 0.6 {
		t.Errorf("last report %+v", last)
	}

	// Private calls stay here and do not change the link.
	l := message(msgVCall, testSrc, 55)
	l[2] = 0x80
	var fa facch1
	copy(fa[:10], l[:])
	f.WriteModem(radio(testRAN).headerFrame(&fa, mode.TagData)[:])
	f.WriteModem([]byte{mode.TagLost})
	r.quiet()
	f.linked(t, testDst)
}

func TestNetworkToRadio(t *testing.T) {
	r := newReflector(t, testDst)
	f := setup(t, []*reflector{r}, func(c *config.Config) {
		c.Modes.NXDN.Talkgroup = testDst
		c.General.Duplex = false
	})
	f.run(t)
	f.linked(t, testDst)

	// None of these may do anything.
	h := netHeaderFrame(msgVCall, testSrc, testDst)
	r.send(packet(h, testDst+1))
	r.send(packet(h, testDst)[:42])
	r.send(append(packet(h, testDst), 0))
	r.send([]byte("NXD"))
	r.send(nil)
	other := newReflector(t, 1)
	other.peer = r.peer
	other.send(packet(h, testDst))
	time.Sleep(20 * time.Millisecond)
	if f.frames(5); f.Busy() {
		t.Fatal("a bad packet started a call")
	}

	rnd := rand.New(rand.NewSource(3))
	want := [][]byte{rfHeaderFrame(msgVCall, testSrc, testDst)}
	r.send(packet(h, testDst))
	for i := 0; i < 14; i++ {
		n := netVoiceFrame(rnd, i, testSrc, testDst, stealNone)
		want = append(want, toAir(n))
		r.send(packet(n, testDst))
	}
	r.send(packet(netHeaderFrame(msgTXRel, testSrc, testDst), testDst))
	end := rfHeaderFrame(msgTXRel, testSrc, testDst)
	end[0] = mode.TagEOT
	want = append(want, end)

	waitFor(t, "packets", func() bool { return len(f.gw.rx) == len(want) })
	got := f.frames(16*80 + 100)
	if len(got) != len(want) {
		t.Fatalf("%d frames, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("frame %d\n got %x\nwant %x", i, got[i], want[i])
		}
	}
	c := f.reports()
	last := c[len(c)-1]
	if f.Busy() || len(c) != 3 || !c[0].Active || last.Active || last.FromRF || last.SrcID != testSrc ||
		last.Loss != 0 || last.Network != "Test 10200" || last.Seconds != 16*0.08 {
		t.Errorf("busy %v, reports %+v", f.Busy(), c)
	}
}

// rx puts a frame from the network where the reader would.
func (f *fixture) rx(n []byte) {
	r := rxFrame{gen: f.gw.gen.Load()}
	copy(r.f[:], n)
	f.gw.rx <- r
}

func TestNetworkLossAndWatchdog(t *testing.T) {
	f := setup(t, nil, nil)
	rnd := rand.New(rand.NewSource(4))
	total := 0
	f.rx(netHeaderFrame(msgVCall, testSrc, testDst))
	for i := 0; i < 30; i++ {
		if i < 10 || i >= 20 {
			f.rx(netVoiceFrame(rnd, i, testSrc, testDst, stealNone))
		}
		total += len(f.frames(80))
	}
	if total < 25 {
		t.Errorf("only %d frames sent: gaps are not filled", total)
	}
	f.frames(1500)
	c := f.reports()
	last := c[len(c)-1]
	if f.Busy() || last.Active || last.Loss < 10 || last.Loss > 30 {
		t.Errorf("busy %v, last report %+v", f.Busy(), last)
	}
	if len(f.frames(500)) != 0 {
		t.Error("still transmitting")
	}

	// A data call whose end is lost must not block the hotspot.
	data, _ := dataFrames(testSrc, testDst)
	f.rx(data[0])
	if f.frames(5); !f.Busy() {
		t.Fatal("data call not started")
	}
	if f.frames(1600); f.Busy() {
		t.Error("data call never ends")
	}
}

func TestNetworkTimeout(t *testing.T) {
	f := setup(t, nil, func(c *config.Config) { c.General.Timeout = 1 })
	rnd := rand.New(rand.NewSource(5))
	f.rx(netHeaderFrame(msgVCall, testSrc, testDst))
	total := 0
	for i := 0; i < 50; i++ {
		f.rx(netVoiceFrame(rnd, i, testSrc, testDst, stealNone))
		total += len(f.frames(80))
	}
	if total > 14 {
		t.Errorf("%d frames sent in a call limited to 1 s", total)
	}
}

func TestQuickReply(t *testing.T) {
	f := setup(t, nil, nil)
	rnd := rand.New(rand.NewSource(6))
	for call := uint16(0); call < 2; call++ {
		f.rx(netHeaderFrame(msgVCall, testSrc+call, testDst))
		for i := 0; i < 5; i++ {
			f.rx(netVoiceFrame(rnd, i, testSrc+call, testDst, stealNone))
		}
		f.rx(netHeaderFrame(msgTXRel, testSrc+call, testDst))
	}
	if n := len(f.frames(2000)); n != 14 {
		t.Errorf("%d frames, want 14", n)
	}
	var src []uint32
	for _, c := range f.reports() {
		if !c.Active {
			src = append(src, c.SrcID)
		}
	}
	if len(src) != 2 || src[0] != testSrc || src[1] != testSrc+1 {
		t.Errorf("ended calls: %v", src)
	}
}

func TestSwitchByRadio(t *testing.T) {
	a, b := newReflector(t, testDst), newReflector(t, 65000)
	f := setup(t, []*reflector{a, b}, startTG(testDst))
	f.run(t)
	f.linked(t, testDst)

	f.WriteModem(rfHeaderFrame(msgVCall, testSrc, 65000))
	for i := 0; i < 3; i++ {
		if got := a.next(); string(got) != "NXDNUN0CALL    \x27\xd8" {
			t.Fatalf("got %q, want an unlink", got)
		}
	}
	if got := b.next(); got[4] != 'D' || got[9] != 0x05 { // kept during the lookup
		t.Fatalf("got %x, want the header", got)
	}
	f.linked(t, 65000)
	f.WriteModem(rfHeaderFrame(msgTXRel, testSrc, 65000))
	if got := b.next(); got[9] != 0x09 {
		t.Fatalf("got %x, want the end", got)
	}
	a.quiet()

	f.WriteModem(rfHeaderFrame(msgVCall, testSrc, unlinkTG))
	if got := b.next(); got[4] != 'U' {
		t.Fatalf("got %x, want an unlink", got)
	}
	waitFor(t, "unlink", func() bool { return f.Status() == mode.Status{} })
	f.WriteModem(rfHeaderFrame(msgTXRel, testSrc, unlinkTG))
	b.next()
	b.next()
	b.quiet()
}

func TestReturnHome(t *testing.T) {
	a, b := newReflector(t, testDst), newReflector(t, 65000)
	f := setup(t, []*reflector{a, b}, startTG(testDst))
	const hang = 200 * time.Millisecond
	f.gw.hang = hang
	f.run(t)
	f.linked(t, testDst)
	stays := func(tg uint16) {
		t.Helper()
		time.Sleep(2 * hang)
		f.linked(t, tg)
	}
	call := func(tg uint16) {
		f.WriteModem(rfHeaderFrame(msgVCall, testSrc, tg))
		f.WriteModem(rfHeaderFrame(msgTXRel, testSrc, tg))
	}

	// Not during a call, even if the radio sends nothing that can be used.
	f.WriteModem(rfHeaderFrame(msgVCall, testSrc, 65000))
	for end := time.Now().Add(3 * hang); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		f.Clock(5)
	}
	f.linked(t, 65000)
	f.WriteModem(rfHeaderFrame(msgTXRel, testSrc, 65000))
	f.linked(t, testDst)

	// Calls from the network count too.
	call(65000)
	f.linked(t, 65000)
	for i := 0; i < 30; i++ {
		b.send(packet(netHeaderFrame(msgIdle, testSrc, 65000), 65000))
		time.Sleep(hang / 10)
	}
	f.linked(t, 65000)
	f.linked(t, testDst)

	// A talkgroup without a reflector: home at once, and home is not left.
	call(65000)
	f.linked(t, 65000)
	call(77)
	f.linked(t, testDst)
	call(77)
	stays(testDst)

	// 9999 stays unlinked.
	call(unlinkTG)
	waitFor(t, "unlink", func() bool { return f.Status() == mode.Status{} })
	time.Sleep(2 * hang)
	if s := f.Status(); s.Target != "" {
		t.Fatalf("linked again after 9999: %+v", s)
	}

	// Link changes home.
	if err := f.Link("65000"); err != nil {
		t.Fatal(err)
	}
	f.linked(t, 65000)
	stays(65000)
	call(testDst)
	f.linked(t, testDst)
	f.linked(t, 65000)

	f.Link("")
	waitFor(t, "unlink", func() bool { return f.gw.networkFor(65000) == "" })
	call(testDst)
	f.linked(t, testDst)
	waitFor(t, "return to nothing", func() bool { return f.Status() == mode.Status{} })
}

func TestLinkAndStop(t *testing.T) {
	a := newReflector(t, testDst)
	f := setup(t, []*reflector{a}, nil)
	f.run(t)
	for _, s := range []string{"x", "0", "70000", "-1", "77"} {
		if f.Link(s) == nil {
			t.Errorf("Link(%q) gave no error", s)
		}
	}
	if err := f.Link(" 10200"); err != nil {
		t.Fatal(err)
	}
	f.linked(t, testDst)
	if err := f.Link(""); err != nil || f.Status().Target != "" {
		t.Fatalf("unlink: %v, %+v", err, f.Status())
	}
	if got := a.next(); got[4] != 'U' {
		t.Fatalf("got %x, want an unlink", got)
	}
	a.next()
	a.next()

	f.Link("10200")
	f.linked(t, testDst)
	f.WriteModem(rfHeaderFrame(msgVCall, testSrc, testDst))
	a.next()
	start := time.Now()
	f.Stop()
	if time.Since(start) > time.Second {
		t.Error("Stop took too long")
	}
	if got := a.next(); got[4] != 'D' || got[9] != 0x09 {
		t.Fatalf("got %x, want the end of the call", got)
	}
	if got := a.next(); got[4] != 'U' {
		t.Fatalf("got %x, want an unlink", got)
	}
	if c := f.reports(); c[len(c)-1].Active {
		t.Error("the call was not ended")
	}
	f.Stop() // again does no harm
}

func TestReconnect(t *testing.T) {
	a := newReflector(t, testDst)
	f := setup(t, []*reflector{a}, startTG(testDst))
	f.run(t)
	f.linked(t, testDst)
	a.mu.Lock()
	a.mute = true
	first := a.peer.Port
	a.mu.Unlock()
	waitFor(t, "loss of the link", func() bool { return !f.Status().Connected })
	if s := f.Status(); s.Target != "10200" || s.Detail == "" {
		t.Errorf("status %+v", s)
	}
	a.mu.Lock()
	a.mute = false
	a.mu.Unlock()
	f.linked(t, testDst)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.peer.Port == first {
		t.Error("the address was not looked up again")
	}
}

func TestUnknownStartTalkgroup(t *testing.T) {
	f := setup(t, nil, startTG(77))
	f.run(t)
	waitFor(t, "retries", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.finds >= 3 // the lists may arrive later
	})
	if s := f.Status(); s.Connected || s.Target != "77" || s.Detail == "" {
		t.Errorf("status %+v", s)
	}
}

func TestEnable(t *testing.T) {
	f := setup(t, nil, nil)
	f.WriteModem(rfHeaderFrame(msgVCall, testSrc, testDst))
	f.Enable(false)
	if f.Busy() || f.ReadModem() != nil {
		t.Error("still busy")
	}
	if c := f.reports(); len(c) != 2 || c[1].Active {
		t.Errorf("reports %+v", c)
	}
	f.rx(netHeaderFrame(msgVCall, testSrc, testDst))
	if f.WriteModem(rfHeaderFrame(msgVCall, testSrc, testDst)) || len(f.frames(500)) != 0 || f.Busy() {
		t.Error("a disabled mode did something")
	}
	f.Enable(true)
	if len(f.frames(500)) != 0 {
		t.Error("an old network frame was kept")
	}
	if !f.WriteModem(rfHeaderFrame(msgVCall, testSrc, testDst)) {
		t.Error("not enabled again")
	}
}

func TestSelfOnly(t *testing.T) {
	f := setup(t, nil, func(c *config.Config) { c.Modes.NXDN.SelfOnly = true })
	hdr := rfHeaderFrame(msgVCall, 99, testDst)
	f.WriteModem(hdr)
	f.WriteModem(hdr) // the second one must not get through either
	if len(f.gw.tx) != 0 || f.ReadModem() != nil || len(f.reports()) != 0 {
		t.Error("another station was let in")
	}
	f.WriteModem([]byte{mode.TagLost})
	f.WriteModem(rfHeaderFrame(msgVCall, testSrc, testDst))
	if len(f.gw.tx) != 1 {
		t.Error("the own station was not let in")
	}

	f = setup(t, nil, func(c *config.Config) { c.Modes.NXDN.SelfOnly, c.Modes.NXDN.ID = true, 0 })
	if f.WriteModem(hdr); len(f.gw.tx) != 1 || f.warns != 1 {
		t.Errorf("without an ID: %d frames, %d warnings", len(f.gw.tx), f.warns)
	}
}

func TestRepeatedHeader(t *testing.T) {
	f := setup(t, nil, nil)
	for i := 0; i < 3; i++ {
		f.WriteModem(rfHeaderFrame(msgVCall, testSrc, testDst))
	}
	if c := f.reports(); len(c) != 1 {
		t.Errorf("%d reports, want 1", len(c))
	}
}

func TestCodecErrors(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for _, c := range []struct {
		ch   *channel
		bits int // on the air
		errs int
	}{{&sacchCh, 60, 1}, {&facch1Ch, 144, 2}, {&udchCh, 348, 2}} {
		for i := 0; i < 500; i++ {
			in, out, air := make([]byte, 26), make([]byte, 26), make([]byte, frameBytes)
			r.Read(in[:c.ch.info/8])
			c.ch.encode(in, air, sacchStart)
			// Errors far apart, which the code can always correct.
			for e := 0; e < c.errs; e++ {
				k := e*c.bits/c.errs + r.Intn(c.bits/c.errs-20)
				pos := sacchStart + k%c.ch.cols*c.ch.rows + k/c.ch.cols
				setBit(air, pos, 1-getBit(air, pos))
			}
			if !c.ch.decode(air, sacchStart, out) || !bytes.Equal(in[:c.ch.info/8], out[:c.ch.info/8]) {
				t.Fatalf("%d bits: not corrected", c.bits)
			}
		}
	}
	for i := 0; i < 500; i++ {
		var v, back [14]byte
		r.Read(v[:12])
		var air [18]byte
		audioFromNet(v[:], air[:])
		bad := air
		// Three errors in the Golay code of a, three in that of b.
		for e := 0; e < 3; e++ {
			for _, k := range []int{e*7 + r.Intn(7), 24 + e*7 + r.Intn(7)} {
				setBit(bad[:], ambePos(k), 1-getBit(bad[:], ambePos(k)))
			}
		}
		if n := regenerateAMBE(bad[:]); n != 6 {
			t.Fatalf("%d errors, want 6", n)
		}
		bad = air
		setBit(bad[:], 0, 1-getBit(bad[:], 0))
		regenerateAMBE(bad[:])
		audioToNet(bad[:], back[:])
		if bad != air || back != v {
			t.Fatal("audio changed")
		}
	}
}

func TestGarbage(t *testing.T) {
	r := rand.New(rand.NewSource(8))
	f := setup(t, nil, nil)
	hdr, voice := rfHeaderFrame(msgVCall, testSrc, testDst), toAir(netVoiceFrame(r, 0, testSrc, testDst, stealNone))
	for i := 0; i < 20000; i++ {
		b := make([]byte, r.Intn(56))
		r.Read(b)
		if len(b) > 0 {
			b[0] &= 3
		}
		if len(b) >= frameLen && r.Intn(2) == 0 {
			copy(b, [][]byte{hdr, voice}[r.Intn(2)])
			b = flip(r, b, 0, 400, r.Intn(20))
		}
		f.WriteModem(b)
		n := make([]byte, 33)
		r.Read(n)
		if r.Intn(2) == 0 {
			n = flip(r, netHeaderFrame(msgVCall, testSrc, testDst), 0, 264, r.Intn(4))
		}
		f.rx(n)
		f.frames(5 * r.Intn(20))
		if i%100 == 0 {
			f.Enable(false)
			f.Enable(true)
		}
		for len(f.gw.tx) > 0 {
			<-f.gw.tx
		}
	}
}

func BenchmarkVoiceFromRadio(b *testing.B) {
	r := rand.New(rand.NewSource(9))
	h := New(testDeps(nil))
	h.WriteModem(rfHeaderFrame(msgVCall, testSrc, testDst))
	f := toAir(netVoiceFrame(r, 0, testSrc, testDst, stealNone))
	for i := 0; i < b.N; i++ {
		h.WriteModem(f)
		h.ReadModem()
	}
}

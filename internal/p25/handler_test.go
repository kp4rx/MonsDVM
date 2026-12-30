package p25

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

type recorder struct {
	mu    sync.Mutex
	calls []mode.Call
	hosts map[string]mode.Reflector
}

func (r *recorder) last() mode.Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		return mode.Call{}
	}
	return r.calls[len(r.calls)-1]
}

func testDeps(duplex bool) (mode.Deps, *recorder) {
	r := &recorder{hosts: map[string]mode.Reflector{}}
	cfg := &config.Config{}
	cfg.General.Callsign = "N0CALL"
	cfg.General.ID = 123456701
	cfg.General.Timeout = 240
	cfg.General.Duplex = duplex
	cfg.Modes.P25 = config.P25Config{Enable: true, NAC: 0x293, Talkgroup: 10200}
	return mode.Deps{
		Config: cfg,
		Report: func(c mode.Call) { r.mu.Lock(); r.calls = append(r.calls, c); r.mu.Unlock() },
		Logf:   func(string, string, ...any) {},
		RSSI:   func(raw uint16) int { return -int(raw) },
		Find: func(k mode.Kind, id string) (mode.Reflector, bool) {
			r.mu.Lock()
			defer r.mu.Unlock()
			v, ok := r.hosts[id]
			return v, ok && k == mode.KindP25
		},
		List:     func(mode.Kind) []mode.Reflector { return nil },
		Callsign: func(mode.ID, uint32) string { return "" },
	}, r
}

// fakeReflector answers polls and keeps what it gets.
type fakeReflector struct {
	conn *net.UDPConn
	mu   sync.Mutex
	peer *net.UDPAddr
	got  [][]byte
}

func newFake(t *testing.T, r *recorder, tg string) *fakeReflector {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeReflector{conn: conn}
	r.mu.Lock()
	r.hosts[tg] = mode.Reflector{ID: tg, Name: "TG " + tg, Host: "127.0.0.1", Port: conn.LocalAddr().(*net.UDPAddr).Port}
	r.mu.Unlock()
	t.Cleanup(func() { conn.Close() })
	go func() {
		buf := make([]byte, 100)
		for {
			n, peer, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			f.mu.Lock()
			f.peer = peer
			f.got = append(f.got, append([]byte(nil), buf[:n]...))
			f.mu.Unlock()
			if buf[0] == recPoll {
				conn.WriteToUDP(buf[:n], peer)
			}
		}
	}()
	return f
}

func (f *fakeReflector) count(kind byte) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.got {
		if p[0] == kind {
			n++
		}
	}
	return n
}

func (f *fakeReflector) send(p []byte) {
	f.mu.Lock()
	peer := f.peer
	f.mu.Unlock()
	f.conn.WriteToUDP(p, peer)
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

func start(t *testing.T, d mode.Deps) *Handler {
	h := New(d)
	h.client.pollEvery = 20 * time.Millisecond
	h.client.silence = 200 * time.Millisecond
	h.client.retryMin, h.client.retryMax = 10*time.Millisecond, 20*time.Millisecond
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Stop)
	return h
}

// rfLDU is an LDU as the modem hands it over.
func rfLDU(duid byte, src, dst uint32, private bool) []byte {
	f := make([]byte, 2+lduBytes)
	f[0], f[1] = mode.TagData, 1
	d := f[2:]
	addSync(d)
	newNIDCodec(0x293).encode(d, duid)
	if duid == duidLDU1 {
		lc := linkControl{src: src, dst: dst}
		if private {
			lc.lcf = lcfPrivate
		}
		lc.encodeLDU1(d)
	} else {
		encodeLDU2(d)
	}
	for i := 0; i < voicePerLDU; i++ {
		encodeAudio(d, nullIMBE[:], i)
	}
	lowSpeedData{}.encode(d)
	return f
}

func rfTerm() []byte {
	f := make([]byte, 2+termBytes+1)
	f[1] = 1
	addSync(f[2:])
	newNIDCodec(0x293).encode(f[2:], duidTerm)
	return f
}

func netCall(src uint32) (out [][]byte) {
	lc := &linkControl{src: src, dst: 10200}
	ldu := rfLDU(duidLDU1, src, 10200, false)[2:]
	return append(buildRecords(recLDU1, ldu, lc, lowSpeedData{}), buildRecords(recLDU2, ldu, lc, lowSpeedData{})...)
}

func drainTX(h *Handler) (tags []byte) {
	for f := h.ReadModem(); f != nil; f = h.ReadModem() {
		tags = append(tags, f[0])
	}
	return
}

func inject(h *Handler, p ...[]byte) {
	for _, b := range p {
		h.client.rx <- packet{tg: h.client.linked(), data: b}
		h.Clock(1)
	}
}

func TestLinkAndCalls(t *testing.T) {
	d, r := testDeps(false)
	a, b := newFake(t, r, "10200"), newFake(t, r, "10300")
	h := start(t, d)
	eventually(t, "linked", func() bool { return h.Status().Connected })
	if s := h.Status(); s.Target != "10200" || s.Name != "TG 10200" {
		t.Fatalf("%+v", s)
	}
	a.mu.Lock()
	if string(a.got[0]) != "\xF0N0CALL    " {
		t.Fatalf("poll %q", a.got[0])
	}
	a.mu.Unlock()

	// A call from the reflector.
	for _, p := range netCall(1234567) {
		a.send(p)
	}
	var tags []byte
	eventually(t, "frames", func() bool { h.Clock(1); tags = append(tags, drainTX(h)...); return len(tags) == 3 })
	if c := r.last(); !h.Busy() || c.SrcID != 1234567 || c.DstID != 10200 || c.Network != "TG 10200" || c.FromRF {
		t.Fatalf("%+v", c)
	}
	a.send(endRecord())
	eventually(t, "end", func() bool { h.Clock(1); return !h.Busy() })
	if tags = drainTX(h); len(tags) != 1 || tags[0] != mode.TagEOT || r.last().Active {
		t.Fatalf("end: %v %+v", tags, r.last())
	}

	// Another address is not listened to.
	a.mu.Lock()
	peer := a.peer
	a.mu.Unlock()
	x, err := net.DialUDP("udp4", nil, peer)
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	for _, p := range netCall(1) {
		x.Write(p)
	}
	time.Sleep(30 * time.Millisecond)
	h.Clock(1)
	if h.Busy() {
		t.Fatal("took a call from a stranger")
	}

	// The radio chooses another talkgroup: nothing of the call is lost.
	if !h.WriteModem(rfLDU(duidLDU1, 1234567, 10300, false)) || !h.WriteModem(rfLDU(duidLDU2, 0, 0, false)) {
		t.Fatal("refused")
	}
	h.WriteModem(rfTerm())
	eventually(t, "the call", func() bool { return b.count(recEnd) == 1 })
	for k := byte(recLDU1); k < recLDU2+9; k++ {
		if b.count(k) != 1 || a.count(k) != 0 {
			t.Fatalf("record %02X: %d and %d", k, b.count(k), a.count(k))
		}
	}
	eventually(t, "unlink", func() bool { return a.count(recUnlink) == 3 })
	if drainTX(h) != nil {
		t.Fatal("repeated in simplex")
	}
	if c := r.last(); c.Active || !c.FromRF || c.DstID != 10300 || c.Seconds != 0.36 || c.BER != 0 {
		t.Fatalf("%+v", c)
	}

	// Later it goes back to the talkgroup from the settings.
	h.client.mu.Lock()
	h.client.last = time.Now().Add(-121 * time.Second)
	h.client.mu.Unlock()
	eventually(t, "back", func() bool { s := h.Status(); return s.Target == "10200" && s.Connected })

	// 9999 unlinks and stays that way.
	h.WriteModem(rfLDU(duidLDU1, 1234567, unlinkTG, false))
	h.WriteModem(rfTerm())
	eventually(t, "unlinked", func() bool { return h.Status() == mode.Status{} && a.count(recUnlink) == 6 })
	time.Sleep(30 * time.Millisecond)
	if a.count(recEnd)+b.count(recEnd) != 1 {
		t.Fatal("the unlink call was sent")
	}

	if h.Link("77") == nil || h.Link("x") == nil || h.Link("0") == nil {
		t.Fatal("unknown target accepted")
	}
	if err := h.Link("10300"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "linked again", func() bool { return h.Status().Connected })
	n := b.count(recUnlink)
	h.Stop()
	eventually(t, "unlinked at the end", func() bool { return b.count(recUnlink) == n+3 })
}

func TestUnknownTalkgroup(t *testing.T) {
	d, r := testDeps(false)
	a, _ := newFake(t, r, "10200"), newFake(t, r, "10300")
	h := start(t, d)
	if err := h.Link("10200"); err != nil {
		t.Fatal(err)
	}
	h.WriteModem(rfLDU(duidLDU1, 1234567, 1, false))
	h.WriteModem(rfTerm())
	h.WriteModem(rfLDU(duidLDU1, 1234567, 10200, true)) // private, the number is an ID
	h.WriteModem(rfTerm())
	eventually(t, "linked", func() bool { return h.Status().Connected })
	time.Sleep(50 * time.Millisecond)
	if a.count(recLDU1) != 0 {
		t.Fatal("sent")
	}
	h.WriteModem(rfLDU(duidLDU1, 1234567, 10300, false))
	h.WriteModem(rfTerm())
	eventually(t, "10300", func() bool { return h.Status().Target == "10300" })
	h.WriteModem(rfLDU(duidLDU1, 1234567, 1, false))
	h.WriteModem(rfTerm())
	eventually(t, "back to 10200", func() bool { return h.Status().Target == "10200" })
}

func TestReconnect(t *testing.T) {
	d, r := testDeps(false)
	h := start(t, d)
	eventually(t, "not in the list", func() bool { return strings.Contains(h.Status().Detail, "list") })
	a := newFake(t, r, "10200") // the list is loaded later
	eventually(t, "linked", func() bool { return h.Status().Connected })
	a.conn.Close()
	eventually(t, "lost", func() bool { s := h.Status(); return !s.Connected && strings.Contains(s.Detail, "answer") })
	newFake(t, r, "10200") // at a new port
	eventually(t, "linked again", func() bool { return h.Status().Connected })
}

func TestNetworkLoss(t *testing.T) {
	d, r := testDeps(true)
	h := New(d)
	call := netCall(1234567)
	inject(h, call...)
	drainTX(h)

	// The end of LDU1 and the start of LDU2 are lost.
	inject(h, call[:6]...)
	inject(h, call[12:]...)
	inject(h, endRecord())
	if tags := drainTX(h); string(tags) != "\x01\x01\x03" {
		t.Fatalf("%v", tags)
	}
	if c := r.last(); c.Active || c.Loss < 16.6 || c.Loss > 16.7 || c.Seconds != 0.72 {
		t.Fatalf("%+v", c)
	}

	// No end: the watchdog.
	inject(h, call...)
	drainTX(h)
	h.Clock(1400)
	if !h.Busy() {
		t.Fatal("too early")
	}
	h.Clock(200)
	if h.Busy() || r.last().Active || string(drainTX(h)) != "\x03" {
		t.Fatal("not ended")
	}

	// Joined in the middle, and stray or short packets.
	inject(h, call[9:]...)
	inject(h, endRecord())
	if h.Busy() || drainTX(h) != nil {
		t.Fatal("call without a caller")
	}
	for n := 0; n < 22; n++ {
		if validRecord(append([]byte{recLDU1}, make([]byte, n)...)) != (n == 21) {
			t.Fatal(n)
		}
	}
	if validRecord([]byte{0x74}) || validRecord([]byte{recPoll}) || validRecord([]byte{0x61}) {
		t.Fatal("accepted")
	}

	// The radio goes first if it was first.
	h.WriteModem(rfLDU(duidLDU1, 1234567, 10200, false))
	drainTX(h)
	inject(h, call...)
	if drainTX(h) != nil {
		t.Fatal("mixed")
	}
}

func TestRadioLoss(t *testing.T) {
	d, r := testDeps(true)
	d.Config.General.Timeout = 1
	h := New(d)
	sent := func() (kinds []byte) {
		for _, p := range h.client.tx {
			kinds = append(kinds, p.data[0])
		}
		h.client.tx = nil
		return
	}
	ldu1, ldu2 := rfLDU(duidLDU1, 1234567, 10200, false), rfLDU(duidLDU2, 0, 0, false)

	h.WriteModem(append(append([]byte(nil), ldu1...), 0, 80))
	// An unreadable NID: the kind is known from the one before.
	bad := append([]byte(nil), ldu2...)
	bad[1] = 0
	for i := 8; i < 16; i++ {
		bad[i] ^= 0xFF
	}
	if !h.WriteModem(bad) {
		t.Fatal("refused")
	}
	h.WriteModem([]byte{mode.TagLost})
	if h.Busy() || string(drainTX(h)) != "\x00\x01\x01\x03" {
		t.Fatal("not ended")
	}
	if k := sent(); len(k) != 19 || k[9] != recLDU2 || k[18] != recEnd {
		t.Fatalf("% X", k)
	}
	if c := r.last(); c.Active || c.RSSI != -80 || c.Seconds != 0.36 {
		t.Fatalf("%+v", c)
	}

	// The timeout: an end is sent once, and the call lasts until the radio stops.
	h.WriteModem(ldu1)
	h.Clock(1100)
	if k := sent(); len(k) != 10 || k[9] != recEnd {
		t.Fatalf("% X", k)
	}
	if string(drainTX(h)) != "\x00\x01\x03" {
		t.Fatal("no end")
	}
	h.WriteModem(ldu2)
	h.WriteModem(ldu1)
	if !h.Busy() || sent() != nil || drainTX(h) != nil {
		t.Fatal("sent after the timeout")
	}
	h.WriteModem(rfTerm())
	if h.Busy() || sent() != nil || drainTX(h) != nil || r.last().Active {
		t.Fatal("end")
	}

	// Another mode takes the modem.
	h.WriteModem(ldu1)
	h.Enable(false)
	if h.Busy() || drainTX(h) != nil || r.last().Active {
		t.Fatal("still busy")
	}
	if k := sent(); len(k) != 10 || k[9] != recEnd {
		t.Fatalf("% X", k)
	}
	if h.WriteModem(ldu1) {
		t.Fatal("took a frame while off")
	}
	inject(h, netCall(1)...)
	if h.Busy() {
		t.Fatal("took a call while off")
	}
	h.Enable(true)
	inject(h, netCall(1)...)
	if !h.Busy() {
		t.Fatal("refused")
	}
	h.Enable(false)
	if h.Busy() || drainTX(h) != nil || r.last().Active {
		t.Fatal("still busy")
	}
}

func TestSelfOnly(t *testing.T) {
	d, r := testDeps(false)
	d.Config.Modes.P25.SelfOnly = true
	h := New(d)
	if h.id != 1234567 {
		t.Fatal(h.id)
	}
	if h.WriteModem(rfLDU(duidLDU1, 1234568, 10200, false)) || h.Busy() || r.calls != nil {
		t.Fatal("let in")
	}
	if !h.WriteModem(rfLDU(duidLDU1, 1234567, 10200, false)) {
		t.Fatal("kept out")
	}
}

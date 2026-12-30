package nxdn

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"math/rand"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

// The files in testdata are input for NXDNControl, its codecs and NXDNNetwork,
// with what the compiled upstream C++ code gave for it (the lines with ">").
// NXDN_SCRIPTS=<dir> go test -run WriteScripts writes the input anew.

const (
	testSrc = 1234
	testDst = 10200
	testRAN = 7
)

func testDeps(edit func(*config.Config)) mode.Deps {
	c := &config.Config{}
	c.General.Callsign = "N0CALL"
	c.General.Timeout = 180
	c.General.Duplex = true
	c.Modes.NXDN.RAN = testRAN
	c.Modes.NXDN.ID = testSrc
	if edit != nil {
		edit(c)
	}
	return mode.Deps{
		Config:   c,
		Report:   func(mode.Call) {},
		Logf:     func(string, string, ...any) {},
		RSSI:     func(raw uint16) int { return -int(raw) },
		Find:     func(mode.Kind, string) (mode.Reflector, bool) { return mode.Reflector{}, false },
		List:     func(mode.Kind) []mode.Reflector { return nil },
		Callsign: func(mode.ID, uint32) string { return "" },
	}
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestUpstream(t *testing.T) {
	for _, file := range []string{"testdata/codec.txt", "testdata/control.txt", "testdata/network.txt"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var cmd string
		var want []string
		var h *Handler
		cases, line, cmdLine := 0, 0, 0
		check := func() {
			if cmd == "" {
				return
			}
			got := runCommand(t, &h, cmd)
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("%s:%d: %s\n got %s\nwant %s", file, cmdLine, cmd, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
			}
			cases += len(want)
		}
		sc := bufio.NewScanner(strings.NewReader(string(data)))
		for sc.Scan() {
			line++
			if s, ok := strings.CutPrefix(sc.Text(), "> "); ok {
				want = append(want, s)
				continue
			}
			check()
			cmd, want, cmdLine = sc.Text(), nil, line
		}
		check()
		if cases == 0 {
			t.Fatalf("%s is empty", file)
		}
	}
}

// udpPacket returns what a session sends.
func udpPacket(t *testing.T, f []string, tg int) string {
	l, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.DialUDP("udp", nil, l.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := &session{g: newGateway(testDeps(nil)), conn: c, tg: uint16(tg)}
	switch f[0] {
	case "poll":
		s.control('P')
	case "unlink":
		s.control('U')
	default:
		var n netFrame
		copy(n[:], unhex(t, f[4]))
		var dst uint16
		fmt.Sscan(f[2], &dst)
		s.src, s.dst, s.group = uint16(tg), dst, f[3] == "1"
		s.data(&n)
	}
	b := make([]byte, 100)
	l.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := l.Read(b)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:n])
}

func runCommand(t *testing.T, hp **Handler, line string) (out []string) {
	f := strings.Fields(line)
	say := func(name string, b []byte) { out = append(out, fmt.Sprintf("%s %x", name, b)) }
	flag := func(name string, v bool) {
		n := 0
		if v {
			n = 1
		}
		out = append(out, fmt.Sprintf("%s %d", name, n))
	}
	h := *hp
	transmit := func() {
		for b := h.ReadModem(); b != nil; b = h.ReadModem() {
			say("tx", b)
		}
	}
	var num [5]int
	for i := 1; i < len(f) && i <= len(num); i++ {
		fmt.Sscan(f[i], &num[i-1])
	}
	air := make([]byte, frameBytes)

	switch f[0] {
	case "new":
		*hp = New(testDeps(func(c *config.Config) {
			c.General.Duplex = num[0] == 1
			c.Modes.NXDN.RAN = uint8(num[1])
			c.Modes.NXDN.ID = uint16(num[2])
			c.Modes.NXDN.SelfOnly = num[3] == 1
			c.General.Timeout = num[4]
		}))
	case "enable":
		h.Enable(num[0] == 1)
		for len(h.gw.tx) > 0 { // upstream does not tell the network
			<-h.gw.tx
		}
	case "clock":
		h.Clock(uint32(num[0]))
		transmit()
		flag("busy", h.Busy())
	case "rx":
		r := rxFrame{}
		copy(r.f[:], unhex(t, f[1]))
		h.gw.rx <- r
	case "rf":
		ret := h.WriteModem(unhex(t, f[1]))
		for len(h.gw.tx) > 0 {
			n := <-h.gw.tx
			say("net", n[:])
		}
		flag("ret", ret)
		transmit()
	case "sacch":
		var s sacch
		copy(s[:], unhex(t, f[1]))
		s.encode(air)
		say("enc", air)
		raw := make([]byte, 4)
		s.raw(raw)
		say("raw", raw)
	case "facch1":
		var s facch1
		copy(s[:], unhex(t, f[1]))
		s.encode(air, facch1Start)
		s.encode(air, facch2Start)
		say("enc", air)
		raw := make([]byte, 12)
		s.raw(raw)
		say("raw", raw)
	case "udch":
		var s udch
		copy(s[:], unhex(t, f[1]))
		s.encode(air)
		say("enc", air)
	case "dsacch":
		var s sacch
		flag("ok", s.decode(unhex(t, f[1])))
		raw := make([]byte, 4)
		s.raw(raw)
		say("raw", raw)
	case "dfacch1":
		var s facch1
		flag("ok", s.decode(unhex(t, f[1]), facch2Start))
		raw := make([]byte, 12)
		s.raw(raw)
		say("raw", raw)
	case "dudch":
		var s udch
		flag("ok", s.decode(unhex(t, f[1])))
		raw := make([]byte, 25)
		copy(raw, s[:23])
		say("raw", raw)
	case "poll", "unlink", "data":
		out = append(out, "udp "+udpPacket(t, f, num[0]))
	case "ambe":
		b := unhex(t, f[1])
		out = append(out, fmt.Sprintf("errs %d", regenerateAMBE(b)))
		say("ambe", b)
	case "todnet":
		raw := make([]byte, 14)
		audioToNet(unhex(t, f[1]), raw)
		say("net", raw)
	case "fromnet":
		raw := make([]byte, 18)
		audioFromNet(unhex(t, f[1]), raw)
		say("air", raw)
	default:
		t.Fatalf("unknown command %q", line)
	}
	return out
}

// ---------------------------------------------------------------------------
// Frames as a radio or a reflector sends them
// ---------------------------------------------------------------------------

func message(typ byte, src, dst uint16) (l layer3) {
	copy(l[:], []byte{typ, 0, 0x20, byte(src >> 8), byte(src), byte(dst >> 8), byte(dst), 0, 0, 0})
	return l
}

func radio(ran byte) *Handler {
	return New(testDeps(func(c *config.Config) {
		c.General.Duplex = false
		c.Modes.NXDN.RAN = ran
	}))
}

func rfHeaderFrame(typ byte, src, dst uint16) []byte {
	l := message(typ, src, dst)
	var fa facch1
	copy(fa[:10], l[:])
	return radio(testRAN).headerFrame(&fa, mode.TagData)[:]
}

func netHeaderFrame(typ byte, src, dst uint16) []byte {
	l := message(typ, src, dst)
	var fa facch1
	copy(fa[:10], l[:])
	return radio(testRAN).headerNet(&fa)[:]
}

// netVoiceFrame makes frame i of a call: the message is spread over four SACCHs.
func netVoiceFrame(r *rand.Rand, i int, src, dst uint16, option byte) []byte {
	l := message(msgVCall, src, dst)
	n := netFrame{byte(newLICH(uscSACCHSS, option, dirInbound))}
	s := sacch{byte(3-i%4)<<6 | testRAN}
	for b := 0; b < 18; b++ {
		setBit(s[:], 8+b, getBit(l[:], i%4*18+b))
	}
	s.raw(n[1:])
	r.Read(n[5:])
	n[17], n[31] = n[17]&0xC0, n[31]&0xC0 // 98 bits are used
	n[18], n[32] = 0, 0
	fl := message(msgIdle, 0, 0)
	var fa facch1
	copy(fa[:10], fl[:])
	if option == stealFACCH || option == stealFACCH11 {
		fa.raw(n[5:])
	}
	if option == stealFACCH || option == stealFACCH12 {
		fa.raw(n[19:])
	}
	return n[:]
}

// toAir makes what a radio would transmit for a voice frame.
func toAir(b []byte) []byte {
	h := radio(testRAN)
	h.netState = stAudio
	var n netFrame
	copy(n[:], b)
	h.netVoice(&n, lich(n[0]))
	return h.jitter[0][:]
}

func dataFrames(src, dst uint16) (net, air [][]byte) {
	for _, typ := range []byte{msgDCallHdr, msgDCall, msgDCall, msgTXRel} {
		l := message(typ, src, dst)
		l[8] = 2
		l[20] = typ
		u := udch{testRAN}
		copy(u[1:23], l[:])
		f := frame{mode.TagData}
		addSync(f[2:])
		newLICH(uscUDCH, stealNone, dirInbound).encode(f[2:])
		u.encode(f[2:])
		var d udch
		d.decode(f[2:]) // for the CRC
		n := netFrame{byte(newLICH(uscUDCH, stealNone, dirInbound))}
		copy(n[1:24], d[:23])
		scrambler(f[2:])
		net, air = append(net, n[:]), append(air, f[:])
	}
	return
}

func flip(r *rand.Rand, b []byte, from, bits, count int) []byte {
	b = append([]byte(nil), b...)
	for ; count > 0; count-- {
		i := from + r.Intn(bits)
		setBit(b, i, 1-getBit(b, i))
	}
	return b
}

func TestWriteScripts(t *testing.T) {
	dir := os.Getenv("NXDN_SCRIPTS")
	if dir == "" {
		t.Skip("NXDN_SCRIPTS is not set")
	}
	r := rand.New(rand.NewSource(1))
	var w *strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(w, format+"\n", a...) }
	random := func(n int) []byte { b := make([]byte, n); r.Read(b); return b }

	w = &strings.Builder{}
	for i := 0; i < 20; i++ {
		air := make([]byte, frameBytes)
		var s sacch
		copy(s[:4], random(4))
		p("sacch %x", s[:])
		s.encode(air)
		p("dsacch %x", flip(r, air, sacchStart, 60, i%3))
		var fa facch1
		copy(fa[:], random(12))
		p("facch1 %x", fa[:])
		fa.encode(air, facch2Start)
		p("dfacch1 %x", flip(r, air, facch2Start, 144, i%7))
		var u udch
		copy(u[:], random(25))
		p("udch %x", u[:25])
		u.encode(air)
		p("dudch %x", flip(r, air, sacchStart, 348, i%10))
		v := random(14)
		p("fromnet %x", v)
		a := make([]byte, 18)
		audioFromNet(v, a)
		p("todnet %x", flip(r, a, 0, 144, i%3))
		p("ambe %x", flip(r, a[:9], 0, 72, i%9))
		p("ambe %x", random(9))
	}
	os.WriteFile(dir+"/codec.in", []byte(w.String()), 0o644)

	w = &strings.Builder{}
	hdr, rel := rfHeaderFrame(msgVCall, testSrc, testDst), rfHeaderFrame(msgTXRel, testSrc, testDst)
	nhdr, nrel := netHeaderFrame(msgVCall, testSrc, testDst), netHeaderFrame(msgTXRel, testSrc, testDst)
	voice := func(i int, option byte) []byte { return netVoiceFrame(r, i, testSrc, testDst, option) }
	netData, airData := dataFrames(testSrc, testDst)
	clocks := func(n int) {
		for ; n > 0; n-- {
			p("clock 40")
		}
	}
	for _, duplex := range []int{1, 0} {
		p("new %d %d 0 0 180", duplex, testRAN)
		// A call from the radio, with bit errors and every kind of frame.
		p("rf %x", hdr)
		for i := 0; i < 12; i++ {
			f := toAir(voice(i, []byte{3, 3, 3, 2, 1, 0}[i%6]))
			f = flip(r, f, 16+facch1Start, 288, i)
			if i == 7 { // a damaged LICH
				f = flip(r, f, 16+lichStart, 1, 1)
			}
			p("rf %x", f)
		}
		p("rf %x", rel)
		p("clock 5")
		// Late entry with the SACCH, then the signal is lost.
		for i := 2; i < 10; i++ {
			p("rf %x", toAir(voice(i, stealNone)))
		}
		p("rf 02")
		p("clock 5")
		// Late entry with a FACCH1.
		n := voice(1, stealFACCH12)
		copy(n[19:31], nhdr[5:17])
		p("rf %x", toAir(n))
		p("rf %x", rel)
		// Another RAN, a repeater, no NXDN.
		l := message(msgVCall, testSrc, testDst)
		var fa facch1
		copy(fa[:10], l[:])
		p("rf %x", radio(testRAN+1).headerFrame(&fa, mode.TagData)[:])
		rpt := radio(testRAN)
		rpt.duplex = true
		p("rf %x", rpt.headerFrame(&fa, mode.TagData)[:])
		p("rf 0100%x", random(48))
		// Data.
		for _, f := range airData {
			p("rf %x", flip(r, f, 16+sacchStart, 348, 3))
		}
		p("clock 5")

		// A call from the network, with a gap.
		p("rx %x", nhdr)
		p("clock 5")
		for i := 0; i < 14; i++ {
			if i < 6 || i > 11 {
				p("rx %x", voice(i, []byte{3, 3, 3, 2, 1, 0}[i%6]))
			}
			clocks(2)
		}
		p("rx %x", nrel)
		clocks(16)
		// Late entry, then nothing until the watchdog ends it.
		for i := 1; i < 20; i++ {
			p("rx %x", voice(i, stealNone))
			clocks(2)
		}
		clocks(42)
		for _, n := range netData {
			p("rx %x", n)
			clocks(1)
		}
		// Another mode takes the modem.
		p("rx %x", nhdr)
		p("clock 5")
		p("rx %x", voice(0, stealNone))
		p("clock 5")
		p("enable 0")
		p("clock 5")
		p("rf %x", hdr)
		p("enable 1")
		p("clock 5")
	}
	// Self only, and a timeout.
	p("new 1 %d %d 1 1", testRAN, testSrc)
	p("rf %x", rfHeaderFrame(msgVCall, 99, testDst))
	p("rf %x", toAir(netVoiceFrame(r, 0, 99, testDst, stealNone)))
	p("rf %x", rfHeaderFrame(msgTXRel, 99, testDst))
	p("rf %x", hdr)
	p("rf %x", toAir(voice(0, stealNone)))
	p("clock 1100")
	p("rf %x", toAir(voice(1, stealNone)))
	p("rf %x", rel)
	p("clock 5")
	os.WriteFile(dir+"/control.in", []byte(w.String()), 0o644)

	w = &strings.Builder{}
	p("poll %d", testDst)
	p("unlink %d", testDst)
	for group := 0; group < 2; group++ {
		for _, n := range append([][]byte{nhdr, nrel, voice(0, stealNone), voice(1, stealFACCH)}, netData...) {
			p("data %d %d %d %x", testSrc, testDst, group, n)
		}
	}
	os.WriteFile(dir+"/network.in", []byte(w.String()), 0o644)
}

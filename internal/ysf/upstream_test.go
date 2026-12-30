package ysf

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

// These tests run the same input through this package and through the upstream
// C++ code, and compare every byte that comes out. The upstream side was built
// once from the commits in CREDITS.md; its output is kept here as a hash.
//
// With YSF_UPSTREAM set to a directory with the three comparison programs, the
// output is compared line by line and the hashes are printed.
//
//	host/cmp     MMDVMHost YSFControl, unchanged
//	hostfix/cmp  the same with the two bugs corrected that the port does not have
//	             (frame number counted twice, bit cleared after a Golay block)
//	gw/cmp       YSFGateway WiresX and FCSNetwork

// rng is a small fixed generator, so that the input never changes.
type rng uint64

func (r *rng) next() uint64 {
	x := uint64(*r)
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	*r = rng(x)
	return x
}

func (r *rng) fill(p []byte) {
	for i := range p {
		p[i] = byte(r.next() >> 24)
	}
}

// damage flips each bit with a probability of permille/1000.
func (r *rng) damage(p []byte, permille uint64) {
	for i := range len(p) * 8 {
		if r.next()>>20%1000 < permille {
			p[i>>3] ^= 1 << uint(i&7)
		}
	}
}

// ambe returns a voice frame without errors.
func (r *rng) ambe() []byte {
	data := uint32(r.next()>>20) & 0xFFF
	a, c := encode24128(data), uint32(r.next()>>20)&0x1FFFFFF
	var prn uint32
	for i, s := 0, 16*data; i < 23; i++ {
		s = scramble(s)
		prn = prn<<1 | s>>15
	}
	b := encode23127(uint32(r.next()>>20)&0xFFF) ^ prn
	p := make([]byte, 9)
	rest := uint64(a)<<48 | uint64(b)<<25 | uint64(c)
	for i := 8; i < 72; i++ {
		setBit(p, ambeBit(i), byte(rest>>uint(71-i))&1)
	}
	for i := range 8 {
		setBit(p, ambeBit(i), byte(a>>uint(23-i))&1)
	}
	return p
}

func csd(a, b string) []byte { return []byte(pad(a, 10) + pad(b, 10)) }

type callSpec struct {
	dt     byte
	cm     byte
	dgID   byte
	source string
	dest   string
	frames int
}

// frames builds a transmission: header, frames, terminator.
func (c callSpec) build(r *rng) [][]byte {
	var out [][]byte
	add := func(fi, fn, ft byte) {
		b := make([]byte, frameLen)
		addSync(b)
		r.fill(b[payloadOff:])
		csd1, csd2 := csd(c.dest, c.source), csd("UPLINK", "DOWNLINK")
		data := func(off, width int) {
			d := make([]byte, 20)
			r.fill(d)
			switch {
			case fi != fiCommunications || width == 9 && c.dt != dtVoiceFR && fn == 0:
				copy(d, csd1)
				if off == half2 {
					copy(d, csd2)
				}
			case width == 9 && fn == 1:
				copy(d, csd2)
			case width == 5 && fn < 4:
				copy(d, append(csd(c.dest, c.source), csd2...)[int(fn)*10:][:10])
			}
			writeBlock(b, off, width, d)
		}
		switch {
		case fi != fiCommunications:
			data(half1, 9)
			data(half2, 9)
		case c.dt == dtVDMode1:
			for i := range 5 {
				copy(b[half2+i*section:], r.ambe())
			}
			data(half1, 9)
		case c.dt == dtVDMode2:
			vd2Audio(b)
			data(half1, 5)
		case c.dt == dtDataFR:
			data(half1, 9)
			data(half2, 9)
		case fn == 0 && ft == 1:
			voiceFRAudio(b, 3)
			var plain [23]byte
			copy(plain[:], csd("CSD3", ""))
			addCRC16(plain[:22])
			convolve(plain[:], 9, b[payloadOff:payloadOff+45])
		default:
			voiceFRAudio(b, 0)
		}
		f := fich{0, 0, c.dt, c.dgID}
		f[0] = c.cm << 2
		f.setFI(fi)
		f.setFN(fn)
		f.setFT(ft)
		f.encode(b)
		out = append(out, b)
	}
	ft := byte(7)
	if c.dt == dtVoiceFR {
		ft = 1
	}
	add(fiHeader, 0, ft)
	fn := byte(0)
	for i := range c.frames {
		if c.dt == dtVoiceFR && i == 1 {
			fn, ft = 0, 0
		}
		add(fiCommunications, fn, ft)
		if fn++; fn > ft {
			fn = 0
		}
	}
	add(fiTerminator, 0, ft)
	return out
}

type step struct {
	op   byte // M from modem, N from network, C clock, E enable
	data []byte
	n    int
}

type scenario struct {
	name     string
	selfOnly bool
	duplex   bool
	lowDev   bool
	timeout  int
	same     bool // unchanged upstream gives the same result
	steps    []step
}

func rfSteps(frames [][]byte) (s []step) {
	for i, f := range frames {
		tag := mode.TagData
		if i == len(frames)-1 {
			tag = mode.TagEOT
		}
		s = append(s, step{op: 'M', data: append([]byte{tag, 1}, f...)}, step{op: 'C', n: 100})
	}
	return s
}

func netSteps(frames [][]byte, via, source, dest string, first int) (s []step) {
	for i, f := range frames {
		p := append([]byte("YSFD"+pad(via, 10)+pad(source, 10)+pad(dest, 10)), byte((first+i)&0x7F)<<1)
		if i == len(frames)-1 {
			p[offCounter] |= 1
		}
		s = append(s, step{op: 'N', data: append(p, f...)}, step{op: 'C', n: 100})
	}
	return s
}

func damageSteps(r *rng, s []step, permille uint64) []step {
	for _, st := range s {
		switch st.op {
		case 'M':
			r.damage(st.data[2+syncLen:], permille)
		case 'N':
			r.damage(st.data[offFrame+syncLen:], permille)
		}
	}
	return s
}

func scenarios() []scenario {
	r := rng(0x4D6F6E7344564D)
	modes := []struct {
		name string
		dt   byte
	}{{"vd1", dtVDMode1}, {"vd2", dtVDMode2}, {"vw", dtVoiceFR}, {"data", dtDataFR}}
	var out []scenario
	for _, m := range modes {
		group := callSpec{dt: m.dt, dgID: 23, source: "W1AW", dest: "**********", frames: 20}
		private := callSpec{dt: m.dt, cm: cmIndividual, source: "W1AW", dest: "N0CALL", frames: 10}
		clean := rfSteps(group.build(&r))
		clean = append(clean, rfSteps(private.build(&r))...)
		out = append(out, scenario{name: "rf-" + m.name, duplex: true, timeout: 180, same: true, steps: clean})
		for _, permille := range []uint64{5, 30, 80} {
			s := rfSteps(callSpec{dt: m.dt, source: "W1AW", dest: "**********", frames: 40}.build(&r))
			damageSteps(&r, s[2:], permille) // the header stays readable
			s = append(s, step{op: 'M', data: []byte{mode.TagLost}})
			out = append(out, scenario{name: fmt.Sprintf("rf-%s-%d", m.name, permille), duplex: true, lowDev: true, timeout: 180, steps: s})
		}

		late := rfSteps(group.build(&r))[2:]
		out = append(out, scenario{name: "rf-late-" + m.name, duplex: true, timeout: 180, same: true,
			steps: append(late, rfSteps(private.build(&r))[2:]...)})

		self := rfSteps(group.build(&r))
		own := group
		own.source = "N0CALL"
		self = append(self, rfSteps(own.build(&r))...)
		self = append(self, rfSteps(group.build(&r))[2:]...)
		out = append(out, scenario{name: "rf-self-" + m.name, selfOnly: true, timeout: 180, same: true, steps: self})
		out = append(out, scenario{name: "rf-timeout-" + m.name, duplex: true, timeout: 1, same: true, steps: rfSteps(group.build(&r))})

		net := netSteps(group.build(&r), "W1AW-RPT", "W1AW", "ALL", 0)
		net = append(net, netSteps(private.build(&r), "FCS002-90", "", "", 120)...)
		net = append(net, netSteps(group.build(&r), "N0CALL", "", "", 5)[4:]...)
		out = append(out, scenario{name: "net-" + m.name, lowDev: true, timeout: 180, same: true, steps: net})
		for _, permille := range []uint64{5, 50} {
			s := damageSteps(&r, netSteps(group.build(&r), "W1AW-RPT", "", "", 3), permille)
			out = append(out, scenario{name: fmt.Sprintf("net-%s-%d", m.name, permille), timeout: 180, steps: s})
		}

		// Duplicates, gaps, a second sender, a missing end and a disabled mode.
		s := netSteps(group.build(&r), "W1AW-RPT", "W1AW", "ALL", 0)
		other := netSteps(group.build(&r), "W1AW-ND", "W1AW", "ALL", 0)
		s = append(append(append([]step{}, s[:10]...), s[8:10]...), s[14:30]...)
		s = append(s, other[:6]...)
		s = append(s, step{op: 'C', n: 1400}, step{op: 'C', n: 200})
		s = append(s, other[6:12]...)
		s = append(s, step{op: 'E', n: 0})
		s = append(s, other[12:20]...)
		s = append(s, step{op: 'E', n: 1})
		s = append(s, other[20:]...)
		out = append(out, scenario{name: "net-faults-" + m.name, timeout: 180, same: true, steps: s})
		out = append(out, scenario{name: "net-timeout-" + m.name, timeout: 1, same: true, steps: netSteps(group.build(&r), "W1AW", "W1AW", "ALL", 0)})

		// The radio and the network at the same time.
		a, b := rfSteps(group.build(&r)), netSteps(group.build(&r), "W1AW", "W1AW", "ALL", 0)
		var mix []step
		for i := 0; i+1 < len(a); i += 2 {
			mix = append(mix, a[i], b[i], a[i+1])
		}
		out = append(out, scenario{name: "both-rf-first-" + m.name, duplex: true, timeout: 180, same: true, steps: mix})
		mix = nil
		for i := 0; i+1 < len(a); i += 2 {
			mix = append(mix, b[i], a[i+1], a[i])
		}
		mix = append(mix, step{op: 'E', n: 0}, step{op: 'E', n: 1})
		out = append(out, scenario{name: "both-net-first-" + m.name, duplex: true, timeout: 180, same: true, steps: mix})
	}
	return out
}

func testDeps(c *config.Config) mode.Deps {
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

func testConfig() *config.Config {
	c := config.DefaultConfig()
	c.General.Callsign = "N0CALL"
	c.General.ID = 1234567
	c.General.Timeout = 180
	c.General.Duplex = false
	c.Info.RXFrequency = 439450000
	c.Info.TXFrequency = 434450000
	c.Info.Location = "Test Place"
	c.Info.Latitude, c.Info.Longitude = 51.01, 0.01 // JO01AA
	c.Modes.YSF = config.YSFConfig{Enable: true, WiresX: true, TXHang: 4}
	return c
}

func (s scenario) run() []string {
	c := testConfig()
	c.General.Duplex = s.duplex
	c.General.Timeout = s.timeout
	c.Modes.YSF.SelfOnly = s.selfOnly
	c.Modes.YSF.LowDeviation = s.lowDev
	h := New(testDeps(c))
	h.setLink("TEST")
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	num := map[bool]int{true: 1}
	for _, st := range s.steps {
		result := ""
		switch st.op {
		case 'M':
			result = fmt.Sprintf("R %d", num[h.WriteModem(st.data)])
		case 'N':
			p := packet{gen: h.link.gen}
			copy(p.data[:], st.data)
			h.rx <- p
		case 'C':
			h.Clock(uint32(st.n))
		case 'E':
			h.Enable(st.n == 1)
		}
		for len(h.tx) > 0 {
			p := <-h.tx
			add("W %x", p.data[:])
		}
		if result != "" {
			add("%s", result)
		}
		for b := h.ReadModem(); b != nil; b = h.ReadModem() {
			add("T %x", b)
		}
		add("B %d", num[h.Busy()])
	}
	return out
}

func (s scenario) input() string {
	var b strings.Builder
	for _, st := range s.steps {
		if st.data != nil {
			fmt.Fprintf(&b, "%c %x\n", st.op, st.data)
		} else {
			fmt.Fprintf(&b, "%c %d\n", st.op, st.n)
		}
	}
	return b.String()
}

func upstream(t *testing.T, program, input string, args ...string) []string {
	t.Helper()
	cmd := exec.Command(filepath.Join(os.Getenv("YSF_UPSTREAM"), program), args...)
	cmd.Stdin = strings.NewReader(input)
	var errs bytes.Buffer
	cmd.Stderr = &errs
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v\n%s", program, err, errs.String())
	}
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n")
}

func compare(t *testing.T, what string, got, want []string) {
	t.Helper()
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			t.Fatalf("%s: line %d of %d\n got %s\nwant %s", what, i, len(want), got[i], want[i])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%s: %d lines, want %d", what, len(got), len(want))
	}
}

func digest(lines []string) string {
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:8])
}

func check(t *testing.T, name string, lines []string) {
	t.Helper()
	if os.Getenv("YSF_UPSTREAM") != "" {
		fmt.Printf("\t%q: %q,\n", name, digest(lines))
	} else if digest(lines) != upstreamDigests[name] {
		t.Errorf("%s: output differs from upstream", name)
	}
}

func TestControlLikeUpstream(t *testing.T) {
	num := map[bool]string{true: "1", false: "0"}
	for _, s := range scenarios() {
		got := s.run()
		if os.Getenv("YSF_UPSTREAM") != "" {
			args := []string{num[s.selfOnly], num[s.duplex], num[s.lowDev], fmt.Sprint(s.timeout)}
			compare(t, s.name, got, upstream(t, "hostfix/cmp", s.input(), args...))
			if s.same {
				compare(t, s.name+" unchanged", got, upstream(t, "host/cmp", s.input(), args...))
			}
		}
		check(t, s.name, got)
	}
}

// command builds the frames of a Wires-X command as a radio sends them.
func command(text string) [][]byte {
	msg := append([]byte{0x01, 0x5D}, text...)
	msg = append(msg, 0x03)
	msg = append(msg, checksum(msg))
	data := make([]byte, 300)
	copy(data, msg)
	ft := blocksLeft(len(msg))
	if len(msg) <= 20 {
		ft = 1
	}
	var out [][]byte
	add := func(fi, fn byte, d1, d2 []byte) {
		b := make([]byte, frameLen)
		addSync(b)
		f := fich{0, 0, dtDataFR, 0}
		f.setFI(fi)
		f.setFN(fn)
		f.setFT(ft)
		f.encode(b)
		writeBlock(b, half1, 9, d1)
		writeBlock(b, half2, 9, d2)
		out = append(out, b)
	}
	c1, c2 := csd("**********", "W1AW"), csd("", "")
	add(fiHeader, 0, c1, c2)
	add(fiCommunications, 0, c1, c2)
	add(fiCommunications, 1, c2, data[:20])
	for fn := byte(2); fn <= ft; fn++ {
		off := int(fn-2)*40 + 20
		add(fiCommunications, fn, data[off:off+20], data[off+20:off+40])
	}
	add(fiTerminator, 0, c1, c2)
	return out
}

const (
	cmdDX         = "q_)"
	cmdConnect    = "#_)"
	cmdDisconnect = "*_)"
	cmdAll        = "f_)"
	cmdCategory   = "g_)"
)

func testList(n int) (ysf, fcs []mode.Reflector) {
	for i := range n {
		ysf = append(ysf, mode.Reflector{ID: fmt.Sprintf("%05d", 20000+i*7), Name: fmt.Sprintf("%c%c-Reflector %d", 'A'+i%26, 'A'+i/26%26, i),
			Description: fmt.Sprintf("Number %d", i), Host: "127.0.0.1", Port: 42000})
	}
	for i := range 5 {
		fcs = append(fcs, mode.Reflector{ID: fmt.Sprintf("FCS0020%d", i), Name: fmt.Sprintf("Room %d", i)})
	}
	return ysf, fcs
}

func TestWiresXLikeUpstream(t *testing.T) {
	ysfList, fcsList := testList(1200)
	deps := testDeps(testConfig())
	deps.List = func(k mode.Kind) []mode.Reflector {
		if k == mode.KindFCS {
			return fcsList
		}
		return ysfList
	}
	h := New(deps)

	input := &strings.Builder{}
	for _, r := range ysfList {
		fmt.Fprintf(input, "R %s|%s|%s|Y\n", r.ID, r.Name, r.Description)
	}
	for i, r := range fcsList {
		fmt.Fprintf(input, "R %05d|%s|%s|F\n", 10+i, r.ID, r.Name)
	}
	fmt.Fprintln(input, "S")

	var got []string
	for _, text := range []string{
		cmdDX, cmdAll + "01001", cmdAll + "01021", cmdAll + "01999", cmdAll + "11001" + pad("reflector 77", 16),
		cmdAll + "11021" + pad("flector 7", 16), cmdAll + "11001" + pad("nothing", 16), cmdAll + "11001" + pad("", 16),
		cmdCategory + "00000" + "03" + "20007" + "99999" + "20014", cmdConnect + "20007", cmdDX, cmdConnect + "00012",
		cmdDisconnect, cmdDX, cmdConnect + "99999",
	} {
		h.rfPayload.source = "W1AW      "
		for _, b := range command(text) {
			fmt.Fprintf(input, "D %x\n", b)
			var f fich
			if !f.decode(b) {
				t.Fatal("FICH")
			}
			h.wiresFrame(b, &f)
		}
		fmt.Fprintln(input, "T")
		if len(h.wires.requests) != 1 {
			t.Fatalf("%q: not understood", text)
		}
		reply := h.wiresRequest(<-h.wires.requests)
		if h.link.target != "" { // no session here
			ref, room, ok := h.resolve(h.link.target)
			if !ok {
				ref.ID = h.link.target
			}
			h.link.id, h.link.room = ref.ID, room
		}
		for _, p := range reply() {
			got = append(got, fmt.Sprintf("P %x", p))
		}
		got = append(got, "--")
	}
	if os.Getenv("YSF_UPSTREAM") != "" {
		var want []string
		for _, l := range upstream(t, "gw/cmp", input.String(), "ND", "Test Place", "434450000", "439450000") {
			if l[0] == 'P' { // upstream ends the unused destination field with a zero
				l = l[:2+33*2] + "20" + l[2+34*2:]
			}
			if l[0] != 'X' {
				want = append(want, l)
			}
		}
		compare(t, "wiresx", got, want)
	}
	check(t, "wiresx", got)
}

func TestFCSLikeUpstream(t *testing.T) {
	r := rng(77)
	p := newFCSProtocol(testConfig(), "N0CALL    ", "FCS00290")
	got := []string{}
	input := &strings.Builder{}
	send := func(packets ...[]byte) {
		for _, b := range packets {
			got = append(got, fmt.Sprintf("F %x", b))
		}
	}
	fmt.Fprintln(input, "L FCS00290")
	send(p.connect()...)
	linked := false
	receive := func(b []byte) {
		fmt.Fprintf(input, "G %x\n", b)
		in := p.decode(b, linked)
		linked = linked || in.linked
		send(in.reply...)
		if in.data != nil {
			got = append(got, fmt.Sprintf("I %x", in.data[:]))
		}
	}
	frames := callSpec{dt: dtVDMode2, source: "W1AW", dest: "**********", frames: 3}.build(&r)
	receive([]byte("ONLINE    "))
	receive([]byte("ONLINE    "))
	receive([]byte("ONLINE1"))
	for _, f := range frames[:4] { // the end is marked by this port only
		receive(append(append([]byte(nil), f...), []byte("          ")...))
	}
	for i, f := range frames {
		var data [packetLen]byte
		copy(data[:], "YSFD"+blankCallsign+blankCallsign+blankCallsign)
		data[offCounter] = byte(i * 2)
		copy(data[offFrame:], f)
		fmt.Fprintf(input, "O %x\n", data)
		send(p.encode(&data, linked))
	}
	fmt.Fprintln(input, "U")
	send(p.disconnect(linked)...)

	if os.Getenv("YSF_UPSTREAM") != "" {
		var want []string
		for _, l := range upstream(t, "gw/cmp", input.String(), "ND", "Test Place", "434450000", "439450000") {
			// Not the pings that stand for an answer inside upstream.
			if !strings.HasPrefix(l, "LOOKUP") && !strings.HasPrefix(l, "I 59534650") {
				want = append(want, l)
			}
		}
		compare(t, "fcs", got, want)
	}
	check(t, "fcs", got)
}

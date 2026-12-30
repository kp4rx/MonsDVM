package dstar

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

// testDeps is an engine for a station N0CALL B that knows no reflectors.
func testDeps() mode.Deps {
	c := &config.Config{}
	c.General.Callsign = "N0CALL"
	c.General.Timeout = 240
	c.Modes.DStar.Module = "B"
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

// recorder keeps the reports and the log.
type recorder struct {
	mu    sync.Mutex
	calls []mode.Call
	log   []string
}

func (r *recorder) attach(d *mode.Deps) {
	d.Report = func(c mode.Call) { r.mu.Lock(); r.calls = append(r.calls, c); r.mu.Unlock() }
	d.Logf = func(l, f string, a ...any) {
		r.mu.Lock()
		r.log = append(r.log, l+" "+fmt.Sprintf(f, a...))
		r.mu.Unlock()
	}
}

func (r *recorder) last() mode.Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		return mode.Call{}
	}
	return r.calls[len(r.calls)-1]
}

func (r *recorder) logged(s string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Contains(strings.Join(r.log, "\n"), s)
}

// clock runs the radio loop for a number of frames, one step per 20 ms.
func clock(h *Handler, frames int) (out [][]byte) {
	for i := 0; i < frames; i++ {
		h.Clock(frameMs)
		for b := h.ReadModem(); b != nil; b = h.ReadModem() {
			out = append(out, b)
		}
	}
	return out
}

func rfHeader(your, my string) []byte {
	hd := newHeader("N0CALL B", "N0CALL G", your, my, "TEST")
	hd[0] = flagRepeater
	hd.seal()
	return append([]byte{mode.TagHeader}, hd[:]...)
}

func sendVoice(h *Handler, frames int, text string) {
	slow := textFrames(text)
	for i := 0; i < frames; i++ {
		v := nullFrame(byte(i % syncEvery))
		if i > 0 && i <= len(slow) {
			v.setSlow(slow[i-1][:])
		}
		h.WriteModem(append([]byte{mode.TagData}, v[:]...))
	}
}

func isText(frames [][]byte, text string) bool {
	var s slowData
	for _, f := range frames {
		if f[0] == mode.TagData {
			var v voice
			copy(v[:], f[1:])
			if !v.isSync() {
				s.add(&v)
			}
			if got, ok := s.takeText(); ok && printable(got) == text {
				return true
			}
		}
	}
	return false
}

func count(frames [][]byte, tag byte) (n int) {
	for _, f := range frames {
		if f[0] == tag {
			n++
		}
	}
	return n
}

func setLink(h *Handler, s string, state linkState) {
	t, _ := parseTarget(s)
	h.link.want(t, "")
	h.link.setState(t, "", state, "")
}

func drain(h *Handler) (f []netFrame) {
	for len(h.link.tx) > 0 {
		f = append(f, <-h.link.tx)
	}
	return f
}

func TestParseTarget(t *testing.T) {
	for in, want := range map[string]string{
		"REF030 C": "REF030 C", "REF030C": "REF030 C", "ref030c": "REF030 C", " xlx001  a ": "XLX001 A",
		"DCS001 Z": "DCS001 Z", "REF030": "", "W1AW   C": "", "ABC030 C": "", "REF030 1": "", "": "", "REF0/0 C": "",
	} {
		got, err := parseTarget(in)
		if (err != nil) != (want == "") || err == nil && got.call() != want {
			t.Errorf("%q: %q, %v", in, got.call(), err)
		}
	}
}

func TestSlowDataWithErrorsAndHeader(t *testing.T) {
	hd := newHeader("N0CALL B", "N0CALL G", "CQCQCQ", "W1AW", "TEST")
	hd[0] = flagRepeater
	hd.seal()
	if !hd.valid() {
		t.Fatal("checksum")
	}
	bad := hd
	bad[30] ^= 4
	if bad.valid() {
		t.Error("a damaged header is accepted")
	}

	// Two groups, the text spread over both.
	var s slowData
	slow := textFrames("TWO GROUPS")
	for i, b := range slow {
		if i == 4 {
			s.sync()
		}
		v := nullFrame(1)
		v.setSlow(b[:])
		s.add(&v)
	}
	if got, ok := s.takeText(); !ok || printable(got) != "TWO GROUPS" {
		t.Errorf("text %q, %v", got, ok)
	}
}

func TestRegenerateCorrectsThreeErrors(t *testing.T) {
	clean := nullFrame(1)
	if n := clean.regenerate(); n != 0 {
		t.Fatalf("%d errors in silence", n)
	}
	v := clean
	for _, i := range []uint{0, 5, 13} {
		p := codeBit(0, i)
		v[p>>3] ^= 0x80 >> (p & 7)
		p = codeBit(2, i+3)
		v[p>>3] ^= 0x80 >> (p & 7)
	}
	if n := v.regenerate(); n != 6 || v != clean {
		t.Errorf("%d errors, %X", n, v)
	}
}

func TestRadioCallReports(t *testing.T) {
	d := testDeps()
	var rec recorder
	rec.attach(&d)
	h := New(d)
	setLink(h, "REF030 C", linkUp)
	if !h.WriteModem(append(rfHeader("CQCQCQ", "W1AW   D"), 0, 90)) {
		t.Fatal("header refused")
	}
	if !h.Busy() {
		t.Error("not busy")
	}
	sendVoice(h, 50, "HELLO")
	h.WriteModem([]byte{mode.TagEOT})
	c := rec.last()
	if c.Active || !c.FromRF || c.Callsign != "W1AW" || c.Text != "HELLO" || c.Dst != "CQCQCQ" ||
		c.Network != "REF030 C" || c.Seconds < 0.9 || c.RSSI != -90 || c.Mode != mode.DStar {
		t.Errorf("%+v", c)
	}
	f := drain(h)
	if len(f) != 52 || f[0].tag != mode.TagHeader || f[51].tag != mode.TagEOT || f[51].seq != 50%21 {
		t.Errorf("%d frames to the network, last %+v", len(f), f[len(f)-1])
	}
	if h.Busy() {
		t.Error("still busy")
	}
	if out := clock(h, 100); len(out) != 0 {
		t.Errorf("simplex without answers sent %d frames", len(out))
	}
}

func TestSelfOnly(t *testing.T) {
	d := testDeps()
	d.Config.Modes.DStar.SelfOnly = true
	h := New(d)
	if h.WriteModem(rfHeader("CQCQCQ", "W1AW")) {
		t.Error("another station accepted")
	}
	h.WriteModem([]byte{mode.TagEOT})
	if !h.WriteModem(rfHeader("CQCQCQ", "N0CALL C")) {
		t.Error("own callsign refused")
	}
}

func TestRadioLostTimeoutAndSilence(t *testing.T) {
	for _, how := range []string{"lost", "silent", "timeout", "disabled"} {
		d := testDeps()
		d.Config.General.Duplex = true
		d.Config.General.Timeout = 1
		var rec recorder
		rec.attach(&d)
		h := New(d)
		setLink(h, "REF030 C", linkUp)
		h.WriteModem(rfHeader("CQCQCQ", "W1AW"))
		sendVoice(h, 10, "")
		switch how {
		case "lost":
			h.WriteModem([]byte{mode.TagLost})
		case "silent":
			clock(h, 120)
		case "timeout":
			for i := 0; i < 60; i++ {
				sendVoice(h, 1, "")
				clock(h, 1)
			}
			if f := drain(h); f[len(f)-1].tag != mode.TagEOT || len(f) > 65 {
				t.Errorf("timeout: %d frames", len(f))
			}
			if !rec.last().Active {
				t.Error("the call has not ended yet")
			}
			h.WriteModem([]byte{mode.TagEOT})
			if f := drain(h); len(f) != 0 {
				t.Errorf("%d frames after the timeout", len(f))
			}
		case "disabled":
			h.Enable(false)
			if h.ReadModem() != nil || h.WriteModem(rfHeader("CQCQCQ", "W1AW")) {
				t.Error("still working when disabled")
			}
		}
		if how != "timeout" {
			if f := drain(h); len(f) != 12 || f[11].tag != mode.TagEOT {
				t.Errorf("%s: %d frames, no end", how, len(f))
			}
		}
		if rec.last().Active || h.rf.state.active() {
			t.Errorf("%s: the call goes on", how)
		}
	}
}

func startNetCall(h *Handler, id uint16) {
	h.link.receive(netFrame{tag: mode.TagHeader, id: id, hdr: newHeader("REF030 G", "REF030 C", "CQCQCQ", "W1AW", "TEST")})
}

func TestNetworkCall(t *testing.T) {
	d := testDeps()
	var rec recorder
	rec.attach(&d)
	h := New(d)
	setLink(h, "REF030 C", linkUp)
	startNetCall(h, 5)
	h.link.receive(netFrame{tag: mode.TagData, id: 9, seq: 0, data: nullFrame(0)}) // another stream
	for i := 0; i < 30; i++ {
		if i != 12 {
			h.link.receive(netFrame{tag: mode.TagData, id: 5, seq: byte(i % 21), data: nullFrame(byte(i % 21))})
		}
	}
	out := clock(h, 1)
	if !h.net.active {
		t.Fatal("no call")
	}
	h.link.receive(netFrame{tag: mode.TagEOT, id: 5, seq: 9})
	out = append(out, clock(h, 1)...)
	if count(out, mode.TagHeader) != 1 || count(out, mode.TagData) != 30 || out[len(out)-1][0] != mode.TagEOT {
		t.Errorf("%d frames", len(out))
	}
	var hd header
	copy(hd[:], out[0][1:])
	if !hd.valid() || hd.rpt1() != "N0CALL G" || hd.rpt2() != "N0CALL B" || hd.my1() != "W1AW    " {
		t.Errorf("header %q", hd[:])
	}
	c := rec.last()
	if c.Active || c.FromRF || c.Callsign != "W1AW" || c.Network != "REF030 C" || c.Loss < 3 || c.Loss > 3.3 {
		t.Errorf("%+v", c)
	}
}

func TestNetworkCallWithoutEnd(t *testing.T) {
	for _, how := range []string{"silent", "timeout", "disabled"} {
		d := testDeps()
		d.Config.General.Timeout = 1
		var rec recorder
		rec.attach(&d)
		h := New(d)
		startNetCall(h, 5)
		var out [][]byte
		n := 10
		if how == "timeout" {
			n = 100
		}
		for i := 0; i < n; i++ {
			h.link.receive(netFrame{tag: mode.TagData, id: 5, seq: byte(i % 21), data: nullFrame(byte(i % 21))})
			out = append(out, clock(h, 1)...)
		}
		switch how {
		case "silent":
			out = append(out, clock(h, 80)...)
		case "timeout":
			if len(out) > 55 || !h.Busy() {
				t.Errorf("timeout: %d frames", len(out))
			}
			h.link.receive(netFrame{tag: mode.TagEOT, id: 5})
			out = append(out, clock(h, 1)...)
		case "disabled":
			h.Enable(false)
			h.link.receive(netFrame{tag: mode.TagData, id: 5, seq: 10})
			if len(clock(h, 5)) != 0 || h.Busy() {
				t.Error("still sending when disabled")
			}
			h.Enable(true)
		}
		if how != "disabled" && (out[len(out)-1][0] != mode.TagEOT || count(out, mode.TagEOT) != 1) {
			t.Errorf("%s: no end", how)
		}
		if rec.last().Active || h.net.active {
			t.Errorf("%s: the call goes on", how)
		}
		// The header is repeated every 21 frames, so the rest is still heard.
		if startNetCall(h, 5); count(clock(h, 1), mode.TagHeader) != 1 {
			t.Errorf("%s: a new call does not start", how)
		}
	}
}

func TestNetworkWaitsForRadio(t *testing.T) {
	h := New(testDeps())
	h.WriteModem(rfHeader("CQCQCQ", "W1AW"))
	startNetCall(h, 5)
	if len(clock(h, 1)) != 0 || h.net.active {
		t.Error("the network interrupts the radio")
	}
}

func command(h *Handler, your string) {
	h.WriteModem(rfHeader(your, "W1AW"))
	sendVoice(h, 21, "")
	h.WriteModem([]byte{mode.TagEOT})
}

func TestCommands(t *testing.T) {
	d := testDeps()
	d.Config.Modes.DStar.URCallLinks = true
	d.Find = func(k mode.Kind, id string) (mode.Reflector, bool) {
		return mode.Reflector{ID: id, Name: "Test"}, k == mode.KindREF && id == "REF030"
	}
	h := New(d)

	command(h, "       I")
	if out := clock(h, 50); !isText(out, "Not linked") || h.Busy() {
		t.Error("info when not linked")
	}

	command(h, "REF030CL")
	h.link.wg.Wait()
	if s := h.Status(); s.Target != "REF030 C" || s.Connected || s.Name != "Test" {
		t.Errorf("%+v", s)
	}
	if len(drain(h)) != 0 {
		t.Error("the command itself goes to the reflector")
	}
	if out := clock(h, 50); !isText(out, "Linking to REF030 C") {
		t.Error("no answer to the link command")
	}
	setLink(h, "REF030 C", linkUp)
	if out := clock(h, 2); !isText(out, "Linked to REF030 C") {
		t.Error("the outcome is not told")
	}
	if len(clock(h, 100)) != 0 {
		t.Error("told twice")
	}

	command(h, "REF030CL") // left in the radio
	if len(drain(h)) != 23 {
		t.Error("voice with the command of the current link is not sent")
	}
	command(h, "REF999CL")
	h.link.wg.Wait()
	if out := clock(h, 50); !isText(out, "REF999 C unknown") || !h.Status().Connected {
		t.Error("unknown reflector")
	}
	for _, your := range []string{"W1AW", "/W1AW  B", "       V"} {
		command(h, your)
		if len(drain(h)) != 0 {
			t.Errorf("%q goes to the reflector", your)
		}
	}

	command(h, "       E")
	if out := clock(h, 200); count(out, mode.TagHeader) != 1 || count(out, mode.TagData) != 21 || count(out, mode.TagEOT) != 1 {
		t.Errorf("echo of %d frames", len(out))
	}
	if h.Busy() || len(drain(h)) != 0 {
		t.Error("after the echo")
	}

	command(h, "       U")
	if out := clock(h, 50); h.Status() != (mode.Status{}) || !isText(out, "Not linked") {
		t.Errorf("unlink: %+v", h.Status())
	}
}

func TestCommandsOff(t *testing.T) {
	h := New(testDeps())
	setLink(h, "REF030 C", linkUp)
	command(h, "       U")
	if !h.Status().Connected || len(drain(h)) != 0 {
		t.Error("the radio unlinked")
	}
}

func TestAckReply(t *testing.T) {
	d := testDeps()
	d.Config.Modes.DStar.AckReply = true
	h := New(d)
	setLink(h, "REF030 C", linkUp)
	command(h, "CQCQCQ")
	out := clock(h, 50)
	if !isText(out, "REF030 C  BER: 0.0%") {
		t.Error("no answer")
	}
	var hd header
	copy(hd[:], out[0][1:])
	if hd.your() != "W1AW    " || hd[0] != flagUnavailable {
		t.Errorf("header %q", hd[:])
	}
}

func TestHostileFrames(t *testing.T) {
	h := New(testDeps())
	for n := 0; n < 50; n++ {
		for tag := 0; tag < 6; tag++ {
			b := make([]byte, n)
			if n > 0 {
				b[0] = byte(tag)
			}
			h.WriteModem(b)
		}
	}
	clock(h, 200)
}

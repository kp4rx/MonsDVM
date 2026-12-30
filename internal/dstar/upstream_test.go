package dstar

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"monsdvm/internal/mode"
)

// The files in testdata come from the upstream C++, compiled: MMDVMHost
// c0fde1d and DStarGateway ba7af1c. control.txt holds what CDStarControl of MMDVMHost gave
// ("> ...") for each input: R from the modem, N from the network, C clock in ms,
// S a new station (duplex, linked). packets.txt holds the packets of
// DStarGateway.

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestControlMatchesUpstream(t *testing.T) {
	file, err := os.Open("testdata/control.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	var (
		h        *Handler
		got      []string
		want     []string
		section  string
		input    string
		line     int
		differ   int
		synced   bool
		compared int
	)
	check := func() {
		// Upstream does not count the position of a late entry before the
		// first sync; compare that part without it.
		if section == "# rf late entry" {
			for _, l := range [][]string{got, want} {
				s := synced
				for i, x := range l {
					if strings.HasPrefix(x, "> D") {
						s = s || strings.HasSuffix(x, "552D16")
						if !s {
							l[i] = x[:4] + "--" + x[6:]
						}
					}
				}
			}
			for _, x := range want {
				synced = synced || strings.HasPrefix(x, "> D") && strings.HasSuffix(x, "552D16")
			}
		}
		if g, w := strings.Join(got, "\n"), strings.Join(want, "\n"); g != w {
			differ++
			if differ <= 5 {
				t.Errorf("%s, line %d, %s\ngot:\n%s\nwant:\n%s", section, line, input, g, w)
			}
		}
		compared += len(want)
		got, want = nil, nil
	}
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		line++
		l := lines.Text()
		if strings.HasPrefix(l, ">") {
			want = append(want, l)
			continue
		}
		check()
		input = l
		op, arg, _ := strings.Cut(l, " ")
		switch op {
		case "#":
			section = l
			synced = false
		case "S":
			d := testDeps()
			d.Config.General.Duplex = arg[0] == '1'
			d.Config.Modes.DStar.AckReply = true
			h = New(d)
			if arg[1] == '1' {
				tg, _ := parseTarget("REF030 C")
				h.link.want(tg, "")
				h.link.setState(tg, "", linkUp, "")
			}
		case "R":
			h.WriteModem(unhex(t, arg))
		case "N":
			b := unhex(t, arg)
			f := netFrame{tag: b[0], id: 1}
			if f.tag == mode.TagHeader {
				copy(f.hdr[:], b[1:])
			} else {
				f.seq = b[1]
				copy(f.data[:], b[2:])
			}
			h.link.receive(f)
		case "C":
			ms, _ := strconv.Atoi(arg)
			h.Clock(uint32(ms))
		}
		if h == nil {
			continue
		}
		for len(h.link.tx) > 0 {
			f := <-h.link.tx
			switch f.tag {
			case mode.TagHeader:
				f.hdr[0] &^= flagRepeater
				f.hdr.seal()
				got = append(got, fmt.Sprintf("> H %X", f.hdr[:]))
			case mode.TagData:
				got = append(got, fmt.Sprintf("> D %02X%X", f.seq, f.data[:]))
			case mode.TagEOT:
				got = append(got, fmt.Sprintf("> E %02X", f.seqByte()))
			}
		}
		for b := h.ReadModem(); b != nil; b = h.ReadModem() {
			got = append(got, fmt.Sprintf("> Q %X", b))
		}
	}
	check()
	if compared < 1000 {
		t.Fatalf("only %d results compared", compared)
	}
	t.Logf("%d results compared, %d steps differ", compared, differ)
}

func TestPacketsMatchUpstream(t *testing.T) {
	raw, err := os.ReadFile("testdata/packets.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{}
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		name, val, _ := strings.Cut(l, " ")
		want[name] = unhex(t, val)
	}
	check := func(name string, got []byte) {
		t.Helper()
		if want[name] == nil || !bytes.Equal(got, want[name]) {
			t.Errorf("%s\n got %X\nwant %X", name, got, want[name])
		}
	}
	st := station{login: "N0CALL  ", repeat: "N0CALL B", gateway: "N0CALL G"}
	hdr := newHeader("N0CALL B", "N0CALL G", "CQCQCQ", "W1AW", "TEST")
	hdr[0] = flagRepeater
	f := netFrame{tag: mode.TagData, id: 0x1234, seq: 7, text: "HELLO FROM THE TEST "}
	for i := range f.data {
		f.data[i] = byte(i*17 + 3)
	}
	end := netFrame{tag: mode.TagEOT, id: 0x1234, seq: 8, data: endFrame(), text: f.text}
	proto := func(s string) protocol {
		tg, err := parseTarget(s)
		if err != nil {
			t.Fatal(err)
		}
		return newProtocol(tg, st)
	}
	poll := func(p protocol) []byte { b, _ := p.poll(); return b }

	p := proto("REF030 C")
	check("dplus.link1", p.connect())
	if pk := p.parse(want["dplus.link1"]); pk.ev != evReply || !bytes.Equal(pk.reply, want["dplus.link2"]) {
		t.Errorf("DPlus login: %+v", pk)
	}
	check("dplus.link2", p.connect())
	check("dplus.unlink", p.disconnect())
	check("dplus.poll", poll(p))
	check("dplus.header", p.header(hdr, f.id))
	check("dplus.voice", p.voice(&f))
	check("dplus.end", p.voice(&end))

	p = proto("XRF012 C")
	check("dextra.link", p.connect())
	check("dextra.unlink", p.disconnect())
	check("dextra.poll", poll(p))
	check("dextra.header", p.header(hdr, f.id))
	check("dextra.voice", p.voice(&f))
	check("dextra.end", p.voice(&end))
	if p.parse(want["dextra.ack"]).ev != evLinked || p.parse(want["dextra.nak"]).ev != evRefused {
		t.Error("DExtra answers not understood")
	}

	p = proto("DCS001 C")
	check("dcs.link", p.connect()[:19])
	if len(p.connect()) != 519 {
		t.Error("length of the DCS link request")
	}
	check("dcs.unlink", p.disconnect())
	if pk := p.parse(want["dcs.poll"]); pk.ev != evReply {
		t.Errorf("DCS poll: %+v", pk)
	} else {
		check("dcs.reply", pk.reply)
	}
	p.header(hdr, f.id)
	check("dcs.voice", p.voice(&f))
	check("dcs.end", p.voice(&end))
	p = proto("XLX001 C")
	check("dcs.link", p.connect()[:19])
	p.header(hdr, f.id)
	check("xlx.voice", p.voice(&f))

	// What we send can be read back; upstream swaps the bytes of the ID.
	for _, s := range []string{"REF030 C", "XRF012 C", "DCS001 C"} {
		p := proto(s)
		p.header(hdr, f.id)
		pk := p.parse(p.voice(&f))
		if pk.ev != evData || pk.frame.seq != 7 || pk.frame.data != f.data {
			t.Errorf("%s: %+v", s, pk)
		}
		if pk = p.parse(p.voice(&end)); pk.ev != evData || pk.frame.tag != mode.TagEOT || pk.frame.seq != 8 {
			t.Errorf("%s: %+v", s, pk)
		}
	}
}

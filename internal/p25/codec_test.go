package p25

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
)

// testdata/upstream.txt was written by a program linked with the C++ sources of
// MMDVMHost c0fde1d: codec inputs and outputs, and what its P25Control does with
// a call from the network and one from the radio. P25_VECTORS may name a longer
// file of the same kind.
func vectors(t *testing.T) [][]string {
	name := os.Getenv("P25_VECTORS")
	if name == "" {
		name = "testdata/upstream.txt"
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out [][]string
	s := bufio.NewScanner(f)
	for s.Scan() {
		out = append(out, strings.Fields(s.Text()))
	}
	return out
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func TestCodecsAgainstUpstream(t *testing.T) {
	codes := map[string]*rsCode{"rs241213": rs241213, "rs24169": rs24169, "rs362017": rs362017}
	n := 0
	for _, v := range vectors(t) {
		n++
		switch v[0] {
		case "rs241213", "rs24169", "rs362017":
			c := codes[v[0]]
			errs, ok := atoi(v[1]), v[2] == "1"
			enc := unhex(t, v[3])
			c.encode(enc)
			if !bytes.Equal(enc, unhex(t, v[4])) {
				t.Fatalf("%s: encoded %x, want %s", v[0], enc, v[4])
			}
			got, up := unhex(t, v[5]), unhex(t, v[6])
			mine := c.decode(got)
			data := (c.n - c.parity) * 6 / 8
			switch {
			case mine && (!ok || !bytes.Equal(got[:data], up[:data])):
				t.Fatalf("%s: decoded what upstream does not", v[0])
			case errs <= c.accept && (!mine || !bytes.Equal(got, enc)):
				t.Fatalf("%s: %d errors not corrected", v[0], errs)
			}
		case "nid":
			f := make([]byte, termBytes)
			c := newNIDCodec(uint16(atoi(v[1])))
			c.encode(f, byte(atoi(v[2])))
			if hex.EncodeToString(f) != v[3] {
				t.Fatalf("NID %v: %x", v, f)
			}
			if d, ok := c.decode(f); !ok || int(d) != atoi(v[2]) {
				t.Fatalf("NID %v decoded as %d", v, d)
			}
		case "lsd":
			f := make([]byte, lduBytes)
			copy(f[193:], unhex(t, v[3]))
			l := regenerateLSD(f)
			if int(l[0]) != atoi(v[1]) || int(l[1]) != atoi(v[2]) || hex.EncodeToString(f[193:199]) != v[4] {
				t.Fatalf("LSD %v: %v %x", v, l, f[193:199])
			}
		case "trellis":
			enc := make([]byte, 25)
			trellisEncode12(unhex(t, v[2]), enc)
			if hex.EncodeToString(enc) != v[3] {
				t.Fatalf("trellis: %x, want %s", enc, v[3])
			}
			dec := make([]byte, 12)
			ok := trellisDecode12(unhex(t, v[4]), dec)
			if ok != (v[1] == "1") || ok && hex.EncodeToString(dec) != v[5] {
				t.Fatalf("trellis %v: %v %x", v, ok, dec)
			}
		}
	}
	if n < 100 {
		t.Fatalf("only %d vectors", n)
	}
}

func TestControlAgainstUpstream(t *testing.T) {
	var h *Handler
	var tx, sent [][]byte
	section := ""
	collect := func() {
		for f := h.ReadModem(); f != nil; f = h.ReadModem() {
			tx = append(tx, f)
		}
		for _, p := range h.client.tx {
			sent = append(sent, p.data)
		}
		h.client.tx = nil
	}
	pop := func(q *[][]byte, what, want string) {
		t.Helper()
		if len(*q) == 0 {
			t.Fatalf("%s: %s: nothing, want %s", section, what, want)
		}
		if got := hex.EncodeToString((*q)[0]); got != want {
			t.Fatalf("%s: %s\n got %s\nwant %s", section, what, got, want)
		}
		*q = (*q)[1:]
	}
	nets, frames := 0, 0
	var ret bool
	for _, v := range vectors(t) {
		switch v[0] {
		case "net", "rf", "tsdu":
			if len(tx)+len(sent) != 0 {
				t.Fatalf("%s: %d frames and %d packets too many", section, len(tx), len(sent))
			}
			section = strings.Join(v[:min(2, len(v))], " ")
			d, _ := testDeps(v[0] != "net" || v[1] == "1")
			h = New(d)
			if v[0] == "tsdu" {
				if !h.WriteModem(append(unhex(t, v[1]), 0)) {
					t.Fatal("TSDU refused")
				}
				collect()
			}
			nets++
		case "in":
			h.client.rx <- packet{tg: 10200, data: unhex(t, v[1])}
			h.Clock(1)
			collect()
		case "rx":
			ret = h.WriteModem(unhex(t, v[1]))
			collect()
		case "ret":
			if ret != (v[1] == "1") {
				t.Fatalf("%s: returned %v", section, ret)
			}
		case "tx":
			pop(&tx, "frame", v[1])
			frames++
		case "sent":
			pop(&sent, "packet", v[1])
		}
	}
	if len(tx)+len(sent) != 0 || nets != 6 || frames < 15 {
		t.Fatalf("%d frames, %d packets left; %d sections, %d frames", len(tx), len(sent), nets, frames)
	}
}

// Three errors in every Golay word and one in every Hamming word are corrected.
func TestIMBECorrection(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for round := 0; round < 200; round++ {
		ldu := make([]byte, lduBytes)
		rng.Read(ldu)
		imbe := make([]byte, imbeBytes)
		rng.Read(imbe)
		k := round % voicePerLDU
		encodeAudio(ldu, imbe, k)
		want := append([]byte(nil), ldu...)
		var f imbeFrame
		f.load(ldu, k)
		for w := 0; w < 4; w++ {
			for _, i := range rng.Perm(23)[:3] {
				f[w*23+i] = !f[w*23+i]
			}
		}
		for w := 0; w < 3; w++ {
			i := 92 + w*15 + rng.Intn(15)
			f[i] = !f[i]
		}
		if n := f.regenerate(); n != 15 {
			t.Fatalf("%d errors counted, not 15", n)
		}
		f.store(ldu, k)
		got := make([]byte, imbeBytes)
		decodeAudio(ldu, got, k)
		if !bytes.Equal(ldu, want) || !bytes.Equal(got, imbe) {
			t.Fatalf("round %d: not corrected", round)
		}
	}
}

func TestLinkControl(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for _, lc := range []linkControl{
		{lcf: lcfGroup, src: 1234567, dst: 10200, emergency: true},
		{lcf: lcfPrivate, src: 1234567, dst: 1234568, mfID: 0x90},
	} {
		ldu := make([]byte, lduBytes)
		lc.encodeLDU1(ldu)
		for _, p := range lduParts { // an error in each Hamming word
			for w := 0; w < 4; w++ {
				n := w*10 + rng.Intn(10)
				for i := p[0]; ; i++ {
					if isStatus(i) {
						continue
					}
					if n == 0 {
						setBit(ldu, i, !getBit(ldu, i))
						break
					}
					n--
				}
			}
		}
		got, ok := decodeLDU1(ldu)
		if !ok || got != lc {
			t.Fatalf("got %+v, want %+v", got, lc)
		}
	}
	if _, ok := decodeLDU1(bytes.Repeat([]byte{0x5A}, lduBytes)); ok {
		t.Fatal("garbage accepted")
	}
	gps := linkControl{lcf: 0x06}
	ldu := make([]byte, lduBytes)
	gps.encodeLDU1(ldu)
	if _, ok := decodeLDU1(ldu); ok {
		t.Fatal("link control without a caller accepted")
	}
}

func FuzzHandler(f *testing.F) {
	f.Add([]byte{1, 1}, []byte{0x73})
	f.Fuzz(func(t *testing.T, frame, pkt []byte) {
		d, _ := testDeps(true)
		h := New(d)
		h.WriteModem(frame)
		if len(pkt) > 0 && validRecord(pkt) {
			h.client.rx <- packet{tg: 10200, data: pkt}
		}
		h.Clock(5)
		h.Enable(false)
		h.Stop()
	})
}

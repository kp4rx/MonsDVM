package pocsag

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"math/bits"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

const testKey = "s3cretkey"

type rig struct {
	*Handler
	mu    sync.Mutex
	calls []mode.Call
	logs  strings.Builder
	clock time.Time
}

func newRig(t *testing.T, edit func(*config.Config)) *rig {
	t.Helper()
	c := &config.Config{}
	c.General.Callsign = "N0CALL"
	c.Modes.POCSAG.AuthKey = testKey
	c.Modes.POCSAG.Server = "127.0.0.1"
	c.Modes.POCSAG.Port = 1
	if edit != nil {
		edit(c)
	}
	r := &rig{clock: time.UnixMilli(0)}
	r.Handler = New(mode.Deps{
		Config: c,
		Report: func(c mode.Call) { r.mu.Lock(); r.calls = append(r.calls, c); r.mu.Unlock() },
		Logf: func(level, format string, args ...any) {
			r.mu.Lock()
			fmt.Fprintf(&r.logs, format+"\n", args...)
			r.mu.Unlock()
		},
	})
	r.now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.clock }
	return r
}

func (r *rig) advance(ms int) {
	for ; ms > 0; ms -= 5 {
		r.mu.Lock()
		r.clock = r.clock.Add(5 * time.Millisecond)
		r.mu.Unlock()
		r.Clock(5)
	}
}

func (r *rig) taken() []mode.Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.calls
	r.calls = nil
	return c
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

// The vectors come from upstream's POCSAGControl.cpp, compiled.
func TestEncodeMatchesUpstream(t *testing.T) {
	data, err := os.ReadFile("testdata/pages.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var ric uint32
		var function uint8
		var text, want string
		if _, err := fmt.Sscan(line, &ric, &function, &text, &want); err != nil {
			t.Fatal(err)
		}
		raw, _ := hex.DecodeString(text)
		m := &message{ric: ric, function: function, text: string(raw)}
		p := &page{words: encode(m), address: int(ric % frameAddresses)}
		var got []byte
		for last := false; !last; {
			var b []byte
			b, last = p.next()
			got = append(got, b...)
		}
		if hex.EncodeToString(got) != want {
			t.Errorf("RIC %d, function %d:\n got %x\nwant %s", ric, function, got, want)
		}
	}
}

func TestBCH(t *testing.T) {
	// The two constant words of the standard are valid code words themselves.
	for _, w := range []uint32{syncWord, idleWord} {
		if got := addBCHAndParity(w &^ 0x7FF); got != w {
			t.Errorf("%08X became %08X", w, got)
		}
	}
	a, b := addressWord(3, 1234567), addressWord(3, 1234575)
	if d := bits.OnesCount32(a ^ b); d < 5 {
		t.Errorf("distance %d", d)
	}
}

func TestParseMessage(t *testing.T) {
	id, m := parseMessage("#FF 6:1:12D687:3:Hello: 1:2 ")
	if id != 0 || m == nil || m.kind != 6 || m.ric != 1234567 || m.function != 3 || m.text != "Hello: 1:2 " {
		t.Fatalf("%d %+v", id, m)
	}
	if id, m = parseMessage("#0A 6:1:8:1:"); id != 0x0B || m == nil || m.function != funcAlert1 {
		t.Fatalf("tone only: %d %+v", id, m)
	}
	for _, s := range []string{"#", "#00", "#00 ", "#zz 6:1:8:3:x", "#00 6:1:8", "#00 6:1:8:3:", "#00 6:1:8:4:x",
		"#00 6:1:FFFFFF:3:x", "#00 6:1:-1:3:x", "#00 :::::", "#00 6:1:8:3:" + strings.Repeat("x", 191)} {
		if _, m := parseMessage(s); m != nil {
			t.Errorf("%q accepted: %+v", s, m)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add("#00 6:1:11A0:3:a%!Ifmmp")
	f.Add("#00 6:1:11A8:3:!")
	f.Add("4:")
	f.Fuzz(func(t *testing.T, s string) {
		parseSchedule(s)
		if s == "" {
			return
		}
		if _, m := parseMessage(s); m != nil {
			display(m)
			p := &page{words: encode(m), address: int(m.ric % frameAddresses)}
			for i, last := 0, false; !last; i++ {
				if _, last = p.next(); i > 20 {
					t.Fatal("endless page")
				}
			}
		}
	})
}

func TestDisplay(t *testing.T) {
	for want, m := range map[string]*message{
		`(6) "Hello"`:  {ric: 4512, function: 3, text: "a\x25!Ifmmp"},
		`(2-2) "News"`: {ric: 4520, function: 3, text: "\x21\x22Ofxt"},
		"a?b":          {ric: 1, function: 3, text: "a\nb"},
		"\"":           {ric: 4520, function: 3, text: "\""},
	} {
		if got := display(m); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestSlots(t *testing.T) {
	r := newRig(t, nil)
	r.setSchedule("4:2")
	r.enqueue(&message{kind: 6, ric: 8, function: 3, text: "one"})
	r.advance(2*6400 - 5)
	if r.ReadModem() != nil {
		t.Fatal("sent outside its slot")
	}
	r.advance(5)
	if f := r.ReadModem(); len(f) != frameBytes {
		t.Fatalf("no frame in its slot: %x", f)
	}
	r.advance(2000)

	// The slot has 240 code words; a page of 100 takes 18+48 or so.
	n := 0
	for i := 0; i < 10; i++ {
		r.enqueue(&message{kind: 6, ric: 8, function: 3, text: strings.Repeat("x", 100)})
	}
	for r.ReadModem() != nil {
		if !r.page0() {
			n++
		}
	}
	if n == 0 || n > 3 {
		t.Fatalf("%d long pages in the rest of a slot", n)
	}

	// Too late in the next one.
	r.advance(100000)
	for r.slotNow() != 2 {
		r.advance(5)
	}
	r.advance(6100)
	if r.ReadModem() != nil {
		t.Fatal("sent although it would not end in time")
	}

	// A new schedule is valid from slot 0.
	r.setSchedule("4:0123456789ABCDEF")
	r.advance(600)
	if r.ReadModem() != nil {
		t.Fatal("new schedule used too early")
	}
	r.advance(13 * 6400)
	if r.ReadModem() == nil {
		t.Fatal("new schedule not used")
	}
}

func (r *rig) page0() bool { r.Handler.mu.Lock(); defer r.Handler.mu.Unlock(); return r.page != nil }
func (r *rig) slotNow() int {
	r.Handler.mu.Lock()
	defer r.Handler.mu.Unlock()
	return r.slot
}

func TestTimeMessagesExpire(t *testing.T) {
	r := newRig(t, nil)
	r.setSchedule("4:5")
	r.enqueue(&message{kind: 6, ric: 8, function: 3, text: "XTIME=1200"})
	r.enqueue(&message{kind: 5, ric: 16, function: 0, text: "12 00"})
	r.enqueue(&message{kind: 6, ric: 24, function: 3, text: "news"})
	r.advance(5 * 6400)
	if r.ReadModem() == nil {
		t.Fatal("nothing sent")
	}
	if c := r.taken(); len(c) != 1 || c[0].DstID != 24 {
		t.Fatalf("%+v", c)
	}
}

func TestCallAndEnable(t *testing.T) {
	r := newRig(t, func(c *config.Config) {
		c.Modes.POCSAG.WhiteList = []uint32{8, 16}
		c.Modes.POCSAG.BlackList = []uint32{16}
	})
	r.setSchedule("4:0123456789ABCDEF")
	for _, ric := range []uint32{8, 16, 24} {
		r.enqueue(&message{kind: 6, ric: ric, function: 3, text: "hi"})
	}
	if r.ReadModem() == nil || !r.Busy() || r.ReadModem() != nil {
		t.Fatal("expected one batch")
	}
	r.advance(2000)
	c := r.taken()
	if len(c) < 2 || !c[0].Active || c[0].Callsign != "DAPNET" || c[0].DstID != 8 || c[0].Text != "hi" || c[0].FromRF ||
		c[len(c)-1].Active || c[len(c)-1].Seconds < 0.8 || r.Busy() {
		t.Fatalf("%+v", c)
	}

	r.enqueue(&message{kind: 6, ric: 8, function: 3, text: strings.Repeat("long ", 30)})
	r.enqueue(&message{kind: 6, ric: 8, function: 3, text: "kept"})
	r.ReadModem()
	r.Enable(false)
	if c = r.taken(); len(c) != 2 || c[1].Active || r.Busy() || r.ReadModem() != nil {
		t.Fatalf("not stopped: %+v", c)
	}
	r.Enable(true)
	if r.ReadModem() == nil {
		t.Fatal("waiting message lost")
	}
	if c = r.taken(); c[0].Text != "kept" {
		t.Fatalf("%+v", c)
	}
	if r.WriteModem([]byte{1, 2, 3}) || r.Link("X") == nil {
		t.Fatal("POCSAG only transmits")
	}
}

func TestQueueIsBounded(t *testing.T) {
	r := newRig(t, nil)
	for i := 0; i < 3*maxQueue; i++ {
		r.enqueue(&message{ric: uint32(i), function: 3, text: "x"})
	}
	if len(r.queue) != maxQueue || r.queue[maxQueue-1].ric != 3*maxQueue-1 {
		t.Fatal("wrong queue")
	}
}

func TestNoAuthKey(t *testing.T) {
	for _, key := range []string{"", "TOPSECRET", "a b\r\n"} {
		r := newRig(t, func(c *config.Config) { c.Modes.POCSAG.AuthKey = key })
		if err := r.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := r.Status(); s.Connected || !strings.Contains(s.Detail, "AuthKey") || r.cancel != nil {
			t.Fatalf("%+v", s)
		}
		r.Stop()
	}
}

func TestSession(t *testing.T) {
	recoverMin, loginBackoff = 10*time.Millisecond, []time.Duration{20 * time.Millisecond}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	r := newRig(t, func(c *config.Config) { c.Modes.POCSAG.Port = l.Addr().(*net.TCPAddr).Port })
	r.Start(context.Background())
	defer r.Stop()

	accept := func() (net.Conn, func(string)) {
		conn, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		br := bufio.NewReader(conn)
		expect := func(want string) {
			t.Helper()
			got := make([]byte, len(want))
			if _, err := br.Read(got[:1]); err != nil {
				t.Fatal(err)
			}
			for i := 1; i < len(got); i++ {
				b, err := br.ReadByte()
				if err != nil {
					t.Fatalf("after %q: %v", got[:i], err)
				}
				got[i] = b
			}
			if !bytes.Equal(got, []byte(want)) {
				t.Fatalf("got %q, want %q", got, want)
			}
		}
		expect("[MonsDVM v1.0 n0call " + testKey + "]\r\n")
		return conn, expect
	}

	conn, expect := accept()
	fmt.Fprintf(conn, "7:bad key %s\r\n", testKey)
	expect("+\r\n")
	waitFor(t, "refusal", func() bool { return strings.Contains(r.Status().Detail, "refused") })
	conn.Close()

	conn, expect = accept()
	fmt.Fprintf(conn, "2:0F")
	time.Sleep(20 * time.Millisecond) // one line in two segments
	fmt.Fprintf(conn, "A1\r\n3:+0\r\n4:0123456789ABCDEF\r\n")
	expect("2:0FA1:0000\r\n+\r\n+\r\n+\r\n")
	if !r.Status().Connected {
		t.Fatalf("%+v", r.Status())
	}
	fmt.Fprintf(conn, "#1F 6:1:12D687:3:Hello\r\n#20 nonsense\r\nwhat\r\n")
	expect("#20 +\r\n#21 -\r\n-\r\n")
	r.advance(5)
	if len(r.ReadModem()) != frameBytes {
		t.Fatal("message not sent")
	}
	fmt.Fprint(conn, strings.Repeat("x", 5000)) // no end of line: the connection is dropped
	conn, expect = accept()
	fmt.Fprintf(conn, "2:1\n")
	expect("2:1:0000\r\n+\r\n")
	conn.Close()
	conn, _ = accept()
	defer conn.Close()
	r.Stop()
	if s := r.Status(); s.Connected {
		t.Fatalf("%+v", s)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.Contains(r.logs.String(), testKey) {
		t.Fatal("the AuthKey was logged")
	}
}

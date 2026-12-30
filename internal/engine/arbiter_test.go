package engine

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/dmrid"
	"monsdvm/internal/mode"
	"monsdvm/internal/model"
	"monsdvm/internal/modem"
)

type fakeMode struct {
	id   mode.ID
	on   bool
	busy bool
	got  [][]byte
	out  [][]byte
}

func (f *fakeMode) ID() mode.ID                 { return f.id }
func (f *fakeMode) Start(context.Context) error { return nil }
func (f *fakeMode) Stop()                       {}
func (f *fakeMode) WriteModem(b []byte) bool    { f.got = append(f.got, b); return b[1] != 0xFF }
func (f *fakeMode) ReadModem() []byte {
	if len(f.out) == 0 {
		return nil
	}
	b := f.out[0]
	f.out = f.out[1:]
	return b
}
func (f *fakeMode) Enable(on bool)      { f.on = on }
func (f *fakeMode) Clock(uint32)        {}
func (f *fakeMode) Busy() bool          { return f.busy }
func (f *fakeMode) Link(string) error   { return nil }
func (f *fakeMode) Status() mode.Status { return mode.Status{} }

type fakeDMR struct{ busy, tx bool }

func (f *fakeDMR) Clock()       {}
func (f *fakeDMR) IsBusy() bool { return f.busy }
func (f *fakeDMR) IsTX() bool   { return f.tx }

type arbTest struct {
	t    *testing.T
	arb  *arbiter
	m    *modem.Modem
	mock *modem.MockTransport
	ysf  *fakeMode
	p25  *fakeMode
	page *fakeMode
	dmr  *fakeDMR
	now  time.Time
}

func newArbTest(t *testing.T) *arbTest {
	cfg := config.DefaultConfig()
	cfg.Modes.YSF.Enable, cfg.Modes.P25.Enable, cfg.Modes.POCSAG.Enable = true, true, true
	cfg.Normalize()
	x := &arbTest{t: t, mock: modem.NewAutoMockTransport(), now: time.Now(),
		ysf: &fakeMode{id: mode.YSF}, p25: &fakeMode{id: mode.P25}, page: &fakeMode{id: mode.POCSAG}, dmr: &fakeDMR{}}
	x.m = modem.New(cfg, x.mock)
	if err := x.m.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { x.m.Close() })
	x.arb = &arbiter{m: x.m, dmr: x.dmr, gate: &dmrGate{Modem: x.m}, rfHang: 20 * time.Second, netHang: 10 * time.Second,
		handlers: []mode.Handler{x.ysf, x.p25, x.page}, logf: func(string, string, string, ...any) {}}
	if err := x.arb.reset(); err != nil {
		t.Fatal(err)
	}
	x.run(time.Second)
	return x
}

func (x *arbTest) run(d time.Duration) {
	x.t.Helper()
	for range d / (5 * time.Millisecond) {
		x.now = x.now.Add(5 * time.Millisecond)
		if err := x.m.Clock(5); err != nil {
			x.t.Fatal(err)
		}
		x.arb.tick(x.now, 5)
	}
}

func (x *arbTest) want(id mode.ID) {
	x.t.Helper()
	if got := x.arb.current(); got != id {
		x.t.Fatalf("the modem is in %s mode, want %s", got, id)
	}
	if closed := x.arb.gate.closed.Load(); closed != (id != mode.Idle && id != mode.DMR) {
		x.t.Errorf("%s: DMR gate closed = %v", id, closed)
	}
	for _, f := range []*fakeMode{x.ysf, x.p25, x.page} {
		if want := id == mode.Idle || id == f.id; f.on != want {
			x.t.Errorf("%s: %s enabled = %v", id, f.id, f.on)
		}
	}
}

func TestArbiterRadio(t *testing.T) {
	x := newArbTest(t)
	x.want(mode.Idle)

	x.mock.InjectFrame(modem.CmdYSFData, 0xFF) // not a valid transmission
	x.run(20 * time.Millisecond)
	x.want(mode.Idle)

	x.mock.InjectFrame(modem.CmdYSFData, 1, 2)
	x.run(20 * time.Millisecond)
	x.want(mode.YSF)
	if got := x.ysf.got[1]; !slices.Equal(got, []byte{mode.TagData, 1, 2}) {
		t.Errorf("frame % X", got)
	}
	x.mock.InjectFrame(modem.CmdP25LDU, 1, 2) // another mode has to wait
	x.p25.out = [][]byte{{mode.TagData, 9}}
	x.dmr.busy = true
	x.run(5 * time.Second)
	x.want(mode.YSF)
	if len(x.p25.got) != 0 || len(x.p25.out) != 1 {
		t.Error("P25 used the modem while YSF had it")
	}
	x.dmr.busy = false
	x.p25.out = nil

	x.ysf.busy = true // a long call outlasts the hang time
	x.run(30 * time.Second)
	x.want(mode.YSF)
	x.ysf.busy = false
	x.run(50 * time.Millisecond)
	x.want(mode.Idle)
	if x.mock.Mode != modem.ModeIdle {
		t.Errorf("modem mode %d", x.mock.Mode)
	}
}

func TestArbiterNetwork(t *testing.T) {
	x := newArbTest(t)
	x.p25.out = [][]byte{{mode.TagHeader, 7}, {mode.TagData, 8}}
	x.mock.ResetWritten()
	x.run(100 * time.Millisecond)
	x.want(mode.P25)
	var sent [][]byte
	for _, f := range x.mock.WrittenFrames() {
		if f[2] == modem.CmdSetMode || f[2] == modem.CmdP25Header || f[2] == modem.CmdP25LDU {
			sent = append(sent, f)
		}
	}
	want := [][]byte{{0xE0, 4, modem.CmdSetMode, modem.ModeP25}, {0xE0, 4, modem.CmdP25Header, 7}, {0xE0, 4, modem.CmdP25LDU, 8}}
	if !slices.EqualFunc(sent, want, slices.Equal[[]byte]) {
		t.Errorf("sent % X", sent)
	}
	x.run(9 * time.Second)
	x.want(mode.P25)
	x.mock.TX = true // still transmitting
	x.run(3 * time.Second)
	x.want(mode.P25)
	x.mock.TX = false
	x.run(time.Second)
	x.want(mode.Idle)
}

func TestArbiterDMRAndPaging(t *testing.T) {
	x := newArbTest(t)
	x.dmr.tx = true
	x.run(time.Second)
	x.want(mode.DMR)
	x.ysf.out = [][]byte{{mode.TagData, 1}}
	x.dmr.busy = true
	x.run(time.Second)
	x.want(mode.DMR)
	x.ysf.out = nil
	x.dmr.tx, x.dmr.busy = false, false
	x.run(21 * time.Second)
	x.want(mode.Idle)

	x.page.out = [][]byte{{1, 2, 3}}
	x.run(time.Second)
	x.want(mode.POCSAG)
	x.run(35 * time.Second) // the mock has no room for it, so it never leaves
	x.want(mode.Idle)
	x.arb.missing = map[mode.ID]bool{mode.POCSAG: true}
	x.page.out = [][]byte{{1, 2, 3}}
	x.run(time.Second)
	x.want(mode.Idle)

	x.arb.dmr = nil // DMR switched off
	if err := x.arb.reset(); err != nil || !x.arb.gate.closed.Load() {
		t.Error("DMR may use the modem although it is off", err)
	}
}

func TestCallLog(t *testing.T) {
	ids := dmrid.NewLookup("")
	if err := ids.LoadReader(testIDs()); err != nil {
		t.Fatal(err)
	}
	l := newCallLog(model.NewEventBus(), ids, dmrid.NewLookup(""), 1)
	start := time.Now()
	c := mode.Call{Mode: mode.YSF, Active: true, Started: start, Callsign: "W1AW-RPT  ", Dst: "ALL", Network: "US-TEST"}
	l.add(c)
	c.Text = "hello"
	l.add(c)
	slots := [2]model.SlotActivity{{Slot: 1}, {Slot: 2, Active: true}}
	old := []model.LastHeardEntry{{ID: 5, Slot: 2, Timestamp: start.Add(time.Second)}, {ID: 4, Slot: 1, Timestamp: start.Add(-time.Second)}}
	heard := l.apply(&slots, old)
	if s := slots[0]; !s.Active || s.Mode != "YSF" || s.SrcName != "Hiram" || s.SrcCallsign != "W1AW-RPT" || s.DstText != "ALL" || s.TalkerAlias != "hello" {
		t.Errorf("card: %+v", s)
	}
	if len(heard) != 3 || heard[0].ID != 5 || heard[1].Mode != "YSF" || heard[2].ID != 4 {
		t.Errorf("heard: %+v", heard)
	}
	c.Active, c.Seconds = false, 3
	l.add(c)
	slots[0] = model.SlotActivity{Slot: 1}
	if heard = l.apply(&slots, nil); len(heard) != 1 || heard[0].Active || heard[0].DurationSec != 3 || slots[0].Active {
		t.Errorf("after the end: %+v %+v", heard, slots[0])
	}

	page := mode.Call{Mode: mode.POCSAG, Active: true, Started: start.Add(time.Minute), Callsign: "DAPNET", DstID: 1234, Text: "secret"}
	l.add(page)
	if l.cur.TalkerAlias != "" {
		t.Error("a pager message is on the public page")
	}
	page.Active = false
	l.add(page)
	if p := l.sentPages(); len(p) != 1 || p[0].Text != "secret" || p[0].RIC != 1234 || len(l.apply(&slots, nil)) != 1 {
		t.Errorf("pages: %+v", p)
	}
}

func testIDs() io.Reader {
	return strings.NewReader("1234567,W1AW,Hiram,,Newington,Connecticut,United States\n")
}

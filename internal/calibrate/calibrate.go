// Package calibrate finds the receive and transmit offsets of a hotspot board
// together with a DMR radio.
//
// The radio transmits, the hotspot moves its receiver up and down until the error
// rate rises, and the receive offset is the middle. The transmit offset is the
// same: in simplex a board receives and transmits with one radio chip and one
// clock, so both are off by the same amount (measured between two hotspots: within
// 50 Hz). It cannot be measured with a radio, since radios follow the hotspot by
// more than 2 kHz; a tone only confirms that the radio hears it.
//
// All this is done in simplex, also with a duplex board: on a duplex channel a
// radio needs the hotspot's signal to go on transmitting, and that is cut off
// each time the board gets another offset. The user therefore sets the radio to
// simplex on the hotspot's transmit frequency ("talkaround"). In duplex, the board
// receives with its second radio chip, so the result is checked on the normal
// channel at the end.
//
// The idea of measuring the error rate while the offset changes is from MMDVMCal;
// no code of it is used.
package calibrate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/dmr"
	"monsdvm/internal/model"
	"monsdvm/internal/modem"
)

// State is what the session is doing, or what it waits for.
type State string

const (
	Starting State = "starting"
	Channel  State = "channel" // duplex board: set the radio to simplex
	Key      State = "key"     // hold the talk button
	RX       State = "rx"      // measuring, keep holding
	Release  State = "release" // let go of the talk button
	TXReady  State = "tx_ready"
	TXFind   State = "tx_find" // is the tone heard?
	Check    State = "check"   // transmit on the normal, duplex channel
	Result   State = "result"
	Failed   State = "failed"
)

// Action is what the user answers.
type Action string

const (
	Next Action = "next" // the user is ready
	Yes  Action = "yes"  // tone heard
	No   Action = "no"   // tone not heard, or the radio does not get through
	Skip Action = "skip" // do not calibrate transmitting, or do not check
)

var allowed = map[State][]Action{
	Channel: {Next},
	TXReady: {Next, Skip},
	TXFind:  {Yes, No, Skip},
	Check:   {No, Skip},
}

const (
	step     = 100 // Hz
	fineStep = 50  // about the smallest step of the radio chip (56 Hz at 14.7456 MHz)
	maxShift = 2500
	maxBER   = 3.0  // percent; the edges of the usable range
	lostBER  = 10.0 // counts as this if nothing is received

	sampleFrames = 12 // voice bursts of 60 ms, two superframes
	syncWait     = 900 * time.Millisecond
	checkFrames  = 24
	burstFrames  = 24 // of the tone
	frameTime    = 60 * time.Millisecond

	keyTimeout    = 3 * time.Minute
	answerTimeout = 5 * time.Minute
	// watchTimeout ends the session when the web page is gone, so that the
	// hotspot never transmits unattended.
	watchTimeout = 30 * time.Second
)

// hops are tried in turn while no radio is heard, or no tone.
var hops = []int{0, 400, -400, 800, -800, 1200, -1200, 1600, -1600, 2000, -2000}

// Point is the error rate at an offset.
type Point struct {
	Offset int     `json:"offset"`
	BER    float64 `json:"ber"` // percent
	Lost   bool    `json:"lost,omitempty"`
}

func (p Point) value() float64 {
	if p.Lost {
		return lostBER
	}
	return min(p.BER, lostBER)
}

// Status is shown on the web page.
type Status struct {
	State    State   `json:"state"`
	Running  bool    `json:"running"`
	RXOffset int     `json:"rx_offset"` // before
	TXOffset int     `json:"tx_offset"`
	NewRX    int     `json:"new_rx"`
	NewTX    int     `json:"new_tx"`
	RXDone   bool    `json:"rx_done"`
	TXDone   bool    `json:"tx_done"`
	Testing  int     `json:"testing"`          // the offset in use
	Points   []Point `json:"points,omitempty"` // of the receive offset
	BER      float64 `json:"ber"`              // with the new receive offset
	Again    bool    `json:"again,omitempty"`  // the radio stopped too early
	Call     string  `json:"call,omitempty"`   // where the radio transmits
	// Of a duplex board.
	Duplex    bool    `json:"duplex,omitempty"`
	Frequency uint32  `json:"frequency"`       // on which the radio must send and receive
	ColorCode uint8   `json:"color_code"`      //
	Check     string  `json:"check,omitempty"` // CheckOK, CheckPoor, CheckFailed; empty if skipped
	CheckBER  float64 `json:"check_ber"`       // on the normal channel
	Error     string  `json:"error,omitempty"`
}

// Results of the check on the normal channel of a duplex hotspot.
const (
	CheckOK     = "ok"
	CheckPoor   = "poor"   // high error rate
	CheckFailed = "failed" // the radio did not get through
)

// Call is what the radio sent; the tone goes back the same way, since the radio
// is sure to play that.
type Call struct {
	Slot         uint8
	SrcID, DstID uint32
	FLCO         model.FLCO
}

// Session is one calibration.
type Session struct {
	cfg    *config.Config // in simplex
	normal *config.Config // of a duplex board
	m      *modem.Modem

	now   func() time.Time
	sleep func(time.Duration)

	mu     sync.Mutex
	st     Status
	action Action
	seen   time.Time // when the web page asked last
	cancel context.CancelFunc
	ctx    context.Context

	// Only Run's goroutine uses the rest.
	ctrl   *dmr.Controller
	last   time.Time
	call   Call
	fec    dmr.AMBEFEC
	synced bool
	bursts int
	errs   uint
	voice  time.Time // of the last voice burst
	heard  bool      // call data received
	home   int       // a receive offset that worked
}

// New prepares a session. transport is nil for the serial port in cfg.
func New(cfg *config.Config, transport modem.Transport) *Session {
	c := *cfg
	c.Modes = config.ModesConfig{} // other modes would take part of the time
	c.DMR.Enable = true
	c.DMR.Slot1, c.DMR.Slot2 = cfg.General.Duplex, true
	c.DMR.Jitter = 0
	c.DMR.CallHang, c.DMR.TXHang = 1, 3
	c.DMR.EmbeddedLCOnly = true
	c.DMR.OVCM = 0
	s := &Session{cfg: &c, now: time.Now, sleep: time.Sleep}
	if c.General.Duplex {
		normal := c
		s.normal = &normal
		c.General.Duplex, c.DMR.Slot1 = false, false
		c.Info.RXFrequency = c.Info.TXFrequency
	}
	s.m = modem.New(&c, transport)
	s.st = Status{Duplex: s.normal != nil, Frequency: c.Info.TXFrequency, ColorCode: c.DMR.ColorCode, State: Starting, Running: true, RXOffset: c.Modem.RXOffset, TXOffset: c.Modem.TXOffset,
		NewRX: c.Modem.RXOffset, NewTX: c.Modem.TXOffset}
	s.home = c.Modem.RXOffset
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

// Status is for the web page; asking keeps the session alive.
func (s *Session) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = s.now()
	st := s.st
	st.Points = append([]Point(nil), st.Points...)
	return st
}

// ErrTooLate is returned for an answer to a question that is no longer asked.
var ErrTooLate = errors.New("the calibration is already at another step")

// Answer passes on what the user pressed while the page showed state.
func (s *Session) Answer(state State, a Action) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.State != state || s.action != "" {
		return ErrTooLate
	}
	for _, ok := range allowed[state] {
		if a == ok {
			s.action = a
			return nil
		}
	}
	return errors.New("unknown answer")
}

func (s *Session) state() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.State
}

// Demo makes a session with the simulated board, whose radio is keyed whenever
// it should be.
func Demo(cfg *config.Config) *Session {
	sim := NewSim(cfg.Info.RXFrequency, cfg.Info.TXFrequency, 350, 350)
	s := New(cfg, sim)
	sim.Color, sim.ID = cfg.DMR.ColorCode, demoID(cfg)
	sim.Keyed = func() bool { st := s.state(); return st == Key || st == RX || st == Check }
	sim.Direct = func() bool { return s.state() != Check }
	return s
}

// Cancel ends the session. Run returns soon after.
func (s *Session) Cancel() { s.cancel() }

func (s *Session) update(fn func(*Status)) {
	s.mu.Lock()
	fn(&s.st)
	s.mu.Unlock()
}

func (s *Session) enter(state State) {
	s.mu.Lock()
	s.st.State = state
	s.action = ""
	s.mu.Unlock()
}

func (s *Session) take() Action {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.action
	s.action = ""
	return a
}

// errSkip leaves the transmit offset as it was.
var errSkip = errors.New("skipped")

// Run does the calibration and closes the modem. The result stays available from
// Status.
func (s *Session) Run() error {
	defer s.cancel()
	s.mu.Lock()
	s.seen = s.now()
	s.mu.Unlock()
	s.last = s.now()

	err := s.run()
	s.ctrl = nil
	for i := 0; i < 600 && s.m.HasTX() && !s.m.DMRSent(); i++ { // also if canceled
		s.sleep(5 * time.Millisecond)
		if s.m.Clock(5) != nil {
			break
		}
	}
	_ = s.m.WriteDMRStart(false)
	_ = s.m.Close()
	s.mu.Lock()
	s.st.Running = false
	if err != nil {
		s.st.State, s.st.Error = Failed, err.Error()
		if errors.Is(err, context.Canceled) {
			s.st.Error = "Calibration was canceled."
		}
	} else {
		s.st.State = Result
	}
	s.mu.Unlock()
	return err
}

func (s *Session) run() error {
	if err := s.m.Open(); err != nil {
		return fmt.Errorf("the modem does not answer: %w", err)
	}
	if !s.m.HasOffsets() {
		return errors.New("this board has no radio of its own, so it has no offsets; adjust the radio connected to it")
	}
	if s.normal != nil {
		s.enter(Channel)
		if _, err := s.answer(); err != nil {
			return err
		}
	}
	if err := s.receive(); err != nil {
		return err
	}
	if err := s.transmit(); err != nil && !errors.Is(err, errSkip) {
		return err
	}
	if s.normal != nil {
		return s.check()
	}
	return nil
}

// answer waits for the user.
func (s *Session) answer() (Action, error) {
	var a Action
	ok, err := s.wait(answerTimeout, func() bool { a = s.take(); return a != "" })
	if err == nil && !ok {
		err = errors.New("nobody answered")
	}
	return a, err
}

// check listens on the normal channel with the new offsets, so that a duplex
// hotspot that would no longer hear the radio is noticed before saving.
func (s *Session) check() error {
	st := s.Status()
	if err := s.tune(s.normal, st.NewRX, st.NewTX, true); err != nil {
		return err
	}
	s.enter(Check)
	var a Action
	ok, err := s.wait(answerTimeout, func() bool {
		a = s.take()
		return a != "" || s.bursts >= checkFrames
	})
	switch {
	case err != nil:
		return err
	case a == Skip:
		return nil
	case !ok || a == No:
		s.update(func(st *Status) { st.Check = CheckFailed })
		return nil
	}
	ber := s.ber()
	s.update(func(st *Status) {
		if st.Check, st.CheckBER = CheckOK, ber; ber > maxBER {
			st.Check = CheckPoor
		}
	})
	return s.released() // otherwise the rest of the call would go to the networks
}

// tick runs the modem for a moment.
func (s *Session) tick() error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.sleep(5 * time.Millisecond)
	now := s.now()
	s.mu.Lock()
	gone := now.Sub(s.seen) > watchTimeout
	s.mu.Unlock()
	if gone {
		return errors.New("the web page was closed")
	}
	ms := min(max(now.Sub(s.last).Milliseconds(), 1), 100)
	s.last = now
	if err := s.m.Clock(uint32(ms)); err != nil {
		return fmt.Errorf("lost contact with the modem: %w", err)
	}
	if s.ctrl != nil {
		s.ctrl.Tick()
		return nil
	}
	t := tap{s.m, s}
	for {
		_, ok1 := t.ReadDMRData1()
		_, ok2 := t.ReadDMRData2()
		if !ok1 && !ok2 {
			return nil
		}
	}
}

// wait runs the modem until done returns true, or for d.
func (s *Session) wait(d time.Duration, done func() bool) (bool, error) {
	for end := s.now().Add(d); s.now().Before(end); {
		if err := s.tick(); err != nil {
			return false, err
		}
		if done != nil && done() {
			return true, nil
		}
	}
	return false, nil
}

// tap shows the session what the modem receives.
type tap struct {
	*modem.Modem
	s *Session
}

func (t tap) ReadDMRData1() ([]byte, bool) { return t.s.note(t.Modem.ReadDMRData1()) }
func (t tap) ReadDMRData2() ([]byte, bool) { return t.s.note(t.Modem.ReadDMRData2()) }

func (s *Session) note(f []byte, ok bool) ([]byte, bool) {
	if !ok || len(f) < 35 || f[1]&(modem.DMRSyncData|modem.DMRIdleRX) != 0 {
		return f, ok
	}
	s.voice = s.now()
	// After retuning, the first bursts may be out of step until the next sync.
	if s.synced = s.synced || f[1]&modem.DMRSyncAudio != 0; s.synced {
		var b [33]byte
		copy(b[:], f[2:])
		s.errs += s.fec.RegenerateDMR(b[:])
		s.bursts++
	}
	return f, ok
}

func (s *Session) resetCount() { s.synced, s.bursts, s.errs = false, 0, 0 }

func (s *Session) ber() float64 { return float64(s.errs) * 100 / float64(141*max(s.bursts, 1)) }

func (s *Session) silent() bool { return s.now().Sub(s.voice) > 800*time.Millisecond }

// tune sets the offsets. withCalls handles calls, as in normal operation.
func (s *Session) tune(cfg *config.Config, rx, tx int, withCalls bool) error {
	s.ctrl = nil
	if err := s.drain(); err != nil {
		return err
	}
	if s.m.HasTX() {
		_ = s.m.WriteDMRStart(false)
		if _, err := s.wait(400*time.Millisecond, func() bool { return !s.m.HasTX() }); err != nil {
			return err
		}
	}
	c := *cfg
	c.Modem.RXOffset, c.Modem.TXOffset = rx, tx
	var err error
	for range 3 { // an answer can get lost between received data
		if err = s.m.Retune(&c); err == nil {
			err = s.m.SetMode(modem.ModeDMR)
			break
		}
	}
	if err != nil {
		return err
	}
	s.resetCount()
	if withCalls {
		s.ctrl = dmr.NewController(&c, tap{s.m, s}, nil, nil, nil, func(f *model.DMRFrame) {
			if f.DstID != 0 && f.SrcID != 0 && (f.DataType == model.DTVoice || f.DataType == model.DTVoiceSync) {
				s.call = Call{f.SlotNo, f.SrcID, f.DstID, f.FLCO}
				s.heard = true
			}
		})
	}
	return nil
}

// drain waits until the board has sent what it got. The rest would stay in its
// buffer, be sent at the next offset and in the end block the transmitter.
func (s *Session) drain() error {
	if !s.m.HasTX() {
		return nil
	}
	_, err := s.wait(3*time.Second, s.m.DMRSent)
	return err
}

// listen waits until a radio transmits, first at home, then also elsewhere.
func (s *Session) listen(again bool) error {
	s.enter(Key)
	s.update(func(st *Status) { st.Again = again })
	s.heard = false
	end := s.now().Add(keyTimeout)
	base := s.home
	for i := 0; s.now().Before(end); i++ {
		off, dwell := base+hops[i%len(hops)], 3*time.Second
		if i%len(hops) == 0 {
			dwell = 10 * time.Second
		}
		if err := s.tune(s.cfg, off, s.cfg.Modem.TXOffset, true); err != nil {
			return err
		}
		s.update(func(st *Status) { st.Testing = off })
		found, err := s.wait(dwell, func() bool { return s.heard })
		if err == nil && !found && !s.silent() {
			found, err = s.wait(2*time.Second, func() bool { return s.heard })
		}
		if err != nil {
			return err
		}
		if found {
			s.home = off
			s.update(func(st *Status) {
				kind := "TG"
				if s.call.FLCO != model.FLCOGroup {
					kind = "private call to"
				}
				st.Call = fmt.Sprintf("%s %d", kind, s.call.DstID)
				st.Again = false
			})
			s.enter(RX)
			return nil
		}
	}
	where := "the hotspot's frequency"
	if s.normal != nil {
		where = fmt.Sprintf("simplex (talkaround) on %.4f MHz", float64(s.cfg.Info.TXFrequency)/1e6)
	}
	return fmt.Errorf("no signal from a radio. Check that it is set to %s and to color code %d, and use low power about 2 meters away", where, s.cfg.DMR.ColorCode)
}

// sample measures at an offset while the radio transmits.
func (s *Session) sample(off int) (Point, error) {
	if err := s.tune(s.cfg, off, s.cfg.Modem.TXOffset, false); err != nil {
		return Point{}, err
	}
	s.update(func(st *Status) { st.Testing = off })
	if _, err := s.wait(syncWait, func() bool { return s.synced }); err != nil {
		return Point{}, err
	}
	if s.synced {
		if _, err := s.wait(syncWait, func() bool { return s.bursts >= sampleFrames }); err != nil {
			return Point{}, err
		}
	}
	return Point{Offset: off, BER: s.ber(), Lost: s.bursts < sampleFrames/2}, nil
}

// measure is sample, but it tells apart a radio that cannot be heard and one
// that stopped transmitting.
func (s *Session) measure(off int) (Point, error) {
	for {
		p, err := s.sample(off)
		if err == nil && p.value() > maxBER { // perhaps only a disturbance
			var q Point
			if q, err = s.sample(off); q.value() < p.value() {
				p = q
			}
		}
		if err != nil {
			return p, err
		}
		if !p.Lost {
			return p, nil
		}
		check, err := s.sample(s.home)
		if err != nil {
			return p, err
		}
		if !check.Lost {
			return p, nil
		}
		if err := s.listen(true); err != nil {
			return p, err
		}
	}
}

func (s *Session) released() error {
	s.enter(Release)
	ok, err := s.wait(2*time.Minute, s.silent)
	if err == nil && !ok {
		err = errors.New("the radio did not stop transmitting")
	}
	return err
}

func (s *Session) receive() error {
	if err := s.listen(false); err != nil {
		return err
	}
	measure := func(off int) (Point, error) {
		p, err := s.measure(off)
		if err == nil {
			s.update(func(st *Status) { st.Points = append(st.Points, p) })
		}
		return p, err
	}
	center, err := measure(s.home)
	if err != nil {
		return err
	}
	// Start from an offset that works well.
	for i := 1; i < len(hops) && center.value() > maxBER; i++ {
		p, err := measure(s.home + hops[i]/2)
		if err != nil {
			return err
		}
		if p.value() < center.value() {
			center = p
		}
	}
	if center.value() > maxBER {
		return errors.New("the error rate is high at every offset. Use low power, about 2 meters away from the hotspot, and check its antenna")
	}
	s.home = center.Offset
	edge := func(dir int) (float64, error) {
		prev := center
		for {
			off := prev.Offset + dir*step
			if off-center.Offset > maxShift || center.Offset-off > maxShift {
				return 0, errors.New("the error rate stays the same at every offset; this modem firmware does not seem to use the offsets")
			}
			p, err := measure(off)
			if err != nil {
				return 0, err
			}
			if p.value() > maxBER {
				part := (maxBER - prev.value()) / (p.value() - prev.value())
				return float64(prev.Offset) + float64(dir*step)*part, nil
			}
			prev = p
		}
	}
	// Near its edge a signal is there one moment and gone the next, so a single
	// row of measurements ends too early or too late by up to 100 Hz. Therefore
	// each edge is measured again in small steps, until two in a row are bad.
	fine := func(dir int) (float64, error) {
		around, err := edge(dir)
		if err != nil {
			return 0, err
		}
		off := int(math.Round(around/fineStep))*fineStep - dir*2*fineStep
		good, err := measure(off)
		for err == nil && good.value() > maxBER && (off-center.Offset)*dir > 0 {
			off -= dir * fineStep
			good, err = measure(off)
		}
		if err != nil {
			return 0, err
		}
		if good.value() > maxBER {
			good = center
		}
		var bad []Point
		for len(bad) < 2 {
			if off += dir * fineStep; off-center.Offset > maxShift || center.Offset-off > maxShift {
				break
			}
			p, err := measure(off)
			if err != nil {
				return 0, err
			}
			if p.value() > maxBER {
				bad = append(bad, p)
			} else {
				good, bad = p, nil
			}
		}
		return float64(good.Offset) + float64(dir*fineStep)/2, nil
	}
	hi, err := fine(1)
	if err != nil {
		return err
	}
	lo, err := fine(-1)
	if err != nil {
		return err
	}
	rx := middle(lo, hi)
	ber := center.BER
	p, err := s.sample(rx)
	if err != nil {
		return err
	}
	if !p.Lost {
		ber = p.BER
	}
	s.home = rx
	s.update(func(st *Status) { st.NewRX, st.RXDone, st.BER, st.Testing = rx, true, ber, rx })
	return s.released()
}

func middle(a, b float64) int { return int(math.Round((a+b)/20)) * 10 }

// play sends the tone once and returns early if the user answers.
func (s *Session) play(off int) (Action, error) {
	if err := s.tune(s.cfg, s.home, off, true); err != nil {
		return "", err
	}
	s.update(func(st *Status) { st.Testing = off })
	stream := uint32(s.now().UnixNano()) | 1
	start := s.now()
	sent := 0
	var a Action
	_, err := s.wait((burstFrames+6)*frameTime, func() bool {
		for due := int(s.now().Sub(start) / frameTime); sent <= min(due, burstFrames); sent++ {
			s.ctrl.WriteNetFrame(toneFrame(s.call, stream, sent))
		}
		if sent == burstFrames+1 {
			f := toneFrame(s.call, stream, sent)
			f.DataType = model.DTTerminatorWithLC
			s.ctrl.WriteNetFrame(f)
			sent++
		}
		a = s.take()
		return a != ""
	})
	if a == Skip && err == nil {
		err = errSkip
	}
	return a, err
}

func (s *Session) transmit() error {
	s.enter(TXReady)
	if a, err := s.answer(); err != nil {
		return err
	} else if a == Skip {
		return errSkip
	}

	// A radio may ignore calls from its own number.
	own := s.cfg.DMR.ID
	for own > 0xFFFFFF || own > 9999999 {
		own /= 10
	}
	if s.call.FLCO != model.FLCOGroup {
		s.call.DstID = s.call.SrcID
	}
	if own == 0 || own == s.call.SrcID {
		own = 9990
	}
	s.call.SrcID = own

	s.enter(TXFind)
	end := s.now().Add(answerTimeout)
	for i := 0; i < len(hops); {
		if s.now().After(end) {
			return errors.New("nobody answered")
		}
		off := s.home + hops[i]
		a, err := s.play(off)
		if err != nil {
			return err
		}
		switch a {
		case Yes:
			s.update(func(st *Status) { st.NewTX, st.TXDone, st.Testing = off, true, off })
			return nil
		case No:
			i++
		}
	}
	return errors.New("the radio does not play the tone. Set its volume up and its squelch open, and check that its receive frequency is the hotspot's transmit frequency")
}

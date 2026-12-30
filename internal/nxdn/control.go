// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   NXDNControl.cpp, NXDNControl.h
//
// Copyright (C) 2015-2021,2023,2025,2026 Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 only.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

// Package nxdn is the NXDN mode (4800 bit/s): what MMDVMHost and NXDNGateway do
// together, without the UDP connection between them.
package nxdn

import (
	"context"
	"sync"
	"time"

	"monsdvm/internal/mode"
)

const (
	frameTime   = 80   // ms
	jitterSlots = 4    // frames buffered before a network call is sent, 320 ms
	netWatchdog = 1500 // ms without a network frame that end the call
	maxQueue    = 97   // frames, as many as upstream's 5000 byte buffers hold
	reportEvery = 12   // frames, about a second
)

type state uint8

const (
	stIdle state = iota // "listening" for the radio side
	stAudio
	stData
	stRejected
)

// frame is what the modem gets: tag, control byte, 48 bytes from the air.
type frame [frameLen]byte

// netFrame is an NXDN frame without its channel coding, as it is on the network:
//
//	voice: LICH, SACCH (4 bytes), two halves of 14 bytes: 98 voice bits or a FACCH1
//	data:  LICH, UDCH (RAN, 22 bytes, CRC)
type netFrame [33]byte

// timer counts milliseconds. As upstream's CTimer, it does nothing if limit is 0.
type timer struct {
	limit, t uint32
}

func (t *timer) start() {
	if t.limit > 0 {
		t.t = 1
	}
}
func (t *timer) stop() { t.t = 0 }
func (t *timer) clock(ms uint32) {
	if t.t > 0 {
		t.t += ms
	}
}
func (t *timer) expired() bool { return t.t > 0 && t.t >= t.limit }

// Handler is the NXDN mode.
type Handler struct {
	d        mode.Deps
	gw       *gateway
	ran      byte
	id       uint16
	selfOnly bool
	duplex   bool

	mu      sync.Mutex
	enabled bool
	queue   []frame // to the modem
	reports []mode.Call

	rfState    state
	rfTimer    timer
	rfTimedOut bool
	rfLICH     lich
	rfL3       layer3
	rfMask     byte
	rfFrames   int
	rfErrs     int
	rfBits     int
	rssi       int
	rssiSum    int
	rssiCount  int
	rfCall     mode.Call

	netState   state
	netGen     uint32
	netTimer   timer
	watchdog   timer
	netL3      layer3
	netMask    byte
	netFrames  int
	netLost    int // frames that were missing when it was time to send them
	netGap     int // the same, but the call may as well be over
	netCall    mode.Call
	jitter     []frame
	playout    uint32
	buffering  bool
	endPending bool
	last       frame // sent again when the next one is late
	lastValid  bool
}

var _ mode.Handler = (*Handler)(nil)

// New makes the NXDN mode from the settings.
func New(d mode.Deps) *Handler {
	c := &d.Config.Modes.NXDN
	timeout := uint32(max(d.Config.General.Timeout, 0)) * 1000
	h := &Handler{
		d:        d,
		gw:       newGateway(d),
		ran:      c.RAN & 0x3F,
		id:       c.ID,
		selfOnly: c.SelfOnly,
		duplex:   d.Config.General.Duplex,
		enabled:  true,
		rfTimer:  timer{limit: timeout},
		netTimer: timer{limit: timeout},
		watchdog: timer{limit: netWatchdog},
	}
	if h.selfOnly && h.id == 0 {
		h.selfOnly = false
		d.Logf("WARN", "NXDN: no ID is set, so \"only my own ID\" has no effect")
	}
	return h
}

func (h *Handler) ID() mode.ID { return mode.NXDN }

func (h *Handler) Start(ctx context.Context) error {
	h.gw.start(ctx)
	return nil
}

func (h *Handler) Stop() {
	h.mu.Lock()
	h.reset()
	h.unlock()
	h.gw.stop()
}

func (h *Handler) Link(target string) error { return h.gw.link(target) }
func (h *Handler) Status() mode.Status      { return h.gw.getStatus() }

func (h *Handler) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rfState != stIdle || h.netState != stIdle
}

func (h *Handler) Enable(on bool) {
	h.mu.Lock()
	defer h.unlock()
	if !on && h.enabled {
		h.reset()
	}
	h.enabled = on
}

// reset ends all calls and empties the queues.
func (h *Handler) reset() {
	h.endRF(h.rfState == stAudio)
	h.endNet()
	h.queue = nil
}

func (h *Handler) ReadModem() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.queue) == 0 {
		return nil
	}
	f := h.queue[0]
	h.queue = h.queue[1:]
	return f[:]
}

// unlock releases h.mu and then sends the reports, so that the receiver may call
// the handler.
func (h *Handler) unlock() {
	r := h.reports
	h.reports = nil
	h.mu.Unlock()
	for _, c := range r {
		h.d.Report(c)
	}
}

func (h *Handler) direction() byte {
	if h.duplex {
		return dirOutbound
	}
	return dirInbound
}

// headerFrame makes a frame that starts or ends a voice call.
func (h *Handler) headerFrame(f *facch1, tag byte) *frame {
	out := &frame{tag}
	p := out[2:]
	addSync(p)
	newLICH(uscSACCHNS, stealFACCH, h.direction()).encode(p)
	s := idleSACCH(h.ran)
	s.encode(p)
	f.encode(p, facch1Start)
	f.encode(p, facch2Start)
	scrambler(p)
	return out
}

// headerNet makes the same for the network.
func (h *Handler) headerNet(f *facch1) *netFrame {
	n := &netFrame{byte(newLICH(uscSACCHNS, stealFACCH, dirInbound))}
	s := idleSACCH(h.ran)
	s.raw(n[1:])
	f.raw(n[5:])
	f.raw(n[19:])
	return n
}

func newCall(l *layer3, fromRF bool) mode.Call {
	return mode.Call{
		Mode: mode.NXDN, FromRF: fromRF, Active: true, Started: time.Now(),
		SrcID: uint32(l.src()), DstID: uint32(l.dst()), Private: l.private(),
	}
}

func groupText(private bool) string {
	if private {
		return ""
	}
	return "TG "
}

// ---------------------------------------------------------------------------
// From the radio
// ---------------------------------------------------------------------------

func (h *Handler) WriteModem(data []byte) bool {
	h.mu.Lock()
	defer h.unlock()

	if !h.enabled || len(data) == 0 {
		return false
	}
	if data[0] == mode.TagLost {
		h.endRF(h.rfState == stAudio)
		return false
	}
	if len(data) < frameLen {
		return false
	}
	if len(data) >= frameLen+2 {
		h.rssi = h.d.RSSI(uint16(data[50])<<8 | uint16(data[51]))
		h.rssiSum += h.rssi
		h.rssiCount++
	}

	var f frame
	copy(f[2:], data[2:])
	scrambler(f[2:])

	// A damaged LICH is replaced by the last good one.
	if l, ok := decodeLICH(f[2:]); ok {
		h.rfLICH = l
	}
	// This is a repeater, not a radio.
	if h.rfLICH.direction() == dirOutbound {
		return false
	}
	if h.rfLICH.usc() == uscUDCH {
		return h.rfData(&f)
	}
	return h.rfVoice(&f)
}

// rejected reports whether a station may not use this hotspot.
func (h *Handler) rejected(l *layer3) bool {
	if !h.selfOnly || l.src() == h.id {
		return false
	}
	h.d.Logf("INFO", "NXDN: ignored ID %d, only %d is allowed", l.src(), h.id)
	return true
}

func (h *Handler) rfVoice(f *frame) bool {
	p := f[2:]
	option := h.rfLICH.option()

	var s sacch
	validSACCH := s.decode(p)
	if validSACCH {
		if ran := s.ran(); ran != h.ran && ran != 0 {
			return false
		}
	} else if h.rfState == stIdle {
		return false
	}

	if h.rfLICH.usc() == uscSACCHNS {
		return h.rfHeader(p)
	}
	if h.rfState == stIdle && !h.rfLateEntry(p, &s, option) {
		return h.rfState == stRejected
	}
	if h.rfState != stAudio {
		return true
	}

	n := &netFrame{byte(newLICH(uscSACCHSS, option, dirInbound))}
	addSync(p)
	newLICH(uscSACCHSS, option, h.direction()).encode(p)
	if validSACCH {
		s.setRAN(h.ran)
		s.encode(p)
	}
	s.raw(n[1:])

	for half := 0; half < 2; half++ {
		bit, air, net := facch1Start+144*half, audioStart+18*half, 5+14*half
		if option == stealFACCH || option == stealFACCH11 && half == 0 || option == stealFACCH12 && half == 1 {
			var fa facch1
			if fa.decode(p, bit) {
				fa.encode(p, bit)
			}
			fa.raw(n[net:])
			continue
		}
		h.rfErrs += regenerateAMBE(p[air:]) + regenerateAMBE(p[air+9:])
		h.rfBits += 94
		audioToNet(p[air:], n[net:])
	}

	f[0] = mode.TagData
	scrambler(p)
	h.toNetwork(n)
	h.repeat(f)

	h.rfFrames++
	if h.rfFrames%reportEvery == 0 {
		h.reportRF(true)
	}
	return true
}

// rfHeader handles a frame with the start or the end of a call.
func (h *Handler) rfHeader(p []byte) bool {
	var fa facch1
	if !fa.decode(p, facch1Start) && !fa.decode(p, facch2Start) {
		return false
	}
	var l3 layer3
	copy(l3[:10], fa[:10])

	switch l3.typ() {
	case msgTXRel:
		if h.rfState != stAudio {
			h.endRF(false)
			return false
		}
		h.rfL3 = l3
		h.toNetwork(h.headerNet(&fa))
		h.repeat(h.headerFrame(&fa, mode.TagEOT))
		h.rfFrames++
		h.endRF(false)
	case msgVCall:
		if h.rfState == stRejected {
			return true
		}
		if h.rfState == stIdle && h.rejected(&l3) {
			h.rfState = stRejected
			return true
		}
		// Some radios send the header more than once.
		again := h.rfState == stAudio && l3.src() == h.rfL3.src() && l3.dst() == h.rfL3.dst()
		if !again {
			if h.rfState == stAudio {
				h.reportRF(false)
			}
			h.rfL3 = l3
			h.startRF("call")
		}
		h.toNetwork(h.headerNet(&fa))
		h.repeat(h.headerFrame(&fa, mode.TagData))
	default:
		return false
	}
	return true
}

// rfLateEntry looks for the start of a call in frames that carry voice, for when
// the header was missed. It returns true if a call was started.
func (h *Handler) rfLateEntry(p []byte, s *sacch, option byte) bool {
	var fa facch1
	valid := false
	if option == stealFACCH || option == stealFACCH11 {
		valid = fa.decode(p, facch1Start)
	}
	if !valid && (option == stealFACCH || option == stealFACCH12) {
		valid = fa.decode(p, facch2Start)
	}
	if valid {
		var l3 layer3
		copy(l3[:10], fa[:10])
		if l3.typ() != msgVCall {
			return false
		}
		h.rfL3 = l3
	} else if !h.rfL3.addSACCH(s[:], &h.rfMask) {
		return false
	}

	if h.rejected(&h.rfL3) {
		h.rfState = stRejected
		return false
	}
	h.startRF("late entry")

	copy(fa[:10], h.rfL3[:10])
	h.toNetwork(h.headerNet(&fa))
	h.repeat(h.headerFrame(&fa, mode.TagData))
	return true
}

func (h *Handler) startRF(how string) {
	h.rfState = stAudio
	h.rfFrames, h.rfErrs, h.rfBits = 0, 0, 0
	h.rssiSum, h.rssiCount = h.rssi, 1
	h.rfTimer.start()
	h.rfTimedOut = false
	h.rfCall = newCall(&h.rfL3, true)
	h.d.Logf("INFO", "NXDN: RF %s from %d to %s%d", how, h.rfCall.SrcID, groupText(h.rfCall.Private), h.rfCall.DstID)
	h.reportRF(true)
}

func (h *Handler) reportRF(active bool) {
	c := &h.rfCall
	c.Active = active
	c.Seconds = float64(h.rfFrames) * frameTime / 1000
	if h.rfBits > 0 {
		c.BER = 100 * float64(h.rfErrs) / float64(h.rfBits)
	}
	c.RSSI = h.rssiSum / max(h.rssiCount, 1)
	c.Network = ""
	if !c.Private {
		c.Network = h.gw.networkFor(uint16(c.DstID))
	}
	h.reports = append(h.reports, *c)
}

// endRF ends what the radio does. With release, the end of the call was not
// heard and is made up for the network, which would have to wait for it.
func (h *Handler) endRF(release bool) {
	if release && h.netState == stIdle {
		var fa facch1
		copy(fa[:10], h.rfL3[:10])
		fa[0] = msgTXRel
		h.toNetwork(h.headerNet(&fa))
	}
	if h.rfState == stAudio {
		h.reportRF(false)
		c := &h.rfCall
		how := "end"
		if release {
			how = "signal lost"
		}
		h.d.Logf("INFO", "NXDN: RF %s from %d to %s%d, %.1f s, BER %.1f%%, RSSI %d dBm", how,
			c.SrcID, groupText(c.Private), c.DstID, c.Seconds, c.BER, c.RSSI)
	}
	h.rfState = stIdle
	h.rfMask = 0
	h.rfL3 = layer3{}
	h.rfTimer.stop()
	h.rssi, h.rssiSum, h.rssiCount = 0, 0, 0
}

func (h *Handler) rfData(f *frame) bool {
	p := f[2:]
	var u udch
	valid := u.decode(p)
	if !valid && h.rfState == stIdle {
		return false
	}
	if ran := u[0] & 0x3F; valid && ran != h.ran && ran != 0 {
		return false
	}
	var l3 layer3 // only correct if valid
	copy(l3[:22], u[1:])

	if h.rfState == stIdle {
		if l3.typ() != msgDCallHdr || h.rejected(&l3) {
			return false
		}
		h.rfL3 = l3
		h.rfState = stData
		h.d.Logf("INFO", "NXDN: RF data from %d to %s%d", l3.src(), groupText(l3.private()), l3.dst())
	}
	if h.rfState != stData {
		return false
	}

	option := h.rfLICH.option()
	n := &netFrame{byte(newLICH(uscUDCH, option, dirInbound))}
	copy(n[1:24], u[:23])

	addSync(p)
	newLICH(uscUDCH, option, h.direction()).encode(p)
	f[0] = mode.TagData
	if valid {
		if l3.typ() == msgTXRel {
			f[0] = mode.TagEOT
		}
		u[0] = h.ran
		u.encode(p)
	}
	scrambler(p)

	h.toNetwork(n)
	h.repeat(f)
	if f[0] == mode.TagEOT {
		h.endRF(false)
	}
	return true
}

// toNetwork sends a frame from the radio to the reflector.
func (h *Handler) toNetwork(n *netFrame) {
	if !h.rfTimer.expired() {
		h.gw.send(n)
	}
}

// repeat transmits a frame from the radio, on a duplex hotspot.
func (h *Handler) repeat(f *frame) {
	if h.duplex && h.netState == stIdle && !h.rfTimer.expired() {
		h.enqueue(f)
	}
}

func (h *Handler) enqueue(f *frame) {
	if len(h.queue) >= maxQueue {
		h.d.Logf("DEBUG", "NXDN: transmit queue is full")
		return
	}
	h.queue = append(h.queue, *f)
}

// ---------------------------------------------------------------------------
// From the network
// ---------------------------------------------------------------------------

func (h *Handler) Clock(ms uint32) {
	h.mu.Lock()
	defer h.unlock()

	// The link moved to another reflector: its frames are not part of the call.
	if gen := h.gw.gen.Load(); gen != h.netGen {
		h.netGen = gen
		h.endNet()
	}
	for more := true; more; {
		select {
		case r := <-h.gw.rx:
			if h.enabled && r.gen == h.netGen {
				h.fromNetwork(&r.f)
			}
		default:
			more = false
		}
	}
	if !h.enabled {
		return
	}

	if h.rfState == stAudio || h.rfState == stData || h.netState != stIdle {
		h.gw.touch()
	}

	h.rfTimer.clock(ms)
	h.netTimer.clock(ms)
	if h.rfTimer.expired() && !h.rfTimedOut {
		h.rfTimedOut = true
		h.d.Logf("WARN", "NXDN: RF call from %d has timed out", h.rfCall.SrcID)
	}

	// Collect a few frames, then send one per frame time. The remainder is kept,
	// so that the average rate is exact and the buffer does not grow.
	if h.netState == stAudio {
		if h.buffering {
			if len(h.jitter) >= jitterSlots || h.endPending {
				h.buffering = false
				h.playout = 0
				h.playNet()
			}
		} else {
			h.playout += ms
			if h.playout > 10*frameTime { // after a stall, no burst
				h.playout = frameTime
			}
			for h.playout >= frameTime {
				h.playout -= frameTime
				h.playNet()
			}
		}
	}

	if h.netState != stIdle {
		h.watchdog.clock(ms)
		if h.watchdog.expired() {
			h.d.Logf("INFO", "NXDN: the network stopped sending")
			h.endNet()
		}
	}
}

func (h *Handler) fromNetwork(n *netFrame) {
	if h.rfState != stIdle && h.netState == stIdle {
		return
	}
	l := lich(n[0])
	// Voice does not belong to a data call, which ends by itself without data.
	if h.netState == stData && l.usc() != uscUDCH {
		return
	}
	h.watchdog.start()

	switch l.usc() {
	case uscUDCH:
		h.netData(n, l)
	case uscSACCHNS:
		h.netHeader(n)
	default:
		h.netVoice(n, l)
	}
}

func (h *Handler) netData(n *netFrame, l lich) {
	var l3 layer3
	copy(l3[:22], n[2:])
	if h.netState == stIdle {
		if l3.typ() != msgDCallHdr {
			return
		}
		h.netState = stData
		h.d.Logf("INFO", "NXDN: network data from %d to %s%d", l3.src(), groupText(l3.private()), l3.dst())
	}
	if h.netState != stData {
		return
	}

	f := frame{mode.TagData}
	if l3.typ() == msgTXRel {
		f[0] = mode.TagEOT
	}
	p := f[2:]
	addSync(p)
	l.withDirection(h.direction()).encode(p)
	u := udch{h.ran}
	copy(u[1:23], n[2:])
	u.encode(p)
	scrambler(p)
	h.enqueue(&f)

	if f[0] == mode.TagEOT {
		h.endNet()
	}
}

func (h *Handler) netHeader(n *netFrame) {
	var fa facch1
	copy(fa[:], n[5:])
	var l3 layer3
	copy(l3[:10], fa[:10])

	switch l3.typ() {
	case msgTXRel:
		if h.netState != stAudio {
			return
		}
		h.buffer(h.headerFrame(&fa, mode.TagEOT))
		h.netFrames++
		h.endPending = true // after the buffer has been sent
	case msgVCall:
		if h.endPending {
			h.flushNet()
		}
		if h.netState != stIdle {
			return
		}
		h.netL3 = l3
		h.startNet()
		h.buffer(h.headerFrame(&fa, mode.TagData))
	}
}

func (h *Handler) netVoice(n *netFrame, l lich) {
	if h.endPending { // another call, and its start was lost
		h.flushNet()
	}
	if h.netState == stIdle {
		if !h.netL3.addSACCH(n[1:5], &h.netMask) {
			return
		}
		h.startNet()
		var fa facch1
		copy(fa[:10], h.netL3[:10])
		h.buffer(h.headerFrame(&fa, mode.TagData))
	}
	h.netFrames++

	f := frame{mode.TagData}
	p := f[2:]
	addSync(p)
	l.withDirection(h.direction()).encode(p)
	var s sacch
	copy(s[:4], n[1:])
	s.setRAN(h.ran)
	s.encode(p)

	option := l.option()
	for half := 0; half < 2; half++ {
		net := n[5+14*half:]
		if option == stealFACCH || option == stealFACCH11 && half == 0 || option == stealFACCH12 && half == 1 {
			var fa facch1
			copy(fa[:], net)
			fa.encode(p, facch1Start+144*half)
		} else {
			audioFromNet(net, p[audioStart+18*half:])
		}
	}
	scrambler(p)
	h.buffer(&f)
	if h.netFrames%reportEvery == 0 {
		h.reportNet(true)
	}
}

func (h *Handler) startNet() {
	h.netState = stAudio
	h.netFrames, h.netLost, h.netGap = 1, 0, 0
	h.netTimer.start()
	h.buffering, h.endPending, h.lastValid = true, false, false
	h.jitter = h.jitter[:0]
	h.netCall = newCall(&h.netL3, false)
	c := &h.netCall
	h.d.Logf("INFO", "NXDN: network call from %d to %s%d", c.SrcID, groupText(c.Private), c.DstID)
	h.reportNet(true)
}

func (h *Handler) reportNet(active bool) {
	c := &h.netCall
	c.Active = active
	c.Seconds = float64(h.netFrames) * frameTime / 1000
	c.Loss = 100 * float64(h.netLost) / float64(h.netFrames+h.netLost)
	if active {
		c.Network = h.gw.networkFor(uint16(c.DstID))
	}
	h.reports = append(h.reports, *c)
}

func (h *Handler) endNet() {
	if h.netState == stAudio {
		h.reportNet(false)
		c := &h.netCall
		h.d.Logf("INFO", "NXDN: network end from %d to %s%d, %.1f s, %.0f%% lost",
			c.SrcID, groupText(c.Private), c.DstID, c.Seconds, c.Loss)
	}
	h.netState = stIdle
	h.netMask = 0
	h.netL3 = layer3{}
	h.netTimer.stop()
	h.watchdog.stop()
	h.playout = 0
	h.jitter = h.jitter[:0]
	h.buffering, h.endPending, h.lastValid = false, false, false
}

// flushNet ends a call at once, because the next one is here already. Its last
// frames go to the modem without waiting.
func (h *Handler) flushNet() {
	for i := range h.jitter {
		h.enqueue(&h.jitter[i])
	}
	h.endNet()
	h.watchdog.start()
}

func (h *Handler) buffer(f *frame) {
	if h.netTimer.expired() {
		return
	}
	if len(h.jitter) >= maxQueue {
		h.d.Logf("DEBUG", "NXDN: network buffer is full")
		return
	}
	h.jitter = append(h.jitter, *f)
	h.netLost += h.netGap
	h.netGap = 0
}

// playNet sends the next frame of the buffer. If there is none, it repeats the
// last one, so that the receiving radio does not lose the call.
func (h *Handler) playNet() {
	switch {
	case len(h.jitter) > 0:
		h.last, h.lastValid = h.jitter[0], true
		h.jitter = append(h.jitter[:0], h.jitter[1:]...)
		h.enqueue(&h.last)
	case h.endPending:
		h.endNet()
	case h.lastValid && !h.netTimer.expired():
		h.netGap++
		h.enqueue(&h.last)
	}
}

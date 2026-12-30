// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   P25Control.cpp
//
// Copyright (C) 2016-2019,2021,2023,2024,2025,2026 Jonathan Naylor G4KLX
// Copyright (C) 2018 Bryan Biedenkapp N2PLL
//
// The original is licensed under the GNU General Public License, version 2 or
// (at your option) any later version.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

// Package p25 is the P25 phase 1 mode: the radio side and the link to a P25
// reflector.
package p25

import (
	"context"
	"sync"
	"time"

	"monsdvm/internal/mode"
)

// timer counts up to limit while it runs.
type timer struct {
	limit, ms uint32
	running   bool
}

func (t *timer) start()        { t.ms, t.running = 0, true }
func (t *timer) stop()         { t.running = false }
func (t *timer) expired() bool { return t.running && t.limit > 0 && t.ms >= t.limit }

// clock returns true when the time is up, once.
func (t *timer) clock(ms uint32) bool {
	if !t.running || t.limit == 0 || t.ms >= t.limit {
		return false
	}
	t.ms += ms
	return t.ms >= t.limit
}

// Handler implements mode.Handler.
type Handler struct {
	d        mode.Deps
	client   *client
	nid      nidCodec
	duplex   bool
	selfOnly bool
	id       uint32

	startStop sync.Mutex
	cancel    context.CancelFunc
	done      chan struct{}

	mu      sync.Mutex
	enabled bool
	tx      [][]byte
	reports []mode.Call // sent when mu is free

	// A call from the radio.
	rfActive   bool
	rfTimer    timer
	rfLC       linkControl
	rfLSD      lowSpeedData
	rfLDU      [lduBytes]byte // the last one, sent once it is known if another follows
	rfLastDUID byte
	rfFrames   int
	rfErrs     int
	rfRSSI     int
	rssiSum    int
	rssiCount  int
	rfCall     mode.Call

	// A call from the network.
	netActive bool
	netTimer  timer
	watchdog  timer
	netLC     linkControl
	netLDU1   [voicePerLDU][]byte // the records received so far
	netLDU2   [voicePerLDU][]byte
	lastIMBE  [imbeBytes]byte
	netFrames int // voice frames
	netLost   int
	netCall   mode.Call
}

var _ mode.Handler = (*Handler)(nil)

func New(d mode.Deps) *Handler {
	cfg := d.Config
	limit := uint32(max(cfg.General.Timeout, 0)) * 1000
	h := &Handler{
		d:        d,
		client:   newClient(d),
		nid:      newNIDCodec(cfg.Modes.P25.NAC & 0xFFF),
		duplex:   cfg.General.Duplex,
		selfOnly: cfg.Modes.P25.SelfOnly,
		id:       cfg.Modes.P25.ID,
		enabled:  true,
		rfTimer:  timer{limit: limit},
		netTimer: timer{limit: limit},
		watchdog: timer{limit: watchdogMs},
		lastIMBE: nullIMBE,
	}
	if h.id == 0 {
		h.id = cfg.General.ID
	}
	for h.id > 9999999 { // without the suffix of a second hotspot
		h.id /= 10
	}
	return h
}

func (h *Handler) ID() mode.ID { return mode.P25 }

func (h *Handler) Start(ctx context.Context) error {
	h.startStop.Lock()
	defer h.startStop.Unlock()
	if h.cancel != nil {
		return nil
	}
	ctx, h.cancel = context.WithCancel(ctx)
	done := make(chan struct{})
	h.done = done
	go func() {
		defer close(done)
		h.client.run(ctx)
	}()
	return nil
}

func (h *Handler) Stop() {
	h.mu.Lock()
	h.endCalls()
	h.unlock()

	h.startStop.Lock()
	defer h.startStop.Unlock()
	if h.cancel == nil {
		return
	}
	h.cancel()
	h.cancel = nil
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
	}
}

func (h *Handler) Link(target string) error { return h.client.link(target) }
func (h *Handler) Status() mode.Status      { return h.client.status() }

func (h *Handler) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rfActive || h.netActive
}

func (h *Handler) Enable(on bool) {
	h.mu.Lock()
	defer h.unlock()
	if !on && h.enabled {
		h.endCalls()
		h.tx = nil
	}
	h.enabled = on
}

// endCalls ends what is going on, with h.mu held.
func (h *Handler) endCalls() {
	if h.rfActive {
		h.endRF()
	}
	if h.netActive {
		h.endNet()
	}
	h.netLDU1, h.netLDU2 = [voicePerLDU][]byte{}, [voicePerLDU][]byte{}
}

// unlock frees h.mu and then sends the reports.
func (h *Handler) unlock() {
	r := h.reports
	h.reports = nil
	h.mu.Unlock()
	for _, c := range r {
		h.d.Report(c)
	}
}

func (h *Handler) ReadModem() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.tx) == 0 {
		return nil
	}
	f := h.tx[0]
	h.tx[0] = nil
	h.tx = h.tx[1:]
	return f
}

func (h *Handler) queue(tag byte, frame []byte) {
	if len(h.tx) >= maxQueuedTX {
		h.d.Logf("WARN", "P25: the transmit queue is full")
		return
	}
	h.tx = append(h.tx, append([]byte{tag, 0}, frame...))
}

func (h *Handler) Clock(ms uint32) {
	h.mu.Lock()
	defer h.unlock()

drain:
	for i := 0; i < netDrainLimit; i++ {
		select {
		case p := <-h.client.rx:
			if h.enabled {
				h.netPacket(p)
			}
		default:
			break drain
		}
	}
	if !h.enabled {
		return
	}
	if h.rfTimer.clock(ms) {
		h.d.Logf("WARN", "P25: the radio exceeded the transmit timeout")
		h.sendLDU(true)
		if h.duplex && !h.netActive {
			h.queue(mode.TagEOT, h.terminator(false, true))
		}
	}
	if h.netTimer.clock(ms) {
		h.d.Logf("WARN", "P25: the network exceeded the transmit timeout")
		h.queue(mode.TagEOT, h.netTerminator())
	}
	if h.watchdog.clock(ms) {
		h.d.Logf("DEBUG", "P25: the call from the network ended without a terminator")
		h.endNet()
	}
	// The link may be made after the call has begun.
	if h.rfActive && h.rfCall.Network != h.rfNetwork() {
		h.reportRF()
	}
}

// ---------------------------------------------------------------------------
// From the radio
// ---------------------------------------------------------------------------

func (h *Handler) WriteModem(frame []byte) bool {
	h.mu.Lock()
	defer h.unlock()
	if !h.enabled || len(frame) == 0 {
		return false
	}
	if frame[0] == mode.TagLost {
		if h.rfActive {
			h.endRF()
		}
		return false
	}
	// Tag, sync flag, frame and perhaps two bytes of RSSI.
	if len(frame) < 2+termBytes || len(frame) > 2+lduBytes+2 {
		return false
	}
	if frame[1] != 0x01 && !h.rfActive {
		return false
	}
	var buf [lduBytes]byte
	n := copy(buf[:], frame[2:])
	data := buf[:]

	duid, valid := h.nid.decode(data)
	if !valid {
		if !h.rfActive {
			return false
		}
		duid = duidLDU1
		if h.rfLastDUID == duidLDU1 {
			duid = duidLDU2
		}
	}
	if len(frame) == 2+lduBytes+2 {
		h.rfRSSI = h.d.RSSI(uint16(frame[218])<<8 | uint16(frame[219]))
		if h.rfActive && h.rfRSSI != 0 {
			h.rssiSum += h.rfRSSI
			h.rssiCount++
		}
	}

	switch duid {
	case duidHeader:
		// Who is calling is known only with the first LDU1.
		return !h.rfActive && !h.selfOnly && n >= hdrBytes && headerValid(data)
	case duidLDU1:
		if n < lduBytes || !h.rfActive && !h.startRF(data) {
			return false
		}
		h.rfVoice(data, duidLDU1)
		return true
	case duidLDU2:
		if n < lduBytes || !h.rfActive {
			return false
		}
		h.rfVoice(data, duidLDU2)
		return true
	case duidTerm, duidTermLC:
		if h.rfActive {
			h.endRF()
		}
	case duidTSDU:
		return !h.rfActive && n >= tsduBytes && h.rfTrunking(data)
	}
	return false
}

func (h *Handler) startRF(ldu []byte) bool {
	lc, ok := decodeLDU1(ldu)
	if !ok || h.selfOnly && lc.src != h.id {
		return false
	}
	h.rfActive = true
	h.rfLC = lc
	h.rfTimer.start()
	h.rfFrames, h.rfErrs, h.rfLastDUID = 0, 0, duidHeader
	h.rssiSum, h.rssiCount = 0, 0
	if h.rfRSSI != 0 {
		h.rssiSum, h.rssiCount = h.rfRSSI, 1
	}
	h.rfCall = mode.Call{
		Mode: mode.P25, FromRF: true, Active: true, Started: time.Now(),
		SrcID: lc.src, DstID: lc.dst, Private: lc.lcf == lcfPrivate,
	}
	if !h.rfCall.Private {
		h.client.call(lc.dst)
	}

	var hdr [hdrBytes]byte
	addSync(hdr[:])
	h.nid.encode(hdr[:], duidHeader)
	lc.encodeHeader(hdr[:])
	addStatus(hdr[:], false, true)
	h.repeat(mode.TagHeader, hdr[:])
	h.reportRF()
	return true
}

// rfVoice regenerates an LDU. The one before it goes to the network now, so that
// the end of the call can be sent with the last one.
func (h *Handler) rfVoice(ldu []byte, duid byte) {
	h.sendLDU(false)

	addSync(ldu)
	h.nid.encode(ldu, duid)
	if duid == duidLDU1 {
		h.rfLC.encodeLDU1(ldu)
	} else {
		encodeLDU2(ldu)
	}
	h.rfLSD = regenerateLSD(ldu)
	h.rfErrs += regenerateAudio(ldu)
	h.rfFrames++
	h.rfLastDUID = duid
	addStatus(ldu, false, true) // inbound busy
	copy(h.rfLDU[:], ldu)

	h.repeat(mode.TagData, ldu)
	if h.rfFrames%ldusPerReport == 0 {
		h.reportRF()
	}
}

// repeat transmits what the radio sent. A call from the network goes first: the
// two cannot be mixed.
func (h *Handler) repeat(tag byte, frame []byte) {
	if h.duplex && !h.netActive && !h.rfTimer.expired() {
		h.queue(tag, frame)
	}
}

// sendLDU sends the last LDU to the network. Private calls stay local: reflectors
// know only talkgroups.
func (h *Handler) sendLDU(end bool) {
	if h.rfLC.lcf != lcfGroup || h.rfTimer.expired() && !end {
		return
	}
	var out [][]byte
	switch h.rfLastDUID {
	case duidLDU1:
		out = buildRecords(recLDU1, h.rfLDU[:], &h.rfLC, h.rfLSD)
	case duidLDU2:
		out = buildRecords(recLDU2, h.rfLDU[:], &h.rfLC, h.rfLSD)
	default:
		return
	}
	if end {
		out = append(out, endRecord())
	}
	h.client.send(h.rfLC.dst, out...)
}

// endRF ends a call, whether the radio said so or was lost.
func (h *Handler) endRF() {
	if !h.rfTimer.expired() { // else this is done already
		h.sendLDU(true)
		h.repeat(mode.TagEOT, h.terminator(false, true))
	}
	h.rfCall.Active = false
	h.reportRF()
	h.rfActive = false
	h.rfTimer.stop()
	h.rfRSSI = 0
}

func (h *Handler) rfNetwork() string {
	if h.rfCall.Private {
		return ""
	}
	return h.client.network(h.rfCall.DstID)
}

func (h *Handler) reportRF() {
	c := &h.rfCall
	c.Network = h.rfNetwork()
	c.Seconds = float64(h.rfFrames*lduMillis) / 1000
	if h.rfFrames > 0 {
		c.BER = float64(h.rfErrs*100) / float64(h.rfFrames*lduVoiceBits)
	}
	if h.rssiCount > 0 {
		c.RSSI = h.rssiSum / h.rssiCount
	}
	h.reports = append(h.reports, *c)
}

// rfTrunking repeats the few trunking messages that are used without trunking,
// and grants a request to talk.
func (h *Handler) rfTrunking(data []byte) bool {
	lc, ok := decodeTSDU(data)
	if !ok || h.selfOnly && lc.src != h.id {
		return false
	}
	first := true // the first status symbol, which differs from the others
	busy := [2]bool{false, true}
	switch lc.lcf {
	case lcfGroup:
		lc.lcf, lc.service = lcfGrant, 0
		first, busy = false, [2]bool{true, false}
	case lcfCallAlert, lcfAckRspFNE:
	default:
		return true
	}
	if h.duplex && !h.netActive {
		var f [tsduBytes]byte
		addSync(f[:])
		h.nid.encode(f[:], duidTSDU)
		lc.encodeTSDU(f[:])
		addStatus(f[:], busy[0], busy[1])
		setBit(f[:], ss0Start, true)
		setBit(f[:], ss0Start+1, first)
		h.queue(mode.TagData, f[:])
	}
	return true
}

func (h *Handler) terminator(b1, b2 bool) []byte {
	f := make([]byte, termBytes)
	addSync(f)
	h.nid.encode(f, duidTerm)
	addStatus(f, b1, b2)
	return f
}

// ---------------------------------------------------------------------------
// From the network
// ---------------------------------------------------------------------------

// netPacket collects the records of an LDU. When the last one is there, or one of
// the next LDU, the LDU is complete; what is missing was lost.
func (h *Handler) netPacket(p packet) {
	if h.rfActive && !h.netActive || p.tg != h.client.linked() {
		return
	}
	h.watchdog.ms = 0
	t := p.data[0]
	switch {
	case t == recEnd:
		if h.netActive {
			h.flushLDU(&h.netLDU1, duidLDU1)
			h.flushLDU(&h.netLDU2, duidLDU2)
			h.endNet()
		}
		h.netLDU1, h.netLDU2 = [voicePerLDU][]byte{}, [voicePerLDU][]byte{}
	case t < recLDU2:
		h.netLDU1[t-recLDU1] = p.data
		h.flushLDU(&h.netLDU2, duidLDU2)
		if t == recLDU2-1 {
			h.flushLDU(&h.netLDU1, duidLDU1)
		}
	default:
		h.netLDU2[t-recLDU2] = p.data
		if h.netActive {
			h.flushLDU(&h.netLDU1, duidLDU1)
		}
		if t == recLDU2+voicePerLDU-1 {
			if !h.netActive {
				if h.netLDU1[4] == nil { // who is calling
					h.netLDU1, h.netLDU2 = [voicePerLDU][]byte{}, [voicePerLDU][]byte{}
					return
				}
				h.startNet(p.tg)
				h.flushLDU(&h.netLDU1, duidLDU1)
			}
			h.flushLDU(&h.netLDU2, duidLDU2)
		}
	}
}

func (h *Handler) startNet(tg uint32) {
	h.netActive = true
	h.netLC = linkControl{lcf: lcfGroup, src: be24(h.netLDU1[4][1:]), dst: tg}
	if r := h.netLDU1[2]; r != nil {
		h.netLC.mfID = r[2]
	}
	h.netFrames, h.netLost = 0, 0
	h.lastIMBE = nullIMBE
	h.netTimer.start()
	h.watchdog.start()
	h.netCall = mode.Call{
		Mode: mode.P25, Active: true, Started: time.Now(),
		SrcID: h.netLC.src, DstID: tg, Network: h.client.network(tg),
	}

	var hdr [hdrBytes]byte
	addSync(hdr[:])
	h.nid.encode(hdr[:], duidHeader)
	h.netLC.encodeHeader(hdr[:])
	addStatus(hdr[:], h.duplex, true)
	h.queue(mode.TagHeader, hdr[:])
	h.reportNet()
}

// flushLDU transmits an LDU if there is any of it.
func (h *Handler) flushLDU(rec *[voicePerLDU][]byte, duid byte) {
	if !h.netActive {
		return
	}
	any := false
	for _, r := range rec {
		any = any || r != nil
	}
	if !any {
		return
	}

	var f [lduBytes]byte
	addSync(f[:])
	h.nid.encode(f[:], duid)
	if duid == duidLDU1 {
		h.netLC.encodeLDU1(f[:])
	} else {
		encodeLDU2(f[:])
	}
	for i, r := range rec {
		if r != nil {
			copy(h.lastIMBE[:], r[recVoice[i]:])
		} else {
			h.netLost++ // repeat the last one
		}
		encodeAudio(f[:], h.lastIMBE[:], i)
	}
	var lsd lowSpeedData
	if r := rec[8]; r != nil {
		lsd = lowSpeedData{r[1], r[2]}
	}
	lsd.encode(f[:])
	addStatus(f[:], h.duplex, true) // inbound idle in duplex, else busy

	*rec = [voicePerLDU][]byte{}
	if !h.netTimer.expired() {
		h.queue(mode.TagData, f[:])
	}
	h.netFrames += voicePerLDU
	if h.netFrames%(ldusPerReport*voicePerLDU) == 0 {
		h.reportNet()
	}
}

func (h *Handler) netTerminator() []byte { return h.terminator(h.duplex, true) }

func (h *Handler) endNet() {
	if !h.netTimer.expired() { // else it is sent already
		h.queue(mode.TagEOT, h.netTerminator())
	}
	h.netCall.Active = false
	h.reportNet()
	h.netActive = false
	h.netTimer.stop()
	h.watchdog.stop()
	h.netLDU1, h.netLDU2 = [voicePerLDU][]byte{}, [voicePerLDU][]byte{}
}

func (h *Handler) reportNet() {
	c := &h.netCall
	c.Seconds = float64(h.netFrames*voiceMillis) / 1000
	if h.netFrames > 0 {
		c.Loss = float64(h.netLost*100) / float64(h.netFrames)
	}
	h.reports = append(h.reports, *c)
}

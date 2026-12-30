// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   DStarControl.cpp (GPL version 2 only), DStarNetwork.cpp
// and DStarGateway (https://github.com/F4FXL/DStarGateway):
//   Common/RepeaterHandler.cpp, Common/EchoUnit.cpp, Common/AudioUnit.cpp
//
// Copyright (C) 2009-2021,2023-2026 Jonathan Naylor G4KLX
// Copyright (C) 2017 Thomas A. Early N7TAE
// Copyright (C) 2021 Geoffrey Merck F4FXL / KC3FRA
//
// DStarControl.cpp is licensed under the GNU General Public License, version 2
// only, the others under version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

// Package dstar is the D-Star mode: the radio side of MMDVMHost and links to
// REF, XRF, DCS and XLX reflectors.
package dstar

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/mode"
)

const (
	ackDelay     = 750
	replyDelay   = 2000 // echo
	rfWatchdog   = 2000 // the modem went quiet without telling the end
	netWatchdog  = 1500
	netFillAfter = 300
	followUp     = 60000 // how long the radio is told the outcome of its link command
	reportEvery  = 1000

	maxQueue = 350             // frames for the modem, 7 s
	maxEcho  = 60000 / frameMs // frames
)

// timer counts down in the radio loop.
type timer struct {
	left    int
	running bool
}

func (t *timer) start(ms int) { t.left, t.running = ms, true }
func (t *timer) stop()        { t.running = false }

// tick returns true once, when the time is up.
func (t *timer) tick(ms int) bool {
	if !t.running {
		return false
	}
	t.left -= ms
	t.running = t.left > 0
	return !t.running
}

type rfState int

const (
	rfListening rfState = iota
	rfLateEntry         // heard a sync, waiting for the header in the slow data
	rfAudio
	rfFastData
	rfRejected // not allowed to use this station
	rfInvalid  // not meant for this station
)

func (s rfState) active() bool { return s == rfAudio || s == rfFastData }

type infoReply int

const (
	infoNone   infoReply = iota
	infoStatus           // tell the state of the link
	infoFollow           // told that the link is being made, now wait for the outcome
)

// Handler implements mode.Handler.
type Handler struct {
	deps     mode.Deps
	link     *linker
	callsign string // 8 characters, with the module
	gateway  string // 8 characters, with G
	startup  string // reflector linked at start

	duplex, selfOnly, ackReply, urcall bool
	timeout                            int // ms

	life   sync.Mutex // Start and Stop
	cancel context.CancelFunc

	mu      sync.Mutex
	enabled bool
	queue   [][]byte // for the modem
	full    bool     // frames for the modem are being dropped
	reports []mode.Call

	rf struct {
		state     rfState
		hdr       header
		slow      slowData
		n         byte // position in the group of 21
		look      *voice
		looked    bool // the first two frames have been looked at
		call      mode.Call
		frames    int
		bits      int
		errs      int
		rssiSum   int
		rssiCount int
		text      string // as received, for DCS

		toNet    bool
		toModem  bool // repeat it (duplex)
		toEcho   bool
		netID    uint16
		netSeq   byte
		timedOut bool
		timeout  timer
		watchdog timer
	}

	net struct {
		active    bool
		fast      bool
		id        uint16
		slow      slowData
		n         byte
		look      *netFrame
		looked    bool
		last      voice
		lastValid bool
		call      mode.Call
		frames    int
		lost      int
		elapsed   int // ms since the header
		timedOut  bool
		timeout   timer
		watchdog  timer
		fill      timer
	}

	ack    timer // answer a call from the radio
	errAck timer // answer a call that was not meant for this station

	info       infoReply
	infoWait   timer
	infoFollow timer
	unknown    string // the radio asked for this reflector, which is not in the list

	echo struct {
		hdr     header
		frames  []voice
		wait    timer
		playing bool
		out     int
		elapsed int
	}

	report timer
}

var _ mode.Handler = (*Handler)(nil)

func New(d mode.Deps) *Handler {
	c := d.Config
	call := strings.ToUpper(strings.TrimSpace(c.General.Callsign))
	if len(call) > 7 {
		call = call[:7]
	}
	call = fmt.Sprintf("%-7s", call)
	module := c.Modes.DStar.Module
	if len(module) != 1 {
		module = "B"
	}
	h := &Handler{
		deps:     d,
		callsign: call + module,
		gateway:  call + "G",
		startup:  c.Modes.DStar.Reflector,
		duplex:   c.General.Duplex,
		selfOnly: c.Modes.DStar.SelfOnly,
		ackReply: c.Modes.DStar.AckReply,
		urcall:   c.Modes.DStar.URCallLinks,
		timeout:  c.General.Timeout * 1000,
		enabled:  true,
	}
	if h.timeout <= 0 {
		h.timeout = 240000
	}
	h.link = newLinker(d, station{login: call + " ", repeat: h.callsign, gateway: h.gateway})
	if h.startup != "" {
		if t, err := parseTarget(h.startup); err != nil {
			d.Logf("WARN", "D-Star: %v", err)
		} else {
			h.link.want(t, "")
		}
	}
	h.report.start(reportEvery)
	return h
}

func (h *Handler) ID() mode.ID { return mode.DStar }

func (h *Handler) Start(ctx context.Context) error {
	h.life.Lock()
	defer h.life.Unlock()
	if h.cancel != nil {
		return nil
	}
	ctx, h.cancel = context.WithCancel(ctx)
	h.link.start(ctx)
	return nil
}

func (h *Handler) Stop() {
	h.life.Lock()
	defer h.life.Unlock()
	if h.cancel == nil {
		return
	}
	h.cancel()
	h.cancel = nil
	h.link.stop(2 * time.Second)
}

func (h *Handler) Link(s string) error {
	if strings.TrimSpace(s) == "" {
		h.link.want(target{}, "")
		return nil
	}
	t, err := parseTarget(s)
	if err != nil {
		return err
	}
	r, ok := h.link.find(t)
	if !ok {
		return fmt.Errorf("reflector %s is not in the list", t.name)
	}
	h.link.want(t, r.Name)
	return nil
}

func (h *Handler) Status() mode.Status {
	i := h.link.status()
	if i.state == linkNone {
		return mode.Status{}
	}
	return mode.Status{Target: i.target.call(), Name: i.name, Connected: i.state == linkUp, Detail: i.detail}
}

// unlock sends the reports outside the lock, in case the receiver asks back.
func (h *Handler) unlock() {
	reports := h.reports
	h.reports = nil
	h.mu.Unlock()
	for _, c := range reports {
		h.deps.Report(c)
	}
}

func (h *Handler) WriteModem(frame []byte) bool {
	h.mu.Lock()
	defer h.unlock()
	if !h.enabled || len(frame) == 0 {
		return false
	}
	return h.fromRF(frame)
}

func (h *Handler) ReadModem() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.queue) == 0 {
		return nil
	}
	f := h.queue[0]
	h.queue[0] = nil
	h.queue = h.queue[1:]
	return f
}

func (h *Handler) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rf.state.active() || h.net.active || h.echo.playing || len(h.queue) > 0
}

func (h *Handler) Enable(on bool) {
	h.mu.Lock()
	defer h.unlock()
	if on == h.enabled {
		return
	}
	h.enabled = on
	if on {
		return
	}
	if h.rf.state.active() {
		h.endRF()
	}
	h.rf.state = rfListening
	h.rf.watchdog.stop()
	if h.net.active {
		h.endNet()
	}
	h.stopReplies()
	h.queue = nil
}

func (h *Handler) Clock(ms uint32) {
	h.mu.Lock()
	defer h.unlock()

	// Read the network also when disabled, so that nothing old is left.
	for i := len(h.link.rx); i > 0; i-- {
		f := <-h.link.rx // only this loop takes from the queue
		if h.enabled {
			h.fromNet(&f)
		}
	}
	if !h.enabled {
		return
	}
	t := int(ms)

	if h.rf.watchdog.tick(t) {
		h.rfLost()
	}
	if h.rf.timeout.tick(t) {
		h.deps.Logf("WARN", "D-Star: %s has been talking too long", h.rf.call.Callsign)
		h.sendEndRF()
		h.rf.timedOut = true
	}
	h.clockNet(t)
	h.clockReplies(t)

	if h.report.tick(t) {
		h.report.start(reportEvery)
		if h.rf.state.active() {
			h.reportRF(true)
		}
		if h.net.active {
			h.reportNet(true)
		}
	}
}

func (h *Handler) push(tag byte, payload []byte) {
	if len(h.queue) >= maxQueue {
		if !h.full {
			h.deps.Logf("ERROR", "D-Star: the queue for the modem is full")
		}
		h.full = true
		return
	}
	h.full = false
	f := make([]byte, 1, 1+len(payload))
	f[0] = tag
	h.queue = append(h.queue, append(f, payload...))
}

func (h *Handler) pushHeader(hdr header) {
	hdr.seal()
	h.push(mode.TagHeader, hdr[:])
}

// ---------------------------------------------------------------------------
// From the radio
// ---------------------------------------------------------------------------

func (h *Handler) fromRF(b []byte) bool {
	r := &h.rf
	tag, payload := b[0], b[1:]
	switch tag {
	case mode.TagLost:
		h.rfLost()
		return false

	case mode.TagEOT:
		switch {
		case r.state.active():
			h.endRF()
		case r.state == rfInvalid:
			h.startErrorReply()
		}
		r.state = rfListening
		r.watchdog.stop()
		return false

	case mode.TagHeader:
		if len(payload) < headerLen {
			return false
		}
		var hdr header
		copy(hdr[:], payload)
		r.watchdog.start(rfWatchdog)
		if r.state.active() {
			h.finishRF() // the end of the last transmission was not received
		}
		r.rssiSum, r.rssiCount = 0, 0
		h.addRSSI(payload[headerLen:])
		return h.startRF(hdr, false)

	case mode.TagData:
		if len(payload) < frameLen {
			return false
		}
		if r.state != rfListening {
			r.watchdog.start(rfWatchdog)
		}
		var v voice
		copy(v[:], payload)
		return h.rfData(&v, payload[frameLen:])
	}
	return false
}

func (h *Handler) addRSSI(b []byte) {
	if len(b) < 2 {
		return
	}
	if dBm := h.deps.RSSI(uint16(b[0])<<8 | uint16(b[1])); dBm != 0 {
		h.rf.rssiSum += dBm
		h.rf.rssiCount++
	}
}

// startRF begins a transmission if the station may be used by it.
func (h *Handler) startRF(hdr header, late bool) bool {
	r := &h.rf
	my := printable(hdr.my1())
	r.hdr = hdr
	refuse := func(state rfState) bool {
		r.state = state
		r.timeout.stop()
		r.timedOut = false
		return false
	}
	switch {
	case !hdr.isRepeater():
		h.deps.Logf("INFO", "D-Star: %s is not using a repeater setting (RPT1)", my)
		return refuse(rfInvalid)
	case hdr.rpt1() != h.callsign:
		h.deps.Logf("INFO", "D-Star: %s called RPT1 %q, this station is %q", my, printable(hdr.rpt1()), h.callsign)
		return refuse(rfInvalid)
	case h.selfOnly && hdr.my1()[:7] != h.callsign[:7]:
		h.deps.Logf("INFO", "D-Star: %s may not use this station", my)
		return refuse(rfRejected)
	}

	h.stopReplies()
	if !r.timeout.running && !r.timedOut {
		r.timeout.start(h.timeout)
	}
	r.state = rfAudio
	r.frames, r.bits, r.errs = 1, 1, 0
	r.look, r.looked = nil, false
	if !late { // or else keep the text received so far and the position
		r.slow = slowData{}
		r.n = 0
	}
	r.text = ""
	r.toNet = hdr.rpt2() == h.gateway && !h.net.active
	r.toModem = h.duplex && !h.net.active
	r.toEcho = false
	r.netID, r.netSeq = newStreamID(), r.n
	r.call = mode.Call{
		Mode: mode.DStar, FromRF: true, Active: true, Started: time.Now(),
		Callsign: baseCall(hdr.my1()), Dst: printable(hdr.your()),
	}
	if hdr.rpt2() == h.gateway {
		h.command(&hdr)
	}

	if r.toModem {
		out := hdr
		out[0] &^= flagRepeater
		out.setRepeaters(h.callsign, h.callsign)
		if !r.timedOut {
			h.pushHeader(out)
		}
	}
	if r.toNet {
		if i := h.link.status(); i.state == linkUp {
			r.call.Network = i.target.call()
		}
		if !r.timedOut {
			h.link.send(netFrame{tag: mode.TagHeader, id: r.netID, hdr: hdr})
		}
	}
	h.deps.Logf("INFO", "D-Star: %s calls %s from the radio", my, r.call.Dst)
	h.reportRF(true)
	return true
}

// baseCall removes the padding and the letter in the last place of a callsign.
func baseCall(s string) string {
	f := strings.Fields(printable(s))
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// command handles what the radio may ask for with its URCALL.
func (h *Handler) command(hdr *header) {
	r := &h.rf
	your := hdr.your()
	if strings.HasPrefix(your, "CQCQ") {
		return
	}
	keep := r.toNet
	r.toNet = false // all the others are not for the reflector
	last := your[7]
	if !h.urcall {
		h.deps.Logf("INFO", "D-Star: URCALL %q ignored, commands from the radio are off", printable(your))
		return
	}
	switch {
	case your == "       E":
		if !h.net.active {
			r.toEcho = true
			h.echo.hdr = *hdr
			h.echo.frames = h.echo.frames[:0]
		}
	case your == "       I":
		h.info = infoStatus
	case your[0] == '/':
		h.deps.Logf("INFO", "D-Star: calls to a repeater (%s) are not supported", printable(your))
	case last == 'U':
		h.link.want(target{}, "")
		h.info = infoStatus
	case last == 'L':
		name := your[:7]
		if your == "       L" {
			name = h.startup
		}
		t, err := parseTarget(name)
		if err != nil {
			h.deps.Logf("INFO", "D-Star: link command: %v", err)
			h.info = infoStatus
			return
		}
		if i := h.link.status(); i.target == t && i.state != linkFailed {
			// Many leave the command in the radio and just talk.
			r.toNet = keep
			return
		}
		h.info = infoStatus
		h.unknown = ""
		h.link.wantIfKnown(t, func(ok bool) {
			if !ok {
				h.deps.Logf("INFO", "D-Star: %s is not in the list of reflectors", t.name)
				h.mu.Lock()
				h.unknown = t.call()
				h.mu.Unlock()
			}
		})
	default:
		h.deps.Logf("INFO", "D-Star: calls to a station (%s) are not supported", printable(your))
	}
}

func (h *Handler) rfData(v *voice, rssi []byte) bool {
	r := &h.rf
	switch r.state {
	case rfRejected, rfInvalid:
		return false

	case rfListening:
		// The modem writes the sync, so it can be compared exactly.
		if v.isSync() {
			r.slow = slowData{}
			r.n = 0
			r.state = rfLateEntry
			r.watchdog.start(rfWatchdog)
			r.rssiSum, r.rssiCount = 0, 0
		}
		return false

	case rfLateEntry:
		if v.isSync() {
			r.slow.sync()
			r.n = 0
			return false
		}
		r.n = (r.n + 1) % syncEvery
		r.slow.add(v)
		hdr, ok := r.slow.getHeader()
		if !ok {
			return false
		}
		h.addRSSI(rssi)
		if !h.startRF(hdr, true) {
			return false
		}
		h.rfVoice(v)
		return true
	}

	h.addRSSI(rssi)
	if v.isSync() {
		r.slow.sync()
		r.n = 0
	} else {
		r.slow.add(v)
	}

	// Fast data uses the voice bits too, and only the second frame tells. Keep
	// the first one until then, or it would be damaged by the error correction.
	if !r.looked {
		if r.look == nil {
			first := *v
			r.look = &first
			return true
		}
		if r.slow.isFast() {
			r.state = rfFastData
		}
		r.looked = true
		h.rfFrame(r.look)
		r.look = nil
	}
	h.rfFrame(v)
	return true
}

func (h *Handler) rfFrame(v *voice) {
	r := &h.rf
	if r.state == rfAudio && r.slow.isFast() {
		r.state = rfFastData
	}
	if r.state == rfFastData && r.slow.isFast() && r.slow.buf[0] > slowFastMax {
		r.state = rfAudio
	}
	if r.state == rfAudio {
		h.rfVoice(v)
		return
	}
	r.bits += 48
	r.frames++
	h.forwardRF(v, *v)
	if r.slow.complete && !r.slow.isFast() {
		r.state = rfAudio
	}
	r.n = (r.n + 1) % syncEvery
}

func (h *Handler) rfVoice(v *voice) {
	r := &h.rf
	if string(v[:voiceLen]) != string(nullVoiceSc) {
		r.errs += int(v.regenerate())
	}
	r.bits += 48
	r.frames++
	if r.n != 0 {
		if text, ok := r.slow.takeText(); ok {
			if r.text == "" {
				r.text = text
			}
			if text = printable(text); text != r.call.Text {
				r.call.Text = text
				h.reportRF(true)
			}
		}
	}
	out := *v
	out.blankDTMF()
	h.forwardRF(v, out)
	r.n = (r.n + 1) % syncEvery
}

// forwardRF passes a frame on to the network, the echo and, in duplex, the modem.
func (h *Handler) forwardRF(v *voice, repeat voice) {
	r := &h.rf
	if r.timedOut {
		return
	}
	if v.isSync() {
		r.netSeq = 0
	}
	if r.toNet {
		h.link.send(netFrame{tag: mode.TagData, id: r.netID, seq: r.netSeq, data: *v, text: r.text})
	}
	r.netSeq = (r.netSeq + 1) % syncEvery
	if r.toEcho && len(h.echo.frames) < maxEcho {
		h.echo.frames = append(h.echo.frames, *v)
	}
	if r.toModem {
		h.push(mode.TagData, repeat[:])
	}
}

// sendEndRF ends what is being passed on. It does nothing after the timeout,
// when it has been done already.
func (h *Handler) sendEndRF() {
	r := &h.rf
	if r.timedOut {
		return
	}
	if r.toNet {
		h.link.send(netFrame{tag: mode.TagEOT, id: r.netID, seq: r.netSeq, data: endFrame(), text: r.text})
	}
	if r.toModem {
		h.push(mode.TagEOT, nil)
	}
}

// finishRF ends a transmission.
func (h *Handler) finishRF() {
	r := &h.rf
	h.sendEndRF()
	r.state = rfListening
	r.look = nil
	h.reportRF(false)
	c := &r.call
	h.deps.Logf("INFO", "D-Star: end of %s from the radio, %.1f s, BER %.1f%%", c.Callsign, c.Seconds, c.BER)
}

// endRF ends a transmission and prepares the answer to it.
func (h *Handler) endRF() {
	h.finishRF()
	r := &h.rf
	r.timeout.stop()
	r.timedOut = false
	if h.net.active {
		return
	}
	if r.toEcho && len(h.echo.frames) > 0 {
		h.echo.wait.start(replyDelay)
	}
	if h.info != infoNone {
		h.infoWait.start(ackDelay)
	} else if h.ackReply {
		h.ack.start(ackDelay)
	}
}

func (h *Handler) rfLost() {
	switch {
	case h.rf.state.active():
		h.endRF()
	case h.rf.state == rfInvalid:
		h.startErrorReply()
	}
	h.rf.state = rfListening
	h.rf.watchdog.stop()
}

func (h *Handler) startErrorReply() {
	if h.ackReply && !h.net.active {
		h.errAck.start(ackDelay)
	}
}

func (h *Handler) rfBER() float64 {
	if h.rf.bits == 0 {
		return 0
	}
	return float64(h.rf.errs) * 100 / float64(h.rf.bits)
}

func (h *Handler) reportRF(active bool) {
	r := &h.rf
	r.call.Active = active
	r.call.Seconds = float64(r.frames*frameMs) / 1000
	r.call.BER = h.rfBER()
	r.call.RSSI = 0
	if r.rssiCount > 0 {
		r.call.RSSI = r.rssiSum / r.rssiCount
	}
	h.reports = append(h.reports, r.call)
}

// ---------------------------------------------------------------------------
// From the network
// ---------------------------------------------------------------------------

func (h *Handler) fromNet(f *netFrame) {
	n := &h.net
	if !n.active {
		if f.tag == mode.TagHeader && !h.rf.state.active() && !h.echo.playing {
			h.startNet(f)
		}
		return
	}
	if f.id != n.id || f.tag == mode.TagHeader {
		return
	}
	n.watchdog.start(netWatchdog)
	if f.tag == mode.TagEOT {
		if n.look != nil {
			h.netFrame(n.look) // a transmission of one frame
			n.look = nil
		}
		n.frames += 2 // the header and the end
		h.endNet()
		return
	}

	if f.seq == 0 {
		f.data.setSlow(syncBytes)
		n.slow.sync()
	} else {
		n.slow.add(&f.data)
	}
	if !n.looked { // see rfData
		if n.look == nil {
			first := *f
			n.look = &first
			return
		}
		n.fast = n.slow.isFast()
		n.looked = true
		h.netFrame(n.look)
		n.look = nil
	}
	h.netFrame(f)
}

func (h *Handler) startNet(f *netFrame) {
	n := &h.net
	hdr := f.hdr
	hdr.clearFlags()
	hdr.setRepeaters(h.gateway, h.callsign)

	n.active = true
	n.fast = false
	n.id = f.id
	n.slow = slowData{}
	n.n = syncEvery - 1
	n.look, n.looked = nil, false
	n.lastValid = false
	n.frames, n.lost, n.elapsed = 0, 0, 0
	n.timedOut = false
	n.timeout.start(h.timeout)
	n.watchdog.start(netWatchdog)
	n.fill.start(netFillAfter)
	h.ack.stop()
	h.errAck.stop()
	h.echo.wait.stop()

	n.call = mode.Call{
		Mode: mode.DStar, Active: true, Started: time.Now(),
		Callsign: baseCall(hdr.my1()), Dst: printable(hdr.your()),
	}
	if i := h.link.status(); i.state == linkUp {
		n.call.Network = i.target.call()
	}
	h.pushHeader(hdr)
	h.deps.Logf("INFO", "D-Star: %s from %s", n.call.Callsign, n.call.Network)
	h.reportNet(true)
}

func (h *Handler) netFrame(f *netFrame) {
	n := &h.net
	fast := n.slow.isFast()
	if !n.fast && fast {
		n.fast = true
	}
	if n.fast && fast && n.slow.buf[0] > slowFastMax {
		n.fast = false
	}
	if n.fast {
		n.n = f.seq
		n.frames++
		n.fill.start(netFillAfter)
		h.pushNet(&f.data)
		if f.seq != 0 && n.slow.complete && !fast {
			n.fast = false
		}
		return
	}

	if string(f.data[:voiceLen]) != string(nullVoiceSc) {
		f.data.regenerate()
		f.data.blankDTMF()
	}
	if !h.fillGap(f.seq) {
		return
	}
	n.last, n.lastValid = f.data, true
	n.n = f.seq
	n.frames++
	n.fill.start(netFillAfter)
	h.pushNet(&f.data)

	if n.n != 0 {
		if text, ok := n.slow.takeText(); ok {
			if text = printable(text); text != n.call.Text {
				n.call.Text = text
				h.reportNet(true)
			}
		}
	}
}

func (h *Handler) pushNet(v *voice) {
	if !h.net.timedOut {
		h.push(mode.TagData, v[:])
	}
}

// fillGap replaces the frames missing before seq. It returns false if the frame
// comes too late to be used.
func (h *Handler) fillGap(seq byte) bool {
	next := (h.net.n + 1) % syncEvery
	missing := (int(seq) + syncEvery - int(next)) % syncEvery
	if missing >= 10 {
		return false
	}
	h.insertSilence(missing)
	return true
}

// insertSilence repeats the last frame up to 3 times and then sends silence.
func (h *Handler) insertSilence(count int) {
	n := &h.net
	for i := 0; i < count; i++ {
		n.n = (n.n + 1) % syncEvery
		v := nullFrame(n.n)
		if i < 3 && n.lastValid {
			copy(v[:voiceLen], n.last[:voiceLen])
		} else {
			n.lastValid = false
		}
		h.pushNet(&v)
		n.frames++
		n.lost++
	}
}

func (h *Handler) endNet() {
	n := &h.net
	if !n.timedOut {
		h.push(mode.TagEOT, nil)
	}
	n.active = false
	n.look = nil
	n.lastValid = false
	n.timeout.stop()
	n.watchdog.stop()
	n.fill.stop()
	h.reportNet(false)
	c := &n.call
	h.deps.Logf("INFO", "D-Star: end of %s, %.1f s, loss %.0f%%", c.Callsign, c.Seconds, c.Loss)
}

func (h *Handler) clockNet(ms int) {
	n := &h.net
	if !n.active {
		return
	}
	n.elapsed += ms
	if n.timeout.tick(ms) {
		h.deps.Logf("WARN", "D-Star: %s has been talking too long", n.call.Callsign)
		h.push(mode.TagEOT, nil)
		n.timedOut = true
	}
	if n.watchdog.tick(ms) {
		n.frames++ // the header
		h.endNet()
		return
	}
	if !n.fast && n.fill.tick(ms) {
		if missing := n.elapsed/frameMs - n.frames; missing > 15 {
			h.insertSilence(missing - 2)
		}
		n.fill.start(netFillAfter)
	}
}

func (h *Handler) reportNet(active bool) {
	n := &h.net
	n.call.Active = active
	n.call.Seconds = float64(n.frames*frameMs) / 1000
	n.call.Loss = 0
	if n.frames > 0 {
		n.call.Loss = float64(n.lost) * 100 / float64(n.frames)
	}
	h.reports = append(h.reports, n.call)
}

// ---------------------------------------------------------------------------
// Answers to the radio
// ---------------------------------------------------------------------------

func (h *Handler) stopReplies() {
	h.ack.stop()
	h.errAck.stop()
	h.info = infoNone
	h.infoWait.stop()
	h.infoFollow.stop()
	h.echo.wait.stop()
	h.echo.playing = false
	h.echo.frames = nil
}

func (h *Handler) clockReplies(ms int) {
	if h.net.active || h.rf.state.active() {
		return
	}
	if h.ack.tick(ms) {
		hdr := newHeader(h.gateway, h.callsign, h.rf.hdr.my1(), h.callsign, "")
		hdr[0] = flagUnavailable
		h.pushText(hdr, h.ackText())
	}
	if h.errAck.tick(ms) {
		hdr := newHeader(h.callsign, h.callsign, h.rf.hdr.my1(), h.callsign, "")
		hdr[0] = flagUnavailable
		h.pushText(hdr, h.ackText())
	}

	ready, over := h.infoWait.tick(ms), h.infoFollow.tick(ms)
	i := h.link.status()
	switch {
	case h.info == infoStatus && ready:
		h.pushInfo(i)
		h.info = infoNone
		if i.state == linkTrying {
			h.info = infoFollow
			h.infoFollow.start(followUp)
		}
	case h.info == infoFollow && over:
		h.info = infoNone
	case h.info == infoFollow && i.state != linkTrying:
		h.info = infoNone
		h.infoFollow.stop()
		h.pushInfo(i)
	}

	if h.echo.wait.tick(ms) {
		h.echo.playing = true
		h.echo.out, h.echo.elapsed = 0, 0
		h.pushHeader(newHeader(h.gateway, h.callsign, "CQCQCQ", h.callsign, "ECHO"))
	}
	if h.echo.playing {
		h.echo.elapsed += ms
		for h.echo.out < h.echo.elapsed/frameMs {
			if h.echo.out == len(h.echo.frames) {
				h.push(mode.TagEOT, nil)
				h.echo.playing = false
				h.echo.frames = nil
				break
			}
			h.push(mode.TagData, h.echo.frames[h.echo.out][:])
			h.echo.out++
		}
	}
}

func (h *Handler) ackText() string {
	ber := h.rfBER()
	if i := h.link.status(); i.state == linkUp {
		return fmt.Sprintf("%-8.8s  BER: %.1f%%", i.target.call(), ber)
	}
	return fmt.Sprintf("BER: %.1f%%", ber)
}

func (h *Handler) pushInfo(i linkInfo) {
	text := "Not linked"
	switch {
	case h.unknown != "":
		text = h.unknown + " unknown"
		h.unknown = ""
	case i.state == linkTrying:
		text = "Linking to " + i.target.call()
	case i.state == linkUp:
		text = "Linked to " + i.target.call()
	case i.state == linkFailed:
		text = "No link to " + i.target.call()
	}
	h.pushText(newHeader(h.gateway, h.callsign, "CQCQCQ", h.callsign, "INFO"), text)
}

// pushText sends a short silent transmission with a text of up to 20 characters.
func (h *Handler) pushText(hdr header, text string) {
	h.pushHeader(hdr)
	v := nullFrame(0)
	h.push(mode.TagData, v[:])
	slow := textFrames(text)
	for i := 0; i < 19; i++ {
		v = nullFrame(1)
		if i < len(slow) {
			v.setSlow(slow[i][:])
		}
		h.push(mode.TagData, v[:])
	}
	h.push(mode.TagEOT, nil)
}

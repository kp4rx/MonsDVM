// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost) and YSFClients
// (https://github.com/g4klx/YSFClients):
//   YSFControl.cpp, YSFNetwork.cpp, YSFGateway.cpp
//
// Copyright (C) 2009-2014,2015-2021,2023,2025,2026 Jonathan Naylor, G4KLX
//
// YSFControl.cpp is licensed under the GNU General Public License, version 2
// only; the others under version 2 or (at your option) any later version.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

// Package ysf is System Fusion: the radio side of MMDVMHost and the YSF, FCS and
// Wires-X parts of YSFGateway, connected in memory.
package ysf

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/mode"
)

const (
	modemLen  = 2 + frameLen // tag, control byte, frame
	packetLen = 155          // YSFD, 3 callsigns, counter, frame

	offVia     = 4
	offSource  = 14
	offDest    = 24
	offCounter = 34
	offFrame   = 35

	maxQueue      = 40 // frames of 100 ms, as upstream's 5000 bytes
	maxRX         = 16
	maxTX         = 32
	watchdogMS    = 1500
	reportMS      = 1000
	wiresPaceMS   = 90
	wiresBusyMS   = 3000
	blankCallsign = "          "
)

type rfState uint8

const (
	rfListening rfState = iota
	rfAudio
	rfData
	rfRejected
)

// timer counts up to its limit and stays expired until it is stopped.
type timer struct {
	running   bool
	ms, limit uint32
}

func (t *timer) start()        { t.running, t.ms = true, 0 }
func (t *timer) stop()         { t.running, t.ms = false, 0 }
func (t *timer) expired() bool { return t.running && t.ms >= t.limit }
func (t *timer) clock(ms uint32) {
	if t.running && t.ms < t.limit {
		t.ms += ms
	}
}

// packet is a data packet, with the link it belongs to.
type packet struct {
	gen  uint32
	data [packetLen]byte
}

// Handler is the System Fusion mode.
type Handler struct {
	d            mode.Deps
	callsign     string // 10 characters
	own          string // without padding
	duplex       bool
	selfOnly     bool
	lowDeviation bool
	wiresX       bool

	mu      sync.Mutex
	enabled bool
	queue   [][]byte // for the modem

	rf         rfState
	rfTimeout  timer
	rfPayload  payload
	lastFICH   fich
	rfDest     string
	rfFrames   uint32
	rfErrs     int
	rfBits     int
	rssi       int // of the last frame
	rssiSum    int
	rssiCount  int
	rfCall     mode.Call
	rfReportMS uint32

	netActive   bool
	netTimeout  timer
	netWatchdog timer
	netPayload  payload
	netTag      string // the sender being received, "" for any
	netOwn      bool   // a Wires-X reply, not a call
	netSource   string
	netDest     string
	netFrames   uint32
	netLost     uint32
	netN        byte
	netCall     mode.Call
	netReported bool
	netReportMS uint32

	rx, tx chan packet

	link  link
	wires wires

	// Reports and log lines, sent after mu is released.
	calls []mode.Call
	logs  []logLine

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	retryMin, retryMax time.Duration
	pollYSF, pollFCS   time.Duration
	lostAfter          time.Duration
	wiresDelay         time.Duration
}

type logLine struct{ level, text string }

// New creates the mode. It does nothing until Start.
func New(d mode.Deps) *Handler {
	c := d.Config
	own := strings.ToUpper(strings.TrimSpace(c.General.Callsign))
	if len(own) > callsignLen {
		own = own[:callsignLen]
	}
	timeout := c.General.Timeout
	if timeout <= 0 {
		timeout = 240
	}
	h := &Handler{
		d:            d,
		callsign:     pad(own, callsignLen),
		own:          own,
		duplex:       c.General.Duplex,
		selfOnly:     c.Modes.YSF.SelfOnly,
		lowDeviation: c.Modes.YSF.LowDeviation,
		wiresX:       c.Modes.YSF.WiresX,
		enabled:      true,
		rx:           make(chan packet, maxRX),
		tx:           make(chan packet, maxTX),

		retryMin:   5 * time.Second,
		retryMax:   5 * time.Minute,
		pollYSF:    5 * time.Second,
		pollFCS:    800 * time.Millisecond,
		lostAfter:  120 * time.Second,
		wiresDelay: time.Second,
	}
	h.rfTimeout.limit = uint32(timeout) * 1000
	h.netTimeout.limit = uint32(timeout) * 1000
	h.netWatchdog.limit = watchdogMS
	h.rfPayload.uplink, h.rfPayload.downlink = h.callsign, h.callsign
	h.netPayload.downlink = h.callsign
	h.link.target = strings.TrimSpace(c.Modes.YSF.Reflector)
	h.initWires()
	return h
}

func (h *Handler) ID() mode.ID { return mode.YSF }

// Start starts the link to the reflector and the Wires-X replies.
func (h *Handler) Start(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctx != nil {
		return nil
	}
	h.ctx, h.cancel = context.WithCancel(ctx)
	ctx = h.ctx
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		h.runLink(ctx)
	}()
	if h.wiresX {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			h.runWires(ctx)
		}()
	}
	return nil
}

func (h *Handler) Stop() {
	h.mu.Lock()
	cancel := h.cancel
	h.endCalls()
	h.unlock()
	if cancel == nil {
		return
	}
	cancel()
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

// unlock releases mu, then sends the reports: Report may call back.
func (h *Handler) unlock() {
	calls, logs := h.calls, h.logs
	h.calls, h.logs = nil, nil
	h.mu.Unlock()
	for _, l := range logs {
		h.d.Logf(l.level, "%s", l.text)
	}
	for _, c := range calls {
		h.d.Report(c)
	}
}

func (h *Handler) logf(level, format string, args ...any) {
	h.logs = append(h.logs, logLine{level, fmt.Sprintf(format, args...)})
}

// ---------------------------------------------------------------------------
// Radio
// ---------------------------------------------------------------------------

func (h *Handler) WriteModem(in []byte) bool {
	h.mu.Lock()
	defer h.unlock()
	if !h.enabled || len(in) == 0 {
		return false
	}
	if in[0] == mode.TagLost {
		if h.rf == rfAudio || h.rf == rfData {
			h.endRF("transmission lost")
		}
		h.rf = rfListening
		h.rfPayload.reset()
		return false
	}
	if len(in) < modemLen {
		return false
	}
	frame := make([]byte, modemLen)
	copy(frame, in)

	if len(in) == modemLen+2 {
		if raw := uint16(in[modemLen])<<8 | uint16(in[modemLen+1]); raw != 0 {
			h.rssi = h.d.RSSI(raw)
			h.rssiSum += h.rssi
			h.rssiCount++
		}
	}

	var f fich
	valid := f.decode(frame[2:])
	if valid {
		h.lastFICH = f
	} else {
		// Go on from the last one. Upstream counts the frame number up twice in
		// V/D and data FR mode, which puts the wrong callsign into V/D 2 frames.
		l := &h.lastFICH
		if l.fi() == fiCommunications && l.ft() > 0 {
			if l.fn() < l.ft() {
				l.setFN(l.fn() + 1)
			} else {
				l.setFN(0)
				if l.bt() > 0 {
					l.setBN(l.bn() + 1)
				}
			}
		}
		l.setFI(fiCommunications)
	}
	return h.rfFrame(frame, valid)
}

// rfFrame merges upstream's processVWData, processDNData and processFRData.
func (h *Handler) rfFrame(frame []byte, valid bool) bool {
	f := &h.lastFICH
	active := rfAudio
	if f.dt() == dtDataFR {
		active = rfData
	}
	body := frame[2:]

	switch {
	case valid && f.fi() == fiHeader:
		if h.rf != rfListening || !h.rfPayload.header(body) {
			return false
		}
		if h.startRF(active, "header") {
			h.sendRF(frame, false)
		}
		return true

	case valid && f.fi() == fiTerminator:
		if h.rf == rfRejected {
			h.rfPayload.reset()
			h.rf = rfListening
		} else if h.rf == active {
			h.rfPayload.header(body)
			h.sendRF(frame, true)
			h.endRF("end of transmission")
		}
		return false

	case h.rf == active:
		switch f.dt() {
		case dtVoiceFR:
			if !valid {
				f.setFT(0)
				f.setFN(0)
			}
			if f.fn() == 0 && f.ft() == 1 {
				// The first frame after the header has callsigns in place of
				// three of the five voice frames.
				voiceFRData(body)
				h.countRF(voiceFRAudio(body, 3), 288)
			} else {
				h.countRF(voiceFRAudio(body, 0), 720)
			}
		case dtVDMode1:
			h.rfPayload.vd1Data(body, f.fn(), false)
			h.countRF(vd1Audio(body), 235)
		case dtVDMode2:
			h.rfPayload.vd2Data(body, f.fn(), false)
			h.countRF(vd2Audio(body), 405)
		case dtDataFR:
			h.rfPayload.dataFR(body, f.fn(), false)
		}
		h.sendRF(frame, false)
		return true

	case valid && h.rf == rfListening:
		return h.lateEntry(frame)
	}
	return false
}

// lateEntry starts a call without its header, as soon as the callsigns are known.
func (h *Handler) lateEntry(frame []byte) bool {
	f := &h.lastFICH
	body := frame[2:]
	ok := false
	switch f.dt() {
	case dtVDMode1:
		ok = h.rfPayload.vd1Data(body, f.fn(), false)
	case dtVDMode2:
		ok = h.rfPayload.vd2Data(body, f.fn(), false)
	}
	if !ok || h.rfPayload.source == "" || !f.group() && h.rfPayload.dest == "" {
		return false
	}
	if !h.startRF(rfAudio, "late entry") {
		return true
	}

	header := make([]byte, modemLen)
	dest := "**********"
	if !f.group() {
		dest = h.rfDest
	}
	writeBlock(header[2:], half1, 9, []byte(dest+h.rfPayload.source))
	writeBlock(header[2:], half2, 9, []byte(blankCallsign+blankCallsign))
	fi := f.fi()
	f.setFI(fiHeader)
	h.sendRF(header, false)
	f.setFI(fi)

	h.rfFrames = 0 // upstream does not count the header it adds
	h.sendRF(frame, false)
	return true
}

// startRF returns false if the station may not use this hotspot.
func (h *Handler) startRF(state rfState, how string) bool {
	f := &h.lastFICH
	source := clean(h.rfPayload.source)
	if h.selfOnly && !h.ownCallsign(h.rfPayload.source) {
		h.logf("INFO", "YSF: rejected %s, only %s may use this hotspot", source, h.own)
		h.rf = rfRejected
		return false
	}
	h.rfDest = "ALL       "
	if !f.group() {
		h.rfDest = h.rfPayload.dest
	}
	h.rf = state
	h.rfFrames, h.rfErrs, h.rfBits = 0, 0, 0
	if state == rfAudio {
		h.rfTimeout.start()
	}
	// Forget the frames before the call.
	if h.rssiCount > 1 {
		h.rssiSum, h.rssiCount = h.rssi, 1
	}
	h.rfCall = mode.Call{
		Mode: mode.YSF, FromRF: true, Active: true, Started: time.Now(),
		Callsign: source, Dst: clean(h.rfDest), Private: f.cm() == cmIndividual,
		Text: dgText(f.dgID()),
	}
	h.logf("INFO", "YSF: RF %s from %s to %s %s", how, source, h.rfCall.Dst, h.rfCall.Text)
	h.reportRF()
	return true
}

func (h *Handler) countRF(errs, bits int) {
	h.rfErrs += errs
	h.rfBits += bits
}

// sendRF completes a frame and passes it to the network and, in duplex, to the
// transmitter.
func (h *Handler) sendRF(frame []byte, end bool) {
	body := frame[2:]
	addSync(body)
	f := h.lastFICH
	f.encode(body)
	frame[0], frame[1] = mode.TagData, 0
	if end {
		frame[0] = mode.TagEOT
	}
	count := byte(h.rfFrames & 0x7F)
	h.rfFrames++

	h.wiresFrame(body, &f)
	if h.rfTimeout.expired() {
		return
	}
	h.sendNetwork(body, count, end)

	if h.duplex && !h.netActive {
		f.setMR(mrBusy)
		f.setDev(h.lowDeviation)
		f.encode(body)
		h.enqueue(frame)
	}
}

func (h *Handler) endRF(how string) {
	h.rfCall.Active = false
	h.reportRF()
	c := &h.rfCall
	h.logf("INFO", "YSF: RF %s from %s, %.1f s, BER %.1f%%", how, c.Callsign, c.Seconds, c.BER)
	h.rf = rfListening
	h.rfTimeout.stop()
	h.rfPayload.reset()
	h.rssiSum, h.rssiCount = 0, 0
	if !h.netActive {
		h.netTag = ""
	}
}

func (h *Handler) reportRF() {
	c := &h.rfCall
	c.Network = ""
	if h.link.connected {
		c.Network = h.link.name
	}
	c.Seconds = float64(h.rfFrames) / 10
	if h.rfBits > 0 {
		c.BER = float64(h.rfErrs) * 100 / float64(h.rfBits)
	}
	if h.rssiCount > 0 {
		c.RSSI = h.rssiSum / h.rssiCount
	}
	h.rfReportMS = 0
	h.calls = append(h.calls, *c)
}

// ownCallsign accepts the station's callsign, alone or with a suffix.
func (h *Handler) ownCallsign(source string) bool {
	rest, ok := strings.CutPrefix(source, h.own)
	return ok && h.own != "" && (rest == "" || strings.IndexByte(" -/", rest[0]) >= 0)
}

// ---------------------------------------------------------------------------
// Network
// ---------------------------------------------------------------------------

// sendNetwork passes a frame from the radio to the reflector.
func (h *Handler) sendNetwork(body []byte, count byte, end bool) {
	if h.link.target == "" {
		return
	}
	// XLX reflectors act on Wires-X commands themselves, but these are for us.
	if h.wiresX && h.link.xlx && h.lastFICH.dt() == dtDataFR {
		return
	}
	p := packet{gen: h.link.gen}
	copy(p.data[:], "YSFD")
	copy(p.data[offVia:], h.callsign)
	copy(p.data[offSource:], pad(h.rfPayload.source, callsignLen))
	copy(p.data[offDest:], pad(h.rfDest, callsignLen))
	p.data[offCounter] = count << 1
	if end {
		p.data[offCounter] |= 1
	}
	copy(p.data[offFrame:], body)
	select {
	case h.tx <- p:
	default:
	}
}

// readNetwork takes the next packet, if any: one per call, since each costs
// noticeable time on a slow CPU.
func (h *Handler) readNetwork() {
	select {
	case p := <-h.rx:
		if p.gen == h.link.gen && h.enabled && h.wires.busyMS == 0 {
			h.netPacket(p.data[:], false)
		}
	default:
	}
}

// netPacket transmits a packet from the reflector or, if own is set, one of a
// Wires-X reply.
func (h *Handler) netPacket(data []byte, own bool) {
	end := data[offCounter]&1 != 0
	n := data[offCounter] >> 1

	// Follow one sender at a time.
	via := string(data[offVia:][:callsignLen])
	if h.netTag != "" && h.netTag != via {
		return
	}
	h.netTag = via
	if end || via == blankCallsign {
		h.netTag = ""
	}

	if h.rf != rfListening && !h.netActive {
		return
	}
	h.netWatchdog.start()
	keep := own || via == h.callsign

	body := data[offFrame:]
	var f fich
	valid := f.decode(body)

	if !h.netTimeout.running {
		if end {
			return
		}
		h.netTimeout.start()
		h.netPayload.reset()
		h.netActive, h.netOwn = true, own
		h.netSource = string(data[offSource:][:callsignLen])
		h.netDest = string(data[offDest:][:callsignLen])
		h.netFrames, h.netLost = 0, 0
		h.netReported, h.netReportMS = false, 0
		h.netCall = mode.Call{Mode: mode.YSF, Active: true, Started: time.Now(), Network: h.link.name}
	} else {
		if h.netN == n {
			return // duplicate
		}
		// A large step is a restarted or late sender, not loss.
		if gap := (n - h.netN) & 0x7F; gap < 32 {
			h.netLost += uint32(gap) - 1
		}
	}

	if valid {
		h.netFrame(body, &f, keep)
	}

	out := make([]byte, modemLen)
	out[0] = mode.TagData
	if end {
		out[0] = mode.TagEOT
	}
	copy(out[2:], body)
	if !h.netTimeout.expired() {
		h.enqueue(out)
	}
	h.netFrames++
	h.netN = n

	if end {
		h.endNet("end of transmission")
	}
}

func (h *Handler) netFrame(body []byte, f *fich, keep bool) {
	if h.netDest == blankCallsign && f.group() {
		h.netDest = "ALL       "
	}
	f.setVoIP()
	f.setMR(mrBusy)
	f.setDev(h.lowDeviation)
	f.encode(body)

	p := &h.netPayload
	switch f.fi() {
	case fiHeader, fiTerminator:
		p.header(body)
	case fiCommunications:
		switch f.dt() {
		case dtVDMode1:
			p.vd1Data(body, f.fn(), keep)
			vd1Audio(body)
		case dtVDMode2:
			p.vd2Data(body, f.fn(), keep)
			vd2Audio(body)
		case dtDataFR:
			p.dataFR(body, f.fn(), keep)
		case dtVoiceFR:
			if f.fn() == 0 && f.ft() == 1 {
				voiceFRData(body)
				voiceFRAudio(body, 3)
			} else {
				voiceFRAudio(body, 0)
			}
		}
	}

	if h.netSource == blankCallsign && p.source != "" {
		h.netSource = p.source
	}
	if h.netDest == blankCallsign && p.dest != "" {
		h.netDest = p.dest
	}
	c := &h.netCall
	source, dest, text := clean(h.netSource), clean(h.netDest), dgText(f.dgID())
	if source != "" && (!h.netReported || source != c.Callsign || dest != c.Dst || text != c.Text) {
		if !h.netReported && !h.netOwn {
			h.logf("INFO", "YSF: network call from %s to %s %s at %s", source, dest, text, h.link.name)
		}
		c.Callsign, c.Dst, c.Text, c.Private = source, dest, text, f.cm() == cmIndividual
		h.reportNet()
	}
}

func (h *Handler) endNet(how string) {
	if h.netReported {
		h.netCall.Active = false
		h.reportNet()
		c := &h.netCall
		h.logf("INFO", "YSF: network %s from %s, %.1f s, %.0f%% packet loss", how, c.Callsign, c.Seconds, c.Loss)
	}
	h.netActive, h.netOwn = false, false
	h.netTimeout.stop()
	h.netWatchdog.stop()
	h.netPayload.reset()
	h.netTag = ""
}

func (h *Handler) reportNet() {
	h.netReportMS = 0
	if h.netOwn {
		return
	}
	c := &h.netCall
	c.Seconds = float64(h.netFrames) / 10
	if h.netFrames > 0 {
		c.Loss = float64(h.netLost) * 100 / float64(h.netFrames+h.netLost)
	}
	h.netReported = true
	h.calls = append(h.calls, *c)
}

// ---------------------------------------------------------------------------
// Both
// ---------------------------------------------------------------------------

func (h *Handler) enqueue(frame []byte) {
	if len(h.queue) >= maxQueue {
		h.logf("WARN", "YSF: transmit queue is full")
		return
	}
	h.queue = append(h.queue, frame)
}

func (h *Handler) ReadModem() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.queue) == 0 {
		return nil
	}
	frame := h.queue[0]
	h.queue[0] = nil
	h.queue = h.queue[1:]
	return frame
}

func (h *Handler) Enable(on bool) {
	h.mu.Lock()
	defer h.unlock()
	if on == h.enabled {
		return
	}
	h.endCalls()
	h.enabled = on
}

// endCalls drops everything that is being received or sent.
func (h *Handler) endCalls() {
	h.queue = nil
	h.wires.out = nil
	for {
		select {
		case <-h.rx:
			continue
		default:
		}
		break
	}
	if h.rf == rfAudio || h.rf == rfData {
		h.endRF("transmission stopped")
	}
	h.rf = rfListening
	h.rfPayload.reset()
	if h.netActive {
		h.endNet("transmission stopped")
	}
	h.netTag = ""
}

func (h *Handler) Clock(ms uint32) {
	h.mu.Lock()
	defer h.unlock()

	h.wires.busyMS -= min(ms, h.wires.busyMS)
	h.wires.paceMS += ms
	if h.wires.paceMS >= wiresPaceMS && len(h.wires.out) > 0 {
		h.wires.paceMS = 0
		p := h.wires.out[0]
		h.wires.out = h.wires.out[1:]
		if h.enabled {
			h.netPacket(p, true)
		}
	} else {
		h.readNetwork()
	}
	if !h.enabled {
		return
	}

	h.rfTimeout.clock(ms)
	h.netTimeout.clock(ms)
	if h.netActive {
		h.netWatchdog.clock(ms)
		if h.netWatchdog.expired() {
			h.endNet("transmission lost")
		}
	}

	if h.rf == rfAudio || h.rf == rfData {
		if h.rfReportMS += ms; h.rfReportMS >= reportMS {
			h.reportRF()
		}
	}
	if h.netActive {
		if h.netReportMS += ms; h.netReportMS >= reportMS {
			h.reportNet()
		}
	}
}

func (h *Handler) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rf != rfListening || h.netActive
}

func dgText(id byte) string {
	if id == 0 {
		return ""
	}
	return fmt.Sprintf("DG-ID %d", id)
}

// clean makes a callsign from the air or the network fit to show.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s != "" && strings.Trim(s, "*") == "" {
		return "ALL"
	}
	return s
}

// pad cuts or fills s to n characters.
func pad(s string, n int) string {
	if len(s) >= n {
		return s[:n]
	}
	return s + strings.Repeat(" ", n-len(s))
}

// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   M17Control.cpp, M17Control.h, M17Network.cpp
//
// Copyright (C) 2020,2021,2023,2025 Jonathan Naylor G4KLX
//
// M17Control.cpp is licensed under the GNU General Public License, version 2
// only; the other files under version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package m17

import (
	"encoding/binary"
	"math/rand/v2"
	"strings"
	"time"

	"monsdvm/internal/mode"
)

const (
	modemFrame = 2 + frameBytes // tag, control, frame
	netFrame   = 54             // "M17 ", stream ID, link setup without CRC, frame number, payload, CRC

	maxModemQueue = 5000 / (modemFrame + 1)
	netWatchdog   = 1500 // ms

	framesPerSecond = 25
)

var (
	syncLinkSetup = [syncBytes]byte{0x55, 0xF7}
	syncStream    = [syncBytes]byte{0xFF, 0x5D}
	syncEOT       = [syncBytes]byte{0x55, 0x5D}

	silence3200 = [8]byte{0x01, 0x00, 0x09, 0x43, 0x9C, 0xE4, 0x21, 0x08}
	silence1600 = [8]byte{0x0C, 0x41, 0x09, 0x03, 0x0C, 0x41, 0x09, 0x03}

	scrambler = [frameBytes - syncBytes]byte{
		0xD6, 0xB5, 0xE2, 0x30, 0x82, 0xFF, 0x84, 0x62, 0xBA, 0x4E, 0x96, 0x90, 0xD8, 0x98, 0xDD, 0x5D,
		0x0C, 0xC8, 0x52, 0x43, 0x91, 0x1D, 0xF8, 0x6E, 0x68, 0x2F, 0x35, 0xDA, 0x14, 0xEA, 0xCD, 0x76,
		0x19, 0x8D, 0xD5, 0x80, 0xD1, 0x33, 0x87, 0x13, 0x57, 0x18, 0x2D, 0x29, 0x78, 0xC3}
)

const interleaved = (frameBytes - syncBytes) * 8

// interleave is its own inverse. The polynomial gives upstream's table.
func interleave(in, out []byte) {
	for i := 0; i < interleaved; i++ {
		setBit(out, (45*i+92*i*i)%interleaved, bit(in, i))
	}
}

// Frames for the modem. body is the frame without the sync.

func newFrame(tag byte, sync [syncBytes]byte, body []byte) []byte {
	f := make([]byte, modemFrame)
	f[0] = tag
	copy(f[2:], sync[:])
	out := f[2+syncBytes:]
	interleave(body, out)
	for i := range out {
		out[i] ^= scrambler[i]
	}
	return f
}

func headerFrame(l *lsf) []byte {
	var body [frameBytes - syncBytes]byte
	l.seal()
	encodeConv(l[:], body[:], lsfBytes*8, puncturedLSF)
	return newFrame(mode.TagHeader, syncLinkSetup, body[:])
}

func streamFrame(l *lsf, n int, data []byte) []byte {
	var body [frameBytes - syncBytes]byte
	l.seal()
	encodeLICH(l, n, body[:])
	encodeConv(data, body[lichFECBytes:], dataBytes*8, puncturedData)
	return newFrame(mode.TagData, syncStream, body[:])
}

func eotFrame() []byte {
	f := make([]byte, 2, modemFrame)
	f[0] = mode.TagEOT
	for len(f) < modemFrame {
		f = append(f, syncEOT[:]...)
	}
	return f
}

// openFrame returns the body of a frame from the modem.
func openFrame(frame []byte) (body [frameBytes - syncBytes]byte) {
	var in [frameBytes - syncBytes]byte
	for i := range in {
		in[i] = frame[2+syncBytes+i] ^ scrambler[i]
	}
	interleave(in[:], body[:])
	return body
}

type rfState uint8

const (
	rfListening rfState = iota
	rfLateEntry         // a signal without a link setup frame so far
	rfVoice
	rfVoiceData
	rfRejected
)

// timer counts up to a limit in ms; a limit of 0 never expires.
type timer struct{ elapsed, limit uint32 }

func (t *timer) clock(ms uint32) {
	if t.elapsed < t.limit {
		t.elapsed += ms
	}
}
func (t *timer) expired() bool { return t.limit > 0 && t.elapsed >= t.limit }

// rfCall is the state of a transmission from the radio.
type rfCall struct {
	call       mode.Call
	timeout    timer
	reported   uint32
	repeated   lsf // for the transmitter
	forwarded  lsf // for the network
	collecting lsf
	collected  *lsf
	n          int // fragment number
	lsfCount   int
	streamID   uint16
	text       textCollector

	frames, errs, bits int
	rssiSum, rssiCount int
}

// netCall is the state of a transmission from the network.
type netCall struct {
	call     mode.Call
	timeout  timer
	watchdog timer
	reported uint32
	streamID uint16
	lsf      lsf
	n        int
	fn       uint16
	text     textCollector

	frames, lost int
}

// netPacket is a stream frame from the reflector or the echo.
type netPacket struct {
	data [netFrame]byte
	from string // reflector, "" for the echo
}

// firstWord gives a callsign without its module letter.
func firstWord(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

func (h *Handler) WriteModem(frame []byte) bool {
	h.mu.Lock()
	defer h.unlock()
	if !h.enabled || len(frame) == 0 {
		return false
	}
	tag := frame[0]
	r := &h.rf
	switch tag {
	case mode.TagLost:
		h.endRF("lost")
		return false
	case mode.TagEOT:
		return h.rfEnd()
	case mode.TagHeader, mode.TagData:
	default:
		return false
	}
	if len(frame) < modemFrame {
		return false
	}
	body := openFrame(frame)

	if h.rfState == rfListening && tag == mode.TagHeader {
		h.rf = rfCall{}
		h.rfState = rfLateEntry // unless the frame is good
		var l lsf
		errs := decodeConv(body[:], l[:], lsfBytes*8, puncturedLSF)
		if !l.valid() {
			return false
		}
		if !h.startRF(&l, false) {
			return false
		}
		r.errs, r.bits = errs, interleaved
		h.addRSSI(frame)
		h.reportRF()
		return true
	}
	if tag != mode.TagData {
		return false
	}

	if h.rfState == rfListening {
		h.rf = rfCall{}
		h.rfState = rfLateEntry
	}
	frag, n, ok := decodeLICH(body[:])

	switch h.rfState {
	case rfLateEntry:
		if !ok {
			return false
		}
		// The link setup frame is repeated in pieces in the stream frames.
		r.collecting.setFragment(frag, n)
		if !r.collecting.valid() {
			return false
		}
		l := r.collecting
		h.rf = rfCall{}
		if !h.startRF(&l, true) {
			return false
		}
		r.n = n
		h.addRSSI(frame)
		h.reportRF()
	case rfVoice, rfVoiceData:
		h.addRSSI(frame)
	default:
		return false
	}

	// Keep looking at the running link setup frame, its META field may change.
	if ok {
		r.collecting.setFragment(frag, n)
		if r.collecting.valid() {
			l := r.collecting
			r.collected, r.collecting = &l, lsf{}
			if text, ok := r.text.add(&l); ok {
				r.call.Text = text
				h.reportRF()
			}
		}
	}
	if r.n == 0 && r.collected != nil {
		r.forwarded, r.collected = *r.collected, nil
		// Every eighth time the repeater tells whose signal it is.
		r.lsfCount++
		h.makeRepeated(r.lsfCount > 7)
		if r.lsfCount > 7 {
			r.lsfCount = 0
		}
	}

	var data [dataBytes]byte
	r.errs += decodeConv(body[lichFECBytes:], data[:], dataBytes*8, puncturedData)
	r.bits += 272
	if h.duplex {
		h.queueRF(streamFrame(&r.repeated, r.n, data[:]))
	}
	data[0] &= 0x7F // an end marker here can only be an error
	h.sendNetwork(data[:])
	r.frames++
	r.n = (r.n + 1) % 6
	return true
}

// startRF checks a link setup frame from the radio and starts the call.
func (h *Handler) startRF(l *lsf, late bool) bool {
	r := &h.rf
	h.rfState = rfListening
	if l.stream() == packetType {
		return false
	}
	source, dest := l.source(), l.dest()
	if can := l.can(); can != h.d.Config.Modes.M17.CAN {
		if !late {
			h.logf("INFO", "[M17] Call from %s ignored, its CAN is %d", source, can)
		}
		return false
	}
	h.rfState = rfRejected
	if l.encryption() != encryptionNone {
		h.logf("INFO", "[M17] Encrypted call from %s to %s rejected", source, dest)
		return false
	}
	if h.d.Config.Modes.M17.SelfOnly && (h.callsign == "" || !strings.HasPrefix(source, h.callsign)) {
		h.logf("INFO", "[M17] Call from %s to %s rejected, only %s may transmit", source, dest, h.callsign)
		return false
	}
	switch l.dataType() {
	case typeVoice:
		h.rfState = rfVoice
	case typeVoiceData:
		h.rfState = rfVoiceData
	default:
		return false // data without voice is not repeated or forwarded upstream either
	}

	r.forwarded = *l
	r.timeout.limit = h.timeout
	r.streamID = uint16(1 + rand.IntN(0xFFFE))
	r.call = mode.Call{Mode: mode.M17, FromRF: true, Active: true, Started: time.Now(),
		Callsign: firstWord(source), Dst: strings.TrimSpace(dest)}
	h.logf("INFO", "[M17] RF call from %s to %s", source, dest)
	h.makeRepeated(true)
	if h.duplex {
		h.queueRF(headerFrame(&r.repeated))
	}
	return true
}

// makeRepeated derives what the hotspot transmits from what it receives.
func (h *Handler) makeRepeated(callsigns bool) {
	r := &h.rf
	r.repeated = r.forwarded
	if callsigns {
		r.repeated.setCallsigns(r.forwarded.source(), "")
	}
	encodeCallsign(h.callsign, r.repeated[6:])
}

// rfEnd handles the end of a transmission. Upstream stays in the states without a
// call until the modem loses the signal, which it does not report after an end.
func (h *Handler) rfEnd() bool {
	if h.rfState != rfVoice && h.rfState != rfVoiceData {
		h.rfState = rfListening
		return false
	}
	if h.duplex {
		h.queueRF(eotFrame())
	}
	data := [dataBytes]byte{0x80, 0x00} // the end marker, with silence
	if h.rfState == rfVoice {
		copy(data[2:], silence3200[:])
		copy(data[10:], silence3200[:])
	} else {
		copy(data[2:], silence1600[:])
	}
	h.sendNetwork(data[:])
	h.endRF("ended")
	return true
}

func (h *Handler) endRF(how string) {
	if h.rf.call.Active {
		h.rf.call.Active = false
		h.reportRF()
		c := &h.rf.call
		h.logf("INFO", "[M17] RF call from %s to %s %s, %.1f s, BER %.1f%%", c.Callsign, c.Dst, how, c.Seconds, c.BER)
	}
	h.rf = rfCall{}
	h.rfState = rfListening
}

func (h *Handler) addRSSI(frame []byte) {
	if len(frame) != modemFrame+2 {
		return
	}
	if v := h.d.RSSI(binary.BigEndian.Uint16(frame[modemFrame:])); v != 0 {
		h.rf.rssiSum += v
		h.rf.rssiCount++
	}
}

func (h *Handler) reportRF() {
	r := &h.rf
	c := &r.call
	c.Seconds = float64(r.frames) / framesPerSecond
	if r.bits > 0 {
		c.BER = float64(r.errs) * 100 / float64(r.bits)
	}
	if r.rssiCount > 0 {
		c.RSSI = r.rssiSum / r.rssiCount
	}
	c.Network = ""
	if h.status.Connected && c.Dst != "ECHO" && c.Dst != "UNLINK" {
		c.Network = h.status.Target
	}
	r.reported = 0
	h.reports = append(h.reports, *c)
}

// sendNetwork hands a frame from the radio to the gateway.
func (h *Handler) sendNetwork(data []byte) {
	r := &h.rf
	if r.timeout.expired() {
		return
	}
	var p [netFrame]byte
	copy(p[:], "M17 ")
	binary.BigEndian.PutUint16(p[4:], r.streamID)
	copy(p[6:34], r.forwarded[:])
	copy(p[34:52], data)
	select {
	case h.toNet <- p:
	default:
	}
}

func (h *Handler) queueRF(f []byte) {
	if h.net.call.Active || h.rf.timeout.expired() {
		return
	}
	h.queueModem(f)
}

func (h *Handler) queueNet(f []byte) {
	if !h.net.timeout.expired() {
		h.queueModem(f)
	}
}

func (h *Handler) queueModem(f []byte) {
	if len(h.modemQueue) < maxModemQueue {
		h.modemQueue = append(h.modemQueue, f)
	}
}

func (h *Handler) ReadModem() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.modemQueue) == 0 {
		return nil
	}
	f := h.modemQueue[0]
	h.modemQueue[0] = nil
	h.modemQueue = h.modemQueue[1:]
	return f
}

func (h *Handler) rfActive() bool { return h.rfState == rfVoice || h.rfState == rfVoiceData }

// fromNetwork handles a stream frame from the reflector.
func (h *Handler) fromNetwork(p *netPacket) {
	if !h.enabled {
		return
	}
	nc := &h.net
	id := binary.BigEndian.Uint16(p.data[4:])
	if nc.call.Active {
		if id != nc.streamID {
			return
		}
	} else if h.rfActive() || h.rfState == rfRejected {
		return
	}

	var l lsf
	copy(l[:lsfBytes-2], p.data[6:])
	if l.encryption() != encryptionNone {
		return
	}
	fn := binary.BigEndian.Uint16(p.data[34:])

	if !nc.call.Active {
		if t := l.dataType(); t != typeVoice && t != typeVoiceData {
			return
		}
		source, dest := l.source(), l.dest()
		h.net = netCall{streamID: id, fn: fn&0x7FFF - 1, timeout: timer{limit: h.timeout}, watchdog: timer{limit: netWatchdog}}
		nc.call = mode.Call{Mode: mode.M17, Active: true, Started: time.Now(),
			Callsign: firstWord(source), Dst: strings.TrimSpace(dest), Network: p.from}
		h.logf("INFO", "[M17] Network call from %s to %s", source, dest)
		h.setNetLSF(&l)
		h.queueNet(headerFrame(&nc.lsf))
		h.reportNet()
	}
	nc.watchdog.elapsed = 0

	// The META field may change, but only at the start of a link setup frame.
	if nc.n == 0 {
		if text, ok := nc.text.add(&l); ok {
			nc.call.Text = text
			h.reportNet()
		}
		h.setNetLSF(&l)
	}
	if gap := int((fn - nc.fn - 1) & 0x7FFF); gap < 10*framesPerSecond {
		nc.lost += gap
	}
	nc.fn = fn

	var data [dataBytes]byte
	copy(data[:], p.data[34:52])
	data[0] &= 0x7F
	h.queueNet(streamFrame(&nc.lsf, nc.n, data[:]))
	nc.frames++
	nc.n = (nc.n + 1) % 6

	if fn&0x8000 != 0 {
		h.queueNet(eotFrame())
		h.endNet("ended")
	}
}

func (h *Handler) setNetLSF(l *lsf) {
	h.net.lsf = *l
	encodeCallsign(h.callsign, h.net.lsf[6:])
	h.net.lsf.setCAN(h.d.Config.Modes.M17.CAN)
}

func (h *Handler) reportNet() {
	nc := &h.net
	c := &nc.call
	c.Seconds = float64(nc.frames) / framesPerSecond
	if nc.lost > 0 {
		c.Loss = float64(nc.lost) * 100 / float64(nc.lost+nc.frames)
	}
	nc.reported = 0
	h.reports = append(h.reports, *c)
}

func (h *Handler) endNet(how string) {
	if h.net.call.Active {
		h.net.call.Active = false
		h.reportNet()
		c := &h.net.call
		h.logf("INFO", "[M17] Network call from %s %s, %.1f s, %.0f%% lost", c.Callsign, how, c.Seconds, c.Loss)
	}
	h.net = netCall{}
}

func (h *Handler) Clock(ms uint32) {
	h.mu.Lock()
	defer h.unlock()
	for i := len(h.fromNet); i > 0; i-- {
		p := <-h.fromNet
		h.fromNetwork(&p)
	}
	if !h.enabled {
		return
	}
	if h.rf.call.Active {
		h.rf.timeout.clock(ms)
		if h.rf.reported += ms; h.rf.reported >= 1000 {
			h.reportRF()
		}
	}
	if h.net.call.Active {
		h.net.timeout.clock(ms)
		h.net.watchdog.clock(ms)
		if h.net.watchdog.expired() {
			h.endNet("lost")
		} else if h.net.reported += ms; h.net.reported >= 1000 {
			h.reportNet()
		}
	}
}

func (h *Handler) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rf.call.Active || h.net.call.Active || len(h.modemQueue) > 0
}

func (h *Handler) Enable(on bool) {
	h.mu.Lock()
	defer h.unlock()
	if h.enabled && !on {
		h.reset()
	}
	if !h.enabled && on {
		for i := len(h.fromNet); i > 0; i-- {
			<-h.fromNet // from before
		}
	}
	h.enabled = on
}

func (h *Handler) reset() {
	h.modemQueue = nil
	h.endRF("ended by another mode")
	h.endNet("ended by another mode")
}

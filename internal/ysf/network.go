// Portions of this file are a Go port of, or are derived from, YSFClients
// (https://github.com/g4klx/YSFClients):
//   YSFNetwork.cpp, FCSNetwork.cpp, YSFReflectors.cpp, YSFGateway.cpp
//
// Copyright (C) 2009-2014,2016-2020,2025 by Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or
// (at your option) any later version.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package ysf

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

const (
	fcsPort   = 62500
	fcsDomain = ".xreflector.net"

	dialTimeout = 15 * time.Second
)

// link is the wanted connection and its state. It is guarded by Handler.mu.
type link struct {
	target    string // "" for none
	gen       uint32 // changes with target
	cancel    context.CancelFunc
	room      bool // FCS
	id        string
	name      string
	xlx       bool
	connected bool
	detail    string
}

// Link connects to a YSF reflector, by ID or name, or to an FCS room.
func (h *Handler) Link(target string) error {
	target = strings.TrimSpace(target)
	if target != "" {
		if _, _, ok := h.resolve(target); !ok {
			return fmt.Errorf("unknown YSF reflector or FCS room %q", target)
		}
	}
	h.mu.Lock()
	h.setLink(target)
	h.unlock()
	return nil
}

// setLink starts over with a new target. h.mu is held.
func (h *Handler) setLink(target string) {
	h.link = link{target: target, gen: h.link.gen + 1, cancel: h.link.cancel}
	if h.link.cancel != nil {
		h.link.cancel()
	}
}

func (h *Handler) Status() mode.Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := &h.link
	return mode.Status{Target: l.target, Name: l.name, Connected: l.connected, Detail: l.detail}
}

// fcsRoom returns the room in upstream's form, e.g. FCS00290 for "fcs002-90".
func fcsRoom(s string) (string, bool) {
	s = strings.ToUpper(strings.ReplaceAll(s, "-", ""))
	if len(s) != 8 || s[:3] != "FCS" {
		return "", false
	}
	for _, c := range s[3:] {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return s, true
}

// resolve finds the entry of a target. For an FCS room, the ID is the room. It
// may be slow and must not run in the radio loop.
func (h *Handler) resolve(target string) (ref mode.Reflector, room, ok bool) {
	if id, ok := fcsRoom(target); ok {
		ref, _ = h.d.Find(mode.KindFCS, id)
		ref.ID = id
		if ref.Host == "" {
			ref.Host = strings.ToLower(id[:6]) + fcsDomain
		}
		if ref.Port == 0 {
			ref.Port = fcsPort
		}
		return ref, true, true
	}
	if ref, ok = h.d.Find(mode.KindYSF, target); ok {
		return ref, false, true
	}
	for _, r := range h.d.List(mode.KindYSF) {
		if strings.EqualFold(strings.TrimSpace(r.Name), target) {
			return r, false, true
		}
	}
	return mode.Reflector{}, false, false
}

// showName is the name of a reflector for people.
func showName(ref mode.Reflector, room bool) string {
	name := strings.TrimSpace(ref.Name)
	switch {
	case name == "":
		return ref.ID
	case room && !strings.Contains(strings.ToUpper(name), ref.ID):
		return ref.ID + " " + name
	}
	return name
}

// isXLX reports an XLX reflector, named like "XLX123" or "DE-XLX123".
func isXLX(ref mode.Reflector) bool {
	name := strings.ToUpper(ref.Name)
	if len(name) > 3 && name[2] == '-' {
		name = name[3:]
	}
	return strings.HasPrefix(name, "XLX")
}

// runLink keeps the wanted link until ctx ends.
func (h *Handler) runLink(ctx context.Context) {
	for ctx.Err() == nil {
		h.mu.Lock()
		tctx, cancel := context.WithCancel(ctx)
		h.link.cancel = cancel
		target, gen := h.link.target, h.link.gen
		h.mu.Unlock()

		if target == "" {
			<-tctx.Done()
		} else {
			h.follow(tctx, target, gen)
		}
		cancel()
	}
}

// follow connects to a target again and again until ctx ends.
func (h *Handler) follow(ctx context.Context, target string, gen uint32) {
	delay := h.retryMin
	for {
		answered, err := h.session(ctx, target, gen)
		if ctx.Err() != nil {
			return
		}
		if answered {
			delay = h.retryMin
		}
		h.update(gen, func(l *link) { l.connected, l.detail = false, err.Error() })
		h.d.Logf("WARN", "YSF: link to %s: %v, next try in %v", target, err, delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, h.retryMax)
	}
}

// update changes the link state unless there is a new target.
func (h *Handler) update(gen uint32, change func(*link)) {
	h.mu.Lock()
	if h.link.gen == gen {
		change(&h.link)
	}
	h.mu.Unlock()
}

// session is one connection. It returns when ctx ends or the link is lost, and
// tells whether the reflector ever answered.
func (h *Handler) session(ctx context.Context, target string, gen uint32) (answered bool, err error) {
	ref, room, ok := h.resolve(target)
	if !ok {
		return false, errors.New("not in the host list")
	}
	name := showName(ref, room)
	h.update(gen, func(l *link) {
		l.id, l.name, l.room, l.xlx = ref.ID, name, room, !room && isXLX(ref)
		l.detail = "connecting"
	})
	if ref.Host == "" || ref.Port < 1 || ref.Port > 65535 {
		return false, errors.New("no usable address in the host list")
	}

	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "udp", net.JoinHostPort(ref.Host, strconv.Itoa(ref.Port)))
	if err != nil {
		var dns *net.DNSError
		if errors.As(err, &dns) {
			return false, fmt.Errorf("cannot find the address of %s", ref.Host)
		}
		return false, err
	}

	var p protocol = newYSFProtocol(h.callsign)
	poll := h.pollYSF
	if room {
		p, poll = newFCSProtocol(h.d.Config, h.callsign, ref.ID), h.pollFCS
	}
	h.d.Logf("INFO", "YSF: connecting to %s", name)

	// The socket is connected: the kernel drops packets from anywhere else.
	in := make(chan []byte, maxRX)
	readerDone := make(chan struct{})
	stopReader := make(chan struct{})
	go func() {
		defer close(readerDone)
		buf := make([]byte, 512)
		for {
			n, err := conn.Read(buf)
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil { // e.g. the host refused the last packet
				select {
				case <-stopReader:
					return
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
			select {
			case in <- append([]byte(nil), buf[:n]...):
			case <-stopReader:
				return
			}
		}
	}()
	defer func() {
		close(stopReader)
		conn.Close()
		<-readerDone
	}()
	send := func(packets ...[]byte) {
		for _, b := range packets {
			conn.Write(b) // errors show as a missing answer
		}
	}

	// Drop what was waiting for an earlier connection.
	for len(h.tx) > 0 {
		<-h.tx
	}
	send(p.connect()...)
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	lost := time.NewTimer(h.lostAfter)
	defer lost.Stop()
	for {
		select {
		case <-ctx.Done():
			send(p.disconnect(answered)...)
			return answered, ctx.Err()
		case <-ticker.C:
			send(p.poll())
		case <-lost.C:
			return answered, errors.New("no answer")
		case out := <-h.tx:
			if out.gen == gen {
				if b := p.encode(&out.data, answered); b != nil {
					send(b)
				}
			}
		case b := <-in:
			r := p.decode(b, answered)
			if !r.alive {
				continue
			}
			lost.Reset(h.lostAfter)
			if r.linked && !answered {
				answered = true
				h.update(gen, func(l *link) { l.connected, l.detail = true, "" })
				h.d.Logf("INFO", "YSF: linked to %s", name)
			}
			send(r.reply...)
			if r.data != nil {
				select {
				case h.rx <- packet{gen: gen, data: *r.data}:
				default: // the radio loop is behind
				}
			}
		}
	}
}

// protocol makes and reads the packets of one kind of reflector.
type protocol interface {
	connect() [][]byte
	poll() []byte
	disconnect(linked bool) [][]byte
	encode(data *[packetLen]byte, linked bool) []byte
	decode(b []byte, linked bool) received
}

type received struct {
	alive  bool // counts as a sign of life
	linked bool
	reply  [][]byte
	data   *[packetLen]byte
}

// ---------------------------------------------------------------------------
// YSF
// ---------------------------------------------------------------------------

type ysfProtocol struct{ pollMsg, unlinkMsg []byte }

func newYSFProtocol(callsign string) *ysfProtocol {
	return &ysfProtocol{[]byte("YSFP" + callsign), []byte("YSFU" + callsign)}
}

func (p *ysfProtocol) connect() [][]byte { return [][]byte{p.pollMsg, p.pollMsg, p.pollMsg} }
func (p *ysfProtocol) poll() []byte      { return p.pollMsg }

func (p *ysfProtocol) disconnect(bool) [][]byte {
	return [][]byte{p.unlinkMsg, p.unlinkMsg, p.unlinkMsg}
}

func (p *ysfProtocol) encode(data *[packetLen]byte, _ bool) []byte { return data[:] }

func (p *ysfProtocol) decode(b []byte, _ bool) (r received) {
	if len(b) < 4 {
		return r
	}
	switch string(b[:4]) {
	case "YSFO", "YSFI":
		return r
	case "YSFP":
		r.linked = true
	case "YSFD":
		if len(b) < packetLen {
			return r
		}
		r.data = new([packetLen]byte)
		copy(r.data[:], b)
	}
	r.alive = true
	return r
}

// ---------------------------------------------------------------------------
// FCS
// ---------------------------------------------------------------------------

const fcsDataLen = 130

type fcsProtocol struct {
	room     string
	ping     []byte
	info     []byte
	n        byte // counter of received frames, the protocol has none
	lastData time.Time
}

func newFCSProtocol(c *config.Config, callsign, room string) *fcsProtocol {
	ping := make([]byte, 25)
	copy(ping, "PING"+pad(strings.TrimSpace(callsign), 6)+room)

	id := c.General.ID
	if id > 9999999 { // with a suffix for several hotspots
		id /= 100
	}
	info := fmt.Sprintf("%9d%9d%-6.6s%-12.12s%7d", c.Info.RXFrequency, c.Info.TXFrequency,
		locator(c.Info.Latitude, c.Info.Longitude), "MMDVM", id)
	return &fcsProtocol{room: room, ping: ping, info: []byte(pad(pad(info, 43), 100))}
}

func (p *fcsProtocol) connect() [][]byte { return [][]byte{p.ping} }
func (p *fcsProtocol) poll() []byte      { return p.ping }

func (p *fcsProtocol) disconnect(linked bool) [][]byte {
	if !linked {
		return nil
	}
	msg := []byte("CLOSE      ")
	return [][]byte{msg, msg, msg}
}

func (p *fcsProtocol) encode(data *[packetLen]byte, linked bool) []byte {
	if !linked {
		return nil
	}
	b := make([]byte, fcsDataLen)
	copy(b, data[offFrame:])
	b[120] = data[offCounter]
	copy(b[121:], p.room+" ")
	return b
}

func (p *fcsProtocol) decode(b []byte, linked bool) (r received) {
	switch len(b) {
	case 7:
		r.linked = true
		r.reply = [][]byte{p.info}
	case 10:
		if !linked {
			r.linked = true
			r.reply = [][]byte{p.info}
		}
	case fcsDataLen:
		now := time.Now()
		if now.Sub(p.lastData) >= time.Second {
			p.n = 0
		}
		p.lastData = now
		r.data = new([packetLen]byte)
		copy(r.data[:], "YSFD"+pad(p.room[:6]+"-"+p.room[6:], callsignLen)+blankCallsign+blankCallsign)
		r.data[offCounter] = p.n << 1
		p.n++
		copy(r.data[offFrame:], b[:frameLen])
		// Rooms do not mark the last packet. Upstream waits for its watchdog.
		var f fich
		if f.decode(r.data[offFrame:]) && f.fi() == fiTerminator {
			r.data[offCounter] |= 1
		}
	default:
		return r
	}
	r.alive = true
	return r
}

// locator is the six character Maidenhead locator.
func locator(lat, lon float64) string {
	if !(lat >= -90 && lat <= 90 && lon >= -360 && lon <= 360) {
		return "AA00AA"
	}
	lat = math.Min(lat+90, 179.9999)
	lon = math.Mod(lon+540, 360)
	digit := func(v *float64, size float64) byte {
		n := math.Floor(*v / size)
		*v -= n * size
		return byte(n)
	}
	return string([]byte{
		'A' + digit(&lon, 20), 'A' + digit(&lat, 10),
		'0' + digit(&lon, 2), '0' + digit(&lat, 1),
		'A' + digit(&lon, 2.0/24), 'A' + digit(&lat, 1.0/24),
	})
}

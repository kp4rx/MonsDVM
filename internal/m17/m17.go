// Portions of this file are a Go port of, or are derived from, M17Gateway
// (https://github.com/g4klx/M17Gateway):
//   M17Gateway.cpp, M17Network.cpp, Reflectors.cpp, Echo.cpp
//
// Copyright (C) 2009-2014,2016-2021,2024,2025 Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

// Package m17 is the M17 mode: the radio side and the link to a reflector.
package m17

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/mode"
)

// Variables, so that the tests need not wait.
var (
	resendTime  = 3 * time.Second
	linkTimeout = time.Minute
	retryMin    = 5 * time.Second
	retryMax    = 10 * time.Minute
	echoDelay   = 2 * time.Second
)

const (
	frameTime  = time.Second / framesPerSecond
	maxEcho    = 240 * framesPerSecond
	tickTime   = 250 * time.Millisecond
	maxPending = 100 // frames in each direction
)

// Handler implements mode.Handler.
type Handler struct {
	d        mode.Deps
	callsign string
	duplex   bool
	timeout  uint32 // ms

	cancel context.CancelFunc
	done   chan struct{}

	toNet   chan [netFrame]byte // from the radio
	fromNet chan netPacket
	relink  chan struct{} // target has changed

	mu         sync.Mutex
	status     mode.Status
	target     target
	enabled    bool
	rfState    rfState
	rf         rfCall
	net        netCall
	modemQueue [][]byte
	reports    []mode.Call // these two are passed on after unlocking
	logs       []logLine
}

type logLine struct {
	level, format string
	args          []any
}

var _ mode.Handler = (*Handler)(nil)

func New(d mode.Deps) *Handler {
	return &Handler{
		d:        d,
		callsign: strings.ToUpper(strings.TrimSpace(d.Config.General.Callsign)),
		duplex:   d.Config.General.Duplex,
		timeout:  uint32(max(d.Config.General.Timeout, 0)) * 1000,
		enabled:  true,
		toNet:    make(chan [netFrame]byte, maxPending),
		fromNet:  make(chan netPacket, maxPending),
		relink:   make(chan struct{}, 1),
	}
}

func (h *Handler) ID() mode.ID { return mode.M17 }

func (h *Handler) Start(ctx context.Context) error {
	if s := h.d.Config.Modes.M17.Reflector; s != "" {
		// The host list may not be there yet, so it is looked up when linking.
		if t, err := parseTarget(s); err != nil {
			h.d.Logf("WARN", "[M17] %v", err)
		} else {
			h.setTarget(t)
		}
	}
	ctx, h.cancel = context.WithCancel(ctx)
	h.done = make(chan struct{})
	g := &gateway{h: h}
	go func() {
		defer close(h.done)
		g.run(ctx)
	}()
	return nil
}

func (h *Handler) Stop() {
	if h.cancel != nil {
		h.cancel()
		select {
		case <-h.done:
		case <-time.After(2 * time.Second):
		}
	}
	h.mu.Lock()
	h.reset()
	h.unlock()
}

// logf may be called with the lock held.
func (h *Handler) logf(level, format string, args ...any) {
	h.logs = append(h.logs, logLine{level, format, args})
}

// unlock also passes on reports and log lines, which must not be done under the lock.
func (h *Handler) unlock() {
	reports, logs := h.reports, h.logs
	h.reports, h.logs = nil, nil
	h.mu.Unlock()
	for _, l := range logs {
		h.d.Logf(l.level, l.format, l.args...)
	}
	for _, c := range reports {
		h.d.Report(c)
	}
}

// target is a reflector and one of its modules.
type target struct {
	name   string
	module byte
}

func (t target) String() string {
	if t.name == "" {
		return ""
	}
	return t.name + " " + string(t.module)
}

// callsign is the target as an address: the module is the ninth character.
func (t target) callsign() string { return fmt.Sprintf("%-8s%c", t.name, t.module) }

func parseTarget(s string) (target, error) {
	f := strings.Fields(strings.ToUpper(strings.ReplaceAll(s, "_", " ")))
	if len(f) == 0 {
		return target{}, nil
	}
	if len(f) != 2 || len(f[1]) != 1 || f[1][0] < 'A' || f[1][0] > 'Z' {
		return target{}, fmt.Errorf("%q is not a reflector with a module, like \"M17-M17 C\"", s)
	}
	if len(f[0]) > 8 {
		return target{}, fmt.Errorf("the reflector name %q is too long", f[0])
	}
	return target{f[0], f[1][0]}, nil
}

func (h *Handler) setTarget(t target) {
	h.mu.Lock()
	h.target = t
	h.status = mode.Status{Target: t.String()}
	if t.name != "" {
		h.status.Detail = "Linking"
	}
	h.mu.Unlock()
	select {
	case h.relink <- struct{}{}:
	default:
	}
}

func (h *Handler) Link(s string) error {
	t, err := parseTarget(s)
	if err != nil {
		return err
	}
	if t.name != "" {
		if h.callsign == "" {
			return errors.New("no callsign is set")
		}
		if _, ok := h.d.Find(mode.KindM17, t.name); !ok {
			return fmt.Errorf("unknown M17 reflector %s", t.name)
		}
	}
	h.setTarget(t)
	return nil
}

func (h *Handler) Status() mode.Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status
}

type linkState uint8

const (
	notLinked linkState = iota // also while waiting for the next attempt
	resolving
	linking
	linked
	unlinking
)

type dialled struct {
	conn net.Conn
	err  error
	gen  int
}

type packet struct {
	data []byte
	gen  int
}

// gateway links to the reflector. All of it runs in one goroutine.
type gateway struct {
	h       *Handler
	wg      sync.WaitGroup
	target  target
	name    string
	state   linkState
	silent  bool // no answer to the last attempt
	own     [6]byte
	conn    net.Conn
	gen     int // tells results of an earlier connection apart
	dials   chan dialled
	packets chan packet

	resend  time.Time
	expires time.Time
	retry   time.Time
	backoff time.Duration

	stream  uint16
	count   int    // frames of this stream since the META field last had the callsigns
	unknown string // the last reflector asked for by radio that is not in the list

	echo     [][netFrame]byte
	echoSent int
	echoLast time.Time // last frame recorded
	echoPlay time.Time // start of the replay
}

func (g *gateway) run(ctx context.Context) {
	h := g.h
	encodeCallsign(fmt.Sprintf("%-8.8s%s", h.callsign, h.d.Config.Modes.M17.Module), g.own[:])
	g.dials = make(chan dialled)
	g.packets = make(chan packet, maxPending)
	tick := time.NewTicker(tickTime)
	defer tick.Stop()
	defer func() {
		if g.state == linking || g.state == linked {
			g.send("DISC")
		}
		g.close()
		g.setStatus(false, "Stopped")
		g.wg.Wait()
	}()

	for {
		var replay <-chan time.Time
		if !g.echoPlay.IsZero() {
			replay = time.After(time.Until(g.echoPlay.Add(time.Duration(g.echoSent) * frameTime)))
		}
		select {
		case <-ctx.Done():
			return
		case <-h.relink:
			g.change(ctx)
		case d := <-g.dials:
			g.dialled(ctx, d)
		case p := <-g.packets:
			if p.gen == g.gen {
				g.received(p.data)
			}
		case p := <-h.toNet:
			g.fromRadio(&p)
		case <-replay:
			g.playEcho()
		case now := <-tick.C:
			g.clock(ctx, now)
		}
	}
}

// setStatus describes the link to the current target, unless a new one is waiting.
func (g *gateway) setStatus(connected bool, detail string) {
	h := g.h
	h.mu.Lock()
	if h.target == g.target {
		h.status.Name, h.status.Connected, h.status.Detail = g.name, connected, detail
	}
	h.mu.Unlock()
}

func (g *gateway) send(what string) {
	if g.conn == nil {
		return
	}
	b := append([]byte(what), g.own[:]...)
	if what == "CONN" {
		b = append(b, g.target.module)
	}
	g.conn.Write(b)
}

func (g *gateway) close() {
	if g.conn != nil {
		g.conn.Close()
		g.conn = nil
	}
	g.gen++
	g.state = notLinked
}

// change links to the target set last.
func (g *gateway) change(ctx context.Context) {
	h := g.h
	h.mu.Lock()
	t := h.target
	h.mu.Unlock()
	if t == g.target && (g.state == linking || g.state == linked) {
		if g.state == linked {
			g.setStatus(true, "")
		}
		return
	}
	if g.state == linking || g.state == linked {
		h.d.Logf("INFO", "[M17] Unlinking from %s", g.target)
		g.send("DISC")
		if t.name == "" { // wait for the confirmation, repeating it if necessary
			g.target, g.name = t, ""
			g.state = unlinking
			g.resend, g.expires = time.Now().Add(resendTime), time.Now().Add(linkTimeout)
			return
		}
	} else if g.state == unlinking && t.name == "" {
		return
	}
	g.close()
	g.target, g.name, g.silent, g.retry, g.backoff = t, "", false, time.Time{}, retryMin
	if t.name != "" {
		g.connect(ctx)
	}
}

func (g *gateway) connect(ctx context.Context) {
	h := g.h
	g.close()
	if h.callsign == "" {
		g.later("No callsign is set")
		return
	}
	r, ok := h.d.Find(mode.KindM17, g.target.name)
	if !ok {
		g.later("Not in the reflector list")
		return
	}
	g.name = r.Name
	g.state = resolving
	gen := g.gen
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		dialer := net.Dialer{Timeout: 10 * time.Second}
		conn, err := dialer.DialContext(ctx, "udp", net.JoinHostPort(r.Host, strconv.Itoa(r.Port)))
		select {
		case g.dials <- dialled{conn, err, gen}:
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
		}
	}()
}

// later schedules another attempt, waiting longer each time.
func (g *gateway) later(why string) {
	g.close()
	g.h.d.Logf("WARN", "[M17] %s: %s, next attempt in %v", g.target, why, g.backoff)
	g.retry = time.Now().Add(g.backoff)
	g.backoff = min(g.backoff*2, retryMax)
	g.setStatus(false, why)
}

func (g *gateway) dialled(ctx context.Context, d dialled) {
	if d.gen != g.gen || g.state != resolving {
		if d.conn != nil {
			d.conn.Close()
		}
		return
	}
	if d.err != nil {
		g.later("Its address is unknown")
		g.h.d.Logf("DEBUG", "[M17] %v", d.err)
		return
	}
	g.h.d.Logf("INFO", "[M17] Linking to %s", g.target)
	g.conn, g.state = d.conn, linking
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		read(ctx, d.conn, d.gen, g.packets)
	}()
	if g.silent {
		g.setStatus(false, "No answer from the reflector, still trying")
	} else {
		g.setStatus(false, "Linking")
	}
	g.send("CONN")
	g.resend, g.expires = time.Now().Add(resendTime), time.Now().Add(linkTimeout)
}

// read takes packets off a connected socket, so they all come from the reflector.
func read(ctx context.Context, conn net.Conn, gen int, out chan<- packet) {
	buf := make([]byte, 200)
	for {
		n, err := conn.Read(buf)
		if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
			return
		}
		if err != nil { // e.g. port unreachable, while the reflector restarts
			time.Sleep(100 * time.Millisecond)
			continue
		}
		select {
		case out <- packet{append([]byte(nil), buf[:n]...), gen}:
		default:
		}
	}
}

func (g *gateway) received(p []byte) {
	if len(p) < 4 {
		return
	}
	switch string(p[:4]) {
	case "ACKN":
		if g.state == linking {
			g.state, g.silent, g.backoff = linked, false, retryMin
			g.h.d.Logf("INFO", "[M17] Linked to %s", g.target)
			g.setStatus(true, "")
		}
	case "NACK", "DISC":
		switch g.state {
		case unlinking:
			g.close()
		case linking, linked:
			// Upstream gives up here. A hotspot runs unattended and a reflector also
			// does this when it restarts, so try again, but rarely.
			g.backoff = max(g.backoff, linkTimeout)
			if p[0] == 'N' {
				g.later("Rejected by the reflector")
			} else {
				g.later("Disconnected by the reflector")
			}
		}
		return
	case "PING":
		if g.state == linked {
			g.send("PONG")
		}
	case "M17 ":
		if g.state == linked && len(p) == netFrame {
			g.toRadio(p)
		}
	default:
		return
	}
	if g.state == linked {
		g.expires = time.Now().Add(linkTimeout)
	}
}

func (g *gateway) clock(ctx context.Context, now time.Time) {
	if len(g.echo) > 0 && g.echoPlay.IsZero() && now.Sub(g.echoLast) > time.Second {
		g.startEcho() // the end was lost
	}
	switch g.state {
	case notLinked:
		if g.target.name != "" && now.After(g.retry) {
			g.connect(ctx)
		}
	case linking, unlinking, linked:
		if now.After(g.expires) {
			if g.state == unlinking {
				g.close()
				return
			}
			g.h.d.Logf("WARN", "[M17] No answer from %s, linking again", g.target)
			g.silent = true
			g.connect(ctx)
			g.setStatus(false, "No answer from the reflector, still trying")
		} else if g.state != linked && now.After(g.resend) {
			g.send(map[linkState]string{linking: "CONN", unlinking: "DISC"}[g.state])
			g.resend = now.Add(resendTime)
		}
	}
}

// toRadio passes a frame from the reflector on, sometimes with the callsign of the
// source and the reflector: the source itself is replaced by the hotspot's.
func (g *gateway) toRadio(p []byte) {
	if len(g.echo) > 0 {
		return
	}
	pkt := netPacket{from: g.target.String()}
	copy(pkt.data[:], p)
	g.addCallsigns(&pkt.data, g.target.callsign())
	encodeCallsign("ALL", pkt.data[6:])
	g.queue(&pkt)
}

func (g *gateway) addCallsigns(p *[netFrame]byte, reflector string) {
	if id := binary.BigEndian.Uint16(p[4:]); id != g.stream {
		g.stream, g.count = id, 0
	}
	if g.count > 40 {
		var l lsf
		copy(l[:lsfBytes-2], p[6:])
		l[13] &^= 0x18 // as upstream, although encrypted frames never get this far
		l.setCallsigns(l.source(), reflector)
		copy(p[6:34], l[:])
		if g.count > 45 {
			g.count = 0
		}
	}
	g.count++
}

func (g *gateway) queue(p *netPacket) {
	select {
	case g.h.fromNet <- *p:
	default:
	}
}

// fromRadio forwards a frame from the radio, or does what its destination says.
func (g *gateway) fromRadio(p *[netFrame]byte) {
	h := g.h
	end := p[34]&0x80 != 0
	switch dst := decodeCallsign(p[6:]); {
	case dst == "ECHO":
		if !g.echoPlay.IsZero() { // recording anew
			g.echo, g.echoSent, g.echoPlay = nil, 0, time.Time{}
		}
		if len(g.echo) < maxEcho {
			g.echo = append(g.echo, *p)
		}
		if g.echoLast = time.Now(); end {
			g.startEcho()
		}
		return
	case dst == "INFO":
		return
	case dst == "UNLINK":
		if g.target.name != "" {
			h.d.Logf("INFO", "[M17] Unlinked by %s", decodeCallsign(p[12:]))
			h.setTarget(target{})
		}
		return
	case len(dst) == 9 && dst[8] >= 'A' && dst[8] <= 'Z' && dst != g.target.callsign():
		t := target{strings.TrimSpace(dst[:8]), dst[8]}
		if t == g.wanted() {
			return // the link is being made
		}
		if _, ok := h.d.Find(mode.KindM17, t.name); ok {
			h.d.Logf("INFO", "[M17] %s links to %s", decodeCallsign(p[12:]), t)
			h.setTarget(t)
		} else {
			if dst != g.unknown {
				h.d.Logf("WARN", "[M17] %s asks for the unknown reflector %s", decodeCallsign(p[12:]), t)
			}
			if g.target.name != "" {
				h.setTarget(target{})
			}
		}
		g.unknown = dst
		return
	}
	if g.state == linked {
		encodeCallsign(g.target.callsign(), p[6:])
		// Upstream leaves the CRC at zero.
		binary.BigEndian.PutUint16(p[netFrame-2:], crc16(p[:netFrame-2]))
		g.conn.Write(p[:])
	}
}

func (g *gateway) wanted() target {
	g.h.mu.Lock()
	defer g.h.mu.Unlock()
	return g.h.target
}

func (g *gateway) startEcho() {
	g.echoSent, g.echoPlay = 0, time.Now().Add(echoDelay)
}

func (g *gateway) playEcho() {
	p := netPacket{data: g.echo[g.echoSent]}
	last := g.echoSent == len(g.echo)-1
	if last {
		p.data[34] |= 0x80 // in case the end was lost
	}
	g.addCallsigns(&p.data, "")
	g.queue(&p)
	g.echoSent++
	if last {
		g.echo, g.echoSent, g.echoPlay = nil, 0, time.Time{}
	}
}

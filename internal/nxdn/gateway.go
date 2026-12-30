// Portions of this file are a Go port of, or are derived from, NXDNClients
// (https://github.com/g4klx/NXDNClients), NXDNGateway:
//   NXDNGateway.cpp, NXDNNetwork.cpp, IcomNetwork.cpp, Reflectors.cpp
//
// Copyright (C) 2009-2014,2016-2018,2020,2023-2026 Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package nxdn

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"monsdvm/internal/mode"
)

const (
	unlinkTG    = 9999
	pollLen     = 17
	dataLen     = 43
	maxPending  = 50 // frames kept while the reflector's name is looked up, 4 s
	netQueueLen = 64
)

// Variables, so that the tests need not wait.
var (
	pollInterval = 5 * time.Second
	silentAfter  = 60 * time.Second // then the address is looked up again
	retryMin     = 5 * time.Second
	retryMax     = 5 * time.Minute
)

type rxFrame struct {
	gen uint32
	f   netFrame
}

// gateway is the link to a reflector. A reflector is a talkgroup: it gets only
// calls to its own number and passes on only those.
//
// The home talkgroup is the one from the settings or from link. The radio can
// choose another, which is left again after a time without calls.
//
// All the work is done by run. A link has a number, gen, to tell apart what
// belongs to it and what came too late from an earlier one.
type gateway struct {
	d        mode.Deps
	callsign [10]byte

	tx  chan netFrame
	rx  chan rxFrame
	gen atomic.Uint32

	hang     time.Duration
	lastCall atomic.Int64 // UnixNano

	mu     sync.Mutex
	home   uint16 // 0 for none
	want   uint16 // asked for by link
	wanted bool
	target uint16
	status mode.Status
	cancel context.CancelFunc
	done   chan struct{}

	wake chan struct{}
}

func newGateway(d mode.Deps) *gateway {
	g := &gateway{
		d:    d,
		tx:   make(chan netFrame, netQueueLen),
		rx:   make(chan rxFrame, netQueueLen),
		wake: make(chan struct{}, 1),
		hang: 120 * time.Second, // RFHangTime of NXDNGateway
	}
	copy(g.callsign[:], "          ")
	copy(g.callsign[:], strings.ToUpper(strings.TrimSpace(d.Config.General.Callsign)))
	if tg := d.Config.Modes.NXDN.Talkgroup; tg != 0 && tg != unlinkTG {
		g.home, g.want, g.wanted = tg, tg, true
		g.status.Target = strconv.Itoa(int(tg))
	}
	return g
}

func (g *gateway) start(ctx context.Context) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cancel != nil {
		return
	}
	ctx, g.cancel = context.WithCancel(ctx)
	g.done = make(chan struct{})
	if !g.wanted && g.target != 0 { // started again
		g.want, g.wanted = g.target, true
	}
	go g.run(ctx, g.done)
}

func (g *gateway) stop() {
	g.mu.Lock()
	cancel, done := g.cancel, g.done
	g.cancel = nil
	g.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

func (g *gateway) link(target string) error {
	var tg uint16
	var r mode.Reflector
	if target = strings.TrimSpace(target); target != "" && target != strconv.Itoa(unlinkTG) {
		n, err := strconv.ParseUint(target, 10, 16)
		if err != nil || n == 0 {
			return fmt.Errorf("%q is not an NXDN talkgroup (1 to 65535)", target)
		}
		tg = uint16(n)
		var ok bool
		if r, ok = g.find(tg); !ok {
			return fmt.Errorf("NXDN talkgroup %d is not in the list of reflectors", tg)
		}
	}
	g.mu.Lock()
	g.home, g.want, g.wanted = tg, tg, true
	if tg != g.target || tg == 0 {
		g.status = mode.Status{Name: r.Name}
		if tg != 0 {
			g.status.Target = strconv.Itoa(int(tg))
		}
	}
	g.mu.Unlock()
	select {
	case g.wake <- struct{}{}:
	default:
	}
	return nil
}

func (g *gateway) find(tg uint16) (mode.Reflector, bool) {
	return g.d.Find(mode.KindNXDN, strconv.Itoa(int(tg)))
}

func (g *gateway) getStatus() mode.Status {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.status
}

// touch notes that there is a call.
func (g *gateway) touch() { g.lastCall.Store(time.Now().UnixNano()) }

// networkFor names the reflector if it is the one for this talkgroup.
func (g *gateway) networkFor(tg uint16) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case tg == 0 || tg != g.target:
		return ""
	case g.status.Name != "":
		return g.status.Name
	}
	return g.status.Target
}

// send is called from the radio loop.
func (g *gateway) send(n *netFrame) {
	select {
	case g.tx <- *n:
	default:
	}
}

type dialResult struct {
	gen  uint32
	conn *net.UDPConn
	err  error
}

// session is what run knows about the link.
type session struct {
	g        *gateway
	ctx      context.Context
	wg       sync.WaitGroup
	dialed   chan dialResult
	tg       uint16
	conn     *net.UDPConn
	stopDial context.CancelFunc
	retryAt  time.Time // zero: nothing to retry
	backoff  time.Duration
	nextPoll time.Time
	since    time.Time    // of the connection
	heard    atomic.Int64 // UnixNano of the last packet, 0 for none
	pending  []netFrame   // while looking up

	// The current call from the radio.
	src, dst       uint16
	group, private bool
}

func (g *gateway) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	s := &session{g: g, ctx: ctx, dialed: make(chan dialResult, 1)}
	tick := time.NewTicker(min(time.Second, pollInterval/5))
	defer tick.Stop()

	s.checkWanted()
	for {
		select {
		case <-ctx.Done():
			for len(g.tx) > 0 { // the end of a call
				s.fromRadio(<-g.tx)
			}
			s.drop()
			s.wg.Wait()
			select { // finished just now
			case r := <-s.dialed:
				if r.conn != nil {
					r.conn.Close()
				}
			default:
			}
			return
		case <-g.wake:
			s.checkWanted()
		case n := <-g.tx:
			s.fromRadio(n)
		case r := <-s.dialed:
			s.connected(r)
		case <-tick.C:
			s.tick()
		}
	}
}

func (s *session) checkWanted() {
	g := s.g
	g.mu.Lock()
	want, ok := g.want, g.wanted
	g.wanted = false
	g.mu.Unlock()
	if ok && (want != s.tg || s.conn == nil) {
		s.linkTo(want)
	}
}

// linkTo leaves the current reflector and connects to another one, 0 for none.
func (s *session) linkTo(tg uint16) {
	g := s.g
	if s.tg != 0 {
		g.d.Logf("INFO", "NXDN: unlinked from talkgroup %d", s.tg)
	}
	s.drop()
	s.tg = tg
	s.backoff = 0
	s.pending = nil
	g.mu.Lock()
	g.target = tg
	g.status = mode.Status{}
	if tg != 0 {
		g.status.Target = strconv.Itoa(int(tg))
	}
	g.mu.Unlock()
	if tg != 0 {
		s.dial()
	}
}

// drop closes the connection, after unlinking.
func (s *session) drop() {
	s.g.gen.Add(1)
	s.retryAt = time.Time{}
	if s.stopDial != nil {
		s.stopDial()
		s.stopDial = nil
	}
	if s.conn != nil {
		for i := 0; i < 3; i++ {
			s.control('U')
		}
		s.conn.Close()
		s.conn = nil
	}
}

func (s *session) setStatus(connected bool, detail string) {
	s.g.mu.Lock()
	s.g.status.Connected, s.g.status.Detail = connected, detail
	s.g.mu.Unlock()
}

func (s *session) retry(why string) {
	if s.backoff = min(s.backoff*2, retryMax); s.backoff < retryMin {
		s.backoff = retryMin
	}
	s.retryAt = time.Now().Add(s.backoff)
	s.pending = nil
	s.setStatus(false, why)
	s.g.d.Logf("WARN", "NXDN: talkgroup %d: %s", s.tg, why)
}

// dial looks up the reflector in the background.
func (s *session) dial() {
	s.retryAt = time.Time{}
	r, ok := s.g.find(s.tg)
	if !ok || r.Host == "" || r.Port <= 0 || r.Port > 65535 {
		// The host lists may not be there yet just after the start.
		s.retry("not in the list of reflectors")
		return
	}
	s.g.mu.Lock()
	s.g.status.Name = r.Name
	s.g.mu.Unlock()
	s.setStatus(false, "looking up "+r.Host)

	gen := s.g.gen.Load()
	ctx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
	s.stopDial = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		var d net.Dialer
		c, err := d.DialContext(ctx, "udp", net.JoinHostPort(r.Host, strconv.Itoa(r.Port)))
		res := dialResult{gen: gen, err: err}
		if err == nil {
			// Connected, so the kernel drops packets from anyone else.
			res.conn = c.(*net.UDPConn)
		}
		select {
		case s.dialed <- res:
		case <-s.ctx.Done():
			if c != nil {
				c.Close()
			}
		}
	}()
}

func (s *session) connected(r dialResult) {
	if r.gen != s.g.gen.Load() { // for a link that is gone
		if r.conn != nil {
			r.conn.Close()
		}
		return
	}
	s.stopDial = nil
	if r.err != nil {
		s.retry("the address was not found: " + r.err.Error())
		return
	}
	s.conn = r.conn
	s.backoff = 0
	s.since = time.Now()
	s.heard.Store(0)
	s.setStatus(false, "waiting for an answer")
	s.g.d.Logf("INFO", "NXDN: linking to talkgroup %d at %s", s.tg, s.conn.RemoteAddr())
	for i := 0; i < 3; i++ {
		s.control('P')
	}
	s.nextPoll = s.since.Add(pollInterval)
	s.wg.Add(1)
	go s.read(s.conn, r.gen, s.tg)

	for i := range s.pending {
		s.data(&s.pending[i])
	}
	s.pending = nil
}

// goHome leaves a talkgroup chosen by the radio if there were no calls for a while.
func (s *session) goHome() {
	g := s.g
	g.mu.Lock()
	home, pending := g.home, g.wanted
	g.mu.Unlock()
	if s.tg == 0 || s.tg == home || pending || time.Since(time.Unix(0, g.lastCall.Load())) < g.hang {
		return
	}
	g.d.Logf("INFO", "NXDN: leaving talkgroup %d after a time without calls", s.tg)
	s.linkTo(home)
}

func (s *session) tick() {
	s.goHome()
	now := time.Now()
	if !s.retryAt.IsZero() && !now.Before(s.retryAt) {
		s.dial()
		return
	}
	if s.conn == nil {
		return
	}
	heard := s.since
	if t := s.heard.Load(); t != 0 {
		heard = time.Unix(0, t)
	}
	if now.Sub(heard) >= silentAfter {
		s.g.d.Logf("WARN", "NXDN: talkgroup %d does not answer", s.tg)
		s.drop()
		s.dial()
		s.setStatus(false, "no answer from the reflector")
		return
	}
	if !now.Before(s.nextPoll) {
		s.nextPoll = now.Add(pollInterval)
		s.control('P')
	}
}

// control sends a poll (P) or an unlink (U).
func (s *session) control(kind byte) {
	b := make([]byte, 0, pollLen)
	b = append(b, 'N', 'X', 'D', 'N', kind)
	b = append(b, s.g.callsign[:]...)
	b = append(b, byte(s.tg>>8), byte(s.tg))
	s.conn.Write(b) // an error shows up as a missing answer
}

// data sends a frame of the current call from the radio.
func (s *session) data(n *netFrame) {
	b := make([]byte, 0, dataLen)
	b = append(b, 'N', 'X', 'D', 'N', 'D', byte(s.src>>8), byte(s.src), byte(s.dst>>8), byte(s.dst))
	b = append(b, dataFlags(n, s.group))
	b = append(b, n[:]...)
	s.conn.Write(b)
}

// dataFlags tells the reflector what a frame is: 1 group call, 2 data, 4 start,
// 8 end.
func dataFlags(n *netFrame, group bool) byte {
	var flags, typ byte
	if group {
		flags = 1
	}
	switch l := n[0]; {
	case l == 0x81 || l == 0x83:
		typ = n[5]
	case l&0xF0 == 0x90:
		flags |= 2
		if l == 0x90 || l == 0x92 || l == 0x9C || l == 0x9E {
			if typ = n[2]; typ == msgDCallHdr {
				flags |= 4
			}
		}
	}
	if n[0]&0xF0 != 0x90 && typ == msgVCall {
		flags |= 4
	}
	if typ == msgTXRel {
		flags |= 8
	}
	return flags
}

// fromRadio follows the call, changes the link if the radio asks for it by
// calling another talkgroup, and sends the frame on.
func (s *session) fromRadio(n netFrame) {
	var l3 []byte
	if (n[0] == 0x81 || n[0] == 0x83) && (n[5] == msgVCall || n[5] == msgTXRel) {
		l3 = n[5:]
	} else if n[0]&0xF0 == 0x90 && n[2]&0x3F == msgDCallHdr {
		l3 = n[2:]
	}
	if l3 != nil {
		s.src = uint16(l3[3])<<8 | uint16(l3[4])
		s.dst = uint16(l3[5])<<8 | uint16(l3[6])
		s.group = l3[2]&0x20 != 0
		s.private = l3[2]&0x80 != 0
		if n[0]&0xF0 == 0x80 && n[5] == msgVCall && !s.private && s.dst != s.tg {
			s.switchTo(s.dst)
		}
	}

	// A private call has nowhere to go, and a reflector takes only its own number.
	if s.tg == 0 || s.private || s.dst != s.tg {
		return
	}
	if s.conn != nil {
		s.data(&n)
	} else if s.stopDial != nil && len(s.pending) < maxPending {
		s.pending = append(s.pending, n)
	}
}

func (s *session) switchTo(tg uint16) {
	g := s.g
	if tg == unlinkTG { // stays unlinked, does not go home
		if s.tg != 0 {
			s.linkTo(0)
		}
		return
	}
	if _, ok := g.find(tg); ok {
		g.d.Logf("INFO", "NXDN: %d switches to talkgroup %d", s.src, tg)
		g.touch()
		s.linkTo(tg)
		return
	}
	g.d.Logf("WARN", "NXDN: there is no reflector for talkgroup %d, called by %d", tg, s.src)
	g.mu.Lock()
	home := g.home
	g.mu.Unlock()
	if s.tg != 0 && s.tg != home {
		s.linkTo(home)
	}
}

// read passes on what the reflector sends, until the connection is closed.
func (s *session) read(c *net.UDPConn, gen uint32, tg uint16) {
	defer s.wg.Done()
	g := s.g
	var buf [200]byte
	up := false
	for {
		n, err := c.Read(buf[:])
		if errors.Is(err, net.ErrClosed) || s.ctx.Err() != nil {
			return
		}
		if err != nil { // e.g. nobody listens there; try again, but slowly
			select {
			case <-s.ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}
		b := buf[:n]
		if n < 5 || string(b[:4]) != "NXDN" || !(b[4] == 'P' && n == pollLen || b[4] == 'D' && n == dataLen) {
			continue
		}
		s.heard.Store(time.Now().UnixNano())
		if !up {
			up = true
			g.mu.Lock()
			if g.gen.Load() == gen {
				g.status.Connected, g.status.Detail = true, ""
			}
			g.mu.Unlock()
			g.d.Logf("INFO", "NXDN: linked to talkgroup %d", tg)
		}
		if b[4] != 'D' || b[9]&0x01 == 0 || uint16(b[7])<<8|uint16(b[8]) != tg {
			continue
		}
		g.touch() // also while another mode has the modem
		r := rxFrame{gen: gen}
		copy(r.f[:], b[10:])
		select {
		case g.rx <- r:
		default:
		}
	}
}

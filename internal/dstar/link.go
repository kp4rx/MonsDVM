// Portions of this file are a Go port of, or are derived from, DStarGateway
// (https://github.com/F4FXL/DStarGateway):
//   Common/RepeaterHandler.cpp, Common/DPlusHandler.cpp,
//   Common/DExtraHandler.cpp, Common/DCSHandler.cpp
//
// Copyright (C) 2010-2015,2018,2026 Jonathan Naylor G4KLX
// Copyright (C) 2021 Geoffrey Merck F4FXL / KC3FRA
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package dstar

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/mode"
)

// target is a module of a reflector.
type target struct {
	kind   mode.Kind
	name   string // 6 characters, e.g. REF030
	module byte
}

// call is the target as a callsign of 8 characters, "REF030 C".
func (t target) call() string { return t.name + " " + string(rune(t.module)) }

// parseTarget reads "REF030 C", "REF030C" or "ref030c".
func parseTarget(s string) (target, error) {
	c := strings.ToUpper(strings.Join(strings.Fields(s), ""))
	if len(c) == 6 {
		return target{}, fmt.Errorf("%q has no module letter, e.g. %s C", s, printable(c))
	}
	if len(c) != 7 || c[6] < 'A' || c[6] > 'Z' {
		return target{}, fmt.Errorf("%q is not a D-Star reflector, e.g. REF030 C", s)
	}
	for _, r := range c {
		if (r < '0' || r > '9') && (r < 'A' || r > 'Z') {
			return target{}, fmt.Errorf("%q is not a D-Star reflector, e.g. REF030 C", s)
		}
	}
	t := target{name: c[:6], module: c[6]}
	switch c[:3] {
	case "REF":
		t.kind = mode.KindREF
	case "XRF":
		t.kind = mode.KindXRF
	case "DCS":
		t.kind = mode.KindDCS
	case "XLX":
		t.kind = mode.KindXLX
	default:
		return target{}, fmt.Errorf("%q is not a REF, XRF, DCS or XLX reflector", s)
	}
	return t, nil
}

type linkState int

const (
	linkNone linkState = iota
	linkTrying
	linkUp
	linkFailed // for now: it is tried again later
)

type linkInfo struct {
	target target // zero if there is none
	name   string
	state  linkState
	detail string
}

const (
	queueLen       = 128                    // 2.5 s of frames
	streamTimeout  = 2 * time.Second        // a stream from the reflector without frames has ended
	linkTick       = 100 * time.Millisecond // resolution of the timers
	resolveTimeout = 10 * time.Second
	refusedRetry   = time.Minute
)

var (
	errSilent   = errors.New("no answer from the reflector")
	errUnlinked = errors.New("unlinked by the reflector")
)

type refusedError struct{ why string }

func (e refusedError) Error() string {
	if e.why == "" {
		return "refused by the reflector"
	}
	return "refused by the reflector (" + e.why + ")"
}

// linker keeps the link to the wanted reflector up. The radio loop talks to it
// only through queues and short locks.
type linker struct {
	deps mode.Deps
	st   station
	auth *authenticator

	retry time.Duration // after a failure, doubled up to a minute; a minute if refused

	rx chan netFrame // from the reflector
	tx chan netFrame // to the reflector

	mu      sync.Mutex
	info    linkInfo
	end     context.CancelFunc // ends the work on the current target
	stopped bool

	wg     sync.WaitGroup
	authOn bool // used by run only
}

func newLinker(d mode.Deps, st station) *linker {
	return &linker{
		deps: d,
		st:   st,

		retry: 5 * time.Second,
		auth:  newAuthenticator(strings.TrimSpace(st.login), d.Logf),
		rx:    make(chan netFrame, queueLen),
		tx:    make(chan netFrame, queueLen),
	}
}

func (l *linker) status() linkInfo {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.info
}

// send queues a frame for the reflector. A full queue drops it.
func (l *linker) send(f netFrame) {
	select {
	case l.tx <- f:
	default:
	}
}

func (l *linker) receive(f netFrame) {
	select {
	case l.rx <- f:
	default:
	}
}

// want changes the target; the zero target unlinks.
func (l *linker) want(t target, name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t == l.info.target && l.info.state != linkFailed {
		return
	}
	l.info = linkInfo{target: t, name: name}
	if t != (target{}) {
		l.info.state = linkTrying
	}
	if l.end != nil {
		l.end()
		l.end = nil
	}
}

// find looks up the reflector, also by its bare number in the XLX list.
func (l *linker) find(t target) (mode.Reflector, bool) {
	r, ok := l.deps.Find(t.kind, t.name)
	if !ok && t.kind == mode.KindXLX {
		r, ok = l.deps.Find(t.kind, t.name[3:])
	}
	return r, ok
}

// wantIfKnown is want for the radio loop, which must not wait for the lookup.
// done is called with false if there is no such reflector.
func (l *linker) wantIfKnown(t target, done func(ok bool)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return
	}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		r, ok := l.find(t)
		if ok {
			l.want(t, r.Name)
		}
		done(ok)
	}()
}

func (l *linker) start(ctx context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = false
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		l.run(ctx)
	}()
}

// stop waits for the background work, whose context has ended.
func (l *linker) stop(limit time.Duration) {
	l.mu.Lock()
	l.stopped = true
	l.mu.Unlock()
	done := make(chan struct{})
	go func() {
		l.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(limit):
	}
}

// setState records the state of the link, unless the target has changed.
func (l *linker) setState(t target, name string, s linkState, detail string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.info.target != t {
		return
	}
	l.info.state = s
	l.info.detail = detail
	if name != "" {
		l.info.name = name
	}
}

func (l *linker) run(ctx context.Context) {
	l.authOn = false
	fails := 0
	var last target
	defer func() {
		if t := l.status().target; t != (target{}) {
			l.setState(t, "", linkTrying, "stopped")
		}
	}()
	for ctx.Err() == nil {
		l.mu.Lock()
		t := l.info.target
		sctx, cancel := context.WithCancel(ctx)
		l.end = cancel
		l.mu.Unlock()
		if t != last {
			fails = 0
			last = t
		}

		if t == (target{}) {
			l.idle(sctx)
			cancel()
			continue
		}

		if t.kind == mode.KindREF && !l.authOn {
			l.authOn = true
			l.wg.Add(1)
			go func() {
				defer l.wg.Done()
				l.auth.run(ctx)
			}()
		}
		linked, err := l.session(sctx, t)
		if sctx.Err() != nil {
			cancel()
			continue
		}
		if linked {
			fails = 0
		}
		fails++
		l.setState(t, "", linkFailed, err.Error())
		level := "WARN"
		if fails > 1 { // once is enough for a reflector that stays away
			level = "DEBUG"
		}
		l.deps.Logf(level, "D-Star: link to %s failed: %v", t.call(), err)

		wait := min(l.retry<<min(fails-1, 4), time.Minute)
		var refused refusedError
		switch {
		case errors.As(err, &refused):
			wait = refusedRetry
		case errors.Is(err, errSilent):
			wait = 0 // it took long enough
		}
		wctx, stop := context.WithTimeout(sctx, wait)
		l.idle(wctx)
		stop()
		cancel()
	}
}

// idle drops what the radio sends until there is something else to do.
func (l *linker) idle(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.tx:
		}
	}
}

// resolve finds the address of the reflector. Names are looked up each time,
// because the addresses of reflectors change.
func (l *linker) resolve(ctx context.Context, t target, p protocol) (string, string, error) {
	r, ok := l.find(t)
	host, port := r.Host, r.Port
	if t.kind == mode.KindREF {
		select {
		case <-l.auth.tried:
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
		if h := l.auth.host(t.name); h != "" {
			host, ok = h, true
		}
	}
	if !ok || host == "" {
		return "", "", fmt.Errorf("%s is not in the list of reflectors", t.name)
	}
	if port <= 0 || port > 65535 {
		port = p.port()
	}
	if ip := net.ParseIP(host); ip == nil {
		rctx, cancel := context.WithTimeout(ctx, resolveTimeout)
		defer cancel()
		ips, err := net.DefaultResolver.LookupIP(rctx, "ip4", host)
		if err != nil {
			return "", "", err
		}
		if len(ips) == 0 {
			return "", "", fmt.Errorf("%s has no address", host)
		}
		host = ips[0].String()
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), r.Name, nil
}

// session links to the reflector and stays until the link fails or ctx ends.
func (l *linker) session(ctx context.Context, t target) (linked bool, err error) {
	p := newProtocol(t, l.st)
	l.setState(t, "", linkTrying, "looking up the address")
	addr, name, err := l.resolve(ctx, t, p)
	if err != nil {
		return false, err
	}
	// A connected socket accepts packets only from this address.
	conn, err := net.Dial("udp", addr)
	if err != nil {
		return false, err
	}
	in := make(chan []byte, 64)
	var reader sync.WaitGroup
	reader.Add(1)
	go func() {
		defer reader.Done()
		read(conn, in)
	}()
	defer reader.Wait()
	defer conn.Close()

	l.setState(t, name, linkTrying, "waiting for the reflector")
	l.deps.Logf("INFO", "D-Star: linking to %s", t.call())
	s := &session{l: l, t: t, p: p, conn: conn, alive: time.Now()}
	defer s.close()
	s.tryAt = s.alive.Add(time.Second)
	s.write(p.connect(), s.repeat())

	tick := time.NewTicker(linkTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return s.linked, ctx.Err()
		case b := <-in:
			err = s.packet(b, time.Now())
		case f := <-l.tx:
			s.transmit(&f)
		case now := <-tick.C:
			err = s.clock(now)
		}
		if err != nil {
			return s.linked, err
		}
	}
}

func read(conn net.Conn, in chan<- []byte) {
	buf := make([]byte, 2048)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(linkTick) // e.g. port unreachable: the reflector may come back
			continue
		}
		if n == 0 {
			continue
		}
		select {
		case in <- append([]byte(nil), buf[:n]...):
		default:
		}
	}
}

// session is a link, up or being made. Only linker.session uses it.
type session struct {
	l    *linker
	t    target
	p    protocol
	conn net.Conn

	linked bool
	over   bool // the reflector has ended the link
	alive  time.Time
	tryAt  time.Time
	tries  int
	pollAt time.Time

	// The stream from the reflector.
	rxOn  bool
	rxID  uint16
	rxHdr header
	rxAt  time.Time

	// The stream from the radio.
	txOn bool
	txID uint16
}

func (s *session) write(b []byte, times int) {
	for i := 0; i < times; i++ {
		s.conn.Write(b)
	}
}

// repeat is how often DExtra sends its link requests, as upstream does.
func (s *session) repeat() int {
	if s.t.kind == mode.KindXRF {
		return 2
	}
	return 1
}

// close ends the link, and with it what the radio is receiving.
func (s *session) close() {
	if !s.over {
		s.write(s.p.disconnect(), 2)
	}
	if s.rxOn {
		s.l.receive(netFrame{tag: mode.TagEOT, id: s.rxID})
	}
	if s.linked {
		s.l.deps.Logf("INFO", "D-Star: unlinked from %s", s.t.call())
	}
}

func (s *session) clock(now time.Time) error {
	if now.Sub(s.alive) >= s.p.silence() {
		return errSilent
	}
	if s.rxOn && now.Sub(s.rxAt) >= streamTimeout {
		s.rxOn = false
	}
	if !s.linked {
		if now.Before(s.tryAt) {
			return nil
		}
		s.write(s.p.connect(), s.repeat())
		s.tryAt = now.Add(min(time.Second<<min(s.tries, 6), time.Minute))
		s.tries++
		return nil
	}
	if b, every := s.p.poll(); b != nil && !now.Before(s.pollAt) {
		s.write(b, 1)
		s.pollAt = now.Add(every)
	}
	return nil
}

func (s *session) packet(b []byte, now time.Time) error {
	pk := s.p.parse(b)
	switch pk.ev {
	case evAlive:
		s.alive = now
	case evReply:
		s.alive = now
		s.write(pk.reply, 1)
	case evLinked:
		if s.linked {
			return nil
		}
		s.linked = true
		s.alive = now
		_, every := s.p.poll()
		s.pollAt = now.Add(every)
		s.l.setState(s.t, "", linkUp, "")
		s.l.deps.Logf("INFO", "D-Star: linked to %s", s.t.call())
	case evRefused:
		if s.linked {
			return nil
		}
		return refusedError{pk.why}
	case evUnlinked:
		s.over = true
		return errUnlinked
	case evHeader:
		if s.linked {
			s.header(&pk.frame, now)
		}
	case evData:
		if s.linked {
			s.data(&pk.frame, now)
		}
	}
	return nil
}

// header starts a stream. A header arrives several times.
func (s *session) header(f *netFrame, now time.Time) {
	if !s.p.mine(&f.hdr) || s.rxOn {
		return
	}
	s.rxOn = true
	s.rxID = f.id
	s.rxAt = now
	s.alive = now
	f.hdr.setCQ()
	f.hdr.clearFlags()
	s.rxHdr = f.hdr
	s.l.receive(*f)
}

func (s *session) data(f *netFrame, now time.Time) {
	if s.t.kind == mode.KindDCS || s.t.kind == mode.KindXLX {
		// Each DCS frame carries the header; a stream starts with a sync.
		if !s.p.mine(&f.hdr) {
			return
		}
		if !s.rxOn {
			if f.seq != 0 || f.tag == mode.TagEOT {
				return
			}
			s.header(&netFrame{tag: mode.TagHeader, id: f.id, hdr: f.hdr}, now)
		}
	}
	if !s.rxOn || f.id != s.rxID {
		return
	}
	s.rxAt = now
	s.alive = now
	if f.seq == 0 {
		// The header again, for a radio side that missed the start.
		s.l.receive(netFrame{tag: mode.TagHeader, id: f.id, hdr: s.rxHdr})
	}
	s.l.receive(*f)
	if f.tag == mode.TagEOT {
		s.rxOn = false
	}
}

// transmit sends a frame from the radio, unless the reflector is talking.
func (s *session) transmit(f *netFrame) {
	if f.tag == mode.TagHeader {
		s.txOn = s.linked && !s.rxOn
		s.txID = f.id
		if s.txOn {
			f.hdr.setCQ()
			if b := s.p.header(f.hdr, f.id); b != nil {
				s.write(b, 5)
			}
		}
		return
	}
	if !s.txOn || f.id != s.txID {
		return
	}
	if !s.rxOn {
		s.write(s.p.voice(f), 1)
	}
	if f.tag == mode.TagEOT {
		s.txOn = false
	}
}

// newStreamID returns a random ID that is not 0.
func newStreamID() uint16 { return uint16(1 + rand.IntN(65535)) }

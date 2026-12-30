// Portions of this file are a Go port of, or are derived from, P25Clients
// (https://github.com/g4klx/P25Clients), P25Gateway:
//   P25Gateway.cpp, P25Network.cpp
// and from MMDVMHost (https://github.com/g4klx/MMDVMHost):
//   P25Network.cpp
//
// Copyright (C) 2009-2014,2016-2026 Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or
// (at your option) any later version.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package p25

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"monsdvm/internal/mode"
)

const (
	recPoll   = 0xF0
	recUnlink = 0xF1
	recEnd    = 0x80
	recLDU1   = 0x62 // to 0x6A
	recLDU2   = 0x6B // to 0x73

	unlinkTG = 9999

	maxQueuedPackets = 128
	maxPacketAge     = 3 * time.Second
)

// recLength is the length of the records 0x62 to 0x6A. Those of an LDU2 have the
// same.
var recLength = [voicePerLDU]int{22, 14, 17, 17, 17, 17, 17, 17, 16}

// recVoice is where a record holds its voice frame.
var recVoice = [voicePerLDU]int{10, 1, 5, 5, 5, 5, 5, 5, 4}

type packet struct {
	tg   uint32
	at   time.Time
	data []byte
}

// client keeps the link to one reflector at a time.
//
// The home talkgroup is the one from the settings or from Link. The radio can
// choose another, which is left again after a time without calls.
type client struct {
	d        mode.Deps
	callsign string // ten characters

	mu        sync.Mutex
	home      uint32
	want      uint32 // the talkgroup to be linked to, 0 for none
	req       uint32 // the talkgroup of a call from the radio, not looked at yet
	name      string // of the reflector want
	detail    string
	connected bool
	last      time.Time // the last call
	tx        []packet

	wake chan struct{}
	rx   chan packet

	// Changed by tests.
	pollEvery, hang, silence, retryMin, retryMax time.Duration
}

func newClient(d mode.Deps) *client {
	c := &client{
		d:        d,
		callsign: fmt.Sprintf("%-10.10s", strings.ToUpper(strings.TrimSpace(d.Config.General.Callsign))),
		home:     uint32(d.Config.Modes.P25.Talkgroup),
		wake:     make(chan struct{}, 1),
		rx:       make(chan packet, 64),

		pollEvery: 5 * time.Second,
		hang:      120 * time.Second, // RFHangTime of P25Gateway
		silence:   60 * time.Second,
		retryMin:  5 * time.Second,
		retryMax:  60 * time.Second,
	}
	if c.home == unlinkTG {
		c.home = 0
	}
	c.want = c.home
	return c
}

func (c *client) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// call tells which talkgroup the radio is calling. The name is looked up later,
// outside of the radio loop.
func (c *client) call(tg uint32) {
	c.mu.Lock()
	c.req = tg
	c.last = time.Now()
	c.mu.Unlock()
	c.signal()
}

// send queues packets of a call to a talkgroup. They are dropped if it turns out
// that there is no such reflector.
func (c *client) send(tg uint32, data ...[]byte) {
	now := time.Now()
	c.mu.Lock()
	c.last = now
	for _, p := range data {
		if len(c.tx) >= maxQueuedPackets {
			break
		}
		c.tx = append(c.tx, packet{tg, now, p})
	}
	c.mu.Unlock()
	c.signal()
}

// next returns the next packet for the reflector the caller is connected to. It
// holds back while a change of the talkgroup is pending.
func (c *client) next(tg uint32) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.tx) > 0 && c.req == 0 && c.want == tg {
		p := c.tx[0]
		c.tx[0] = packet{}
		if c.tx = c.tx[1:]; len(c.tx) == 0 {
			c.tx = nil
		}
		if p.tg == tg && time.Since(p.at) < maxPacketAge {
			return p.data
		}
	}
	return nil
}

func (c *client) dropQueue() {
	c.mu.Lock()
	if c.req == 0 && c.want == 0 {
		c.tx = nil
	}
	c.mu.Unlock()
}

// touch keeps a talkgroup chosen by the radio.
func (c *client) touch() {
	c.mu.Lock()
	c.last = time.Now()
	c.mu.Unlock()
}

// network returns the name of the reflector a talkgroup is linked to, "" if it is
// not.
func (c *client) network(tg uint32) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tg == 0 || tg != c.want {
		return ""
	}
	if c.name != "" {
		return c.name
	}
	return strconv.FormatUint(uint64(tg), 10)
}

func (c *client) linked() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.want
}

func (c *client) find(tg uint32) (mode.Reflector, bool) {
	return c.d.Find(mode.KindP25, strconv.FormatUint(uint64(tg), 10))
}

func (c *client) setWant(tg uint32, name string) { // with c.mu held
	if tg != c.want {
		c.want, c.name, c.connected, c.detail = tg, name, false, ""
	}
}

func (c *client) link(target string) error {
	target = strings.TrimSpace(target)
	var tg uint32
	var name string
	if target != "" {
		n, err := strconv.ParseUint(target, 10, 16)
		if err != nil || n == 0 {
			return fmt.Errorf("P25: %q is not a talkgroup", target)
		}
		if n != unlinkTG {
			r, ok := c.find(uint32(n))
			if !ok {
				return fmt.Errorf("P25: no reflector for talkgroup %d", n)
			}
			tg, name = uint32(n), r.Name
		}
	}
	c.mu.Lock()
	c.home, c.req = tg, 0
	c.setWant(tg, name)
	c.mu.Unlock()
	c.signal()
	return nil
}

func (c *client) status() mode.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.want == 0 {
		return mode.Status{}
	}
	return mode.Status{
		Target:    strconv.FormatUint(uint64(c.want), 10),
		Name:      c.name,
		Connected: c.connected,
		Detail:    c.detail,
	}
}

// target returns the talkgroup to be linked to, after a look at what the radio
// asked for and at the time since the last call.
func (c *client) target() uint32 {
	c.mu.Lock()
	req, want := c.req, c.want
	c.mu.Unlock()

	if req != 0 {
		var r mode.Reflector
		ok := false
		if req != unlinkTG && req != want {
			r, ok = c.find(req)
		}
		var msg string
		c.mu.Lock()
		if c.req == req { // else there is a newer one
			c.req = 0
			switch {
			case req == unlinkTG:
				if c.want != 0 {
					msg = "unlinked by the radio"
				}
				c.setWant(0, "")
			case req == c.want:
			case ok:
				msg = fmt.Sprintf("the radio chose talkgroup %d", req)
				c.setWant(req, r.Name)
			case c.want != c.home && c.want != 0:
				msg = fmt.Sprintf("no reflector for talkgroup %d", req)
				c.setWant(c.home, "")
			}
		}
		c.mu.Unlock()
		if msg != "" {
			c.d.Logf("INFO", "P25: %s", msg)
		}
		c.signal() // what was held back can go now
	}

	c.mu.Lock()
	want = c.want
	expired := want != 0 && want != c.home && c.req == 0 && time.Since(c.last) > c.hang
	if expired {
		c.setWant(c.home, "")
	}
	now := c.want
	c.mu.Unlock()
	if expired {
		c.d.Logf("INFO", "P25: leaving talkgroup %d after a time without calls", want)
	}
	return now
}

func (c *client) setState(tg uint32, connected bool, detail string) {
	c.mu.Lock()
	if c.want == tg {
		c.connected, c.detail = connected, detail
	}
	c.mu.Unlock()
}

// run keeps the link until ctx ends.
func (c *client) run(ctx context.Context) {
	var tg uint32
	fails := 0
	for ctx.Err() == nil {
		t := c.target()
		if t != tg {
			tg, fails = t, 0
		}
		if tg == 0 {
			c.dropQueue()
			c.wait(ctx, 0, time.Hour)
			continue
		}
		r, ok := c.find(tg)
		err := errors.New("not in the reflector list")
		if ok {
			c.mu.Lock()
			if c.want == tg {
				c.name = r.Name
			}
			c.mu.Unlock()
			var answered bool
			if answered, err = c.session(ctx, tg, r, fails); err == nil {
				continue // the target has changed
			}
			if answered {
				fails = 0
			}
		}
		if fails == 0 {
			c.d.Logf("WARN", "P25: talkgroup %d: %v", tg, err)
		}
		c.setState(tg, false, err.Error())
		delay := c.retryMin << min(fails, 6)
		fails++
		c.wait(ctx, tg, min(delay, c.retryMax))
	}
}

// wait returns after d, or earlier if the target is no longer tg.
func (c *client) wait(ctx context.Context, tg uint32, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			return
		case <-c.wake:
			if c.target() != tg {
				return
			}
			c.dropQueue()
		}
	}
}

// resolve looks up the reflector and gives up if the target changes meanwhile.
func (c *client) resolve(ctx context.Context, tg uint32, host string) ([]netip.Addr, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	type result struct {
		ips []netip.Addr
		err error
	}
	ch := make(chan result, 1)
	go func() {
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		ch <- result{ips, err}
	}()
	for {
		select {
		case r := <-ch:
			if r.err != nil || len(r.ips) == 0 {
				return nil, false, fmt.Errorf("the address of %s was not found", host)
			}
			return r.ips, false, nil
		case <-c.wake:
			if c.target() != tg {
				return nil, true, nil
			}
		}
	}
}

// session is one connection to a reflector. It returns no error if it ended
// because the target changed or ctx ended.
func (c *client) session(ctx context.Context, tg uint32, r mode.Reflector, attempt int) (answered bool, err error) {
	if r.Port <= 0 || r.Port > 65535 {
		return false, errors.New("the reflector has no valid port")
	}
	ips, moved, err := c.resolve(ctx, tg, r.Host)
	if ctx.Err() != nil || moved {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Try the next address each time. A connected socket takes packets only from
	// the reflector, and cannot be made if there is no route.
	addr := netip.AddrPortFrom(ips[attempt%len(ips)].Unmap(), uint16(r.Port))
	conn, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(addr))
	if err != nil {
		return false, errors.New("the reflector cannot be reached")
	}

	heard := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.read(conn, tg, heard)
	}()
	defer func() {
		c.control(conn, recUnlink)
		conn.Close()
		<-done
	}()

	c.control(conn, recPoll)
	poll := time.NewTicker(c.pollEvery)
	defer poll.Stop()
	lastHeard := time.Now()
	c.signal() // send what was queued while there was no connection
	for {
		select {
		case <-ctx.Done():
			c.flush(conn, tg)
			return answered, nil
		case <-heard:
			if !answered {
				c.d.Logf("INFO", "P25: linked to talkgroup %d", tg)
			}
			answered, lastHeard = true, time.Now()
			c.setState(tg, true, "")
			continue
		case <-poll.C:
			quiet := time.Since(lastHeard)
			if quiet > c.silence {
				return answered, errors.New("the reflector does not answer")
			}
			if quiet > 3*c.pollEvery {
				c.setState(tg, false, "the reflector does not answer")
			}
			conn.Write(c.controlPacket(recPoll))
		case <-c.wake:
		}
		if c.target() != tg {
			return answered, nil
		}
		c.flush(conn, tg)
	}
}

func (c *client) flush(conn *net.UDPConn, tg uint32) {
	for p := c.next(tg); p != nil; p = c.next(tg) {
		conn.Write(p) // a lost packet is not sent again
	}
}

func (c *client) controlPacket(kind byte) []byte {
	return append([]byte{kind}, c.callsign...)
}

// control sends a poll or an unlink three times, as upstream.
func (c *client) control(conn *net.UDPConn, kind byte) {
	for i := 0; i < 3; i++ {
		conn.Write(c.controlPacket(kind))
	}
}

func (c *client) read(conn *net.UDPConn, tg uint32, heard chan<- struct{}) {
	buf := make([]byte, 512)
	for {
		n, err := conn.Read(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// The answer to an earlier packet, e.g. that the port is closed.
			if !errors.Is(err, syscall.ECONNREFUSED) {
				c.d.Logf("DEBUG", "P25: %v", err)
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if n == 0 {
			continue
		}
		select {
		case heard <- struct{}{}:
		default:
		}
		if !validRecord(buf[:n]) {
			continue
		}
		c.touch()
		select {
		case c.rx <- packet{tg: tg, data: append([]byte(nil), buf[:n]...)}:
		default: // nobody takes them
		}
	}
}

// validRecord reports whether a packet is part of a call and long enough.
func validRecord(p []byte) bool {
	switch t := p[0]; {
	case t == recEnd:
		return true
	case t >= recLDU1 && t < recLDU2+voicePerLDU:
		return len(p) >= recLength[(t-recLDU1)%voicePerLDU]
	}
	return false
}

// buildRecords turns a regenerated LDU into the nine records of the network.
func buildRecords(first byte, ldu []byte, lc *linkControl, lsd lowSpeedData) [][]byte {
	out := make([][]byte, voicePerLDU, voicePerLDU+1)
	for i := range out {
		p := make([]byte, recLength[i])
		p[0] = first + byte(i)
		if i > 0 && i < 8 {
			p[len(p)-1] = 0x02
		}
		out[i] = p
	}
	copy(out[0][1:], []byte{0x02, 0x02, 0x0C, 0x0B, 0x12, 0x64, 0x00, 0x00, 0x80})
	if first == recLDU1 {
		out[2][2] = lc.mfID // the LCF in byte 1 is always that of a group call
		putBE24(out[3][1:], lc.dst)
		putBE24(out[4][1:], lc.src)
		copy(out[5][1:], []byte{0xF0, 0x9D, 0x6A})
		copy(out[6][1:], []byte{0x19, 0xD4, 0x26})
		copy(out[7][1:], []byte{0xE0, 0xEB, 0x7B})
	} else {
		out[5][1] = algoClear
		copy(out[6][1:], []byte{0xAC, 0xB8, 0xA4})
		copy(out[7][1:], []byte{0x9B, 0xDC, 0x75})
	}
	out[8][1], out[8][2], out[8][3] = lsd[0], lsd[1], 0x02
	for i, p := range out {
		decodeAudio(ldu, p[recVoice[i]:], i)
	}
	return out
}

func endRecord() []byte {
	p := make([]byte, 17)
	p[0] = recEnd
	return p
}

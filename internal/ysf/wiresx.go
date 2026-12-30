// Portions of this file are a Go port of, or are derived from, YSFClients
// (https://github.com/g4klx/YSFClients):
//   WiresX.cpp, YSFReflectors.cpp, YSFGateway.cpp
//
// Copyright (C) 2016-2020,2025 by Jonathan Naylor G4KLX
//
// The original is licensed under the GNU General Public License, version 2 or
// (at your option) any later version.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package ysf

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"monsdvm/internal/mode"
)

const (
	wiresPerPage = 20
	maxWiresOut  = 64 // packets, as upstream's 10000 bytes
	wiresPageLen = 29 + wiresPerPage*50
)

type wiresKind uint8

const (
	wiresDX wiresKind = iota
	wiresAll
	wiresSearch
	wiresCategory
	wiresConnect
	wiresDisconnect
)

// wiresRequest is a command from the radio.
type wiresRequest struct {
	kind   wiresKind
	source string
	start  int      // index of the first entry wanted
	search string   // upper case
	ids    []string // connect: one, category: up to 20
}

// wires is the Wires-X part of the handler. The first group is guarded by
// Handler.mu, the second is used by the reply goroutine only.
type wires struct {
	command [300]byte
	out     [][]byte // packets of replies
	paceMS  uint32
	busyMS  uint32 // the reflector is ignored while a new link is reported

	seq        byte
	entries    []wiresEntry
	node       string // 10 characters
	id         string // 5 digits
	name       string // 14 characters
	csd1, csd2 [20]byte
	csd3       [20]byte
	requests   chan wiresRequest
}

// wiresEntry is a reflector as the radio sees it.
type wiresEntry struct {
	id   string // 5 digits
	name string // 16 characters, upper case
	desc string // 14 characters, upper case
	ref  string // what Link takes
	room bool
}

func (h *Handler) initWires() {
	w := &h.wires
	c := h.d.Config
	suffix := "-ND"
	if h.duplex {
		suffix = "-RPT"
	}
	w.node = pad(h.own+suffix, callsignLen)
	name := ascii(c.Info.Location)
	if name == "" {
		name = h.own
	}
	w.name = pad(name, 14)
	w.id = fmt.Sprintf("%05d", nameHash(name))

	copy(w.csd1[:], "**********"+w.node)
	copy(w.csd2[:], h.callsign+blankCallsign)
	copy(w.csd3[:], w.id+blankCallsign+w.id)
	w.requests = make(chan wiresRequest, 4)
}

// nameHash is the five digit number upstream derives from a name.
func nameHash(name string) uint32 {
	var hash uint32
	for i := range len(name) {
		hash += uint32(name[i])
		hash += hash << 10
		hash ^= hash >> 6
	}
	hash += hash << 3
	hash ^= hash >> 11
	hash += hash << 15
	return hash % 100000
}

// ---------------------------------------------------------------------------
// Commands, in the radio loop
// ---------------------------------------------------------------------------

// wiresFrame collects a command from the data frames of a transmission. h.mu is
// held.
func (h *Handler) wiresFrame(body []byte, f *fich) {
	if !h.wiresX || f.dt() != dtDataFR || f.fi() != fiCommunications || f.fn() == 0 {
		return
	}
	cmd := &h.wires.command
	fn := int(f.fn())
	read := func(off, at int) bool {
		b, ok := readBlock(body, off, 9)
		copy(cmd[at:], b[:])
		return ok
	}
	if fn == 1 {
		if !read(half2, 0) {
			return
		}
	} else if at := (fn-2)*40 + 20; !read(half1, at) || !read(half2, at+20) {
		return
	}
	if f.fn() != f.ft() {
		return
	}

	end := (fn-1)*40 + 20
	for end > 0 && cmd[end] != 0x03 {
		end--
	}
	if end == 0 || checksum(cmd[:end+1]) != cmd[end+1] {
		return
	}
	r, ok := parseWires(cmd[:])
	if !ok {
		h.logf("DEBUG", "YSF: unknown Wires-X command % X", cmd[:end+1])
		return
	}
	r.source = clean(h.rfPayload.source)
	select {
	case h.wires.requests <- r:
	default:
	}
}

func parseWires(cmd []byte) (r wiresRequest, ok bool) {
	number := func(p []byte) (n int) { // as atoi
		for _, c := range p {
			if c < '0' || c > '9' {
				break
			}
			n = n*10 + int(c-'0')
		}
		return n
	}
	data := cmd[5:]
	switch string(cmd[1:4]) {
	case "\x5D\x71\x5F":
		r.kind = wiresDX
	case "\x5D\x23\x5F":
		r.kind = wiresConnect
		r.ids = []string{string(data[:5])}
	case "\x5D\x2A\x5F":
		r.kind = wiresDisconnect
	case "\x5D\x66\x5F":
		r.start = max(number(data[2:5])-1, 0)
		switch string(data[:2]) {
		case "01":
			r.kind = wiresAll
		case "11":
			r.kind = wiresSearch
			r.search = strings.ToUpper(strings.TrimRight(ascii(string(data[5:21])), " "))
		default:
			return r, false
		}
	case "\x5D\x67\x5F":
		r.kind = wiresCategory
		n := number(data[5:7])
		if n == 0 || n > wiresPerPage {
			return r, false
		}
		for i := range n {
			r.ids = append(r.ids, string(data[7+i*5:][:5]))
		}
	default:
		return r, false
	}
	return r, true
}

// ---------------------------------------------------------------------------
// Replies, in their own goroutine: the list may be long
// ---------------------------------------------------------------------------

func (h *Handler) runWires(ctx context.Context) {
	var reply func() [][]byte
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-h.wires.requests:
			// The radio needs a moment to listen again.
			reply = h.wiresRequest(r)
			timer.Reset(h.wiresDelay)
		case <-timer.C:
			if reply == nil {
				continue
			}
			packets := reply()
			reply = nil
			h.mu.Lock()
			if h.enabled && len(h.wires.out)+len(packets) <= maxWiresOut {
				h.wires.out = append(h.wires.out, packets...)
			}
			h.mu.Unlock()
		}
	}
}

// wiresRequest acts on a command and returns what makes the reply.
func (h *Handler) wiresRequest(r wiresRequest) func() [][]byte {
	h.d.Logf("DEBUG", "YSF: Wires-X request %d from %s", r.kind, r.source)
	switch r.kind {
	case wiresAll:
		if r.start == 0 {
			h.wires.entries = nil // take the present list
		}
		return func() [][]byte { return h.listReply("21", "", '5', h.wiresEntries(), r.start) }

	case wiresSearch:
		return func() [][]byte { return h.searchReply(r) }

	case wiresCategory:
		return func() [][]byte {
			var found []wiresEntry
			for _, id := range r.ids {
				if e, ok := h.wiresEntry(id); ok {
					found = append(found, e)
				}
			}
			return h.listReply("21", "", '5', found, 0)
		}

	case wiresConnect:
		e, ok := h.wiresEntry(r.ids[0])
		h.mu.Lock()
		h.wires.busyMS = wiresBusyMS
		if ok {
			h.setLink(e.ref)
		} else {
			h.setLink("")
		}
		h.mu.Unlock()
		if !ok {
			h.d.Logf("WARN", "YSF: %s asked for the unknown reflector %s", r.source, ascii(r.ids[0]))
			return func() [][]byte {
				return append(h.stateReply(0x41, '0', nil), h.stateReply(0x41, '2', nil)...)
			}
		}
		h.d.Logf("INFO", "YSF: %s connects to %s", r.source, strings.TrimSpace(e.name))
		return func() [][]byte { return h.stateReply(0x41, '3', &e) }

	case wiresDisconnect:
		h.mu.Lock()
		h.setLink("")
		h.mu.Unlock()
		h.d.Logf("INFO", "YSF: %s disconnects", r.source)
		return func() [][]byte { return h.stateReply(0x41, '2', nil) }
	}

	return func() [][]byte {
		h.mu.Lock()
		target, id, room := h.link.target, h.link.id, h.link.room
		h.mu.Unlock()
		if target != "" {
			for _, e := range h.wiresEntries() {
				if e.room == room && strings.EqualFold(e.ref, id) {
					return h.stateReply(0x51, '3', &e)
				}
			}
			if id != "" { // an FCS room that is not in the list
				e := wiresEntry{id: "00000", name: pad(strings.ToUpper(ascii(id)), 16), desc: pad("", 14)}
				return h.stateReply(0x51, '3', &e)
			}
		}
		return h.stateReply(0x51, '2', nil)
	}
}

// wiresEntries returns the list in the order the radio shows it.
func (h *Handler) wiresEntries() []wiresEntry {
	if h.wires.entries != nil {
		return h.wires.entries
	}
	reflectors, rooms := h.d.List(mode.KindYSF), h.d.List(mode.KindFCS)
	used := make(map[string]bool, len(reflectors)+len(rooms))
	for _, r := range reflectors {
		if isWiresID(r.ID) {
			used[r.ID] = true
		}
	}
	// free finds an unused number, going up from n.
	free := func(n uint32) string {
		for range 100000 {
			id := fmt.Sprintf("%05d", n%100000)
			if n++; !used[id] {
				used[id] = true
				return id
			}
		}
		return "00000"
	}
	text := func(s string, n int) string { return pad(strings.ToUpper(ascii(s)), n) }

	list := make([]wiresEntry, 0, len(reflectors)+len(rooms))
	for _, r := range reflectors {
		name, desc := r.Name, r.Description
		if name == "" {
			name = r.ID
		}
		if desc == "" {
			desc = name
		}
		id := r.ID
		if !isWiresID(id) {
			id = free(nameHash(strings.ToUpper(r.ID)))
		}
		list = append(list, wiresEntry{id: id, name: text(name, 16), desc: text(desc, 14), ref: r.ID})
	}
	next := uint32(10)
	for _, r := range rooms {
		desc := r.Name
		if desc == "" || strings.EqualFold(desc, r.ID) {
			desc = r.Description
		}
		id := free(next)
		fmt.Sscanf(id, "%d", &next)
		next++
		list = append(list, wiresEntry{id: id, name: text(r.ID, 16), desc: text(desc, 14), ref: r.ID, room: true})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].name < list[j].name })
	h.wires.entries = list
	return list
}

func (h *Handler) wiresEntry(id string) (wiresEntry, bool) {
	for _, e := range h.wiresEntries() {
		if e.id == id {
			return e, true
		}
	}
	return wiresEntry{}, false
}

func isWiresID(id string) bool {
	if len(id) != 5 {
		return false
	}
	for i := range 5 {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

// put writes s at off, for the fixed fields of the replies.
func put(b []byte, off int, s string) { copy(b[off:], s) }

func (h *Handler) replyHead(b []byte, code byte) {
	b[0] = h.wires.seq
	h.wires.seq++
	put(b, 1, string([]byte{0x5D, code, 0x5F, 0x26}))
}

// finish adds the end marker and the checksum at n and makes the packets.
func (h *Handler) finish(b []byte, n int) [][]byte {
	b[n] = 0x03
	b[n+1] = checksum(b[:n+1])
	return h.wiresPackets(b[:n+2])
}

// stateReply answers DX (0x51), connect and disconnect (0x41). The state is 0
// offline, 1 busy, 2 disconnected, 3 connected.
func (h *Handler) stateReply(code, state byte, e *wiresEntry) [][]byte {
	w := &h.wires
	n := 89
	if code == 0x51 {
		n = 127
	}
	b := make([]byte, n+2)
	for i := range n {
		b[i] = ' '
	}
	h.replyHead(b, code)
	put(b, 5, w.id+w.node+w.name)
	b[34], b[35] = '1', state
	put(b, 57, "000")
	if e != nil {
		put(b, 36, e.id+e.name)
		put(b, 70, e.desc)
	}
	if code == 0x51 {
		put(b, 84, frequencies(h.d.Config.Info.TXFrequency, h.d.Config.Info.RXFrequency))
	} else if e != nil {
		put(b, 84, "00000")
	}
	return h.finish(b, n)
}

func frequencies(tx, rx uint32) string {
	sign, offset := '-', tx-rx
	if tx < rx {
		sign, offset = '+', rx-tx
	}
	khz := min((tx%1000000+500)/1000, 999)
	return pad(fmt.Sprintf("%05d.%03d000%c%03d.%06d", tx/1000000, khz, sign, offset/1000000, offset%1000000), 23)
}

func (h *Handler) searchReply(r wiresRequest) [][]byte {
	var found []wiresEntry
	for _, e := range h.wiresEntries() {
		if strings.Contains(strings.TrimRight(e.name, " "), r.search) {
			found = append(found, e)
		}
	}
	if len(found) > 0 {
		return h.listReply("02", "1", '1', found, r.start)
	}
	b := make([]byte, 31)
	h.replyHead(b, 0x46)
	put(b, 5, "01"+h.wires.id+h.wires.node+"100000\r")
	return h.finish(b, 29)
}

// listReply makes a page of 20 entries. For a search, lead is the first digit of
// the count.
func (h *Handler) listReply(kind, lead string, mark byte, list []wiresEntry, start int) [][]byte {
	b := make([]byte, wiresPageLen+2)
	h.replyHead(b, 0x46)
	count := fmt.Sprintf("%03d%03d", wiresPerPage, min(len(list), 999))
	if lead != "" {
		count = lead + count[1:]
	}
	put(b, 5, kind+h.wires.id+h.wires.node+count+"\r")

	page := list[min(start, len(list)):]
	page = page[:min(len(page), wiresPerPage)]
	for i := range wiresPerPage {
		line := b[29+i*50:][:50]
		for j := range line {
			line[j] = ' '
		}
		if i < len(page) {
			line[0] = mark
			put(line, 1, page[i].id+page[i].name+"000")
			put(line, 35, page[i].desc)
		}
		line[49] = '\r'
	}
	return h.finish(b, wiresPageLen)
}

// wiresPackets splits a message into the packets of a transmission.
func (h *Handler) wiresPackets(msg []byte) [][]byte {
	w := &h.wires
	length := len(msg)
	bt := 0
	if length > 260 {
		bt = 1 + (length-260)/259
		length += bt
	}
	if length > 20 {
		blocks := (length - 20) / 40
		if length%40 > 0 {
			blocks++
		}
		length = blocks*40 + 20
	} else {
		length = 20
	}
	// The blocks may read a little past the padded length.
	data := make([]byte, length+320)
	copy(data, msg)

	frame := make([]byte, packetLen)
	copy(frame, "YSFD"+h.callsign+w.node+"ALL       ")
	body := frame[offFrame:]
	addSync(body)

	var packets [][]byte
	var seq byte
	emit := func(f *fich, end bool) {
		f.encode(body)
		frame[offCounter] = seq
		if end {
			frame[offCounter] |= 1
		}
		seq += 2
		packets = append(packets, append([]byte(nil), frame...))
	}

	f := fich{0x20, 0x00, 0x01, 0x00}
	f.setFI(fiHeader)
	f.setBT(byte(bt))
	f.setFT(blocksLeft(length))
	writeBlock(body, half1, 9, w.csd1[:])
	writeBlock(body, half2, 9, w.csd2[:])
	emit(&f, false)

	f.setFI(fiCommunications)
	fn, bn := byte(0), byte(0)
	for off := 0; off < length; {
		switch fn {
		case 0:
			f.setFT(blocksLeft(length - off))
			writeBlock(body, half1, 9, w.csd1[:])
			writeBlock(body, half2, 9, w.csd2[:])
		case 1:
			writeBlock(body, half1, 9, w.csd3[:])
			if bn == 0 {
				writeBlock(body, half2, 9, data[off:off+20])
				off += 20
			} else { // all later parts start with a zero
				writeBlock(body, half2, 9, append([]byte{0}, data[off:off+19]...))
				off += 19
			}
		default:
			writeBlock(body, half1, 9, data[off:off+20])
			writeBlock(body, half2, 9, data[off+20:off+40])
			off += 40
		}
		f.setFN(fn)
		f.setBN(bn)
		emit(&f, false)
		if fn++; fn == 8 {
			fn = 0
			bn++
		}
	}

	f.setFI(fiTerminator)
	f.setFN(fn)
	f.setBN(bn)
	writeBlock(body, half1, 9, w.csd1[:])
	writeBlock(body, half2, 9, w.csd2[:])
	emit(&f, true)
	return packets
}

// blocksLeft is the number of the last frame that carries the rest of a message.
func blocksLeft(length int) byte {
	if length > 220 {
		return 7
	}
	if length <= 20 {
		return 1
	}
	return byte((length-21)/40 + 2)
}

// ascii replaces what the radio cannot show.
func ascii(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return '?'
		}
		return r
	}, s))
}

// Portions of this file are a Go port of, or are derived from, DAPNETGateway
// (https://github.com/g4klx/DAPNETGateway) and MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   DAPNETGateway.cpp; POCSAGControl.cpp
//
// Copyright (C) 2018-2020,2023-2025 Jonathan Naylor G4KLX
//
// DAPNETGateway.cpp is licensed under the GNU General Public License, version 2
// or later; POCSAGControl.cpp under version 2 only.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

// Package pocsag sends the messages of the amateur paging network DAPNET.
package pocsag

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/mode"
)

const (
	slots    = 16
	slotTime = 6400 * time.Millisecond

	codewordTime      = 26667 * time.Microsecond
	preambleCodewords = frameWords + 1
	slotCodewords     = int(slotTime / codewordTime)

	maxTimeAge = 15 * time.Second
	maxQueue   = 200
)

// Handler implements mode.Handler. It only transmits.
type Handler struct {
	d        mode.Deps
	now      func() time.Time
	server   string
	port     int
	callsign string
	authKey  string

	cancel context.CancelFunc
	done   chan struct{}

	mu       sync.Mutex
	status   mode.Status
	enabled  bool
	queue    []*message
	schedule *[slots]bool // in force
	pending  *[slots]bool // received, valid from slot 0
	allSlots bool
	slot     int
	sent     int // code words sent in this slot

	page     *page
	call     mode.Call
	air      time.Duration // sent to the modem but not yet on the air
	reported time.Duration // since the last report
	reports  []mode.Call   // passed on after unlocking
}

var _ mode.Handler = (*Handler)(nil)

func New(d mode.Deps) *Handler {
	c := &d.Config.Modes.POCSAG
	h := &Handler{
		d:        d,
		now:      time.Now,
		server:   c.Server,
		port:     c.Port,
		callsign: strings.ToLower(strings.TrimSpace(d.Config.General.Callsign)),
		authKey:  strings.TrimSpace(c.AuthKey),
		enabled:  true,
		slot:     -1,
	}
	h.status = mode.Status{Name: "DAPNET", Detail: "Not started"}
	return h
}

func (h *Handler) ID() mode.ID { return mode.POCSAG }

func (h *Handler) Start(ctx context.Context) error {
	switch {
	case h.authKey == "" || h.authKey == "TOPSECRET": // the placeholder of upstream's settings
		h.setStatus(false, "No DAPNET AuthKey is set")
	case strings.ContainsFunc(h.authKey, func(r rune) bool { return r <= ' ' || r > '~' }):
		h.setStatus(false, "The DAPNET AuthKey has invalid characters")
	case h.callsign == "" || strings.ContainsFunc(h.callsign, func(r rune) bool { return r <= ' ' || r > '~' }):
		h.setStatus(false, "No valid callsign is set")
	case h.server == "" || h.port <= 0:
		h.setStatus(false, "No DAPNET server is set")
	default:
		ctx, h.cancel = context.WithCancel(ctx)
		h.done = make(chan struct{})
		h.setStatus(false, "Connecting to DAPNET")
		go func() {
			defer close(h.done)
			h.run(ctx)
		}()
		return nil
	}
	h.d.Logf("WARN", "[POCSAG] %s", h.Status().Detail)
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
	h.queue = nil
	h.abort()
	h.unlock()
}

// unlock also passes on the reports, which must not be done under the lock.
func (h *Handler) unlock() {
	reports := h.reports
	h.reports = nil
	h.mu.Unlock()
	for _, c := range reports {
		h.d.Report(c)
	}
}

func (h *Handler) setStatus(connected bool, detail string) {
	h.mu.Lock()
	h.status.Connected, h.status.Detail = connected, detail
	h.mu.Unlock()
}

func (h *Handler) Status() mode.Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status
}

func (h *Handler) Link(string) error {
	return errors.New("POCSAG has no reflectors, it is always connected to DAPNET")
}

func (h *Handler) WriteModem([]byte) bool { return false }

func (h *Handler) setSchedule(line string) {
	h.mu.Lock()
	h.pending = parseSchedule(line)
	h.mu.Unlock()
	h.d.Logf("INFO", "[POCSAG] Schedule received: %s", printable(line))
}

func (h *Handler) enqueue(m *message) {
	c := &h.d.Config.Modes.POCSAG
	if len(c.WhiteList) > 0 && !slices.Contains(c.WhiteList, m.ric) || slices.Contains(c.BlackList, m.ric) {
		h.d.Logf("DEBUG", "[POCSAG] Message to %07d left out by the white or black list", m.ric)
		return
	}
	h.mu.Lock()
	m.queued = h.now()
	full := len(h.queue) >= maxQueue
	if full {
		h.queue = slices.Delete(h.queue, 0, 1)
	}
	h.queue = append(h.queue, m)
	h.mu.Unlock()
	if full {
		h.d.Logf("WARN", "[POCSAG] Queue full, the oldest message is dropped")
	}
}

// updateSlot follows the clock: 16 slots of 6.4 s, the same for all transmitters.
// It returns the time since the start of the slot.
func (h *Handler) updateSlot(now time.Time) time.Duration {
	t := time.Duration(now.UnixMilli()%(slots*slotTime.Milliseconds())) * time.Millisecond
	if slot := int(t / slotTime); slot != h.slot {
		h.slot, h.sent = slot, 0
		if h.pending != nil && (h.schedule == nil || slot == 0) {
			h.schedule, h.pending = h.pending, nil
			h.allSlots = !slices.Contains(h.schedule[:], false)
		}
	}
	return t % slotTime
}

// nextMessage takes the next message off the queue if it may be sent now.
func (h *Handler) nextMessage() *message {
	now := h.now()
	elapsed := h.updateSlot(now)
	for len(h.queue) > 0 && h.schedule != nil && h.schedule[h.slot] {
		m := h.queue[0]
		total := h.sent + preambleCodewords + m.codewords()
		if !h.allSlots {
			airtime := time.Duration(preambleCodewords+m.codewords()) * codewordTime
			if total >= slotCodewords || airtime >= slotTime-elapsed {
				return nil
			}
		}
		h.queue[0] = nil
		h.queue = h.queue[1:]
		if m.isTime() && now.Sub(m.queued) >= maxTimeAge {
			continue
		}
		h.sent = total
		return m
	}
	return nil
}

func (h *Handler) ReadModem() []byte {
	h.mu.Lock()
	defer h.unlock()
	if !h.enabled {
		return nil
	}
	if h.page == nil {
		m := h.nextMessage()
		if m == nil {
			return nil
		}
		h.endCall()
		h.page = &page{words: encode(m), address: int(m.ric % frameAddresses)}
		h.call = mode.Call{Mode: mode.POCSAG, Active: true, Started: h.now(), Callsign: "DAPNET",
			DstID: m.ric, Private: true, Text: display(m), Network: "DAPNET"}
		h.air, h.reported = codewordTime*preambleCodewords, 0
		h.report()
	}
	batch, last := h.page.next()
	h.air += codewordTime * frameWords
	if last {
		h.page = nil
	}
	return batch
}

// report must be called with the lock held.
func (h *Handler) report() {
	c := h.call
	c.Seconds = h.now().Sub(c.Started).Seconds()
	h.reports = append(h.reports, c)
}

func (h *Handler) endCall() {
	if h.call.Active {
		h.call.Active = false
		h.report()
	}
	h.air = 0
}

func (h *Handler) abort() {
	h.page = nil
	h.endCall()
}

func (h *Handler) Enable(on bool) {
	h.mu.Lock()
	defer h.unlock()
	if on == h.enabled {
		return
	}
	h.enabled = on
	if on {
		// The time spent in another mode is gone from this slot.
		h.sent = int(h.updateSlot(h.now()) / codewordTime)
		return
	}
	// As with DAPNETGateway, messages waiting for their slot are kept.
	h.abort()
}

func (h *Handler) Clock(ms uint32) {
	h.mu.Lock()
	defer h.unlock()
	h.updateSlot(h.now())
	if !h.call.Active {
		return
	}
	d := time.Duration(ms) * time.Millisecond
	h.air = max(h.air-d, 0)
	if h.air == 0 && h.page == nil {
		h.endCall()
		return
	}
	if h.reported += d; h.reported >= time.Second {
		h.reported = 0
		h.report()
	}
}

// Busy stays true until the modem has sent what it was given.
func (h *Handler) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.page != nil || h.call.Active
}

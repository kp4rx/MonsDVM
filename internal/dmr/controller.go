// Portions of this file are a Go port of, or are derived from, MMDVMHost
// (https://github.com/g4klx/MMDVMHost):
//   DMRSlot.cpp, DMRControl.cpp
//
// Copyright (C) 2015-2021,2023,2025-2026 Jonathan Naylor G4KLX
// Copyright (C) 2026 Adrian Musceac YO8RZZ
//
// The original is licensed under the GNU General Public License, version 2 only.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package dmr

import (
	"context"
	"strconv"
	"sync"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/dmrid"
	"monsdvm/internal/model"
	"monsdvm/internal/rssi"
)

const maxLastHeardEntries = 50

// ModemIO defines the minimal modem interface required by the DMR Controller,
// keeping internal/dmr completely decoupled from internal/modem.
//
// Frame format (exact MMDVMHost convention):
//   - ReadDMRData1 / ReadDMRData2 return:
//   - len 1:  [TagLost (0x02)]
//   - len 35: [TagData (0x01) | TagEOT (0x03), control, 33-byte DMR payload]
//   - len 37: [TagData (0x01) | TagEOT (0x03), control, 33-byte DMR payload, rssiHi, rssiLo]
//     where control carries DMRIdleRX (0x80), DMRSyncData (0x40), DMRSyncAudio (0x20),
//     and lower 4 bits = DataType (for DataSync) or Voice burst N 0..5 (for Voice).
//   - WriteDMRData1 / WriteDMRData2 accept 35 bytes:
//     [TagData (0x01) | TagEOT (0x03), 0x00, 33-byte DMR payload].
//   - WriteDMRShortLC accepts the 9-byte encoded CACH Short LC.
//   - WriteDMRStart activates (true) or deactivates (false) Duplex BS TX.
type ModemIO interface {
	ReadDMRData1() ([]byte, bool)
	ReadDMRData2() ([]byte, bool)
	WriteDMRData1(data []byte) bool
	WriteDMRData2(data []byte) bool
	HasDMRSpace1(space uint8) bool
	HasDMRSpace2(space uint8) bool
	WriteDMRShortLC(lc []byte) error
	WriteDMRStart(tx bool) error
}

// ModemAbort is an optional interface a ModemIO implementation may satisfy
// to flush in-flight slot TX buffers on duplex call takeover.
type ModemAbort interface {
	WriteDMRAbort(slot uint8) error
}

// NetFrameHandler is called whenever an RF burst is decoded and ready to send
// to the DMR network gateway.
type NetFrameHandler func(frame *model.DMRFrame)

// Controller coordinates Duplex (Slot 1 + Slot 2) or Simplex DMR operation,
// CACH Short LC updates, BS activation/TXHang, live SlotActivity, and LastHeard.
type Controller struct {
	mu sync.Mutex

	cfg        *config.Config
	modem      ModemIO
	lookup     *dmrid.Lookup
	rssiMapper *rssi.Interpolator
	bus        *model.EventBus
	onNetFrame NetFrameHandler
	tgResolver func(network string, slot uint8, dstID uint32) string
	rfNetwork  func(slot uint8, srcID, dstID uint32, flco model.FLCO) string
	dstShown   func(network string, slot uint8, dstID uint32, private bool) uint32

	slots [2]*Slot

	// Shared Short LC state across both slots (Duplex CACH)
	id1   byte
	flco1 model.FLCO
	act1  ActivityType
	id2   byte
	flco2 model.FLCO
	act2  ActivityType

	// Duplex BS TX activation & hang state
	duplex         bool
	txActive       bool
	txHang         time.Duration
	txHangDeadline time.Time

	// LastHeard history (newest first)
	lastHeard []model.LastHeardEntry
	nextLHID  uint64

	// Clock source (injectable for deterministic tests)
	nowFunc func() time.Time

	// Buffered outbound network frames flushed outside c.mu
	pendingNetFrames []*model.DMRFrame
}

// NewController constructs a DMR Controller for Duplex (Slot 1 & 2) or Simplex operation.
func NewController(
	cfg *config.Config,
	modem ModemIO,
	lookup *dmrid.Lookup,
	rssiMapper *rssi.Interpolator,
	bus *model.EventBus,
	onNetFrame NetFrameHandler,
) *Controller {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	txHangSec := cfg.DMR.TXHang
	if txHangSec <= 0 {
		txHangSec = 4
	}
	if rssiMapper == nil {
		rssiMapper = rssi.DefaultMMDVMHS()
	}

	c := &Controller{
		cfg:        cfg,
		modem:      modem,
		lookup:     lookup,
		rssiMapper: rssiMapper,
		bus:        bus,
		onNetFrame: onNetFrame,
		duplex:     cfg.General.Duplex,
		txHang:     time.Duration(txHangSec) * time.Second,
		nowFunc:    time.Now,
	}

	c.slots[0] = newSlot(c, 1)
	c.slots[1] = newSlot(c, 2)

	return c
}

// SetNowFunc overrides the internal clock (intended for unit testing timers/hangs).
func (c *Controller) SetNowFunc(fn func() time.Time) {
	c.mu.Lock()
	if fn == nil {
		c.nowFunc = time.Now
	} else {
		c.nowFunc = fn
	}
	c.mu.Unlock()
}

// SetTGResolver registers an optional callback that maps (networkName, slot, dstID)
// to a human-readable talkgroup name for live SlotActivity and LastHeard entries.
func (c *Controller) SetTGResolver(fn func(network string, slot uint8, dstID uint32) string) {
	c.mu.Lock()
	c.tgResolver = fn
	c.mu.Unlock()
}

// SetRFNetwork registers an optional callback that names the network a call from
// the radio is routed to.
func (c *Controller) SetRFNetwork(fn func(slot uint8, srcID, dstID uint32, flco model.FLCO) string) {
	c.mu.Lock()
	c.rfNetwork = fn
	c.mu.Unlock()
}

// SetTargetDisplay registers an optional callback that returns the number to
// display for a destination, or 0 to display it as it is.
func (c *Controller) SetTargetDisplay(fn func(network string, slot uint8, dstID uint32, private bool) uint32) {
	c.mu.Lock()
	c.dstShown = fn
	c.mu.Unlock()
}

func (c *Controller) shownTarget(network string, slot uint8, dstID uint32, flco model.FLCO) uint32 {
	if c.dstShown == nil {
		return 0
	}
	return c.dstShown(network, slot, dstID, flco != model.FLCOGroup)
}

func (c *Controller) resolveTGName(network string, slot uint8, dstID uint32) string {
	if c.tgResolver == nil || dstID == 0 {
		return ""
	}
	return c.tgResolver(network, slot, dstID)
}

// RefreshNames re-resolves caller callsigns/names and talkgroup names for any
// currently active QSOs and recent LastHeard entries. Call this after async
// startup loading of DMRIds.dat or network TG directories finishes so an
// in-flight QSO immediately updates on both the OLED and Dashboard.
func (c *Controller) RefreshNames() {
	c.mu.Lock()
	var slotUpdates []model.SlotActivity
	var lhUpdates []model.LastHeardEntry

	for _, s := range c.slots {
		if s == nil || !s.activity.Active {
			continue
		}
		changed := false
		if c.lookup != nil && s.activity.SrcID != 0 {
			cs, nm, cc, ok := c.lookup.FindDetailed(s.activity.SrcID)
			if ok {
				if cs != "" && s.activity.SrcCallsign != cs {
					s.activity.SrcCallsign = cs
					changed = true
				}
				if nm != "" && s.activity.SrcName != nm {
					s.activity.SrcName = nm
					changed = true
				}
			}
			if p := c.lookup.Place(s.activity.SrcID); p != "" && s.activity.SrcPlace != p {
				s.activity.SrcPlace = p
				changed = true
			}
			if cc != "" && s.activity.SrcCountry != cc {
				s.activity.SrcCountry = cc
				changed = true
			}
		}
		if s.activity.DstID != 0 {
			if tgName := c.resolveTGName(s.activity.Network, s.activity.Slot, s.activity.DstID); tgName != "" && s.activity.DstName != tgName {
				s.activity.DstName = tgName
				changed = true
			}
		}
		if changed {
			slotUpdates = append(slotUpdates, s.activity)
		}
	}

	for i := range c.lastHeard {
		lh := &c.lastHeard[i]
		changed := false
		if c.lookup != nil && lh.SrcID != 0 {
			cs, nm, cc, ok := c.lookup.FindDetailed(lh.SrcID)
			if ok {
				if cs != "" && lh.SrcCallsign != cs {
					lh.SrcCallsign = cs
					changed = true
				}
				if nm != "" && lh.SrcName != nm {
					lh.SrcName = nm
					changed = true
				}
			}
			if p := c.lookup.Place(lh.SrcID); p != "" && lh.SrcPlace != p {
				lh.SrcPlace = p
				changed = true
			}
			if cc != "" && lh.SrcCountry != cc {
				lh.SrcCountry = cc
				changed = true
			}
		}
		if lh.DstID != 0 && lh.DstName == "" {
			if tgName := c.resolveTGName(lh.Network, lh.Slot, lh.DstID); tgName != "" {
				lh.DstName = tgName
				changed = true
			}
		}
		if changed {
			lhUpdates = append(lhUpdates, *lh)
		}
	}
	c.mu.Unlock()

	if c.bus != nil {
		for _, act := range slotUpdates {
			c.bus.Publish(model.Event{Type: "slot", Data: act})
		}
		for _, lh := range lhUpdates {
			c.bus.Publish(model.Event{Type: "last_heard", Data: lh})
		}
	}
}

// Run executes Tick() on a 10ms cadence until ctx is cancelled.
func (c *Controller) Run(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			c.mu.Lock()
			if c.duplex && c.txActive {
				c.stopTXLocked()
			}
			c.mu.Unlock()
			return
		case <-ticker.C:
			c.Tick()
		}
	}
}

// Tick executes one full controller cycle:
//  1. Reads and processes RF bursts from ModemIO for Slot 1 and Slot 2 (including BS wakeup CSBK).
//  2. Clocks both slot state machines (timeouts, network watchdogs, jitter silence fill).
//  3. Pumps queued TX bursts to ModemIO respecting HasDMRSpace1/2 and activating Duplex BS TX.
//  4. Manages Duplex TXHang and stops BS TX when both slots are idle after TXHang.
func (c *Controller) Tick() {
	c.mu.Lock()
	now := c.nowFunc()

	// 1. Drain RX bursts from modem
	// Note: MMDVM_HS simplex firmware always transports simplex bursts over DATA2
	// regardless of whether the user chose TS1 or TS2. When in simplex mode with
	// only Slot 1 enabled, route DATA2 to slots[0] so TS1 works seamlessly.
	simplexTS1 := !c.duplex && c.slots[0].enabled && !c.slots[1].enabled

	if c.modem != nil {
		for {
			data, ok := c.modem.ReadDMRData1()
			if !ok {
				break
			}
			if c.duplex && !c.txActive && len(data) >= FrameLengthBytes+2 &&
				data[0] == TagData && data[1] == (DMRIdleRX|DMRSyncData|byte(model.DTCSBK)) {
				if c.processWakeupLocked(data) {
					c.startTXLocked(now)
					continue
				}
			}
			if c.slots[0].writeModem(data, now) && c.duplex {
				c.touchTXHangLocked(now)
			}
		}

		for {
			data, ok := c.modem.ReadDMRData2()
			if !ok {
				break
			}
			if c.duplex && !c.txActive && len(data) >= FrameLengthBytes+2 &&
				data[0] == TagData && data[1] == (DMRIdleRX|DMRSyncData|byte(model.DTCSBK)) {
				if c.processWakeupLocked(data) {
					c.startTXLocked(now)
					continue
				}
			}
			target := c.slots[1]
			if simplexTS1 {
				target = c.slots[0]
			}
			if target.writeModem(data, now) && c.duplex {
				c.touchTXHangLocked(now)
			}
		}
	}

	// 2. Clock slot timers & watchdogs
	c.slots[0].clock(now)
	c.slots[1].clock(now)

	// 3. Pump TX queues to modem
	if c.modem != nil {
		// Do not wait for space: a modem with full buffers empties them only while
		// it transmits.
		if c.duplex && !c.txActive && (c.slots[0].hasQueued() || c.slots[1].hasQueued()) {
			c.startTXLocked(now)
		}
		if simplexTS1 {
			for c.slots[0].hasQueued() && c.modem.HasDMRSpace2(1) {
				frame, ok := c.slots[0].popTXFrame()
				if !ok {
					break
				}
				c.modem.WriteDMRData2(frame[:])
			}
		} else {
			for c.slots[0].hasQueued() && c.modem.HasDMRSpace1(1) {
				frame, ok := c.slots[0].popTXFrame()
				if !ok {
					break
				}
				c.modem.WriteDMRData1(frame[:])
				if c.duplex {
					c.touchTXHangLocked(now)
				}
			}
		}

		for c.slots[1].hasQueued() && c.modem.HasDMRSpace2(1) {
			frame, ok := c.slots[1].popTXFrame()
			if !ok {
				break
			}
			c.modem.WriteDMRData2(frame[:])
			if c.duplex {
				c.touchTXHangLocked(now)
			}
		}
	}

	// 4. Manage Duplex BS TXHang
	if c.duplex && c.txActive {
		if c.slots[0].isBusy() || c.slots[1].isBusy() || c.slots[0].hasQueued() || c.slots[1].hasQueued() {
			c.txHangDeadline = now.Add(c.txHang)
		} else if !now.Before(c.txHangDeadline) {
			c.stopTXLocked()
		}
	}

	var toEmit []*model.DMRFrame
	if len(c.pendingNetFrames) > 0 {
		toEmit = c.pendingNetFrames
		c.pendingNetFrames = nil
	}
	handler := c.onNetFrame
	c.mu.Unlock()

	if handler != nil {
		for _, f := range toEmit {
			handler(f)
		}
	}
}

// Clock is an alias for Tick.
func (c *Controller) Clock() {
	c.Tick()
}

// WriteNetFrame delivers an inbound network DMRFrame to Slot 1 or Slot 2.
func (c *Controller) WriteNetFrame(frame *model.DMRFrame) {
	if frame == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.nowFunc()
	switch frame.SlotNo {
	case 1:
		c.slots[0].writeNetwork(frame, now)
	case 2:
		c.slots[1].writeNetwork(frame, now)
	}
}

// ProcessWakeup checks whether a Slot 1 modem RX frame is a valid BS Outbound
// Activation (BSDWNACT) CSBK from an authorized source ID.
func (c *Controller) ProcessWakeup(data []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.processWakeupLocked(data)
}

func (c *Controller) processWakeupLocked(data []byte) bool {
	if len(data) < FrameLengthBytes+2 {
		return false
	}
	if data[0] != TagData || data[1] != (DMRIdleRX|DMRSyncData|byte(model.DTCSBK)) {
		return false
	}
	csbk := NewCSBK()
	if !csbk.Decode(data[2:]) {
		return false
	}
	if csbk.CSBKO != CSBKOBSDwnAct {
		return false
	}
	return c.slots[0].validateSrcID(csbk.SrcID)
}

// Slots returns a snapshot of the live activity for Slot 1 and Slot 2.
func (c *Controller) Slots() [2]model.SlotActivity {
	c.mu.Lock()
	defer c.mu.Unlock()
	return [2]model.SlotActivity{
		c.slots[0].activity,
		c.slots[1].activity,
	}
}

// SlotState returns the current RFState of the specified slot (1 or 2).
func (c *Controller) SlotState(slotNo uint8) RFState {
	c.mu.Lock()
	defer c.mu.Unlock()
	if slotNo == 1 {
		return c.slots[0].State()
	}
	if slotNo == 2 {
		return c.slots[1].State()
	}
	return RFSListening
}

// LastHeard returns a copy of the recent call log (newest first).
func (c *Controller) LastHeard() []model.LastHeardEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]model.LastHeardEntry, len(c.lastHeard))
	copy(out, c.lastHeard)
	return out
}

// IsBusy reports whether either timeslot is currently active.
func (c *Controller) IsBusy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.slots[0].isBusy() || c.slots[1].isBusy()
}

// IsTX reports whether the Duplex Base Station transmitter is currently keyed.
func (c *Controller) IsTX() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.txActive
}

// SetSlotEnabled enables or disables Slot 1 or Slot 2 at runtime.
func (c *Controller) SetSlotEnabled(slotNo uint8, enabled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if slotNo == 1 {
		c.slots[0].setEnabled(enabled)
	} else if slotNo == 2 {
		c.slots[1].setEnabled(enabled)
	}
}

// --- Internal helpers (caller holds c.mu) ---

func (c *Controller) startTXLocked(now time.Time) {
	if c.modem != nil {
		_ = c.modem.WriteDMRStart(true)
	}
	c.txActive = true
	c.txHangDeadline = now.Add(c.txHang)
}

func (c *Controller) touchTXHangLocked(now time.Time) {
	c.txHangDeadline = now.Add(c.txHang)
}

func (c *Controller) stopTXLocked() {
	if c.modem != nil {
		_ = c.modem.WriteDMRStart(false)
	}
	c.txActive = false
	c.id1 = 0
	c.id2 = 0
	c.act1 = ActivityNone
	c.act2 = ActivityNone
}

func (c *Controller) abortModemSlot(slotNo uint8) {
	if aborter, ok := c.modem.(ModemAbort); ok {
		_ = aborter.WriteDMRAbort(slotNo)
	}
}

func (c *Controller) emitNetFrame(frame *model.DMRFrame) {
	if c.onNetFrame != nil {
		c.pendingNetFrames = append(c.pendingNetFrames, frame)
	}
}

func (c *Controller) lookupID(id uint32) (string, string, string) {
	if c.lookup != nil {
		cs, name, cc, ok := c.lookup.FindDetailed(id)
		if ok && cs != "" {
			return cs, name, cc
		}
		return strconv.FormatUint(uint64(id), 10), "", cc
	}
	cc := dmrid.CountryCodeFromMCC(id)
	ccStr := ""
	if cc[0] != 0 {
		ccStr = string(cc[:])
	}
	return strconv.FormatUint(uint64(id), 10), "", ccStr
}

func (c *Controller) lookupPlace(id uint32) string {
	if c.lookup == nil {
		return ""
	}
	return c.lookup.Place(id)
}

func (c *Controller) interpolateRSSI(raw uint16) int {
	if c.rssiMapper == nil || raw == 0 {
		return 0
	}
	return c.rssiMapper.Interpolate(raw)
}

func (c *Controller) setShortLC(slotNo uint8, dstID uint32, flco model.FLCO, act ActivityType) {
	var hashed byte
	if dstID != 0 {
		buf := [3]byte{byte(dstID >> 16), byte(dstID >> 8), byte(dstID)}
		hashed = CRC8(buf[:])
	}

	switch slotNo {
	case 1:
		c.id1 = hashed
		c.flco1 = flco
		c.act1 = act
	case 2:
		c.id2 = hashed
		c.flco2 = flco
		c.act2 = act
	default:
		return
	}

	if c.id1 == 0 && c.id2 == 0 {
		return
	}

	var lc [5]byte
	lc[0] = 0x01

	if c.id1 != 0 {
		lc[2] = c.id1
		lc[1] |= shortLCActivityNibble(c.act1, c.flco1)
	}
	if c.id2 != 0 {
		lc[3] = c.id2
		lc[1] |= shortLCActivityNibble(c.act2, c.flco2) << 4
	}
	lc[4] = CRC8(lc[:4])

	var sLC [9]byte
	EncodeShortLC(lc[:], sLC[:])
	if c.modem != nil {
		_ = c.modem.WriteDMRShortLC(sLC[:])
	}
}

func shortLCActivityNibble(act ActivityType, flco model.FLCO) byte {
	grp := flco == model.FLCOGroup
	switch act {
	case ActivityVoice:
		if grp {
			return 0x08
		}
		return 0x09
	case ActivityData:
		if grp {
			return 0x0B
		}
		return 0x0A
	case ActivityCSBK:
		if grp {
			return 0x02
		}
		return 0x03
	case ActivityEmerg:
		if grp {
			return 0x0C
		}
		return 0x0D
	default:
		return 0x00
	}
}

func (c *Controller) recordLastHeardStart(entry model.LastHeardEntry) uint64 {
	c.nextLHID++
	entry.ID = c.nextLHID
	c.lastHeard = append([]model.LastHeardEntry{entry}, c.lastHeard...)
	if len(c.lastHeard) > maxLastHeardEntries {
		c.lastHeard = c.lastHeard[:maxLastHeardEntries]
	}
	if c.bus != nil {
		c.bus.Publish(model.Event{Type: "last_heard", Data: entry})
	}
	return entry.ID
}

func (c *Controller) updateLastHeardAlias(id uint64, alias string) {
	if id == 0 {
		return
	}
	for i := range c.lastHeard {
		if c.lastHeard[i].ID == id {
			c.lastHeard[i].TalkerAlias = alias
			if c.bus != nil {
				c.bus.Publish(model.Event{Type: "last_heard", Data: c.lastHeard[i]})
			}
			return
		}
	}
}

func (c *Controller) recordLastHeardEnd(id uint64, durSec, lossPct, berPct float64, rssiDBm int, alias string) {
	if id == 0 {
		return
	}
	for i := range c.lastHeard {
		if c.lastHeard[i].ID == id {
			c.lastHeard[i].Active = false
			c.lastHeard[i].EndedAt = c.nowFunc()
			c.lastHeard[i].DurationSec = durSec
			c.lastHeard[i].LossPercent = lossPct
			c.lastHeard[i].BERPercent = berPct
			if rssiDBm != 0 {
				c.lastHeard[i].RSSIdBm = rssiDBm
			}
			if alias != "" {
				c.lastHeard[i].TalkerAlias = alias
			}
			if c.bus != nil {
				c.bus.Publish(model.Event{Type: "last_heard", Data: c.lastHeard[i]})
			}
			return
		}
	}
}

func (c *Controller) publishSlotEvent(act model.SlotActivity) {
	if c.bus != nil {
		c.bus.Publish(model.Event{Type: "slot", Data: act})
	}
}

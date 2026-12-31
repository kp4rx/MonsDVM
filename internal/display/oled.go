package display

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
	"monsdvm/internal/qr"
)

const (
	defaultScreensaverTimeout = 60 * time.Second
	defaultMessageTimeout     = 5 * time.Second
	dualSlotSwitchInterval    = 3 * time.Second
	updateTurnSeconds         = 4 // how long the idle screen shows the IP address and an available update in turn
	scrollStepPixels          = 2
	screensaverStepTicks      = 20 // ~3s at 150ms Tick() interval
)

// screensaverOffsets keeps the screensaver content well inside 128x64 while
// gently shifting pixels to prevent OLED phosphor/organic burn-in.
var screensaverOffsets = [16][2]int{
	{0, 0}, {4, 1}, {8, 2}, {12, 3},
	{14, 5}, {12, 7}, {8, 8}, {4, 7},
	{0, 6}, {2, 4}, {6, 2}, {10, 0},
	{14, 2}, {10, 5}, {6, 8}, {2, 3},
}

// OLED manages a 128x64 I2C monochrome OLED display (SSD1306 Type=3 or SH1106
// Type=6) and maintains a pixel-accurate virtual framebuffer mirror for the
// MonsDVM web dashboard.
type OLED struct {
	mu sync.Mutex

	cfg     config.OLEDConfig
	bus     Bus
	ownsBus bool
	open    bool

	canvas      Canvas
	lastFlushed [BufferSize]byte
	hasFlushed  bool

	// Station metadata
	infoSet   bool
	profile   string   // empty if there is only one
	modes     []string // tags of the modes that are on
	callsign  string
	rxFreq    uint32
	txFreq    uint32
	colorCode uint8
	duplex    bool
	ip        string
	firmware  string

	// Network status
	netConnected int
	netTotal     int

	update     string // newer version that is available, "" if none
	updateTurn bool   // the idle screen shows it instead of the IP address

	// Optional CPU temperature telemetry
	hasCPUTemp bool
	cpuTempC   float64

	// Live DMR timeslot state (index 0 = Slot 1, index 1 = Slot 2)
	slots             [2]model.SlotActivity
	activeDisplaySlot uint8
	lastSlotSwitch    time.Time

	// Temporary overlays
	splashUntil time.Time
	msgLine1    string
	msgLine2    string
	msgUntil    time.Time
	msgTimeout  time.Duration

	// Instructions for the setup, nil if none are due
	setup     *Setup
	setupCode *qr.Code
	setupTurn int

	// Scroll & screensaver state
	scrollOffset       int
	hasScrollable      bool
	lastActivity       time.Time
	screensaverTimeout time.Duration
	screensaverActive  bool
	screensaverTick    int
	screensaverPhase   int

	// Frame-change callback (invoked outside mutex)
	onChange func([BufferSize]byte)

	// Injectable clock for deterministic testing
	now func() time.Time
}

// New creates a new OLED controller. If bus is nil, Open() opens the configured
// Linux I2C device (or a no-op bus on non-Linux platforms). Passing a custom Bus
// allows full hardware-free unit testing.
func New(cfg config.OLEDConfig, bus Bus) *OLED {
	if cfg.Type == 0 {
		cfg.Type = TypeSSD1306
	}
	if cfg.I2CBus == "" {
		cfg.I2CBus = DefaultI2CBus
	}
	if cfg.I2CAddress == 0 {
		cfg.I2CAddress = DefaultI2CAddr
	}
	nowFn := time.Now
	o := &OLED{
		cfg:                cfg,
		bus:                bus,
		lastActivity:       nowFn(),
		screensaverTimeout: defaultScreensaverTimeout,
		msgTimeout:         defaultMessageTimeout,
		now:                nowFn,
	}
	return o
}

// Width returns the OLED display width in pixels (128).
func (o *OLED) Width() int { return ScreenWidth }

// Height returns the OLED display height in pixels (64).
func (o *OLED) Height() int { return ScreenHeight }

// OnChange registers an optional callback invoked whenever the rendered 1024-byte
// framebuffer changes. Pass nil to clear the callback.
func (o *OLED) OnChange(fn func([BufferSize]byte)) {
	o.mu.Lock()
	o.onChange = fn
	o.mu.Unlock()
}

// SetScreensaverTimeout overrides the idle timeout before the logo screensaver
// activates. Values <= 0 reset to the 60-second default.
func (o *OLED) SetScreensaverTimeout(d time.Duration) {
	o.mu.Lock()
	if d <= 0 {
		d = defaultScreensaverTimeout
	}
	o.screensaverTimeout = d
	o.mu.Unlock()
}

// Open initializes the I2C bus (if needed), configures the SSD1306/SH1106 panel,
// and flushes the initial frame. If cfg.Enable is false, Open is a no-op for the
// physical bus while keeping the virtual framebuffer active.
func (o *OLED) Open() error {
	o.mu.Lock()
	var (
		cb    func([BufferSize]byte)
		frame [BufferSize]byte
		fire  bool
	)

	if o.cfg.Enable {
		if o.bus == nil {
			bus, err := OpenI2C(o.cfg.I2CBus, o.cfg.I2CAddress)
			if err != nil {
				o.mu.Unlock()
				return err
			}
			o.bus = bus
			o.ownsBus = true
		}
		if err := initPanel(o.bus, o.cfg); err != nil {
			if o.ownsBus {
				_ = o.bus.Close()
				o.bus = nil
				o.ownsBus = false
			}
			o.mu.Unlock()
			return err
		}
		o.open = true
	}

	o.lastActivity = o.now()
	o.hasFlushed = false
	var err error
	cb, frame, fire, err = o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
	return err
}

// Close turns the physical panel off (0xAE) and closes the I2C bus.
func (o *OLED) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()

	var firstErr error
	if o.open && o.bus != nil {
		if err := sendCommands(o.bus, 0xAE); err != nil {
			firstErr = err
		}
		o.open = false
	}
	if o.bus != nil {
		if err := o.bus.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		if o.ownsBus {
			o.bus = nil
			o.ownsBus = false
		}
	}
	return firstErr
}

// UpdateConfig applies updated OLED settings at runtime (rotation, invert,
// brightness/contrast, scroll, screensaver, panel type, enable).
func (o *OLED) UpdateConfig(cfg config.OLEDConfig) {
	if cfg.Type == 0 {
		cfg.Type = TypeSSD1306
	}
	if cfg.I2CBus == "" {
		cfg.I2CBus = DefaultI2CBus
	}
	if cfg.I2CAddress == 0 {
		cfg.I2CAddress = DefaultI2CAddr
	}

	o.mu.Lock()
	prev := o.cfg
	o.cfg = cfg

	if !cfg.LogoScreensaver {
		o.screensaverActive = false
	}
	if !cfg.Scroll {
		o.scrollOffset = 0
	}

	if o.open && o.bus != nil {
		switch {
		case !cfg.Enable && prev.Enable:
			_ = sendCommands(o.bus, 0xAE)
		case cfg.Enable && !prev.Enable:
			_ = initPanel(o.bus, cfg)
			o.hasFlushed = false
		case cfg.Enable && cfg.Type != prev.Type:
			_ = initPanel(o.bus, cfg)
			o.hasFlushed = false
		case cfg.Enable:
			var cmds []byte
			if cfg.Rotate != prev.Rotate {
				seg, com := rotateCommands(cfg.Rotate)
				cmds = append(cmds, seg, com)
			}
			if cfg.Invert != prev.Invert {
				cmds = append(cmds, invertCommand(cfg.Invert))
			}
			if cfg.Brightness != prev.Brightness {
				cmds = append(cmds, 0x81, effectiveContrast(cfg.Brightness))
			}
			if len(cmds) > 0 {
				_ = sendCommands(o.bus, cmds...)
			}
		}
	}

	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// ShowSplash displays the startup splash screen (MonsDVM logo + Callsign +
// Firmware) for the specified duration before returning to the idle screen.
func (o *OLED) ShowSplash(duration time.Duration) {
	if duration <= 0 {
		duration = 3 * time.Second
	}
	o.mu.Lock()
	now := o.now()
	o.splashUntil = now.Add(duration)
	o.lastActivity = now
	o.screensaverActive = false
	o.scrollOffset = 0
	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// SetInfo updates the station metadata shown on the splash, idle, screensaver,
// and active DMR headers.
func (o *OLED) SetInfo(callsign string, rxFreq, txFreq uint32, colorCode uint8, duplex bool, ip string, firmware string) {
	o.mu.Lock()
	o.infoSet = true
	o.callsign = strings.TrimSpace(callsign)
	o.rxFreq = rxFreq
	o.txFreq = txFreq
	o.colorCode = colorCode
	o.duplex = duplex
	o.ip = strings.TrimSpace(ip)
	o.firmware = strings.TrimSpace(firmware)
	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// SetProfile sets the name of the active profile, "" to show none. It is on the idle screen and
// the screensaver. It appears with the station metadata.
func (o *OLED) SetProfile(name string) {
	o.mu.Lock()
	// The font only has ASCII: one "?" per other character, not one per byte.
	o.profile = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7E {
			return '?'
		}
		return r
	}, strings.TrimSpace(name))
	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// SetModes sets the modes that are turned on, by name. It appears with the
// station metadata.
func (o *OLED) SetModes(names []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.modes = nil
	for _, n := range names {
		o.modes = append(o.modes, modeTag(model.SlotActivity{Mode: n}))
	}
}

// SetNetworks updates the connected/total upstream DMR network counts shown in
// the idle screen header.
func (o *OLED) SetNetworks(connectedCount, totalCount int) {
	o.mu.Lock()
	if connectedCount < 0 {
		connectedCount = 0
	}
	if totalCount < 0 {
		totalCount = 0
	}
	o.netConnected = connectedCount
	o.netTotal = totalCount
	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// SetUpdate sets the newer version that is available, "" for none. It takes turns with the
// IP address on the idle screen and with the last line of the screensaver.
func (o *OLED) SetUpdate(version string) {
	o.mu.Lock()
	if version == o.update {
		o.mu.Unlock()
		return
	}
	o.update = version
	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// SetCPUTemp sets the optional host CPU temperature (in Celsius) displayed in
// the idle bottom status bar.
func (o *OLED) SetCPUTemp(tempC float64) {
	o.mu.Lock()
	o.hasCPUTemp = true
	o.cpuTempC = tempC
	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// SetSlot updates live DMR timeslot 1 or 2 activity. Active traffic immediately
// wakes the display from screensaver, splash, or message overlays.
func (o *OLED) SetSlot(slot model.SlotActivity) {
	if slot.Slot != 1 && slot.Slot != 2 {
		return
	}
	idx := slot.Slot - 1

	o.mu.Lock()
	prev := o.slots[idx]
	o.slots[idx] = slot
	now := o.now()

	if slot.Active {
		o.lastActivity = now
		o.screensaverActive = false
		o.splashUntil = time.Time{}
		o.msgLine1 = ""
		o.msgLine2 = ""
		o.msgUntil = time.Time{}

		otherIdx := 1 - idx
		otherActive := o.slots[otherIdx].Active
		if !otherActive {
			// Only this slot is active: focus it immediately.
			o.activeDisplaySlot = slot.Slot
			o.lastSlotSwitch = now
		} else if o.activeDisplaySlot != 1 && o.activeDisplaySlot != 2 {
			o.activeDisplaySlot = slot.Slot
			o.lastSlotSwitch = now
		} else if !prev.Active && now.Sub(o.lastSlotSwitch) >= dualSlotSwitchInterval {
			// Second slot just keyed up after the first has been on screen >= 3s.
			o.activeDisplaySlot = slot.Slot
			o.lastSlotSwitch = now
			o.scrollOffset = 0
		}

		if o.activeDisplaySlot == slot.Slot && (!prev.Active || prev.SrcID != slot.SrcID || prev.DstID != slot.DstID) {
			o.scrollOffset = 0
		}
	} else if prev.Active {
		otherIdx := 1 - idx
		if o.slots[otherIdx].Active {
			// Other slot is still active: switch straight to it.
			o.activeDisplaySlot = uint8(otherIdx + 1)
			o.lastSlotSwitch = now
			o.scrollOffset = 0
		} else {
			// Call ended: restart idle timer from call completion.
			o.activeDisplaySlot = 0
			o.lastSlotSwitch = time.Time{}
			o.lastActivity = now
			o.scrollOffset = 0
		}
	}

	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// SetMessage displays a 1- or 2-line status/alert message (e.g. boot status or
// config reload). Passing empty strings clears the message immediately.
func (o *OLED) SetMessage(line1, line2 string) {
	o.mu.Lock()
	now := o.now()
	o.msgLine1 = strings.TrimSpace(line1)
	o.msgLine2 = strings.TrimSpace(line2)
	o.scrollOffset = 0
	if o.msgLine1 == "" && o.msgLine2 == "" {
		o.msgUntil = time.Time{}
	} else {
		o.msgUntil = now.Add(o.msgTimeout)
		o.lastActivity = now
		o.screensaverActive = false
	}
	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// Tick advances smooth marquee scrolling, message/splash expirations, and logo
// screensaver burn-in shifting. It only writes over I2C when the framebuffer
// actually changes.
func (o *OLED) Tick() {
	o.mu.Lock()
	now := o.now()
	needsRender := false

	// Check splash expiration.
	if !o.splashUntil.IsZero() && !now.Before(o.splashUntil) {
		o.splashUntil = time.Time{}
		o.scrollOffset = 0
		needsRender = true
	}

	// Check message expiration.
	if !o.msgUntil.IsZero() && !now.Before(o.msgUntil) {
		o.msgLine1 = ""
		o.msgLine2 = ""
		o.msgUntil = time.Time{}
		o.scrollOffset = 0
		needsRender = true
	}

	activeDMR := o.slots[0].Active || o.slots[1].Active
	showingSplash := !o.splashUntil.IsZero() || (!o.infoSet && !activeDMR && o.msgLine1 == "" && o.msgLine2 == "")
	showingMsg := o.msgLine1 != "" || o.msgLine2 != ""

	needsRender = o.setupTickLocked() || needsRender

	// Check screensaver activation & burn-in drift.
	if o.setup == nil && o.cfg.LogoScreensaver && o.infoSet && !activeDMR && !showingSplash && !showingMsg {
		if !o.screensaverActive && now.Sub(o.lastActivity) >= o.screensaverTimeout {
			o.screensaverActive = true
			o.screensaverTick = 0
			o.screensaverPhase = 0
			needsRender = true
		} else if o.screensaverActive {
			o.screensaverTick++
			if o.screensaverTick >= screensaverStepTicks {
				o.screensaverTick = 0
				o.screensaverPhase = (o.screensaverPhase + 1) % len(screensaverOffsets)
				needsRender = true
			}
		}
	} else if o.screensaverActive {
		o.screensaverActive = false
		needsRender = true
	}

	// Alternate between TS1 and TS2 every 3 seconds when both slots are active.
	if o.slots[0].Active && o.slots[1].Active {
		if o.activeDisplaySlot != 1 && o.activeDisplaySlot != 2 {
			o.activeDisplaySlot = 1
			o.lastSlotSwitch = now
			o.scrollOffset = 0
			needsRender = true
		} else if !o.lastSlotSwitch.IsZero() && now.Sub(o.lastSlotSwitch) >= dualSlotSwitchInterval {
			if o.activeDisplaySlot == 1 {
				o.activeDisplaySlot = 2
			} else {
				o.activeDisplaySlot = 1
			}
			o.lastSlotSwitch = now
			o.scrollOffset = 0
			needsRender = true
		}
	}

	if turn := o.update != "" && now.Unix()/updateTurnSeconds%2 == 1; turn != o.updateTurn {
		o.updateTurn = turn
		needsRender = true
	}

	// Advance horizontal scrolling only when visible text actually overflows.
	if o.cfg.Scroll && o.hasScrollable && !o.screensaverActive {
		o.scrollOffset += scrollStepPixels
		needsRender = true
	}

	if !needsRender {
		o.mu.Unlock()
		return
	}

	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// Snapshot returns a copy of the current 1024-byte 128x64 monochrome framebuffer
// in native SSD1306/SH1106 page layout.
func (o *OLED) Snapshot() [BufferSize]byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.hasFlushed {
		o.renderLocked()
	}
	return o.canvas.Buf
}

// SnapshotBase64 returns the current 1024-byte framebuffer encoded as standard
// base64 for lightweight Web Dashboard streaming.
func (o *OLED) SnapshotBase64() string {
	snap := o.Snapshot()
	return base64.StdEncoding.EncodeToString(snap[:])
}

func (o *OLED) renderAndFlushLocked() (func([BufferSize]byte), [BufferSize]byte, bool, error) {
	o.renderLocked()

	if o.hasFlushed && o.canvas.Buf == o.lastFlushed {
		return nil, [BufferSize]byte{}, false, nil
	}

	frame := o.canvas.Buf
	var err error
	if o.open && o.cfg.Enable && o.bus != nil {
		err = flushPanel(o.bus, o.cfg.Type, &frame)
	}
	o.lastFlushed = frame
	o.hasFlushed = true

	return o.onChange, frame, o.onChange != nil, err
}

func (o *OLED) renderLocked() {
	o.canvas.Clear()
	o.hasScrollable = false

	activeDMR := o.slots[0].Active || o.slots[1].Active
	if activeDMR {
		o.renderActiveDMRLocked()
		return
	}
	if o.msgLine1 != "" || o.msgLine2 != "" {
		o.renderMessageLocked()
		return
	}
	if !o.splashUntil.IsZero() || !o.infoSet {
		o.renderSplashLocked()
		return
	}
	if o.setup != nil {
		o.renderSetupLocked()
		return
	}
	if o.screensaverActive && o.cfg.LogoScreensaver {
		o.renderScreensaverLocked()
		return
	}
	o.renderIdleLocked()
}

// renderSplashLocked renders the startup splash screen:
// MonsDVM radio wave logo + "MonsDVM" title + Callsign + Firmware version.
func (o *OLED) renderSplashLocked() {
	c := &o.canvas
	c.DrawBitmap(4, 4, radioWaveLogoWidth, radioWaveLogoHeight, radioWaveLogo, true)
	c.DrawText2x(34, 8, "MonsDVM", true)
	c.DrawHLine(4, 30, ScreenWidth-8, true)

	call := o.callsign
	if call == "" {
		call = "Starting..."
	}
	if MeasureText2x(call) <= ScreenWidth-4 {
		x := (ScreenWidth - MeasureText2x(call)) / 2
		c.DrawText2x(x, 35, call, true)
	} else {
		x := (ScreenWidth - MeasureText(call)) / 2
		if x < 2 {
			x = 2
		}
		if o.cfg.Scroll {
			if c.DrawScrollingText(2, 38, ScreenWidth-4, call, o.scrollOffset, true) {
				o.hasScrollable = true
			}
		} else {
			c.DrawTextClipped(x, 38, 2, ScreenWidth-2, call, true)
		}
	}

	fw := o.firmware
	if fw == "" {
		fw = "Duplex DMR Hotspot"
	}
	if MeasureText(fw) <= ScreenWidth-4 {
		x := (ScreenWidth - MeasureText(fw)) / 2
		c.DrawText(x, 54, fw, true)
	} else if o.cfg.Scroll {
		if c.DrawScrollingText(2, 54, ScreenWidth-4, fw, o.scrollOffset, true) {
			o.hasScrollable = true
		}
	} else {
		c.DrawTextClipped(2, 54, 2, ScreenWidth-2, fw, true)
	}
}

// renderMessageLocked renders a temporary status/reload alert message.
func (o *OLED) renderMessageLocked() {
	c := &o.canvas
	c.DrawText(2, 1, "MonsDVM", true)
	if o.callsign != "" {
		cw := MeasureText(o.callsign)
		c.DrawText(ScreenWidth-2-cw, 1, o.callsign, true)
	}
	c.DrawHLine(0, 10, ScreenWidth, true)

	if o.msgLine1 != "" {
		y := 22
		if o.msgLine2 == "" {
			y = 28
		}
		if MeasureText(o.msgLine1) <= ScreenWidth-4 {
			x := (ScreenWidth - MeasureText(o.msgLine1)) / 2
			c.DrawText(x, y, o.msgLine1, true)
		} else if o.cfg.Scroll {
			if c.DrawScrollingText(2, y, ScreenWidth-4, o.msgLine1, o.scrollOffset, true) {
				o.hasScrollable = true
			}
		} else {
			c.DrawTextClipped(2, y, 2, ScreenWidth-2, o.msgLine1, true)
		}
	}

	if o.msgLine2 != "" {
		if MeasureText(o.msgLine2) <= ScreenWidth-4 {
			x := (ScreenWidth - MeasureText(o.msgLine2)) / 2
			c.DrawText(x, 40, o.msgLine2, true)
		} else if o.cfg.Scroll {
			if c.DrawScrollingText(2, 40, ScreenWidth-4, o.msgLine2, o.scrollOffset, true) {
				o.hasScrollable = true
			}
		} else {
			c.DrawTextClipped(2, 40, 2, ScreenWidth-2, o.msgLine2, true)
		}
	}
}

// renderIdleLocked renders the Idle / Listening screen:
//   - Top bar (y=0..15): Callsign + DMR badge + Network indicator
//   - Middle (y=18..45): RX/TX frequencies + Duplex/CC badge, "Listening" or profile name
//   - Bottom bar (y=48..63): IP address, taking turns with an available update, + optional CPU temp
func (o *OLED) renderIdleLocked() {
	c := &o.canvas

	// Top bar (y=0..15)
	call := o.callsign
	if call == "" {
		call = "N0CALL"
	}
	if MeasureText2x(call) <= 72 {
		c.DrawText2x(1, 1, call, true)
	} else {
		c.DrawTextClipped(1, 4, 1, 74, call, true)
	}

	// Inverted mode badge
	badge := "DMR"
	if len(o.modes) > 0 {
		badge = o.modes[0]
	}
	c.FillRect(76, 3, 21, 9, true)
	c.DrawText(78, 4, badge, false)

	// Network status badge (right-aligned)
	netStr := formatNetworkBadge(o.netConnected, o.netTotal)
	c.DrawText(ScreenWidth-1-MeasureText(netStr), 4, netStr, true)

	// Top separator
	c.DrawHLine(0, 16, ScreenWidth, true)

	// Middle band (y=18..45): Clear RX/TX frequencies + Color Code + Duplex badge
	rxLine := fmt.Sprintf("RX %s MHz", formatFreqMHz(o.rxFreq))
	txLine := fmt.Sprintf("TX %s MHz", formatFreqMHz(o.txFreq))
	c.DrawText(2, 19, rxLine, true)
	c.DrawText(2, 29, txLine, true)

	// Right-aligned Color Code badge + Duplex/Simplex mode
	ccBadge := fmt.Sprintf("CC%d", o.colorCode)
	ccW := MeasureText(ccBadge) + 4
	c.FillRect(ScreenWidth-2-ccW, 18, ccW, 9, true)
	c.DrawText(ScreenWidth-ccW, 19, ccBadge, false)

	modeTag := "SIM"
	if o.duplex {
		modeTag = "DUP"
	}
	modeW := MeasureText(modeTag) + 4
	c.DrawRect(ScreenWidth-2-modeW, 28, modeW, 9, true)
	c.DrawText(ScreenWidth-modeW, 29, modeTag, true)

	// The profile name gets the whole row, if there is one.
	switch {
	case o.profile == "":
		c.DrawText(2, 39, "Listening", true)
	case MeasureText(o.profile) <= ScreenWidth-4 || !o.cfg.Scroll:
		c.DrawTextClipped(2, 39, 2, ScreenWidth-2, o.profile, true)
	default:
		if c.DrawScrollingText(2, 39, ScreenWidth-4, o.profile, o.scrollOffset, true) {
			o.hasScrollable = true
		}
	}

	// Bottom separator
	c.DrawHLine(0, 47, ScreenWidth, true)

	// Bottom bar (y=48..63): IP address + optional CPU temp
	ipStr, ip := o.ipLabel(), o.ip
	if o.updateTurn && o.update != "" {
		ipStr, ip = o.updateLabel(), ""
	}
	if o.hasCPUTemp {
		tempStr := fmt.Sprintf("%.0fC", o.cpuTempC)
		tempW := MeasureText(tempStr)
		if MeasureText(ipStr)+6+tempW <= ScreenWidth-4 {
			c.DrawText(2, 52, ipStr, true)
			c.DrawText(ScreenWidth-2-tempW, 52, tempStr, true)
			return
		}
		// The longest addresses fit with a narrower space after the label.
		if x := 2 + MeasureText("IP") + 3; ip != "" && x+MeasureText(ip)+4+tempW <= ScreenWidth-2 {
			c.DrawText(2, 52, "IP", true)
			c.DrawText(x, 52, ip, true)
			c.DrawText(ScreenWidth-2-tempW, 52, tempStr, true)
			return
		}
		combined := ipStr + "  " + tempStr
		if o.cfg.Scroll {
			if c.DrawScrollingText(2, 52, ScreenWidth-4, combined, o.scrollOffset, true) {
				o.hasScrollable = true
			}
		} else {
			c.DrawTextClipped(2, 52, 2, ScreenWidth-2, combined, true)
		}
		return
	}

	if MeasureText(ipStr) <= ScreenWidth-4 {
		c.DrawText(2, 52, ipStr, true)
	} else if o.cfg.Scroll {
		if c.DrawScrollingText(2, 52, ScreenWidth-4, ipStr, o.scrollOffset, true) {
			o.hasScrollable = true
		}
	} else {
		c.DrawTextClipped(2, 52, 2, ScreenWidth-2, ipStr, true)
	}
}

func (o *OLED) ipLabel() string {
	if o.ip == "" {
		return "No IP"
	}
	return "IP " + o.ip
}

func (o *OLED) updateLabel() string { return "UPDATE " + o.update }

// renderScreensaverLocked draws the anti-burn-in screensaver, which drifts slowly:
//
//	logo  CALLSIGN
//	      profile name, or MonsDVM if there is only one profile
//	RX frequency   CC
//	TX frequency   DUP/SIM
//	IP address, taking turns with an available update and with the modes if there are others than DMR
func (o *OLED) renderScreensaverLocked() {
	c := &o.canvas
	off := screensaverOffsets[o.screensaverPhase%len(screensaverOffsets)]
	dx, dy := off[0]/2, off[1]/2 // Keep drift subtle (0..7px X, 0..4px Y) so all 5 rows stay crisp
	const maxDX = 7
	// A text with several parts shows the next one each time the picture moves.
	turn := func(parts []string) string { return parts[o.screensaverPhase%len(parts)] }

	c.DrawBitmap(2+dx, 2+dy, radioWaveLogoWidth, radioWaveLogoHeight, radioWaveLogo, true)

	call := o.callsign
	if call == "" {
		call = "N0CALL"
	}
	textX := 30 + dx
	if MeasureText2x(call) <= ScreenWidth-textX-2 {
		c.DrawText2x(textX, 1+dy, call, true)
	} else {
		c.DrawTextClipped(textX, 5+dy, textX, ScreenWidth-2, call, true)
	}
	name := o.profile
	if name == "" {
		name = "MonsDVM"
	}
	c.DrawTextClipped(textX, 18+dy, textX, ScreenWidth-2-maxDX+dx, turn(wrapText(name, ScreenWidth-2-30-maxDX)), true)

	c.DrawText(2+dx, 30+dy, "RX "+formatFreqMHz(o.rxFreq)+" MHz", true)
	c.DrawText(2+dx, 40+dy, "TX "+formatFreqMHz(o.txFreq)+" MHz", true)
	const right = ScreenWidth - 2 - maxDX
	if len(o.modes) == 0 || slices.Contains(o.modes, "DMR") {
		cc := fmt.Sprintf("CC%d", o.colorCode)
		c.DrawText(right-MeasureText(cc)+dx, 30+dy, cc, true)
	}
	modeTag := "SIM"
	if o.duplex {
		modeTag = "DUP"
	}
	c.DrawText(right-MeasureText(modeTag)+dx, 40+dy, modeTag, true)

	bottom := []string{o.ipLabel()}
	if o.update != "" {
		bottom = append(bottom, o.updateLabel())
	}
	if len(o.modes) > 1 || (len(o.modes) == 1 && o.modes[0] != "DMR") {
		bottom = append(bottom, wrapText(strings.Join(o.modes, " "), right-2)...)
	}
	c.DrawTextClipped(2+dx, 52+dy, 2, ScreenWidth-2, turn(bottom), true)
}

// wrapText splits s between words into lines of at most width pixels. A longer
// word gets a line of its own. There is at least one line.
func wrapText(s string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(s) {
		if line != "" && MeasureText(line+" "+word) > width {
			lines = append(lines, line)
			line = ""
		}
		line = strings.TrimSpace(line + " " + word)
	}
	return append(lines, line)
}

// renderActiveDMRLocked renders a clean, spacious single-slot active screen.
// When both TS1 and TS2 are active simultaneously, Tick() alternates between
// them every 3 seconds and the top-left badge indicates dual-slot activity.
//
// Layout (128x64):
//   - y=0..10:  Header: [TS1]/[TS2] pill (+ dual indicator) | Network tag | [TX]/[RX]
//   - y=11:     Divider
//   - y=15..28: 2x Callsign (hero font, 14px tall)
//   - y=33..39: Operator name (or Talker Alias)
//   - y=45..51: >TG / >PC number + right-aligned RF BER/RSSI or NET loss
//   - y=56..62: Talkgroup name (or Talker Alias fallback, scrolls if long)
func (o *OLED) renderActiveDMRLocked() {
	c := &o.canvas

	bothActive := o.slots[0].Active && o.slots[1].Active
	var s model.SlotActivity
	switch {
	case bothActive:
		if o.activeDisplaySlot == 2 {
			s = o.slots[1]
		} else {
			s = o.slots[0]
		}
	case o.slots[0].Active:
		s = o.slots[0]
	default:
		s = o.slots[1]
	}

	// Header left: TS badge (with secondary slot box when both slots are live)
	if bothActive {
		if s.Slot == 1 {
			c.FillRect(0, 1, 21, 9, true)
			c.DrawText(2, 2, "TS1", false)
			c.DrawRect(23, 1, 9, 9, true)
			c.DrawText(25, 2, "2", true)
		} else {
			c.DrawRect(0, 1, 9, 9, true)
			c.DrawText(2, 2, "1", true)
			c.FillRect(11, 1, 21, 9, true)
			c.DrawText(13, 2, "TS2", false)
		}
	} else {
		c.FillRect(0, 1, 21, 9, true)
		c.DrawText(2, 2, modeTag(s), false)
	}

	// Header right: TX (inverted) or RX (outlined) pill
	dirBadge := "TX"
	if s.Direction == model.DirRF {
		dirBadge = "RX"
	}
	dirW := MeasureText(dirBadge) + 4
	dirX := ScreenWidth - dirW
	if s.Direction == model.DirRF {
		c.DrawRect(dirX, 1, dirW, 9, true)
		c.DrawText(dirX+2, 2, dirBadge, true)
	} else {
		c.FillRect(dirX, 1, dirW, 9, true)
		c.DrawText(dirX+2, 2, dirBadge, false)
	}

	// Header center: network/source tag (BM, TGIF, FDMR, RF, etc.)
	tag := shortNetTag(s)
	tagW := MeasureText(tag)
	minTagX := 34
	maxTagX := dirX - 2 - tagW
	tagX := (ScreenWidth - tagW) / 2
	if tagX < minTagX {
		tagX = minTagX
	}
	if tagX > maxTagX {
		tagX = maxTagX
	}
	if tagX >= minTagX {
		c.DrawTextClipped(tagX, 2, minTagX, dirX-2, tag, true)
	}

	c.DrawHLine(0, 11, ScreenWidth, true)

	// Row 1 (y=15..28): Big 2x Callsign (or DMR ID)
	call := formatCallsignOnly(s)
	if MeasureText2x(call) <= ScreenWidth-4 {
		c.DrawText2x(2, 15, call, true)
	} else if o.cfg.Scroll {
		if c.DrawScrollingText(2, 18, ScreenWidth-4, call, o.scrollOffset, true) {
			o.hasScrollable = true
		}
	} else {
		c.DrawTextClipped(2, 18, 2, ScreenWidth-2, call, true)
	}

	// Row 2 (y=33..39): Operator name, falling back to Talker Alias
	nameLine := strings.TrimSpace(s.SrcName)
	usedTAOnName := false
	if nameLine == "" {
		if ta := strings.TrimSpace(s.TalkerAlias); ta != "" {
			nameLine = ta
			usedTAOnName = true
		}
	}
	if nameLine != "" {
		if MeasureText(nameLine) <= ScreenWidth-4 {
			c.DrawText(2, 33, nameLine, true)
		} else if o.cfg.Scroll {
			if c.DrawScrollingText(2, 33, ScreenWidth-4, nameLine, o.scrollOffset, true) {
				o.hasScrollable = true
			}
		} else {
			c.DrawTextClipped(2, 33, 2, ScreenWidth-2, nameLine, true)
		}
	}

	// Row 3 (y=45..51): Target TG/PC + optional right-aligned RF/Loss metrics
	tgLabel := formatTargetID(s)
	metric := formatSlotMetrics(s)
	if metric != "" {
		tgW := MeasureText(tgLabel)
		mW := MeasureText(metric)
		if tgW+4+mW <= ScreenWidth-4 {
			c.DrawText(2, 45, tgLabel, true)
			c.DrawText(ScreenWidth-2-mW, 45, metric, true)
		} else {
			combined := tgLabel + " " + metric
			if o.cfg.Scroll {
				if c.DrawScrollingText(2, 45, ScreenWidth-4, combined, o.scrollOffset, true) {
					o.hasScrollable = true
				}
			} else {
				c.DrawTextClipped(2, 45, 2, ScreenWidth-2, combined, true)
			}
		}
	} else {
		c.DrawTextClipped(2, 45, 2, ScreenWidth-2, tgLabel, true)
	}

	// Row 4 (y=56..62): Talkgroup Name (or Talker Alias if not already shown)
	bottomLine := strings.TrimSpace(s.DstName)
	if bottomLine == "" && !usedTAOnName {
		bottomLine = strings.TrimSpace(s.TalkerAlias)
	}
	if bottomLine != "" {
		if MeasureText(bottomLine) <= ScreenWidth-4 {
			c.DrawText(2, 56, bottomLine, true)
		} else if o.cfg.Scroll {
			if c.DrawScrollingText(2, 56, ScreenWidth-4, bottomLine, o.scrollOffset, true) {
				o.hasScrollable = true
			}
		} else {
			c.DrawTextClipped(2, 56, 2, ScreenWidth-2, bottomLine, true)
		}
	}
}

func formatFreqMHz(hz uint32) string {
	mhz := hz / 1_000_000
	frac := (hz % 1_000_000) / 100 // 4 decimal places (100 Hz resolution)
	return fmt.Sprintf("%d.%04d", mhz, frac)
}

func formatNetworkBadge(connected, total int) string {
	if connected <= 0 {
		return "--"
	}
	if total == 1 && connected == 1 {
		return "OK"
	}
	if total > 0 && connected < total {
		return fmt.Sprintf("%d/%d", connected, total)
	}
	return fmt.Sprintf("%dN", connected)
}

func shortNetTag(s model.SlotActivity) string {
	if s.Direction == model.DirRF {
		return "RF"
	}
	n := strings.TrimSpace(s.Network)
	if n == "" {
		return "NET"
	}
	low := strings.ToLower(n)
	switch {
	case strings.Contains(low, "brandmeister") || strings.HasPrefix(low, "bm_") || low == "bm":
		return "BM"
	case strings.Contains(low, "tgif"):
		return "TGIF"
	case strings.Contains(low, "dmr+") || strings.Contains(low, "dmrplus"):
		return "DMR+"
	case strings.Contains(low, "freedmr"):
		return "FDMR"
	case strings.Contains(low, "xlx"):
		return "XLX"
	}
	up := strings.ToUpper(n)
	if len(up) > 4 {
		return up[:4]
	}
	return up
}

func formatCallsignOnly(s model.SlotActivity) string {
	if call := strings.TrimSpace(s.SrcCallsign); call != "" {
		return call
	}
	if s.SrcID != 0 {
		return strconv.FormatUint(uint64(s.SrcID), 10)
	}
	return "UNKNOWN"
}

func formatTargetID(s model.SlotActivity) string {
	return ">" + s.TargetLabel()
}

// modeTag names a mode in the three letters the header has room for.
func modeTag(s model.SlotActivity) string {
	switch s.Mode {
	case "":
		return fmt.Sprintf("TS%d", s.Slot)
	case "D-Star":
		return "DST"
	case "NXDN":
		return "NXD"
	case "POCSAG":
		return "PAG"
	}
	return s.Mode
}

func formatSlotMetrics(s model.SlotActivity) string {
	var parts []string
	if s.Direction == model.DirRF {
		if s.BER > 0 {
			parts = append(parts, fmt.Sprintf("%.1f%%", s.BER))
		}
		if s.RSSI != 0 {
			parts = append(parts, fmt.Sprintf("%ddB", s.RSSI))
		}
	} else if s.Loss > 0 {
		parts = append(parts, fmt.Sprintf("L:%.0f%%", s.Loss))
	}
	return strings.Join(parts, " ")
}

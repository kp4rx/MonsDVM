package display

import "monsdvm/internal/qr"

// Setup is what the display shows while the hotspot waits to be set up: four short
// lines, in turn with a QR code if Code is not empty. It replaces the idle screen and the
// screensaver until it is set to nil.
type Setup struct {
	Lines [4]string
	Code  string    // text of the QR code
	Hint  [4]string // beside the code, up to 10 characters each
}

const setupTurnSeconds = 8

// SetSetup shows the instructions, or the normal screens again with nil.
func (o *OLED) SetSetup(s *Setup) {
	o.mu.Lock()
	if o.setup == nil && s == nil || o.setup != nil && s != nil && *o.setup == *s {
		o.mu.Unlock()
		return
	}
	o.setup, o.setupCode = nil, nil
	if s != nil {
		cp := *s
		o.setup = &cp
		// Two pixels for each module, with a margin: more than this does not fit.
		if c, err := qr.Encode(s.Code, qr.L); s.Code != "" && err == nil && c.Size <= 25 {
			o.setupCode = c
		}
	}
	o.setupTurn, o.scrollOffset = 0, 0
	o.lastActivity = o.now()
	o.screensaverActive = false
	cb, frame, fire, _ := o.renderAndFlushLocked()
	o.mu.Unlock()

	if fire && cb != nil {
		cb(frame)
	}
}

// setupTickLocked reports whether another picture of the instructions is due.
func (o *OLED) setupTickLocked() bool {
	if o.setup == nil {
		return false
	}
	turn := int(o.now().Unix() / setupTurnSeconds % 1000)
	changed := turn != o.setupTurn
	o.setupTurn = turn
	return changed
}

func (o *OLED) renderSetupLocked() {
	c := &o.canvas
	if o.setupCode != nil && o.setupTurn%2 == 1 {
		c.FillRect(0, 0, ScreenHeight, ScreenHeight, true)
		edge := (ScreenHeight - 2*o.setupCode.Size) / 2
		for y := 0; y < o.setupCode.Size; y++ {
			for x := 0; x < o.setupCode.Size; x++ {
				if o.setupCode.Dark(x, y) {
					c.FillRect(edge+2*x, edge+2*y, 2, 2, false)
				}
			}
		}
		for i, l := range o.setup.Hint {
			c.DrawTextClipped(ScreenHeight+4, 8+13*i, ScreenHeight+4, ScreenWidth, l, true)
		}
		return
	}
	// It moves a little, because it may stay for days.
	shift := []int{0, 1, 2, 1}[o.setupTurn/2%4]
	for i, l := range o.setup.Lines {
		y := shift + []int{2, 14, 33, 45}[i]
		if i%2 == 0 {
			c.DrawTextClipped(0, y, 0, ScreenWidth, l, true)
		} else if c.DrawScrollingText(shift, y, ScreenWidth-shift, l, o.scrollOffset, true) {
			o.hasScrollable = true
		}
	}
	if o.setup.Lines[2] != "" {
		c.DrawHLine(0, 26+shift, ScreenWidth, true)
	}
}

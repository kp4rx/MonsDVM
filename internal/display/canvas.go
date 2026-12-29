package display

const (
	// ScreenWidth is the OLED horizontal resolution in pixels.
	ScreenWidth = 128
	// ScreenHeight is the OLED vertical resolution in pixels.
	ScreenHeight = 64
	// ScreenPages is the number of 8-pixel-tall GDDRAM pages (64 / 8).
	ScreenPages = ScreenHeight / 8
	// BufferSize is the total monochrome framebuffer size in bytes (1024).
	BufferSize = ScreenWidth * ScreenPages
)

// Canvas is a 128x64 monochrome framebuffer laid out in native SSD1306/SH1106
// GDDRAM page format: 8 horizontal pages of 128 vertical-byte columns.
// Bit 0 of byte buf[page*128+x] is the topmost pixel in that page.
type Canvas struct {
	Buf [BufferSize]byte
}

// Clear turns all pixels off.
func (c *Canvas) Clear() {
	c.Buf = [BufferSize]byte{}
}

// Fill sets every pixel in the framebuffer to on (true) or off (false).
func (c *Canvas) Fill(on bool) {
	if !on {
		c.Clear()
		return
	}
	for i := range c.Buf {
		c.Buf[i] = 0xFF
	}
}

// SetPixel sets or clears the pixel at (x, y). Out-of-bounds coordinates are ignored.
func (c *Canvas) SetPixel(x, y int, on bool) {
	if x < 0 || x >= ScreenWidth || y < 0 || y >= ScreenHeight {
		return
	}
	idx := (y>>3)*ScreenWidth + x
	mask := byte(1 << uint(y&7))
	if on {
		c.Buf[idx] |= mask
	} else {
		c.Buf[idx] &^= mask
	}
}

// GetPixel returns true if the pixel at (x, y) is lit. Out-of-bounds returns false.
func (c *Canvas) GetPixel(x, y int) bool {
	if x < 0 || x >= ScreenWidth || y < 0 || y >= ScreenHeight {
		return false
	}
	idx := (y>>3)*ScreenWidth + x
	mask := byte(1 << uint(y&7))
	return (c.Buf[idx] & mask) != 0
}

// DrawHLine draws a horizontal line of length w starting at (x, y).
func (c *Canvas) DrawHLine(x, y, w int, on bool) {
	if w <= 0 || y < 0 || y >= ScreenHeight {
		return
	}
	x0 := x
	x1 := x + w
	if x0 < 0 {
		x0 = 0
	}
	if x1 > ScreenWidth {
		x1 = ScreenWidth
	}
	for px := x0; px < x1; px++ {
		c.SetPixel(px, y, on)
	}
}

// DrawVLine draws a vertical line of length h starting at (x, y).
func (c *Canvas) DrawVLine(x, y, h int, on bool) {
	if h <= 0 || x < 0 || x >= ScreenWidth {
		return
	}
	y0 := y
	y1 := y + h
	if y0 < 0 {
		y0 = 0
	}
	if y1 > ScreenHeight {
		y1 = ScreenHeight
	}
	for py := y0; py < y1; py++ {
		c.SetPixel(x, py, on)
	}
}

// FillRect draws a filled rectangle at (x, y) with dimensions w x h.
func (c *Canvas) FillRect(x, y, w, h int, on bool) {
	if w <= 0 || h <= 0 {
		return
	}
	x0, x1 := x, x+w
	y0, y1 := y, y+h
	if x0 < 0 {
		x0 = 0
	}
	if x1 > ScreenWidth {
		x1 = ScreenWidth
	}
	if y0 < 0 {
		y0 = 0
	}
	if y1 > ScreenHeight {
		y1 = ScreenHeight
	}
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			c.SetPixel(px, py, on)
		}
	}
}

// DrawRect draws a 1-pixel rectangle outline at (x, y) with dimensions w x h.
func (c *Canvas) DrawRect(x, y, w, h int, on bool) {
	if w <= 0 || h <= 0 {
		return
	}
	c.DrawHLine(x, y, w, on)
	c.DrawHLine(x, y+h-1, w, on)
	c.DrawVLine(x, y, h, on)
	c.DrawVLine(x+w-1, y, h, on)
}

// MeasureText returns the pixel width of s rendered in the 5x7 font.
func MeasureText(s string) int {
	if len(s) == 0 {
		return 0
	}
	return len(s)*6 - 1
}

// MeasureText2x returns the pixel width of s rendered in the 2x (10x14) font.
func MeasureText2x(s string) int {
	if len(s) == 0 {
		return 0
	}
	return len(s)*12 - 2
}

// DrawChar draws a single 5x7 ASCII glyph at (x, y) and returns the advance (6px).
func (c *Canvas) DrawChar(x, y int, ch byte, on bool) int {
	g := glyph5x7(ch)
	for col := 0; col < 5; col++ {
		bits := g[col]
		if bits == 0 {
			continue
		}
		for row := 0; row < 7; row++ {
			if bits&(1<<uint(row)) != 0 {
				c.SetPixel(x+col, y+row, on)
			}
		}
	}
	return 6
}

// DrawText draws ASCII text using the 5x7 font at (x, y). Returns the ending X.
func (c *Canvas) DrawText(x, y int, s string, on bool) int {
	cx := x
	for i := 0; i < len(s); i++ {
		cx += c.DrawChar(cx, y, s[i], on)
	}
	return cx
}

// DrawTextClipped draws 5x7 text clipped strictly within horizontal range [clipMinX, clipMaxX).
func (c *Canvas) DrawTextClipped(x, y, clipMinX, clipMaxX int, s string, on bool) {
	cx := x
	for i := 0; i < len(s); i++ {
		if cx >= clipMaxX {
			break
		}
		if cx+5 > clipMinX {
			g := glyph5x7(s[i])
			for col := 0; col < 5; col++ {
				px := cx + col
				if px < clipMinX || px >= clipMaxX {
					continue
				}
				bits := g[col]
				if bits == 0 {
					continue
				}
				for row := 0; row < 7; row++ {
					if bits&(1<<uint(row)) != 0 {
						c.SetPixel(px, y+row, on)
					}
				}
			}
		}
		cx += 6
	}
}

// DrawText2x draws 2x scaled (10x14) ASCII text at (x, y). Returns the ending X.
func (c *Canvas) DrawText2x(x, y int, s string, on bool) int {
	cx := x
	for i := 0; i < len(s); i++ {
		g := glyph5x7(s[i])
		for col := 0; col < 5; col++ {
			bits := g[col]
			if bits == 0 {
				continue
			}
			for row := 0; row < 7; row++ {
				if bits&(1<<uint(row)) != 0 {
					px := cx + col*2
					py := y + row*2
					c.SetPixel(px, py, on)
					c.SetPixel(px+1, py, on)
					c.SetPixel(px, py+1, on)
					c.SetPixel(px+1, py+1, on)
				}
			}
		}
		cx += 12
	}
	return cx
}

// DrawScrollingText draws 5x7 text clipped to [x, x+maxWidth). If s fits within
// maxWidth, it is drawn statically at x. Otherwise, it smoothly scrolls by
// offset pixels with a wrap-around gap. Returns true if the text required scrolling.
func (c *Canvas) DrawScrollingText(x, y, maxWidth int, s string, offset int, on bool) bool {
	if maxWidth <= 0 || len(s) == 0 {
		return false
	}
	textW := MeasureText(s)
	if textW <= maxWidth {
		c.DrawTextClipped(x, y, x, x+maxWidth, s, on)
		return false
	}
	// Repeat text with a 3-space gap for seamless marquee wrap-around.
	const gapPx = 18 // 3 character widths
	cycle := textW + gapPx
	if offset < 0 {
		offset = 0
	}
	shift := offset % cycle
	startX := x - shift
	c.DrawTextClipped(startX, y, x, x+maxWidth, s, on)
	if startX+cycle < x+maxWidth {
		c.DrawTextClipped(startX+cycle, y, x, x+maxWidth, s, on)
	}
	return true
}

// DrawBitmap draws a row-major, MSB-first 1-bit monochrome bitmap of size w x h
// at (x, y). Each row occupies (w+7)/8 bytes. Set bits are drawn with value on.
func (c *Canvas) DrawBitmap(x, y, w, h int, data []byte, on bool) {
	if w <= 0 || h <= 0 {
		return
	}
	stride := (w + 7) / 8
	for row := 0; row < h; row++ {
		rowOff := row * stride
		if rowOff >= len(data) {
			break
		}
		for col := 0; col < w; col++ {
			bIdx := rowOff + (col >> 3)
			if bIdx >= len(data) {
				break
			}
			if data[bIdx]&(0x80>>uint(col&7)) != 0 {
				c.SetPixel(x+col, y+row, on)
			}
		}
	}
}

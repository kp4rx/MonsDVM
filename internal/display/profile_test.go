package display

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"monsdvm/internal/config"
)

// Set OLED_PNG to a folder to look at the result.
func savePNG(t *testing.T, name string, buf [BufferSize]byte) {
	dir := os.Getenv("OLED_PNG")
	if dir == "" {
		return
	}
	const k = 6
	c := Canvas{Buf: buf}
	img := image.NewGray(image.Rect(0, 0, ScreenWidth*k, ScreenHeight*k))
	for y := 0; y < ScreenHeight*k; y++ {
		for x := 0; x < ScreenWidth*k; x++ {
			if c.GetPixel(x/k, y/k) {
				img.SetGray(x, y, color.Gray{Y: 255})
			}
		}
	}
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func TestProfileNameKeepsOffOtherText(t *testing.T) {
	for _, tc := range []struct {
		file, name string
		scroll     bool
		cc         uint8
	}{
		{"basic", "Basic", true, 1}, {"field", "Field day", true, 1},
		{"long", "WWWWWWWWWWWWWWWWWWWWWWWW", true, 15}, {"long-noscroll", "Summer holiday, Kleinöd.", false, 15},
	} {
		now := time.Now()
		o := New(config.OLEDConfig{Enable: true, Scroll: tc.scroll, LogoScreensaver: true}, NopBus{})
		o.now = func() time.Time { return now }
		o.lastActivity = now
		o.SetInfo("KP4RX", 439450000, 434450000, tc.cc, true, "192.168.100.123", "fw")
		o.SetCPUTemp(47)
		check := func(what string, x0, x1, y0, y1 int, without, with [BufferSize]byte) {
			t.Helper()
			a, b, changed := Canvas{Buf: without}, Canvas{Buf: with}, false
			for y := 0; y < ScreenHeight; y++ {
				for x := 0; x < ScreenWidth; x++ {
					if a.GetPixel(x, y) == b.GetPixel(x, y) {
						continue
					}
					changed = true
					if x < x0 || x >= x1 || y < y0 || y > y1 {
						t.Fatalf("%s %s: pixel %d,%d changed", tc.file, what, x, y)
					}
				}
			}
			if !changed {
				t.Errorf("%s %s: the name is not shown", tc.file, what)
			}
		}

		plain := o.Snapshot()
		o.SetProfile(tc.name)
		turns := tc.scroll && len(tc.name) > 7
		if turns { // with "Listening", every 3 seconds
			if o.Snapshot() != plain {
				t.Errorf("%s: the name should not show yet", tc.file)
			}
			for i := 0; i < screensaverStepTicks; i++ {
				o.Tick()
			}
			check("idle", 25, ScreenWidth-2, 39, 45, plain, o.Snapshot())
		} else {
			check("idle", 25, 67, 39, 45, plain, o.Snapshot())
		}
		savePNG(t, "idle-"+tc.file, o.Snapshot())

		now = now.Add(time.Hour)
		o.Tick()
		if !o.screensaverActive {
			t.Fatal("no screensaver")
		}
		for i := range screensaverOffsets {
			o.screensaverPhase = i
			o.SetProfile("")
			o.renderLocked()
			plain := o.canvas.Buf
			o.SetProfile(tc.name)
			o.renderLocked()
			dy := screensaverOffsets[i][1] / 2
			if i < 2 {
				savePNG(t, "saver-"+tc.file+string(rune('0'+i)), o.canvas.Buf)
			}
			if MeasureText(tc.name) <= 40 || i%2 == 1 {
				check("screensaver", 30, ScreenWidth-2, 18+dy, 24+dy, plain, o.canvas.Buf)
			}
		}
	}
}

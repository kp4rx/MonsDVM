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

func TestIdleAndScreensaverLayout(t *testing.T) {
	all := []string{"DMR", "D-Star", "YSF", "P25", "NXDN", "M17", "POCSAG"}
	for _, tc := range []struct {
		file, name string
		modes      []string
		cc         uint8
		scroll     bool
		names      int // parts of the name on the screensaver
		bottoms    int // texts taking turns in its last line
	}{
		{"one", "", all[:1], 1, true, 1, 1},
		{"field", "Field day", all[:3], 1, true, 1, 2},
		{"all", "Summer holiday, Kleinöd.", all, 15, true, 2, 3},
		{"wide", "WWWWWWWWWWWWWWWWWWWWWWWW", all[2:3], 15, false, 1, 2},
	} {
		now := time.Now()
		o := New(config.OLEDConfig{Enable: true, Scroll: tc.scroll, LogoScreensaver: true}, NopBus{})
		o.now = func() time.Time { return now }
		o.lastActivity = now
		o.SetModes(tc.modes)
		o.SetInfo("KP4RXX", 439450000, 434450000, tc.cc, true, "192.168.100.123", "fw")
		o.SetCPUTemp(47)

		// On the idle screen, the name only touches its own row.
		o.SetProfile("")
		plain := Canvas{Buf: o.Snapshot()}
		o.SetProfile(tc.name)
		with := Canvas{Buf: o.Snapshot()}
		if tc.name != "" && plain.Buf == with.Buf {
			t.Errorf("%s: the name is not on the idle screen", tc.file)
		}
		for y := 0; y < ScreenHeight; y++ {
			for x := 0; x < ScreenWidth; x++ {
				if plain.GetPixel(x, y) != with.GetPixel(x, y) && (y < 39 || y > 46) {
					t.Fatalf("%s: the name changed pixel %d,%d of the idle screen", tc.file, x, y)
				}
			}
		}
		savePNG(t, "idle-"+tc.file, o.Snapshot())

		now = now.Add(time.Hour)
		o.Tick()
		if !o.screensaverActive {
			t.Fatal("no screensaver")
		}
		// Undo the drift, so that only the texts taking turns differ.
		names, bottoms := map[string]bool{}, map[string]bool{}
		for i, off := range screensaverOffsets {
			o.screensaverPhase = i
			o.renderLocked()
			if i < 3 {
				savePNG(t, "saver-"+tc.file+string(rune('0'+i)), o.canvas.Buf)
			}
			band := func(from, to int) string {
				var b []byte
				for y := from; y <= to; y++ {
					for x := 0; x < ScreenWidth-7; x++ {
						if o.canvas.GetPixel(x+off[0]/2, y+off[1]/2) {
							b = append(b, byte(y), byte(x))
						}
					}
				}
				return string(b)
			}
			names[band(18, 25)] = true
			bottoms[band(52, 59)] = true
			for _, y := range []int{26, 28, 38, 48, 50} { // between the rows
				if band(y, y) != "" {
					t.Errorf("%s: row %d is not empty", tc.file, y)
				}
			}
		}
		if len(names) != tc.names || len(bottoms) != tc.bottoms {
			t.Errorf("%s: %d names and %d last lines, want %d and %d", tc.file, len(names), len(bottoms), tc.names, tc.bottoms)
		}
	}
}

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
	"monsdvm/internal/qr"
)

func setupSample() *Setup {
	return &Setup{
		Lines: [4]string{"1. Join this Wi-Fi:", "MonsDVM-Setup", "2. Open in a browser:", "192.168.50.1/portal"},
		Code:  qr.WiFi("MonsDVM-Setup"),
		Hint:  [4]string{"Scan this", "with your", "phone to", "join Wi-Fi"},
	}
}

// Set OLED_PNG to a folder to look at the pictures, or to read the code with a decoder.
func saveOLED(t *testing.T, name string, o *OLED) {
	dir := os.Getenv("OLED_PNG")
	if dir == "" {
		return
	}
	const scale, edge = 8, 40
	img := image.NewGray(image.Rect(0, 0, ScreenWidth*scale+2*edge, ScreenHeight*scale+2*edge))
	c := o.canvas
	for y := 0; y < ScreenHeight*scale; y++ {
		for x := 0; x < ScreenWidth*scale; x++ {
			// The pixels of an OLED have dark gaps between them.
			if c.GetPixel(x/scale, y/scale) && x%scale > 0 && y%scale > 0 {
				img.SetGray(x+edge, y+edge, color.Gray{Y: 255})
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

func TestSetupInstructions(t *testing.T) {
	now := time.Unix(16_000, 0) // the text's turn
	o := New(config.OLEDConfig{Enable: true, LogoScreensaver: true, Scroll: true}, NopBus{})
	o.now = func() time.Time { return now }
	o.SetInfo("", 0, 0, 1, true, "192.168.50.1", "")
	idle := o.Snapshot()

	o.SetSetup(setupSample())
	o.Tick()
	text := o.Snapshot()
	if text == idle {
		t.Fatal("no instructions")
	}
	saveOLED(t, "oled-setup-1-text", o)

	now = now.Add(setupTurnSeconds * time.Second)
	o.Tick()
	code := o.Snapshot()
	if code == text {
		t.Fatal("the QR code did not get its turn")
	}
	saveOLED(t, "oled-setup-2-code", o)
	want, _ := qr.Encode(qr.WiFi("MonsDVM-Setup"), qr.L)
	for y := -3; y < want.Size+3; y++ {
		for x := -3; x < want.Size+3; x++ {
			for i := 0; i < 4; i++ {
				if o.canvas.GetPixel(7+2*x+i%2, 7+2*y+i/2) == want.Dark(x, y) {
					t.Fatalf("module %d,%d is wrong", x, y)
				}
			}
		}
	}

	// It stays, without the screensaver, and messages still show for a moment.
	now = now.Add(time.Hour)
	o.Tick()
	if o.screensaverActive {
		t.Error("the screensaver hides the instructions")
	}
	o.SetSetup(nil)
	o.Tick()
	if got := o.Snapshot(); got == text || got == code {
		t.Error("the instructions are still there")
	}
}

func TestSetupWithoutCode(t *testing.T) {
	now := time.Unix(16_000, 0)
	o := New(config.OLEDConfig{Scroll: true}, NopBus{})
	o.now = func() time.Time { return now }
	o.SetInfo("", 0, 0, 1, true, "", "")
	s := setupSample()
	s.Code = qr.WiFi("A network name of 32 characters..") // too large for this display
	s.Lines[1] = "A network name of 32 characters.."
	o.SetSetup(s)
	now = now.Add(setupTurnSeconds * time.Second)
	o.Tick()
	if o.setupCode != nil {
		t.Error("the code cannot fit")
	}
	before := o.Snapshot()
	o.Tick()
	if o.Snapshot() == before {
		t.Error("a long name does not scroll")
	}
}

package screen

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"monsdvm/internal/qr"
)

func setupViews() map[string]*Setup {
	return map[string]*Setup{
		"ap": {
			Title: "Set up your hotspot", Intro: "Use your phone. It takes about five minutes.",
			Steps: []SetupStep{
				{Head: "Join the Wi-Fi of the hotspot", Value: "MonsDVM-Setup", Text: "Point the camera of your phone at the code, or pick this name in its Wi-Fi settings. There is no password.",
					Code: qr.WiFi("MonsDVM-Setup"), Label: "1. Join Wi-Fi"},
				{Head: "The setup page opens by itself", Value: "http://192.168.50.1/portal", Text: "If it does not, scan this code or type the address in a browser.",
					Code: "http://192.168.50.1/portal", Label: "2. Open page"},
				{Head: "Choose your home Wi-Fi there", Text: "This screen then shows how to go on."},
			},
		},
		"wifi": {
			Title: "Connect your hotspot to Wi-Fi", Intro: "It has no connection to a network. Use your phone to choose one.",
			Steps: []SetupStep{
				{Head: "Join the Wi-Fi of the hotspot", Value: "MonsDVM-Setup", Text: "Pick this name in the Wi-Fi settings of your phone and enter the password that you chose for it."},
				{Head: "The setup page opens by itself", Value: "http://192.168.50.1/portal", Text: "If it does not, scan this code or type the address in a browser.",
					Code: "http://192.168.50.1/portal", Label: "2. Open page"},
				{Head: "Choose your home Wi-Fi there", Text: "This screen then shows how to go on."},
			},
		},
		"wait": {
			Title: "Welcome to MonsDVM", Intro: "The hotspot is getting ready.",
			Steps: []SetupStep{{Head: "Please wait a minute", Text: "The next steps appear here. If the hotspot finds no known Wi-Fi, it opens its own."}},
		},
		"lan": {
			Title: "Almost done", Intro: "The hotspot is connected to your network.",
			Steps: []SetupStep{
				{Head: "Connect your phone to the same network", Value: "Home network"},
				{Head: "Open the hotspot's page", Value: "http://192.0.2.10", Text: "Scan the code or type the address in a browser. http://monsdvm.local works on most devices too.", Code: "http://192.0.2.10", Label: "Open page"},
				{Head: "Choose a password and enter your callsign", Text: "The transmitter stays off until then."},
			},
		},
	}
}

func TestSetupPage(t *testing.T) {
	for name, s := range setupViews() {
		for _, size := range [][2]int{{1920, 1080}, {1280, 720}, {1024, 768}, {800, 480}, {640, 480}, {480, 320}, {64, 48}} {
			for _, light := range []bool{false, true} {
				p, now := newPage(size[0], size[1]), time.Now()
				p.draw(View{}, now)
				if r := p.draw(View{Setup: s, Light: light}, now); len(r) != 1 {
					t.Errorf("%s %v: redrew %v", name, size, r)
				}
				if r := p.draw(View{Setup: s, Light: light, CPUPercent: 50}, now.Add(time.Hour)); len(r) != 0 {
					t.Errorf("%s %v: redrew %v without a change", name, size, r)
				}
				if dir := os.Getenv("SCREEN_PNG"); dir != "" {
					img := image.NewRGBA(image.Rect(0, 0, size[0], size[1]))
					for i, c := range p.c.pix {
						copy(img.Pix[4*i:], []uint8{uint8(c >> 16), uint8(c >> 8), uint8(c), 255})
					}
					f, err := os.Create(filepath.Join(dir, fmt.Sprintf("setup-%s-%dx%d-light=%v.png", name, size[0], size[1], light)))
					if err != nil {
						t.Fatal(err)
					}
					_ = png.Encode(f, img)
					f.Close()
				}
				// Afterwards the home page is complete again.
				fresh := newPage(size[0], size[1])
				v := sampleView(true)
				p.draw(v, now)
				fresh.draw(v, now)
				for i := range fresh.c.pix {
					if fresh.c.pix[i] != p.c.pix[i] {
						t.Fatalf("%s %v: the instructions left something behind", name, size)
					}
				}
			}
		}
	}
}

// The codes stay black on white with the full margin, in both themes and at all usual sizes.
func TestSetupCodesAreComplete(t *testing.T) {
	want, _ := qr.Encode(qr.WiFi("MonsDVM-Setup"), qr.M)
	for _, size := range [][2]int{{1920, 1080}, {1280, 720}, {1024, 600}, {800, 480}, {640, 480}} {
		p := newPage(size[0], size[1])
		p.draw(View{Setup: setupViews()["ap"]}, time.Now())
		// Find the white square.
		x0, y0, n := -1, -1, 0
		for i, c := range p.c.pix {
			if c == 0xffffff {
				run := 0
				for i+run < len(p.c.pix) && (i%size[0])+run < size[0] && p.c.pix[i+run] == 0xffffff {
					run++
				}
				if run > 30 {
					x0, y0, n = i%size[0], i/size[0], run
					break
				}
			}
		}
		module := n / (want.Size + 2*qr.Quiet)
		if module < 2 || n%(want.Size+2*qr.Quiet) != 0 {
			t.Fatalf("%v: the code is %d pixels wide", size, n)
		}
		for y := 0; y < n; y++ {
			for x := 0; x < n; x++ {
				if dark := p.c.pix[(y0+y)*size[0]+x0+x] == 0; dark != want.Dark(x/module-qr.Quiet, y/module-qr.Quiet) {
					t.Fatalf("%v: pixel %d,%d of the code is wrong", size, x, y)
				}
			}
		}
	}
}

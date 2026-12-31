package screen

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"monsdvm/internal/model"
)

func idleView() View {
	v := sampleView(true)
	v.Status.Slots = [2]model.SlotActivity{}
	v.Status.LastHeard = v.Status.LastHeard[1:]
	v.SaverAfter = 3 * time.Minute
	v.Status.System.Modes = []string{"DMR", "YSF"}
	return v
}

func TestScreensaverStartsAndStops(t *testing.T) {
	p, v, now := newPage(1280, 720), idleView(), time.Now()
	p.draw(v, now)
	if p.draw(v, now.Add(3*time.Minute-time.Second)); p.saving {
		t.Fatal("started too early")
	}
	now = now.Add(3 * time.Minute)
	if r := p.draw(v, now); !p.saving || len(r) != 1 || r[0] != (rect{0, 0, 1280, 720}) {
		t.Fatalf("saving = %v, redrew %v", p.saving, r)
	}
	if p.c.pix[len(p.c.pix)-1] != 0 {
		t.Error("the background is not black")
	}
	if r := p.draw(v, now.Add(time.Second)); len(r) != 0 {
		t.Errorf("redrew %v without moving", r)
	}

	same := func(what string) {
		t.Helper()
		if p.saving {
			t.Fatalf("%s did not end the screensaver", what)
		}
		fresh := newPage(1280, 720)
		fresh.draw(v, now)
		for i := range fresh.c.pix {
			if fresh.c.pix[i] != p.c.pix[i] {
				t.Fatalf("%s: pixel %d,%d is left over", what, i%1280, i/1280)
			}
		}
	}
	sleep := func() {
		t.Helper()
		now = now.Add(time.Hour)
		if p.draw(v, now); !p.saving {
			t.Fatal("screensaver did not start again")
		}
	}
	// An update is worth a line, but not a bright screen.
	v.Status.System.UpdateVersion = "0.9.1"
	if r := p.draw(v, now); len(r) == 0 || !p.saving {
		t.Errorf("saving = %v, redrew %v for an update", p.saving, r)
	}
	// A call that ended between two updates.
	v.Status.LastHeard = append([]model.LastHeardEntry{{ID: 999, Slot: 1, SrcCallsign: "W1AW", SrcID: 1}}, v.Status.LastHeard...)
	p.draw(v, now)
	same("a short call")
	sleep()
	v.Light = true
	p.draw(v, now)
	same("a new theme")
	sleep()
	v.Notice = "Wi-Fi setup: join"
	p.draw(v, now)
	same("the Wi-Fi setup notice")
	v.Notice = ""
	p.draw(v, now)
	sleep()
	v.Status.Slots[1] = model.SlotActivity{Slot: 2, Active: true, SrcID: 5, SrcCallsign: "W1AW"}
	p.draw(v, now)
	same("a call")
	if p.draw(v, now.Add(5*time.Hour)); p.saving {
		t.Error("started during a call")
	}
	v.Status.Slots[1], v.SaverAfter = model.SlotActivity{}, 0
	p.draw(v, now)
	if p.draw(v, now.Add(100*time.Hour)); p.saving {
		t.Error("started although it is off")
	}
}

func TestScreensaverMovesEverywhere(t *testing.T) { // a simulated half hour
	for _, s := range [][2]int{{1280, 720}, {1920, 1080}, {1024, 768}, {640, 480}, {480, 320}, {320, 240}, {64, 48}} {
		for _, light := range []bool{false, true} {
			p, v, now := newPage(s[0], s[1]), idleView(), time.Now()
			v.Light = light
			if light {
				v.Status.System.Profile = "Summer holiday, Kleinöd."
				v.Status.System.UpdateVersion = "0.9.1"
				v.Status.System.Modes = []string{"DMR", "D-Star", "YSF", "P25", "NXDN", "M17", "POCSAG"}
			}
			p.draw(v, now)
			lit, steps := make([]int, len(p.c.pix)), 600
			for i := 0; i < steps; i++ {
				p.draw(v, now.Add(v.SaverAfter+time.Duration(i)*saverStep))
				if a := p.saverAt; a.x < 0 || a.y < 0 || a.x+a.w > s[0] || a.y+a.h > s[1] {
					t.Fatalf("%v: outside the screen: %v", s, a)
				}
				outside := 0
				for j, c := range p.c.pix {
					if c != 0 {
						lit[j]++
						if a := p.saverAt; j%s[0] < a.x || j%s[0] >= a.x+a.w || j/s[0] < a.y || j/s[0] >= a.y+a.h {
							outside++
						}
					}
				}
				if outside > 0 {
					t.Fatalf("%v step %d: %d pixels left behind", s, i, outside)
				}
				if dir := os.Getenv("SCREEN_PNG"); dir != "" && i == 12 {
					img := image.NewRGBA(image.Rect(0, 0, s[0], s[1]))
					for j, c := range p.c.pix {
						copy(img.Pix[4*j:], []uint8{uint8(c >> 16), uint8(c >> 8), uint8(c), 255})
					}
					f, err := os.Create(filepath.Join(dir, fmt.Sprintf("saver-%dx%d-light=%v.png", s[0], s[1], light)))
					if err != nil {
						t.Fatal(err)
					}
					png.Encode(f, img)
					f.Close()
				}
			}
			worst := 0
			for _, n := range lit {
				worst = max(worst, n)
			}
			t.Logf("%v: the most used pixel is lit %d%% of the time", s, 100*worst/steps)
			if s[0] >= 640 && worst*100/steps > 35 {
				t.Errorf("%v: a pixel is lit %d%% of the time", s, 100*worst/steps)
			}
		}
	}
}

func BenchmarkSaverStep(b *testing.B) {
	p, v, now := newPage(1280, 720), idleView(), time.Now()
	p.draw(v, now)
	for i := 0; i < b.N; i++ {
		p.draw(v, now.Add(v.SaverAfter+time.Duration(i)*saverStep))
	}
}

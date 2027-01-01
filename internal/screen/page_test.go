package screen

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"monsdvm/internal/model"
)

func sampleView(duplex bool) View {
	now := time.Date(2026, 1, 2, 20, 15, 30, 0, time.UTC)
	st := model.FullStatus{
		System: model.SystemStatus{Callsign: "W1AW", DMRId: 3101234, Profile: "Field day", Modes: []string{"DMR", "YSF"}},
		Modem:  model.ModemStatus{Connected: true, Duplex: duplex, Slot2: true, ColorCode: 1, RXFreqHz: 439_450_000, TXFreqHz: 434_450_000},
	}
	st.Slots[1] = model.SlotActivity{Slot: 2, Active: true, Direction: model.DirNet, SrcID: 2621234, SrcCallsign: "DL1ÄBC",
		SrcName: "Jürgen Weiß", SrcCountry: "DE", SrcPlace: "Köln, Nordrhein-Westfalen, Germany", DstID: 91, DstName: "World-wide", FLCO: "Group", Network: "BrandMeister", TalkerAlias: "DL1ABC Jürgen Köln", BER: 0.4, StartedAt: now, DurationSec: 12}
	names := []string{"José Núñez", "Иван", "山田太郎", "A very long operator name that cannot possibly fit in the column", ""}
	for i := 0; i < 12; i++ {
		st.LastHeard = append(st.LastHeard, model.LastHeardEntry{ID: uint64(100 - i), Timestamp: now.Add(-time.Duration(i) * time.Minute), Slot: uint8(i%2 + 1),
			Direction: []model.CallDirection{model.DirNet, model.DirRF}[i%2], SrcID: 3100000 + uint32(i), SrcCallsign: fmt.Sprintf("KD9XY%c", 'A'+i),
			SrcCountry: []string{"US", "PR", "JP", "NP", "ZZ", "", "GB"}[i%7], SrcName: names[i%len(names)], DstID: 3100 + uint32(i), DstName: "USA - Nationwide", FLCO: "Group", Network: "TGIF_Network",
			DurationSec: 4.2, BERPercent: float64(i) / 2, RSSIdBm: -47 * (i % 2), Active: i == 0})
	}
	st.System.IPAddress, st.System.CPUTempC, st.System.UptimeSec = "192.0.2.10", 41.8, 273_900
	st.System.MemUsedMB, st.System.MemTotalMB, st.System.ProcMemMB = 119, 426, 48.3
	return View{Status: st, CPUPercent: 17.4}
}

// Set SCREEN_PNG to a folder to look at the result.
func TestDrawAtCommonSizes(t *testing.T) {
	for _, s := range [][2]int{{1280, 720}, {1920, 1080}, {1024, 768}, {1024, 600}, {800, 480}, {640, 480}, {480, 320}, {480, 800}, {320, 240}, {64, 48}} {
		for i := 0; i < 4; i++ {
			duplex, light := i&1 == 0, i&2 != 0
			p, v := newPage(s[0], s[1]), sampleView(duplex)
			v.Light = light
			if !duplex {
				v.Status.System.Profile = "Summer holiday, Kleinöd." // the longest: 24 characters
				v.Status.System.UpdateVersion = "0.9.1"
				v.Status.System.Modes = []string{"DMR", "D-Star", "YSF", "P25", "NXDN", "M17", "POCSAG"}
			}
			if len(p.draw(v, time.Now())) == 0 {
				t.Errorf("%v: nothing drawn", s)
			}
			p.draw(View{}, time.Now()) // the state right after booting
			p.drawn = map[string]string{}
			p.draw(v, time.Now())
			if dir := os.Getenv("SCREEN_PNG"); dir != "" {
				img := image.NewRGBA(image.Rect(0, 0, s[0], s[1]))
				for i, c := range p.c.pix {
					copy(img.Pix[4*i:], []uint8{uint8(c >> 16), uint8(c >> 8), uint8(c), 255})
				}
				f, err := os.Create(filepath.Join(dir, fmt.Sprintf("s%dx%d-duplex=%v-light=%v.png", s[0], s[1], duplex, light)))
				if err != nil {
					t.Fatal(err)
				}
				png.Encode(f, img)
				f.Close()
			}
		}
	}
}

func TestOnlyChangedPartsAreRedrawn(t *testing.T) {
	p, now := newPage(1280, 720), time.Now()
	v := sampleView(true)
	p.draw(v, now)
	if r := p.draw(v, now); len(r) != 0 {
		t.Errorf("unchanged view redrew %v", r)
	}
	if r := p.draw(v, now.Add(time.Second)); len(r) != 1 || r[0].h > 200 {
		t.Errorf("a running call redrew %v, want only its card", r)
	}
	v.Status.Modem.Connected = false
	if r := p.draw(v, now.Add(time.Second)); len(r) != 1 || r[0].y != 0 {
		t.Errorf("modem loss redrew %v, want only the header", r)
	}
}

func TestProfileNameIsShown(t *testing.T) {
	p, v, now := newPage(1280, 720), sampleView(true), time.Now()
	p.draw(v, now)
	v.Status.System.Profile = "Home"
	if r := p.draw(v, now); len(r) != 1 || r[0].y != 0 {
		t.Errorf("a new profile name redrew %v, want only the header", r)
	}
	// It never covers the state of the modem, however little room there is.
	for _, width := range []int{1280, 800, 640, 480, 400, 320} {
		tail := func(name string) []color {
			p, v := newPage(width, width*9/16), sampleView(true)
			v.Status.System.Profile = name
			p.draw(v, now)
			var out []color
			from := width - p.px(20) - p.bold.width("MODEM READY", p.px(12)) - p.px(18)
			for y := 0; y < p.px(58); y++ {
				out = append(out, p.c.pix[y*width+from:(y+1)*width]...)
			}
			return out
		}
		if !slices.Equal(tail(""), tail("WWWWWWWWWWWWWWWWWWWWWWWW")) {
			t.Errorf("width %d: the profile name runs into the modem state", width)
		}
	}
}

func TestUpdateIsShown(t *testing.T) {
	now := time.Now()
	for _, width := range []int{1920, 1280, 1024, 800, 640, 480, 320} {
		// split returns the header left and right of where the modem state begins.
		split := func(version string) (left, right []color) {
			p, v := newPage(width, width*9/16), sampleView(true)
			v.Status.System.Callsign, v.Status.System.UpdateVersion = "VK9/N0CALL/P", version
			p.draw(v, now)
			from := width - p.px(20) - p.bold.width("MODEM READY", p.px(12)) - p.px(18)
			for y := 0; y < p.px(58); y++ {
				left = append(left, p.c.pix[y*width:y*width+from]...)
				right = append(right, p.c.pix[y*width+from:(y+1)*width]...)
			}
			return left, right
		}
		left, right := split("")
		for _, version := range []string{"0.9.1", "1234567890.1234567890.1234567890"} {
			l, r := split(version)
			if slices.Equal(l, left) {
				t.Errorf("width %d: no sign of the update %s", width, version)
			}
			if width >= 480 && !slices.Equal(r, right) {
				t.Errorf("width %d: the update %s runs into the modem state", width, version)
			}
		}
	}
	p, v := newPage(1280, 720), sampleView(true)
	p.draw(v, now)
	v.Status.System.UpdateVersion = "0.9.1"
	if r := p.draw(v, now); len(r) != 1 || r[0].y != 0 {
		t.Errorf("an update redrew %v, want only the header", r)
	}
}

func TestSystemStats(t *testing.T) {
	list := func(v View) (s string) {
		for _, it := range systemStats(v) {
			s += it.label + "=" + strings.Join(it.vals, " ") + ";"
		}
		return s
	}
	got := list(sampleView(true))
	if want := "CPU=17% 42 °C;SYS MEM=119 / 426 MB;APP MEM=48 MB;UPTIME=3d 4h 5m;IP=192.0.2.10;"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	got = list(View{CPUPercent: -1})
	if want := "CPU=— ;SYS MEM=—;APP MEM=—;UPTIME=0h 0m;IP=Not connected;"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// Only the bottom line is redrawn when they change.
	p, v, now := newPage(1280, 720), sampleView(true), time.Now()
	p.draw(v, now)
	v.CPUPercent = 30
	if r := p.draw(v, now); len(r) != 1 || r[0].y < 680 {
		t.Errorf("redrew %v, want only the bottom line", r)
	}
}

func TestSystemStatsStayInPlace(t *testing.T) {
	for _, width := range []int{1920, 1280, 1024, 800, 640, 480} {
		p, v := newPage(width, width*9/16), sampleView(true)
		// The pixels right of the processor load must not change with it.
		tail := func(load float64) []color {
			v.CPUPercent = load
			p.draw(v, time.Now())
			var out []color
			from := p.px(20) + p.bold.width("CPU", p.px(12)) + p.px(8) + p.regular.width("100%", p.px(15)) + 1
			for y := p.c.h - p.px(30); y < p.c.h; y++ {
				out = append(out, p.c.pix[y*p.c.w+from:(y+1)*p.c.w]...)
			}
			return out
		}
		if !slices.Equal(tail(5), tail(100)) {
			t.Errorf("width %d: the bottom line moves with the processor load", width)
		}
	}
}

func TestIdleSlotKeepsLastTalker(t *testing.T) {
	p, v, now := newPage(1280, 720), sampleView(true), time.Now()
	v.Status.LastHeard = v.Status.LastHeard[1:2]
	v.Status.LastHeard[0].Slot, v.Status.LastHeard[0].EndedAt = 1, now
	p.draw(v, now)
	if d := p.lastUntil.Sub(now); d != model.LastTalkerShown {
		t.Errorf("to be cleared after %v", d)
	}
	last := p.drawn["slot0"]
	if !strings.Contains(last, "KD9XYB") {
		t.Fatalf("idle timeslot shows %q", last)
	}
	if r := p.draw(v, now.Add(14*time.Second)); len(r) != 1 {
		t.Errorf("redrew %v, want only the running call on the other timeslot", r)
	}
	p.draw(v, now.Add(model.LastTalkerShown))
	if strings.Contains(p.drawn["slot0"], "KD9XYB") || !p.lastUntil.IsZero() {
		t.Error("talker still shown after 15 seconds")
	}
	if !strings.Contains(p.drawn["heard"], "KD9XYB") {
		t.Error("the call is gone from the list too")
	}
}

func TestHiddenPrefixRedraws(t *testing.T) {
	p, v, now := newPage(1280, 720), sampleView(true), time.Now()
	v.Status.LastHeard[1].DstID = 5000091
	p.draw(v, now)
	v.Status.LastHeard[1].DstShown = 91
	if r := p.draw(v, now); len(r) == 0 {
		t.Error("nothing redrawn after hiding a prefix")
	}
}

func TestThemeChangeRedrawsEverything(t *testing.T) {
	p, now := newPage(1280, 720), time.Now()
	v := sampleView(true)
	p.draw(v, now)
	v.Light = true
	if r := p.draw(v, now); len(r) == 0 || r[0] != (rect{0, 0, 1280, 720}) {
		t.Errorf("redrew %v, want the whole screen", r)
	}
	fresh := newPage(1280, 720)
	fresh.draw(v, now)
	for i := range fresh.c.pix {
		if fresh.c.pix[i] != p.c.pix[i] {
			t.Fatalf("pixel %d,%d keeps the old theme", i%1280, i/1280)
		}
	}
}

func TestEveryGlyphRenders(t *testing.T) {
	for _, d := range [][]byte{regularTTF, boldTTF, monoTTF} {
		f := mustFont(d)
		for r := rune(32); r < 0x3000; r++ {
			f.glyph(r, 17)
		}
	}
}

func TestRasterCoverage(t *testing.T) {
	r := newRaster(10, 4)
	r.contour([]point{{1.5, 1, true}, {8, 1, true}, {8, 3, true}, {1.5, 3, true}}, 0, 0)
	want := []uint8{0, 128, 255, 255, 255, 255, 255, 255, 0, 0}
	for y := 0; y < 4; y++ {
		for x, w := range want {
			if y == 0 || y == 3 {
				w = 0
			}
			if got := r.mask()[y*10+x]; got != w {
				t.Errorf("coverage at %d,%d = %d, want %d", x, y, got, w)
			}
		}
	}
	// A shallow diagonal covers exactly half of the box.
	r = newRaster(10, 2)
	r.contour([]point{{0, 0, true}, {10, 2, true}, {0, 2, true}}, 0, 0)
	sum := 0
	for _, m := range r.mask() {
		sum += int(m)
	}
	if sum < 2540 || sum > 2560 {
		t.Errorf("triangle covers %d, want about 2550", sum)
	}
}

func BenchmarkFullPage(b *testing.B) {
	p := newPage(1280, 720)
	for i := 0; i < b.N; i++ {
		p.drawn = map[string]string{}
		p.draw(sampleView(true), time.Now())
	}
}

func BenchmarkCallTimer(b *testing.B) {
	p, now := newPage(1280, 720), time.Now()
	for i := 0; i < b.N; i++ {
		p.draw(sampleView(true), now.Add(time.Duration(i)*time.Second))
	}
}

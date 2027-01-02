package system

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"monsdvm/internal/release"
)

const original = "# do not modify this file as it will be overwritten on upgrade.\n# create and/or modify usercfg.txt instead.\n# https://www.raspberrypi.com/documentation/computers/config_txt.html\n\nkernel=boot/vmlinuz-rpi\ninitramfs boot/initramfs-rpi\narm_64bit=0\ninclude usercfg.txt\n"

var errCut = errors.New("power cut")

// pi is a Pi with an SD card. Its firmware chooses the system as the real one does.
type pi struct {
	t        *testing.T
	dir      string
	key      ed25519.PrivateKey
	tryboot  bool
	writes   int
	cutAfter int // writes until the power fails, 0 for never
	free     int64
}

func newPi(t *testing.T) *pi {
	pub, key, _ := ed25519.GenerateKey(nil)
	old := release.PublicKey
	release.PublicKey = pub
	t.Cleanup(func() { release.PublicKey = old })
	p := &pi{t: t, dir: t.TempDir(), key: key, free: 1 << 30}
	p.write("config.txt", original)
	p.write("cmdline.txt", "modules=loop quiet console=tty1\n")
	p.write("boot/vmlinuz-rpi", "original kernel")
	return p
}

func (p *pi) write(name, s string) {
	p.t.Helper()
	f := filepath.Join(p.dir, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(f), 0o755), os.WriteFile(f, []byte(s), 0o644)); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pi) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(p.dir, name))
	return string(b)
}

// boot starts the Pi: what the firmware reads, then what MonsDVM does.
func (p *pi) boot() *Card {
	p.t.Helper()
	conf := p.read("config.txt")
	trial := p.tryboot && p.read("tryboot.txt") != ""
	if trial {
		conf = p.read("tryboot.txt")
	}
	p.tryboot, p.cutAfter, p.writes = false, 0, 0
	prefix, line := "", "cmdline.txt"
	for _, l := range strings.Split(conf, "\n") {
		if v, ok := strings.CutPrefix(l, "os_prefix="); ok {
			prefix = v
		}
		if v, ok := strings.CutPrefix(l, "cmdline="); ok {
			line = v
		}
	}
	if !strings.Contains(conf, "include usercfg.txt") || p.read(prefix+"boot/vmlinuz-rpi") == "" || p.read(prefix+line) == "" {
		p.t.Fatalf("the Pi does not start, config.txt:\n%s", conf)
	}
	c := &Card{Dir: p.dir, App: "1.2", Cmdline: p.read(prefix + line), Trial: trial,
		Free: func(string) (int64, error) { return p.free, nil }, Reboot: func() error { p.tryboot = true; return nil }}
	c.OnCard = func(f func() error) error {
		if p.writes++; p.cutAfter > 0 && p.writes >= p.cutAfter {
			if p.writes == p.cutAfter {
				_ = f() // it happened, but nobody learns of it
			}
			return errCut
		}
		return f()
	}
	if err := c.Settle(); err != nil {
		p.t.Fatal(err)
	}
	return c
}

type made struct {
	signed release.Signed
	parts  map[string][]byte
}

func (p *pi) release(version, kernel, pkg string) made {
	p.t.Helper()
	m := release.System{Product: release.SystemProduct, Version: version, Arch: release.Arch, Alpine: "3.25.1", Kernel: "6.18.68-0-rpi", Date: "2027-01-02"}
	r := made{parts: map[string][]byte{}}
	for name, files := range map[string]map[string][]byte{
		release.PartBoot: {"boot/vmlinuz-rpi": []byte(kernel), "boot/modloop-rpi": bytes.Repeat([]byte(kernel), 1<<20), "boot/initramfs-rpi": []byte("i"),
			"overlays/miniuart-bt.dtbo": {}, "bcm2708-rpi-zero-w.dtb": []byte("d")},
		release.PartPackages: {"apks/armhf/APKINDEX.tar.gz": []byte("index"), "apks/armhf/musl-1.2.6-r9.apk": []byte(pkg)},
	} {
		var order []string
		for n := range files {
			order = append(order, n)
		}
		sort.Strings(order)
		var b bytes.Buffer
		index, err := release.WritePart(&b, name, files, order)
		if err != nil {
			p.t.Fatal(err)
		}
		r.parts[name] = b.Bytes()
		m.Parts = append(m.Parts, release.Part{Name: name, URL: "https://github.com/x/" + name, Size: int64(b.Len()), SHA256: fmt.Sprintf("%x", sha256.Sum256(b.Bytes())), Index: index})
	}
	sort.Slice(m.Parts, func(i, j int) bool { return m.Parts[i].Name < m.Parts[j].Name })
	var err error
	if r.signed, err = release.SignSystem(p.key, m); err != nil {
		p.t.Fatal(err)
	}
	return r
}

func update(c *Card, r made) (downloads int, err error) {
	need, err := c.Begin(r.signed)
	if err != nil {
		return 0, err
	}
	load := map[string]bool{}
	for _, p := range need {
		load[p.Name] = true
	}
	for _, name := range []string{release.PartBoot, release.PartPackages} {
		if load[name] {
			err = c.AddPart(name, bytes.NewReader(r.parts[name]))
		} else {
			err = c.CopyPart(name)
		}
		if err != nil {
			return len(need), err
		}
	}
	return len(need), c.Start(Had{Modem: true})
}

func TestUpdateTwice(t *testing.T) {
	p := newPi(t)
	c := p.boot()
	if n, err := update(c, p.release("2027.1.0", "kernel 1", "musl 1")); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	c = p.boot()
	if c.Running() != "a" || !c.OnTrial() {
		t.Fatalf("running %q, trial %v", c.Running(), c.OnTrial())
	}
	if _, err := c.Begin(p.release("2027.1.1", "k", "m").signed); err == nil {
		t.Fatal("an update started during the trial")
	}
	if err := c.Confirm(); err != nil {
		t.Fatal(err)
	}
	c = p.boot()
	if d, ok := c.Current(); !ok || d.Version != "2027.1.0" || c.OnTrial() || !c.Last().OK || strings.Contains(c.Cmdline, "watchdog") {
		t.Fatalf("%+v %v %+v %q", d, ok, c.Last(), c.Cmdline)
	}
	// Only the packages changed: the kernel comes from the running system.
	if n, err := update(c, p.release("2027.2.0", "kernel 1", "musl 2")); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	c = p.boot()
	if c.Running() != "b" || p.read("systems/b/apks/armhf/musl-1.2.6-r9.apk") != "musl 2" || p.read("systems/b/boot/vmlinuz-rpi") != "kernel 1" {
		t.Fatal("wrong content in b")
	}
	if err := c.Confirm(); err != nil {
		t.Fatal(err)
	}
	if c = p.boot(); c.Running() != "b" {
		t.Fatalf("running %q", c.Running())
	}
	if p.read("boot/vmlinuz-rpi") != "original kernel" {
		t.Fatal("the original system was changed")
	}
}

func TestBrokenSystemGoesAway(t *testing.T) {
	p := newPi(t)
	if _, err := update(p.boot(), p.release("2027.1.0", "k", "m")); err != nil {
		t.Fatal(err)
	}
	p.boot() // on trial, and then the watchdog restarts it
	c := p.boot()
	if l := c.Last(); c.Running() != "" || l == nil || l.OK || l.To != "2027.1.0" || c.OnTrial() {
		t.Fatalf("running %q, last %+v", c.Running(), l)
	}
}

// Whenever the power fails, the Pi must start, and with a complete system.
func TestPowerCuts(t *testing.T) {
	for _, phase := range []string{"install", "confirm"} {
		cuts := 0
		for cut := 1; ; cut++ {
			p := newPi(t)
			r1, r2 := p.release("2027.1.0", "k1", "m1"), p.release("2027.2.0", "k2", "m2")
			if _, err := update(p.boot(), r1); err != nil {
				t.Fatal(err)
			}
			if err := p.boot().Confirm(); err != nil {
				t.Fatal(err)
			}
			c := p.boot()
			var err error
			if phase == "install" {
				p.writes, p.cutAfter = 0, cut
				_, err = update(c, r2)
			} else {
				if _, err := update(c, r2); err != nil {
					t.Fatal(err)
				}
				c = p.boot()
				p.writes, p.cutAfter = 0, cut
				err = c.Confirm()
			}
			p.tryboot = false // the power was off
			c = p.boot()
			switch c.Running() {
			case "a":
				if _, err := update(c, r2); err != nil {
					t.Fatalf("%s, cut %d: no update afterwards: %v", phase, cut, err)
				}
			case "b":
				if got := p.read("systems/b/boot/vmlinuz-rpi") + p.read("systems/b/apks/armhf/musl-1.2.6-r9.apk"); got != "k2m2" || !c.Last().OK {
					t.Fatalf("%s, cut %d: %q %+v", phase, cut, got, c.Last())
				}
			default:
				t.Fatalf("%s, cut %d: running %q", phase, cut, c.Running())
			}
			if err == nil {
				break
			}
			cuts++
		}
		if cuts == 0 {
			t.Fatalf("%s: nothing was cut", phase)
		}
		t.Logf("%s: %d power cuts", phase, cuts)
	}
}

func TestRefused(t *testing.T) {
	p := newPi(t)
	good := p.release("2027.1.0", "k", "m")
	cases := map[string]func(c *Card) error{
		"signature": func(c *Card) error {
			s := good.signed
			s.Manifest = bytes.Replace(s.Manifest, []byte("2027.1.0"), []byte("2028.1.0"), 1)
			_, err := c.Begin(s)
			return err
		},
		"changed file": func(c *Card) error {
			if _, err := c.Begin(good.signed); err != nil {
				return nil
			}
			return c.AddPart(release.PartPackages, bytes.NewReader(bytes.Replace(good.parts[release.PartPackages], []byte("index"), []byte("INDEX"), 1)))
		},
		"cut off": func(c *Card) error {
			if _, err := c.Begin(good.signed); err != nil {
				return nil
			}
			b := good.parts[release.PartBoot]
			return c.AddPart(release.PartBoot, bytes.NewReader(b[:len(b)/2]))
		},
		"wrong part": func(c *Card) error {
			if _, err := c.Begin(good.signed); err != nil {
				return nil
			}
			return c.AddPart(release.PartBoot, bytes.NewReader(good.parts[release.PartPackages]))
		},
		"incomplete": func(c *Card) error {
			if _, err := c.Begin(good.signed); err != nil {
				return nil
			}
			return c.Start(Had{})
		},
		"card full": func(c *Card) error {
			p.free = 1 << 20
			defer func() { p.free = 1 << 30 }()
			_, err := c.Begin(good.signed)
			return err
		},
		"config by hand": func(c *Card) error {
			p.write("config.txt", "os_prefix=mine/\n"+original)
			defer p.write("config.txt", original)
			_, err := c.Begin(good.signed)
			return err
		},
		"confirm nothing": func(c *Card) error { return c.Confirm() },
	}
	for name, f := range cases {
		if err := f(p.boot()); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if p.read("tryboot.txt") != "" || p.read("config.txt") != original {
			t.Errorf("%s: the start was changed", name)
		}
	}
	// A card that does not keep the data.
	c := p.boot()
	if _, err := c.Begin(good.signed); err != nil {
		t.Fatal(err)
	}
	for n, b := range good.parts {
		if err := c.AddPart(n, bytes.NewReader(b)); err != nil {
			t.Fatal(err)
		}
	}
	p.write("systems/a/boot/vmlinuz-rpi", "K")
	if err := c.Start(Had{}); err == nil || p.tryboot {
		t.Errorf("a damaged card was accepted: %v", err)
	}
	// An older one.
	if _, err := update(p.boot(), good); err != nil {
		t.Fatal(err)
	}
	if err := p.boot().Confirm(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.boot().Begin(p.release("2026.12.0", "k", "m").signed); err == nil {
		t.Error("an older system was accepted")
	}
}

func TestIndexNames(t *testing.T) {
	sum := strings.Repeat("0", 64)
	for _, n := range []string{"../config.txt", "boot/../../config.txt", "boot/a/b", "/boot/x", "config.txt", "overlays/..", "apks/armhf/x.apk", "boot/"} {
		if _, err := release.ParseIndex(release.PartBoot, []byte(sum+" 1 "+n+"\n")); err == nil {
			t.Errorf("%q was accepted", n)
		}
	}
	if _, err := release.ParseIndex(release.PartBoot, []byte(sum+" 1 boot/x\n"+sum+" 1 boot/X\n")); err == nil {
		t.Error("two names for the same file were accepted")
	}
}

func TestConfigFitsOneSector(t *testing.T) {
	p := newPi(t)
	c := p.boot()
	if err := c.setStart("a"); err != nil {
		t.Fatal(err)
	}
	if s := p.read("config.txt"); len(s) != len(original) || len(s) > sector {
		t.Fatalf("%d bytes", len(s))
	}
	if s, err := c.starts(); s != "a" || err != nil {
		t.Fatal(s, err)
	}
}

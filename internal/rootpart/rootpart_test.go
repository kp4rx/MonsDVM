//go:build linux

package rootpart

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"monsdvm/internal/flasher"
	"monsdvm/internal/hostname"
	"monsdvm/internal/model"
	"monsdvm/internal/release"
	"monsdvm/internal/system"
	"monsdvm/internal/wifi"
)

type fakeRoot struct {
	mu     sync.Mutex
	got    []byte
	reason string
}

func (f *fakeRoot) Usable() error { return nil }
func (f *fakeRoot) Unpack(_ release.Signed, gz io.Reader) (err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got, err = io.ReadAll(io.LimitReader(gz, 1<<20))
	if err == nil && len(f.got) < 1<<20 {
		err = errors.New("the download is damaged: unexpected EOF")
	}
	return err
}
func (f *fakeRoot) Discard()                        {}
func (f *fakeRoot) Replace(bool) error              { return nil }
func (f *fakeRoot) Restart()                        {}
func (f *fakeRoot) OnTrial() (bool, bool)           { return true, true }
func (f *fakeRoot) Confirm() error                  { panic("broken") }
func (f *fakeRoot) Rollback(r string) error         { f.mu.Lock(); f.reason = r; f.mu.Unlock(); return nil }
func (f *fakeRoot) Settle() error                   { return nil }
func (f *fakeRoot) Offer() *release.Signed          { return nil }
func (f *fakeRoot) SaveOffer(*release.Signed) error { return nil }
func (f *fakeRoot) Last() *model.UpdateResult       { return &model.UpdateResult{To: "1.2"} }

func connect(t *testing.T, change ...func(*server)) (*Client, *server, *fakeRoot) {
	t.Helper()
	conn, end, err := pair()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeRoot{}
	s := newServer(conn, f, &fakeSystem{})
	s.wifi = func(string) wifi.Control { return wifi.NewManager(wifi.Options{Mock: true}) }
	s.commit = func() error { return errors.New("commit refused") }
	s.power = func(a string) error { return errors.New("power " + a) }
	for _, f := range change {
		f(s)
	}
	go s.serve()
	fd, err := syscall.Dup(int(end.Fd()))
	end.Close()
	if err != nil {
		t.Fatal(err)
	}
	u, err := unixConn(fd)
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(u)
	t.Cleanup(func() { u.Close(); conn.Close() })
	return c, s, f
}

func TestRequests(t *testing.T) {
	c, _, f := connect(t)
	ctx := context.Background()
	if err := c.call(ctx, opCommit, nil, nil); err == nil || err.Error() != "commit refused" {
		t.Errorf("commit: %v", err)
	}
	if err := c.Power("reboot"); err == nil || err.Error() != "power reboot" {
		t.Errorf("power: %v", err)
	}
	if err := c.SetHostname("a\nb"); err == nil || err.Error() != hostname.ErrInvalid.Error() {
		t.Errorf("hostname: %v", err)
	}
	if err := c.call(ctx, "shell", "id", nil); err == nil {
		t.Error("an unknown request was accepted")
	}
	if trial, modem := c.OnTrial(); !trial || !modem {
		t.Error("trial")
	}
	if l := c.Last(); l == nil || l.To != "1.2" {
		t.Errorf("last: %+v", l)
	}
	if err := c.Confirm(); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("a panic must become an error: %v", err)
	}
	err := c.Rollback(strings.Repeat("x", 9999))
	f.mu.Lock()
	if err != nil || len(f.reason) != 500 {
		t.Errorf("rollback: %v, %d", err, len(f.reason))
	}
	f.mu.Unlock()
	if err := c.SaveOffer(&release.Signed{Manifest: make([]byte, 2*maxMessage)}); err == nil {
		t.Error("a message that is too long was accepted")
	}

	w := c.WiFi("")
	if st, err := w.Status(ctx); err != nil || st.SSID != "ShackWiFi" {
		t.Errorf("status: %+v %v", st, err)
	}
	if err := w.Connect(ctx, "nowhere"); !errors.Is(err, wifi.ErrNetworkNotFound) {
		t.Errorf("connect: %v", err)
	}
	if err := w.AddOrUpdateNetwork(ctx, wifi.AddNetworkRequest{SSID: "a\"\nload_dynamic_eap=/tmp/x.so", PSK: "12345678"}); !errors.Is(err, wifi.ErrInvalidSSID) {
		t.Errorf("add: %v", err)
	}
	if _, err := c.WiFi("wlan0;id").Scan(ctx); err == nil {
		t.Error("a bad interface name was accepted")
	}

	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if nets, err := w.Scan(ctx); err != nil || len(nets) != 4 {
				t.Errorf("scan: %v %v", nets, err)
			}
		}()
	}
	wg.Wait()
}

func TestDevices(t *testing.T) {
	c, _, _ := connect(t)
	link := "/dev/ttyS199"
	if os.Symlink("/dev/null", link) == nil {
		defer os.Remove(link)
	}
	for _, p := range []string{"/dev/mem", "/dev/null", "/dev/mmcblk0", "/etc/shadow", "/dev/../etc/shadow", "/dev/tty", "/dev/console",
		"ttyAMA0", "", "/dev/ttyS1/../mem", link} {
		if fd, err := c.open(p, false); err == nil {
			t.Errorf("%q was opened", p)
			syscall.Close(fd)
		}
	}
	if _, err := c.open("/dev/ttyUSB7", true); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing device: %v", err)
	}

	// The same device as /dev/null, under an allowed name.
	node := "/dev/i2c-199"
	if err := syscall.Mknod(node, syscall.S_IFCHR|0o600, 1<<8|3); err != nil {
		t.Skipf("needs root: %v", err)
	}
	defer os.Remove(node)
	for _, nonblock := range []bool{false, true} {
		fd, err := c.open(node, nonblock)
		if err != nil {
			t.Skipf("the container cannot open devices: %v", err)
		}
		flags, _, _ := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
		if got := flags&syscall.O_NONBLOCK != 0; got != nonblock {
			t.Errorf("non-blocking: %v, want %v", got, nonblock)
		}
		if n, err := syscall.Write(fd, []byte("x")); n != 1 || err != nil {
			t.Errorf("write: %d %v", n, err)
		}
		syscall.Close(fd)
	}
}

func TestFlashChecks(t *testing.T) {
	ok := flashArgs{Port: "/dev/ttyAMA0", Baud: 115200, Boot0Pin: 20, ResetPin: 21}
	for name, change := range map[string]func(*flashArgs){
		"port": func(a *flashArgs) { a.Port = "/dev/mmcblk0" },
		"tool": func(a *flashArgs) { a.Tool = "/etc/monsdvm/evil" },
		"baud": func(a *flashArgs) { a.Baud = -1 },
		"pin":  func(a *flashArgs) { a.ResetPin = 512 },
	} {
		a := ok
		change(&a)
		if _, err := a.options(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestFlash(t *testing.T) {
	tty := "/dev/ttyS198"
	if err := syscall.Mknod(tty, syscall.S_IFCHR|0o600, 1<<8|3); err != nil {
		t.Skipf("needs root: %v", err)
	}
	defer os.Remove(tty)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "stm32flash"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	image := []byte(strings.Repeat("firmware", 20000)) // more than a pipe holds
	flash := func(_ context.Context, got []byte, o flasher.Options) (*flasher.Result, error) {
		if string(got) != string(image) || o.Port != tty || !o.Verify {
			return nil, errors.New("wrong request")
		}
		for i := range 50 {
			o.OnProgress(flasher.Progress{Percent: i})
		}
		return &flasher.Result{BytesWritten: len(got), Output: make([]string, 5000)}, nil
	}
	c, _, _ := connect(t, func(s *server) { s.flash = flash })
	last := -1
	o := flasher.DefaultOptions()
	o.Port, o.OnProgress = tty, func(p flasher.Progress) { last = p.Percent }
	res, err := c.Flash(context.Background(), image, o)
	if err != nil || res.BytesWritten != len(image) || last != 49 {
		t.Errorf("%+v %v, last progress %d", res, err, last)
	}
}

type broken struct{ n int }

func (b *broken) Read(p []byte) (int, error) {
	if b.n -= len(p); b.n < 0 {
		return 0, errors.New("the server is gone")
	}
	return len(p), nil
}

func TestUnpack(t *testing.T) {
	c, _, f := connect(t)
	err := c.Unpack(release.Signed{}, io.LimitReader(&broken{n: 1 << 30}, 5<<20))
	f.mu.Lock()
	if err != nil || len(f.got) != 1<<20 {
		t.Errorf("%v, %d bytes", err, len(f.got))
	}
	f.mu.Unlock()
	if err := c.Unpack(release.Signed{}, &broken{n: 200 << 10}); err == nil || !strings.Contains(err.Error(), "the server is gone") {
		t.Errorf("the reason is lost: %v", err)
	}
}

func TestLost(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	c, s, _ := connect(t, func(s *server) { s.commit = func() error { <-block; return nil } })
	done := make(chan error)
	go func() { done <- c.call(context.Background(), opCommit, nil, nil) }()
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c.call(ctx, opCommit, nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("deadline: %v", err)
	}
	s.conn.Close()
	select {
	case err := <-done:
		if !errors.Is(err, errGone) {
			t.Errorf("%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for a root part that has ended")
	}
}

func TestHandOver(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	base := t.TempDir()
	dir, secret := filepath.Join(base, "monsdvm"), filepath.Join(base, "secret")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "profiles"), 0o700))
	must(os.MkdirAll(filepath.Join(secret, "sub"), 0o700))
	must(os.WriteFile(filepath.Join(dir, "profiles", "a.json"), nil, 0o600))
	must(os.WriteFile(filepath.Join(secret, "shadow"), nil, 0o600))
	must(os.Symlink(secret, filepath.Join(dir, "out")))
	must(os.Symlink(filepath.Join(secret, "shadow"), filepath.Join(dir, "file")))
	must(os.Link(filepath.Join(secret, "shadow"), filepath.Join(dir, "hard")))
	must(handOver(dir, UID, GID))
	owner := func(p string) uint32 {
		fi, err := os.Lstat(p)
		must(err)
		return fi.Sys().(*syscall.Stat_t).Uid
	}
	for _, p := range []string{dir, dir + "/profiles", dir + "/profiles/a.json"} {
		if owner(p) != UID {
			t.Errorf("%s was not handed over", p)
		}
	}
	for _, p := range []string{secret, secret + "/shadow", secret + "/sub"} {
		if owner(p) != 0 {
			t.Errorf("%s was handed over", p)
		}
	}
	if err := handOver(dir+"/out", UID, GID); err == nil {
		t.Error("a link was accepted as the folder")
	}
}

func TestDataFile(t *testing.T) {
	got := make(chan string, 1) // of the path and the content
	c, _, _ := connect(t, func(s *server) {
		s.data = func(p string, src *os.File) error {
			b, err := io.ReadAll(io.NewSectionReader(src, 0, 100))
			got <- p + " " + string(b)
			return err
		}
	})
	src, err := os.Create(filepath.Join(t.TempDir(), "x"))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.WriteString("a list")
	if err := c.call(context.Background(), opData, "/a/b", nil, int(src.Fd())); err != nil {
		t.Fatal(err)
	}
	if g := <-got; g != "/a/b a list" {
		t.Error(g)
	}
	if err := c.call(context.Background(), opData, "/a/b", nil); err == nil {
		t.Error("a request without a file was accepted")
	}
}

type fakeSystem struct {
	mu  sync.Mutex
	did []string
}

func (f *fakeSystem) note(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.did = append(f.did, s)
	return nil
}
func (f *fakeSystem) Info() system.Info {
	return system.Info{Version: "2027.1.0", Trial: true, Had: system.Had{Modem: true}}
}
func (f *fakeSystem) Begin(s release.Signed) ([]release.Part, error) {
	return []release.Part{{Name: "boot", URL: "https://x"}}, f.note("begin " + string(s.Manifest))
}
func (f *fakeSystem) AddPart(n string, r io.Reader) error {
	b, err := io.ReadAll(r)
	return errors.Join(err, f.note("add "+n+" "+string(b)))
}
func (f *fakeSystem) CopyPart(n string) error { return f.note("copy " + n) }
func (f *fakeSystem) Discard()                { _ = f.note("discard") }
func (f *fakeSystem) Start(h system.Had) error {
	return errors.Join(f.note("start"), errors.New("no restart here"))
}
func (f *fakeSystem) Confirm() error { return f.note("confirm") }
func (f *fakeSystem) GiveUp() error  { return f.note("give up") }

func TestSystem(t *testing.T) {
	c, s, _ := connect(t)
	sys := c.System()
	if i := sys.Info(); i.Version != "2027.1.0" || !i.Trial || !i.Had.Modem {
		t.Errorf("%+v", i)
	}
	parts, err := sys.Begin(release.Signed{Manifest: []byte("m")})
	if err != nil || len(parts) != 1 || parts[0].URL != "https://x" {
		t.Errorf("%v %v", parts, err)
	}
	err = errors.Join(sys.AddPart("boot", strings.NewReader("data")), sys.CopyPart("packages"), sys.Confirm(), sys.GiveUp())
	sys.Discard()
	if err != nil {
		t.Error(err)
	}
	if err := sys.Start(system.Had{}); err == nil || !strings.Contains(err.Error(), "no restart") {
		t.Error(err)
	}
	fake := s.system.(*fakeSystem)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if got := strings.Join(fake.did, ","); got != "begin m,add boot data,copy packages,confirm,give up,discard,start" {
		t.Error(got)
	}
}

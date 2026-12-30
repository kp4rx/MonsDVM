package device

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testStore(dir string, hw ...string) *Store {
	s := NewStore(filepath.Join(dir, "monsdvm.json"))
	s.hardware = func() []string { return hw }
	s.write = func(fn func() error) error { return fn() }
	return s
}

func get(t *testing.T, s *Store) Identity {
	t.Helper()
	i, err := s.Get()
	if err != nil || !i.valid() {
		t.Fatalf("Get: %+v, %v", i, err)
	}
	return i
}

func TestIdentity(t *testing.T) {
	dir := t.TempDir()
	const hw = "00000000deadbeef"
	s := testStore(dir, hw)
	p, err := s.Peek()
	if err != nil || !p.valid() {
		t.Fatal(p, err)
	}
	if e, _ := os.ReadDir(dir); len(e) != 0 {
		t.Fatal("Peek wrote to the card")
	}
	a := get(t, s)
	if a != p {
		t.Error("Peek and Get differ")
	}
	// python3 -c "import hashlib;print(hashlib.pbkdf2_hmac('sha256',b'00000000deadbeef',b'monsdvm device id v1',50000).hex()[:20])"
	if a.ID != "52fb3dfd489eac840b84" {
		t.Errorf("ID %s", a.ID)
	}
	path := filepath.Join(dir, fileName)
	b, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(b), "deadbeef") {
		t.Errorf("file: %s %v", b, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	if b := get(t, testStore(dir, hw)); b != a {
		t.Error("not kept at the next start")
	}
	if b := get(t, testStore(dir)); b != a {
		t.Error("lost because the hardware ID could not be read")
	}
	if b := get(t, testStore(dir, "x", hw)); b != a {
		t.Error("second hardware ID not accepted")
	}
	// A card moved to another Pi.
	c := get(t, testStore(dir, "0000000012345678"))
	if c.ID == a.ID || c.Secret == a.Secret {
		t.Error("another Pi has the same identity")
	}
	os.WriteFile(path, []byte("{broken"), 0o600)
	if d := get(t, testStore(dir, hw)); d.ID != a.ID || d.Secret == a.Secret {
		t.Error("damaged file")
	}
}

func TestRandomIdentity(t *testing.T) {
	dir := t.TempDir()
	a := get(t, testStore(dir))
	if b := get(t, testStore(dir)); b != a {
		t.Error("random ID not kept")
	}
	if b := get(t, testStore(t.TempDir())); b.ID == a.ID {
		t.Error("not random")
	}
}

// If the card could not be written, the next start must not find a leftover in
// the RAM disk, and the same identity is saved again.
func TestFailedSaveIsRepeated(t *testing.T) {
	dir := t.TempDir()
	s := testStore(dir, "hw")
	s.write = func(fn func() error) error { fn(); return errors.New("lbu failed") }
	if _, err := s.Get(); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(filepath.Join(dir, fileName)); err == nil {
		t.Error("file left behind")
	}
	p, _ := s.Peek()
	s.write = func(fn func() error) error { return fn() }
	if a := get(t, s); a != p {
		t.Error("identity changed")
	}
}

func TestSerial(t *testing.T) {
	cpu := "processor\t: 0\nHardware\t: BCM2835\nSerial\t\t: 00000000ABCDEF12\nModel\t\t: Raspberry Pi Zero W Rev 1.1\n"
	for _, c := range []struct{ dt, cpu, want string }{
		{"00000000abcdef12\x00", cpu, "00000000abcdef12"},
		{"", cpu, "00000000abcdef12"},
		{"0000000000000000\x00", "Serial : 0000000000000000\n", ""},
		{"", "processor: 0\n", ""},
	} {
		if got := serial(c.dt, c.cpu); got != c.want {
			t.Errorf("%q: got %q, want %q", c.dt, got, c.want)
		}
	}
}

func TestPasswordPerServer(t *testing.T) {
	i, _ := newIdentity([]string{"hw"})
	if i.Password("A.example:8883") != i.Password("a.example:8883") {
		t.Error("depends on the case")
	}
	if i.Password("a.example:8883") == i.Password("b.example:8883") || len(i.Password("x")) != 64 {
		t.Error("same password for two servers")
	}
}

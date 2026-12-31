package update

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"monsdvm/internal/persist"
	"monsdvm/internal/release"
)

func newKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	old := release.PublicKey
	release.PublicKey = pub
	t.Cleanup(func() { release.PublicKey = old })
	return key
}

// program is a script that answers -version, also after other arguments.
func program(version string) []byte {
	return fmt.Appendf(nil, "#!/bin/sh\nfor a; do last=$a; done\n[ \"$last\" = -version ] && echo 'MonsDVM %s (abc1234)'\n", version)
}

func pack(t *testing.T, key ed25519.PrivateKey, version string, prog []byte, change func(*release.Manifest)) (release.Signed, []byte) {
	t.Helper()
	var gz bytes.Buffer
	z := gzip.NewWriter(&gz)
	z.Write(prog)
	z.Close()
	m := release.Manifest{Product: release.Product, Version: version, Arch: release.Arch, Date: "2026-12-31", Notes: "New",
		Size: int64(len(prog)), SHA256: fmt.Sprintf("%x", sha256.Sum256(prog)), GzSize: int64(gz.Len())}
	if change != nil {
		change(&m)
	}
	s, err := release.Sign(key, m)
	if err != nil {
		t.Fatal(err)
	}
	return s, gz.Bytes()
}

type execed struct{ program string }

// newSystem is a hotspot in a folder of its own. start plays the supervisor or a
// successful exec: it returns the System of the version that is in place now.
func newSystem(t *testing.T, dir, version string) *System {
	t.Helper()
	t.Cleanup(func() { persist.GuardCommit = nil })
	return &System{
		version: version, program: filepath.Join(dir, "monsdvm"), state: filepath.Join(dir, "state"), result: filepath.Join(dir, "etc", "update.json"),
		offer: filepath.Join(dir, "etc", "update-offer.json"),
		args:  []string{"monsdvm", "-config", "x"},
		exec:  func(p string, _, _ []string) error { panic(execed{p}) },
		exit:  func(int) { panic("exit") },
	}
}

func boot(t *testing.T, dir string) (s *System, restarted bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "monsdvm"))
	if err != nil {
		t.Fatal(err)
	}
	_, v, _ := strings.Cut(string(b), "MonsDVM ")
	persist.GuardCommit = nil
	s = newSystem(t, dir, strings.Fields(v)[0])
	return s, restarts(s.Boot)
}

// restarts runs f and reports whether it started a program.
func restarts(f func()) (yes bool) {
	defer func() {
		if e, ok := recover().(execed); ok {
			yes = true
		} else if e != (execed{}) {
			panic(e)
		}
	}()
	f()
	return false
}

func install(t *testing.T, dir, version string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "monsdvm"), program(version), 0o755); err != nil {
		t.Fatal(err)
	}
}

// upgrade brings the folder to the point where 0.9.1 is started for the first time.
func upgrade(t *testing.T, dir string) {
	t.Helper()
	key := newKey(t)
	install(t, dir, "0.9")
	s := newSystem(t, dir, "0.9")
	signed, gz := pack(t, key, "0.9.1", program("0.9.1"), nil)
	if err := s.Unpack(signed, bytes.NewReader(gz)); err != nil {
		t.Fatal(err)
	}
	if err := s.Replace(true); err != nil {
		t.Fatal(err)
	}
	if !restarts(s.Restart) {
		t.Fatal("not restarted")
	}
}

func files(t *testing.T, dir string) string {
	t.Helper()
	l, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n []string
	for _, f := range l {
		n = append(n, f.Name())
	}
	return strings.Join(n, " ")
}

func inPlace(t *testing.T, dir, version string) {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, "monsdvm"))
	if !bytes.Equal(b, program(version)) {
		t.Errorf("not version %s: %s", version, b)
	}
}

func TestUnpackRefuses(t *testing.T) {
	key := newKey(t)
	_, other, _ := ed25519.GenerateKey(nil)
	good := program("0.9.1")
	for name, c := range map[string]struct {
		key     ed25519.PrivateKey
		version string
		prog    []byte
		change  func(*release.Manifest)
		file    func([]byte) []byte
	}{
		"signature":         {key: other},
		"same version":      {version: "0.9"},
		"older version":     {version: "0.8"},
		"checksum":          {change: func(m *release.Manifest) { m.SHA256 = strings.Repeat("ab", 32) }},
		"larger":            {change: func(m *release.Manifest) { m.Size-- }},
		"smaller":           {change: func(m *release.Manifest) { m.Size++ }},
		"packed larger":     {change: func(m *release.Manifest) { m.GzSize-- }},
		"packed smaller":    {change: func(m *release.Manifest) { m.GzSize++ }},
		"truncated":         {file: func(b []byte) []byte { return b[:len(b)-12] }},
		"empty":             {file: func([]byte) []byte { return nil }},
		"something behind":  {file: func(b []byte) []byte { return append(b, b...) }},
		"other -version":    {prog: program("0.9.2")},
		"does not run":      {prog: []byte("nonsense")},
		"ends with failure": {prog: append(bytes.Clone(good), "exit 1\n"...)},
	} {
		t.Run(name, func(t *testing.T) {
			if c.key == nil {
				c.key = key
			}
			if c.version == "" {
				c.version = "0.9.1"
			}
			if c.prog == nil {
				c.prog = good
			}
			signed, gz := pack(t, c.key, c.version, c.prog, c.change)
			if c.file != nil {
				gz = c.file(gz)
			}
			dir := t.TempDir()
			install(t, dir, "0.9")
			s := newSystem(t, dir, "0.9")
			if err := s.Unpack(signed, bytes.NewReader(gz)); err == nil {
				t.Error("accepted")
			} else {
				t.Log(err)
			}
			if s.Replace(false) == nil {
				t.Error("installed")
			}
			if f := files(t, dir); f != "monsdvm" {
				t.Errorf("left behind: %s", f)
			}
			inPlace(t, dir, "0.9")
		})
	}
}

func TestTrialSucceeds(t *testing.T) {
	dir := t.TempDir()
	upgrade(t, dir)
	inPlace(t, dir, "0.9.1")
	s, again := boot(t, dir)
	if trial, modem := s.OnTrial(); again || !trial || !modem || s.Last() != nil {
		t.Fatalf("trial %v, modem %v, last %+v", trial, modem, s.Last())
	}

	// Settings that are saved now go to the SD card with the old program.
	for _, fail := range []error{nil, errors.New("card")} {
		if err := persist.GuardCommit(func() error { inPlace(t, dir, "0.9"); return fail }); err != fail {
			t.Error(err)
		}
		inPlace(t, dir, "0.9.1")
	}

	if err := s.Confirm(); err != nil {
		t.Fatal(err)
	}
	if f := files(t, dir); f != "etc monsdvm" || persist.GuardCommit != nil {
		t.Errorf("left behind: %s", f)
	}
	s, _ = boot(t, dir)
	if trial, _ := s.OnTrial(); trial {
		t.Error("still on trial")
	}
	if l := s.Last(); l == nil || !l.OK || l.From != "0.9" || l.To != "0.9.1" || l.At == 0 {
		t.Errorf("last %+v", l)
	}
}

func TestCrashingVersionIsRolledBack(t *testing.T) {
	dir := t.TempDir()
	upgrade(t, dir)
	for i := range maxStarts {
		if _, again := boot(t, dir); again {
			t.Fatalf("given up at start %d", i+1)
		}
	}
	if _, again := boot(t, dir); !again {
		t.Fatal("no rollback")
	}
	inPlace(t, dir, "0.9")
	for range 2 { // the result is there at once, and also after it was saved
		s, again := boot(t, dir)
		if l := s.Last(); again || l == nil || l.OK || l.To != "0.9.1" || !strings.Contains(l.Error, "3 times") {
			t.Fatalf("last %+v", l)
		}
		if err := s.Settle(); err != nil {
			t.Fatal(err)
		}
		if f := files(t, dir); f != "etc monsdvm" {
			t.Errorf("left behind: %s", f)
		}
	}
}

func TestRollbackAndFailedExec(t *testing.T) {
	dir := t.TempDir()
	upgrade(t, dir)
	s, _ := boot(t, dir)
	if err := s.Rollback("no modem"); err != nil {
		t.Fatal(err)
	}
	if s, _ = boot(t, dir); s.Last() == nil || s.Last().Error != "no modem" || s.version != "0.9" {
		t.Fatalf("last %+v", s.Last())
	}

	// The kernel refuses the new program: the old one is back before the exit.
	dir = t.TempDir()
	key := newKey(t)
	install(t, dir, "0.9")
	s = newSystem(t, dir, "0.9")
	signed, gz := pack(t, key, "0.9.1", program("0.9.1"), nil)
	if err := errors.Join(s.Unpack(signed, bytes.NewReader(gz)), s.Replace(false)); err != nil {
		t.Fatal(err)
	}
	code := 0
	s.exec, s.exit = func(string, []string, []string) error { return errors.New("exec format error") }, func(c int) { code = c }
	s.Restart()
	inPlace(t, dir, "0.9")
	if s, _ = boot(t, dir); code != 1 || s.Last() == nil || !strings.Contains(s.Last().Error, "exec format error") {
		t.Errorf("exit %d, last %+v", code, s.Last())
	}
}

// The new version ended while the old program was in place for a commit.
func TestCrashWhileSaving(t *testing.T) {
	dir := t.TempDir()
	upgrade(t, dir)
	boot(t, dir)
	func() {
		defer func() { recover() }()
		persist.GuardCommit(func() error {
			s, _ := boot(t, dir)
			if s.version != "0.9" || s.Last() == nil || s.Last().OK {
				t.Errorf("version %s, last %+v", s.version, s.Last())
			}
			return nil
		})
	}()
}

func TestVersionInstalledByHandEndsTheTrial(t *testing.T) {
	dir := t.TempDir()
	upgrade(t, dir)
	install(t, dir, "0.9.5")
	s, again := boot(t, dir)
	if trial, _ := s.OnTrial(); again || trial || s.Last() != nil || files(t, dir) != "monsdvm" {
		t.Errorf("trial %v, last %+v, files %s", trial, s.Last(), files(t, dir))
	}
}

func TestSavedOffer(t *testing.T) {
	dir := t.TempDir()
	key := newKey(t)
	s := newSystem(t, dir, "0.9")
	good, _ := pack(t, key, "0.9.1", program("0.9.1"), nil)
	old, _ := pack(t, key, "0.9", program("0.9"), nil)
	forged := good
	forged.Signature = make([]byte, len(good.Signature))
	for name, r := range map[string]release.Signed{"old": old, "forged": forged} {
		if s.SaveOffer(&r) == nil || s.Offer() != nil {
			t.Errorf("%s: saved", name)
		}
	}
	if err := s.SaveOffer(&good); err != nil || s.Offer() == nil {
		t.Fatalf("not saved: %v", err)
	}
	// The same one is not written again, also after a restart.
	before, _ := os.Stat(s.offer)
	s = newSystem(t, dir, "0.9")
	if err := s.SaveOffer(&good); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(s.offer); !os.SameFile(before, after) {
		t.Error("written again")
	}
	if newSystem(t, dir, "0.9.1").Offer() != nil {
		t.Error("offers the running version")
	}
	b, _ := json.Marshal(forged)
	os.WriteFile(s.offer, b, 0o644)
	if s.Offer() != nil {
		t.Error("the signature of the saved offer is not checked")
	}
	if err := errors.Join(s.SaveOffer(nil), s.SaveOffer(nil)); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(s.offer); err == nil {
		t.Error("not forgotten")
	}
}

// Confirm removes the offer it was made from, but not a newer one.
func TestConfirmCleansUpTheOffer(t *testing.T) {
	for _, v := range []string{"0.9.1", "0.9.2"} {
		dir := t.TempDir()
		upgrade(t, dir)
		s, _ := boot(t, dir)
		offer, _ := pack(t, newKey(t), v, program(v), nil)
		s.version = "0.9"
		if err := s.SaveOffer(&offer); err != nil {
			t.Fatal(err)
		}
		s.version = "0.9.1"
		if err := s.Confirm(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(s.offer); (err == nil) != (v == "0.9.2") {
			t.Errorf("%s: %v", v, err)
		}
	}
}

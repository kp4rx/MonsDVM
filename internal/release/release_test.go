package release

import (
	"bytes"
	"crypto/ed25519"
	"io"
	"strings"
	"testing"
)

func testKey(t *testing.T) ed25519.PrivateKey {
	pub, key, _ := ed25519.GenerateKey(nil)
	old := PublicKey
	PublicKey = pub
	t.Cleanup(func() { PublicKey = old })
	return key
}

func manifest() Manifest {
	return Manifest{Product: Product, Version: "0.9.1", Arch: Arch, Date: "2026-12-31", Notes: "New:\n- ä", Size: 5, SHA256: strings.Repeat("ab", 32), GzSize: 4}
}

func TestBundle(t *testing.T) {
	key := testKey(t)
	s, err := Sign(key, manifest())
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := WriteBundle(&b, s); err != nil {
		t.Fatal(err)
	}
	b.WriteString("PACK")
	r := bytes.NewReader(b.Bytes())
	_, m, err := ReadBundle(r)
	if rest, _ := io.ReadAll(r); err != nil || m != manifest() || string(rest) != "PACK" {
		t.Fatalf("%+v %q %v", m, rest, err)
	}
	// Whatever is changed or cut off, it is refused.
	for i := range b.Len() - 4 {
		c := bytes.Clone(b.Bytes())
		c[i] ^= 1
		if _, m, err := ReadBundle(bytes.NewReader(c)); err == nil && m != manifest() {
			t.Fatalf("byte %d changed: accepted as %+v", i, m)
		}
		if _, _, err := ReadBundle(bytes.NewReader(b.Bytes()[:i])); err == nil {
			t.Fatalf("cut at %d: accepted", i)
		}
	}
	testKey(t)
	if _, err := s.Open(); err == nil {
		t.Fatal("accepted another key")
	}
}

func TestSignRefusesBadManifests(t *testing.T) {
	key := testKey(t)
	for name, change := range map[string]func(*Manifest){
		"product": func(m *Manifest) { m.Product = "x" }, "arch": func(m *Manifest) { m.Arch = "amd64" },
		"version": func(m *Manifest) { m.Version = "0.9-3-gabc" }, "date": func(m *Manifest) { m.Date = "today" },
		"size": func(m *Manifest) { m.Size = MaxProgram + 1 }, "sum": func(m *Manifest) { m.SHA256 = "AB" },
		"notes": func(m *Manifest) { m.Notes = "\x1b[2J" },
	} {
		m := manifest()
		change(&m)
		if _, err := Sign(key, m); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.9.1", "0.9", true}, {"0.10", "0.9.9", true}, {"1.0", "0.99.99", true}, {"0.9", "0.9.0", false}, {"0.9.0", "0.9", false},
		{"0.9", "0.9.1", false}, {"0.9.1", "dev", false}, {"dev", "0.9", false}, {"0.9.1", "", false}, {"0.09", "0.8", false}, {"1", "0.9", false}} {
		if Newer(c.a, c.b) != c.want {
			t.Errorf("Newer(%q, %q) != %v", c.a, c.b, c.want)
		}
	}
}

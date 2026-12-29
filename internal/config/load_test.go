package config

import (
	"os"
	"path/filepath"
	"testing"
)

func loadString(t *testing.T, s string) *Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadJSON(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLoadDoesNotInheritDefaultNetworkRules(t *testing.T) {
	c := loadString(t, `{"networks":[{"name":"Mine","address":"a.example","port":1,"pass_all_tg":[],"pass_all_pc":null}]}`)
	n := c.Networks[0]
	if len(n.TGRewrites)+len(n.PCRewrites)+len(n.TypeRewrites)+len(n.SrcRewrites)+len(n.PassAllTG)+len(n.PassAllPC) != 0 || n.Password != "" || n.Location {
		t.Fatalf("settings leaked in from the default network: %+v", n)
	}
}

// Files saved by older versions rely on the first network defaulting to pass-all.
func TestOldFileKeepsPassAllOnFirstNetworkOnly(t *testing.T) {
	c := loadString(t, `{"networks":[{"name":"BM"},{"name":"TGIF"}]}`)
	if n := c.Networks[0]; len(n.PassAllTG) != 2 || len(n.PassAllPC) != 2 {
		t.Errorf("first network lost pass-all: %v %v", n.PassAllTG, n.PassAllPC)
	}
	if n := c.Networks[1]; len(n.PassAllTG)+len(n.PassAllPC) != 0 {
		t.Errorf("second network gained pass-all: %v %v", n.PassAllTG, n.PassAllPC)
	}
}

func TestPassAllOffSurvivesReload(t *testing.T) {
	c := DefaultConfig()
	c.Networks[0].PassAllTG, c.Networks[0].PassAllPC = SlotList{}, nil
	p := filepath.Join(t.TempDir(), "c.json")
	if err := SaveJSON(p, c); err != nil {
		t.Fatal(err)
	}
	got, err := LoadJSON(p)
	if err != nil {
		t.Fatal(err)
	}
	if n := got.Networks[0]; len(n.PassAllTG)+len(n.PassAllPC) != 0 {
		t.Errorf("pass-all came back on: %v %v", n.PassAllTG, n.PassAllPC)
	}
}

func TestLoadNetworksAbsentOrEmpty(t *testing.T) {
	if n := len(loadString(t, `{}`).Networks); n != 1 {
		t.Errorf("absent networks: got %d, want the default one", n)
	}
	for _, s := range []string{`{"networks":[]}`, `{"networks":null}`} {
		if n := len(loadString(t, s).Networks); n != 0 {
			t.Errorf("%s: got %d networks, want 0", s, n)
		}
	}
}

func TestSetupAPIsOpenByDefault(t *testing.T) {
	c := DefaultConfig()
	if c.WiFi.APPassword != "" {
		t.Fatalf("default setup AP has password %q", c.WiFi.APPassword)
	}
	p := filepath.Join(t.TempDir(), "c.json")
	if err := SaveJSON(p, c); err != nil {
		t.Fatal(err)
	}
	got, err := LoadJSON(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.WiFi.APPassword != "" {
		t.Errorf("open AP came back with password %q", got.WiFi.APPassword)
	}
	if got := loadString(t, `{"wifi":{"ap_password":"my-password"}}`).WiFi.APPassword; got != "my-password" {
		t.Errorf("chosen password lost: %q", got)
	}
}

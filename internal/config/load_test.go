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
	c := loadString(t, `{"networks":[{"name":"Mine","address":"a.example","port":1}]}`)
	n := c.Networks[0]
	if len(n.TGRewrites)+len(n.PCRewrites)+len(n.TypeRewrites)+len(n.SrcRewrites)+len(n.PassAllTG)+len(n.PassAllPC) != 0 || n.Password != "" || n.Location {
		t.Fatalf("settings leaked in from the default network: %+v", n)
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

func TestOpenSetupAPSurvivesReload(t *testing.T) {
	c := DefaultConfig()
	c.WiFi.APPassword = ""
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
	if loadString(t, `{}`).WiFi.APPassword == "" {
		t.Error("a config without AP settings must keep the default password")
	}
}

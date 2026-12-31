package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBeacon(t *testing.T) {
	c := DefaultConfig()
	if c.Normalize(); c.Beacon.Enable || c.Beacon.Minutes != 10 {
		t.Errorf("default %+v, want off and 10 minutes", c.Beacon)
	}
	p := filepath.Join(t.TempDir(), "mmdvmhost")
	if err := os.WriteFile(p, []byte("[CW Id]\nEnable=1\nTime=15\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ImportWPSD(p, "")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Beacon.Enable || c.Beacon.Minutes != 15 {
		t.Errorf("imported %+v", c.Beacon)
	}
}

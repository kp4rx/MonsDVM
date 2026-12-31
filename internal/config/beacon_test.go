package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBeacon(t *testing.T) {
	c := DefaultConfig()
	if c.Normalize(); c.Beacon.Enable {
		t.Errorf("default %+v, want off", c.Beacon)
	}
	p := filepath.Join(t.TempDir(), "mmdvmhost")
	if err := os.WriteFile(p, []byte("[CW Id]\nEnable=1\nTime=15\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ImportWPSD(p, "")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Beacon.Enable || c.Beacon.Minutes != nil {
		t.Errorf("imported %+v", c.Beacon)
	}
}

// Files of version 0.11 have an interval. They still load, also the strict way, and
// the interval is gone when they are saved again.
func TestOldBeaconInterval(t *testing.T) {
	p := filepath.Join(t.TempDir(), "monsdvm.json")
	if err := os.WriteFile(p, []byte(`{"beacon":{"enable":true,"minutes":15}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadJSON(p)
	if err != nil || !c.Beacon.Enable {
		t.Fatalf("%v, %+v", err, c)
	}
	raw, err := json.Marshal(c)
	if err != nil || !strings.Contains(string(raw), `"beacon":{"enable":true}`) {
		t.Errorf("%v: %s", err, raw)
	}
}

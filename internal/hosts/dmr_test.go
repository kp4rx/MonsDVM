package hosts

import (
	"context"
	"testing"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

func TestDMRServers(t *testing.T) {
	m := New("", "test", testConfig(""))
	r, ok := m.Find(mode.KindBM, "3102")
	if !ok || r.Host != "3102.master.brandmeister.network" || r.Port != 62031 || r.Country != "US" {
		t.Fatalf("%+v", r)
	}
	for _, k := range []mode.Kind{mode.KindTGIF, mode.KindFreeDMR, mode.KindSystemX} {
		for _, r := range m.List(k) {
			if !validHost(r.Host) || r.Port != 62031 {
				t.Errorf("%s: %+v", k, r)
			}
		}
		if len(m.List(k)) == 0 {
			t.Errorf("%s: empty", k)
		}
	}

	// A download replaces the built-in list: closed servers disappear.
	c := newConsole(t)
	c.set("bm", mode.KindBM, 30)
	m.Configure(testConfig(c.URL))
	if err := m.Refresh(context.Background(), mode.KindBM); err != nil {
		t.Fatal(err)
	}
	if _, old := m.Find(mode.KindBM, "3102"); old || len(m.List(mode.KindBM)) != 30 {
		t.Errorf("%d entries, old one kept: %v", len(m.List(mode.KindBM)), old)
	}
}

func TestWanted(t *testing.T) {
	cfg := config.DefaultConfig()
	if l := Wanted(cfg); len(l) != 0 {
		t.Error("nothing is in use:", l)
	}
	cfg.DMR.Enable = true
	cfg.Networks = []config.NetworkConfig{{Address: "3102.master.brandmeister.network", Enabled: true}, {Address: "tgif.network"},
		{Address: "dmr.freestar.network", Enabled: true}, {Address: "usa.freestar.network", Enabled: true}, {Address: "192.0.2.1", Enabled: true}}
	cfg.Modes.M17.Enable = true
	if l := Wanted(cfg); len(l) != 3 || l[0] != mode.KindM17 || l[1] != mode.KindBM || l[2] != mode.KindSystemX {
		t.Error(l)
	}
	cfg.DMR.Enable = false
	if l := Wanted(cfg); len(l) != 1 {
		t.Error(l)
	}
}

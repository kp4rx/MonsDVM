package tglist

import (
	"testing"

	"monsdvm/internal/config"
)

func TestParseFormats(t *testing.T) {
	bm := Parse([]byte(`{"91":"World-wide","3100":"USA Nationwide"}`))
	if bm[91] != "World-wide" || bm[3100] != "USA Nationwide" {
		t.Fatalf("unexpected BM parse: %+v", bm)
	}

	tgif := Parse([]byte(`[{"id":"101","name":"Tac-101"},{"id":47265,"name":"Texas Nexus"}]`))
	if tgif[101] != "Tac-101" || tgif[47265] != "Texas Nexus" {
		t.Fatalf("unexpected TGIF parse: %+v", tgif)
	}

	freedmr := Parse([]byte(`{"results":[{"tgid":91,"callsign":"Worldwide"},{"tgid":9517,"callsign":"M17 Module C"}]}`))
	if freedmr[91] != "Worldwide" || freedmr[9517] != "M17 Module C" {
		t.Fatalf("unexpected FreeDMR parse: %+v", freedmr)
	}

	csv := Parse([]byte("TG Number,TG Name\n31665,TGIF Main\n"))
	if csv[31665] != "TGIF Main" {
		t.Fatalf("unexpected CSV parse: %+v", csv)
	}
}

func TestResolveWithRewrites(t *testing.T) {
	nets := []config.NetworkConfig{
		{
			Name:      "BM_3102_United_States",
			Enabled:   true,
			Address:   "3102.master.brandmeister.network",
			PassAllTG: []uint8{1, 2},
		},
		{
			Name:    "TGIF_Network",
			Enabled: true,
			Address: "tgif.network",
			TGRewrites: []config.RewriteRule{
				{FromSlot: 2, FromID: 5000001, ToSlot: 2, ToID: 1, Range: 999999},
			},
		},
	}

	mgr := NewManager(nets)
	mgr.SetNetworkMap("BM_3102_United_States", map[uint32]string{
		3100: "USA Nationwide",
		91:   "World-wide",
	})
	mgr.SetNetworkMap("TGIF_Network", map[uint32]string{
		47265: "Texas Nexus",
		777:   "Lucky 777",
	})

	// Net call from TGIF with prefix 5 rewrite applied
	if got := mgr.Resolve("TGIF_Network", 2, 5047265); got != "Texas Nexus" {
		t.Fatalf("expected Texas Nexus for TGIF 5047265, got %q", got)
	}
	// RF call (no network tag yet) with prefix 5 -> resolves via TGIF rewrite
	if got := mgr.Resolve("", 2, 5000777); got != "Lucky 777" {
		t.Fatalf("expected Lucky 777 for RF 5000777, got %q", got)
	}
	// RF call without prefix -> resolves via BM PassAllTG
	if got := mgr.Resolve("", 2, 3100); got != "USA Nationwide" {
		t.Fatalf("expected USA Nationwide for RF 3100, got %q", got)
	}
	// Special TG fallback
	if got := mgr.Resolve("", 2, 9990); got != "Parrot" {
		t.Fatalf("expected Parrot for 9990, got %q", got)
	}
	// Native TG resolution for Networks panel
	if got := mgr.ResolveNative("TGIF_Network", 47265); got != "Texas Nexus" {
		t.Fatalf("expected Texas Nexus native, got %q", got)
	}
}

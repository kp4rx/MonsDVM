package config

// NetworkPreset is a starting point for a new DMR network.
type NetworkPreset struct {
	ID      string        `json:"id"`
	Label   string        `json:"label"`
	Network NetworkConfig `json:"network"`
}

// NetworkPresets lists the networks offered by the web UI. The dialing prefixes
// follow the convention WPSD users know: none for BrandMeister, 5 for TGIF,
// 8 for FreeDMR, 4 for SystemX and 9 for anything else. A prefixed talkgroup is
// the prefix digit followed by the talkgroup padded to six digits.
func NetworkPresets() []NetworkPreset {
	bm := DefaultConfig().Networks[0]
	bm.Address, bm.Password = "", ""

	tgif := prefixedNetwork("TGIF_Network", 5, true)
	tgif.Address = "tgif.network"

	freeDMR := prefixedNetwork("FreeDMR", 8, true)
	addShortcuts(&freeDMR, 8)
	systemX := prefixedNetwork("SystemX", 4, true)
	addShortcuts(&systemX, 4)

	other := prefixedNetwork("Other", 9, false)
	other.TGRewrites = append([]RewriteRule{{FromSlot: 2, FromID: 11, ToSlot: 2, ToID: 9, Range: 1}}, other.TGRewrites...)

	return []NetworkPreset{
		{"brandmeister", "BrandMeister", bm},
		{"tgif", "TGIF", tgif},
		{"freedmr", "FreeDMR", freeDMR},
		{"systemx", "SystemX", systemX},
		{"other", "Other network", other},
	}
}

func prefixedNetwork(name string, digit uint32, parrot bool) NetworkConfig {
	const span = 999999
	base := digit * 1000000
	n := NetworkConfig{Name: name, Port: 62031}
	for slot := uint8(1); slot <= 2; slot++ {
		rule := func(from, to, count uint32) RewriteRule {
			return RewriteRule{FromSlot: slot, FromID: from, ToSlot: slot, ToID: to, Range: count}
		}
		n.TGRewrites = append(n.TGRewrites, rule(base+1, 1, span))
		if parrot {
			// Specific rules come first: the first match wins.
			n.PCRewrites = append([]RewriteRule{rule(base+9990, 9990, 1)}, n.PCRewrites...)
			n.TypeRewrites = append(n.TypeRewrites, rule(base+9990, 9990, 1))
			n.SrcRewrites = append([]RewriteRule{rule(9990, base+9990, 1)}, n.SrcRewrites...)
		}
		// WPSD leaves private calls to TGIF limited to its parrot.
		if name != "TGIF_Network" {
			n.PCRewrites = append(n.PCRewrites, rule(base+1, 1, span))
		}
		n.SrcRewrites = append(n.SrcRewrites, rule(1, base+1, span))
	}
	return n
}

// addShortcuts maps TG <digit> to the network's local TG 9, and private calls to
// <digit>4000-<digit>5000 to its reflector controls.
func addShortcuts(n *NetworkConfig, digit uint32) {
	n.TGRewrites = append([]RewriteRule{{FromSlot: 2, FromID: digit, ToSlot: 2, ToID: 9, Range: 1}}, n.TGRewrites...)
	n.PCRewrites = append([]RewriteRule{{FromSlot: 2, FromID: digit*10000 + 4000, ToSlot: 2, ToID: 4000, Range: 1001}}, n.PCRewrites...)
}

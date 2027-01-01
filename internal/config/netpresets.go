package config

// NetworkPreset is a starting point for a new DMR network.
type NetworkPreset struct {
	ID      string        `json:"id"`
	Label   string        `json:"label"`
	Prefix  uint32        `json:"prefix"` // the digit to dial in front of a talkgroup, 0 for none
	Network NetworkConfig `json:"network"`
}

// NetworkPresets lists the networks offered by the web UI. The dialing prefixes
// follow the convention WPSD users know: none for BrandMeister, 5 for TGIF,
// 8 for FreeDMR, 4 for SystemX and 9 for anything else. A prefixed talkgroup is
// the prefix digit followed by the talkgroup padded to six digits.
func NetworkPresets() []NetworkPreset {
	var out []NetworkPreset
	for _, k := range networkKinds {
		out = append(out, k.preset(k.prefix))
	}
	return out
}

// MaxNetworkPrefix is the highest prefix: a talkgroup on the air has 24 bits.
const MaxNetworkPrefix = 9

// NetworkPresetsWith lists the same networks with the rules for another prefix, 0 for none.
func NetworkPresetsWith(prefix uint32) []NetworkPreset {
	var out []NetworkPreset
	for _, k := range networkKinds {
		out = append(out, k.preset(prefix))
	}
	return out
}

type networkKind struct {
	id, label, name, address string
	prefix                   uint32 // the usual one
	parrot                   bool   // echoes on 9990
}

var networkKinds = []networkKind{
	{"brandmeister", "BrandMeister", "BrandMeister", "", 0, true},
	{"tgif", "TGIF", "TGIF_Network", "tgif.network", 5, true},
	{"freedmr", "FreeDMR", "FreeDMR", "", 8, true},
	{"systemx", "SystemX", "SystemX", "", 4, true},
	{"other", "Other network", "Other", "", 9, false},
}

func (k networkKind) preset(prefix uint32) NetworkPreset {
	var n NetworkConfig
	switch {
	case prefix == 0 && k.id == "brandmeister":
		n = DefaultConfig().Networks[0]
		n.Password = ""
	case prefix == 0:
		n = NetworkConfig{Port: 62031, PassAllTG: []uint8{1, 2}, PassAllPC: []uint8{1, 2}}
		if k.parrot {
			n.TypeRewrites = []RewriteRule{{FromSlot: 1, FromID: 9990, ToSlot: 1, ToID: 9990, Range: 1}, {FromSlot: 2, FromID: 9990, ToSlot: 2, ToID: 9990, Range: 1}}
		}
	default:
		n = prefixedNetwork(k.name, prefix, k.parrot)
		switch {
		case k.id == "tgif":
		case prefix == 9: // TG 9 and 94000 to 95000 belong to BrandMeister
			if k.prefix == 9 {
				n.TGRewrites = append([]RewriteRule{{FromSlot: 2, FromID: 11, ToSlot: 2, ToID: 9, Range: 1}}, n.TGRewrites...)
			}
		default:
			addShortcuts(&n, prefix)
		}
		n.Location = k.id == "brandmeister"
	}
	n.Name, n.Address = k.name, k.address
	return NetworkPreset{k.id, k.label, prefix, n}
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

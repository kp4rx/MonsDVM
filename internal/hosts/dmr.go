package hosts

import (
	"strings"

	"monsdvm/internal/mode"
)

const dmrPort = 62031

// DMRKind tells from a server's address which DMR network it belongs to, "" if
// it is not a known one.
func DMRKind(host string) mode.Kind {
	host = strings.ToLower(strings.TrimSpace(host))
	for kind, domains := range map[mode.Kind][]string{
		mode.KindBM:      {"brandmeister.network"},
		mode.KindTGIF:    {"tgif.network"},
		mode.KindFreeDMR: {"freedmr.link", "freedmr.uk"},
		mode.KindSystemX: {"freestar.network"},
	} {
		for _, d := range domains {
			if host == d || strings.HasSuffix(host, "."+d) {
				return kind
			}
		}
	}
	for kind, list := range dmrServers() {
		for _, r := range list {
			if r.Host == host {
				return kind
			}
		}
	}
	return ""
}

// dmrServers are the servers of the DMR networks without a list to download. The
// console has the same ones (internal/lists/parse.go there) and can add to them.
//   - SystemX: https://freestar.network/systemx-dmr/, read on 2026-12-30.
//   - FreeDMR publishes only this one, https://www.freedmr.uk/index.php/mmdvm-hotspot/.
func dmrServers() map[mode.Kind][]mode.Reflector {
	out := map[mode.Kind][]mode.Reflector{}
	add := func(k mode.Kind, name, country, host string) {
		out[k] = append(out[k], mode.Reflector{ID: name, Name: name, Country: country, Host: host, Port: dmrPort})
	}
	add(mode.KindTGIF, "TGIF", "", "tgif.network")
	add(mode.KindFreeDMR, "FreeDMR hotspot server", "", "hotspot.uk.freedmr.link")
	add(mode.KindSystemX, "FreeSTAR", "GB", "dmr.freestar.network")
	add(mode.KindSystemX, "Apollo", "GB", "apollo.dmr.uk.pe")
	add(mode.KindSystemX, "CQ-UK", "GB", "dmr.cq-uk.uk")
	add(mode.KindSystemX, "United States", "US", "usa.freestar.network")
	add(mode.KindSystemX, "California", "US", "california.freestar.network")
	add(mode.KindSystemX, "Ohio", "US", "digital.irn.radio")
	add(mode.KindSystemX, "Europe", "DE", "europe.freestar.network")
	add(mode.KindSystemX, "Greece", "GR", "gr.freestar.network")
	add(mode.KindSystemX, "Mexico", "MX", "mx.freestar.network")
	add(mode.KindSystemX, "New Zealand", "NZ", "nzdmr.freestar.network")
	add(mode.KindSystemX, "Spain", "ES", "es.freestar.network")
	return out
}

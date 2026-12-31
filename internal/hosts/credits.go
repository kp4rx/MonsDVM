package hosts

import (
	"slices"

	"monsdvm/internal/mode"
)

// Credit names where lists come from. DVRef's license asks for it, so a page that
// shows the lists must show it too.
type Credit struct {
	Text    string `json:"text"`
	URL     string `json:"url"`
	License string `json:"license,omitempty"`
}

var (
	creditDVRef = Credit{"Reflector data provided by DVRef — https://dvref.com/ (shortened by MonsDVM)", "https://dvref.com/", "CC-BY-4.0"}
	creditFCS   = Credit{"FCS rooms from YSFClients by Jonathan Naylor G4KLX, made by xreflector.net", "https://github.com/g4klx/YSFClients", "GPL-2.0"}
	creditXLX   = Credit{"D-Star reflectors from the XLX registry", "http://xlxapi.rlx.lu/", ""}
	creditDStar = Credit{"D-Star host names from DStarGateway", "https://github.com/F4FXL/DStarGateway", ""}
	creditBM    = Credit{"Servers of BrandMeister", "https://brandmeister.network/", ""}
)

// Credits returns the sources of some lists, each once.
func Credits(kinds []mode.Kind) []Credit {
	out := []Credit{}
	for _, k := range kinds {
		var of []Credit
		switch k {
		case mode.KindYSF, mode.KindP25, mode.KindNXDN, mode.KindM17:
			of = []Credit{creditDVRef}
		case mode.KindFCS:
			of = []Credit{creditFCS}
		case mode.KindREF:
			of = []Credit{creditDStar}
		case mode.KindXLX, mode.KindXRF, mode.KindDCS:
			of = []Credit{creditXLX, creditDStar}
		case mode.KindBM:
			of = []Credit{creditBM}
		}
		for _, c := range of {
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

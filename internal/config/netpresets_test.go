package config

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// Rules WPSD writes to /etc/dmrgateway for these networks.
const wpsdRules = `[DMR Network 1]
Name=tgif
PCRewrite1=1,5009990,1,9990,1
PCRewrite2=2,5009990,2,9990,1
TypeRewrite1=1,5009990,1,9990
TypeRewrite2=2,5009990,2,9990
TGRewrite1=1,5000001,1,1,999999
TGRewrite2=2,5000001,2,1,999999
SrcRewrite1=1,9990,1,5009990,1
SrcRewrite2=2,9990,2,5009990,1
SrcRewrite3=1,1,1,5000001,999999
SrcRewrite4=2,1,2,5000001,999999
[DMR Network 2]
Name=freedmr
TGRewrite0=2,8,2,9,1
TGRewrite1=1,8000001,1,1,999999
TGRewrite2=2,8000001,2,1,999999
PCRewrite0=2,84000,2,4000,1001
PCRewrite1=1,8009990,1,9990,1
PCRewrite2=2,8009990,2,9990,1
PCRewrite3=1,8000001,1,1,999999
PCRewrite4=2,8000001,2,1,999999
TypeRewrite1=1,8009990,1,9990
TypeRewrite2=2,8009990,2,9990
SrcRewrite1=1,9990,1,8009990,1
SrcRewrite2=2,9990,2,8009990,1
SrcRewrite3=1,1,1,8000001,999999
SrcRewrite4=2,1,2,8000001,999999
[DMR Network 3]
Name=systemx
TGRewrite0=2,4,2,9,1
TGRewrite1=1,4000001,1,1,999999
TGRewrite2=2,4000001,2,1,999999
PCRewrite0=2,44000,2,4000,1001
PCRewrite1=1,4009990,1,9990,1
PCRewrite2=2,4009990,2,9990,1
PCRewrite3=1,4000001,1,1,999999
PCRewrite4=2,4000001,2,1,999999
TypeRewrite1=1,4009990,1,9990
TypeRewrite2=2,4009990,2,9990
SrcRewrite1=1,9990,1,4009990,1
SrcRewrite2=2,9990,2,4009990,1
SrcRewrite3=1,1,1,4000001,999999
SrcRewrite4=2,1,2,4000001,999999
[DMR Network 4]
Name=other
TGRewrite0=2,11,2,9,1
TGRewrite1=1,9000001,1,1,999999
TGRewrite2=2,9000001,2,1,999999
PCRewrite1=1,9000001,1,1,999999
PCRewrite2=2,9000001,2,1,999999
SrcRewrite1=1,1,1,9000001,999999
SrcRewrite2=2,1,2,9000001,999999
[DMR Network 5]
Name=brandmeister
TGRewrite0=2,9,2,9,1
PCRewrite0=2,94000,2,4000,1001
TypeRewrite0=2,9990,2,9990
SrcRewrite0=2,4000,2,9,1001
PassAllPC0=1
PassAllTG0=1
PassAllPC1=2
PassAllTG1=2
`

// Order between slots does not matter; order within a slot does (first match wins).
func perSlot(rules []RewriteRule) []RewriteRule {
	out := append([]RewriteRule{}, rules...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].FromSlot < out[j].FromSlot })
	return out
}

func TestNetworkPresetsMatchWPSDRules(t *testing.T) {
	want := &Config{}
	ini := filepath.Join(t.TempDir(), "dmrgateway")
	if err := os.WriteFile(ini, []byte(wpsdRules), 0o600); err != nil {
		t.Fatal(err)
	}
	sections, err := parseINI(ini)
	if err != nil {
		t.Fatal(err)
	}
	applyDMRGatewayINI(want, sections)
	byName := map[string]NetworkConfig{}
	for _, n := range want.Networks {
		byName[n.Name] = n
	}
	for _, p := range NetworkPresets() {
		w, ok := byName[p.ID]
		if !ok {
			t.Errorf("no reference rules for %s", p.ID)
			continue
		}
		g := p.Network
		for kind, pair := range map[string][2][]RewriteRule{
			"tg": {g.TGRewrites, w.TGRewrites}, "pc": {g.PCRewrites, w.PCRewrites},
			"type": {g.TypeRewrites, w.TypeRewrites}, "src": {g.SrcRewrites, w.SrcRewrites},
		} {
			if a, b := perSlot(pair[0]), perSlot(pair[1]); !reflect.DeepEqual(a, b) {
				t.Errorf("%s %s rules\n got %v\nwant %v", p.ID, kind, a, b)
			}
		}
		if len(g.PassAllTG) != len(w.PassAllTG) || len(g.PassAllPC) != len(w.PassAllPC) {
			t.Errorf("%s pass-all differs", p.ID)
		}
		if g.Password != "" || g.Enabled {
			t.Errorf("%s preset must start disabled and without a password", p.ID)
		}
	}
}

func TestNetworkPresetsWithUsualPrefix(t *testing.T) {
	for i, p := range NetworkPresets() {
		if w := NetworkPresetsWith(p.Prefix)[i]; !reflect.DeepEqual(p, w) {
			t.Errorf("%s differs:\n%+v\n%+v", p.ID, p, w)
		}
	}
}

package hosts

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"monsdvm/internal/mode"
)

func TestDMRServers(t *testing.T) {
	m := New("", "test", testConfig())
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
		if len(m.List(k)) == 0 || m.Refresh(context.Background(), k) != nil {
			t.Errorf("%s: empty or not refreshable", k)
		}
	}

	// A download replaces the built-in list: closed servers disappear.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "[")
		for i := range 30 {
			fmt.Fprintf(w, `{"id":%d,"country":"US","address":"192.0.2.1"},`, 4000+i)
		}
		fmt.Fprint(w, `{"id":5,"country":"XX","address":"x"}]`)
	}))
	defer srv.Close()
	m.sourceOf(mode.KindBM).url = srv.URL
	if err := m.Refresh(context.Background(), mode.KindBM); err != nil {
		t.Fatal(err)
	}
	if _, old := m.Find(mode.KindBM, "3102"); old || len(m.List(mode.KindBM)) != 30 {
		t.Errorf("%d entries, old one kept: %v", len(m.List(mode.KindBM)), old)
	}
}

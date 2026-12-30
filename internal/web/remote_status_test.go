package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"monsdvm/internal/model"
)

type statusMock struct {
	*mockBackend
	st   model.FullStatus
	logs []model.LogEntry
}

func (s *statusMock) Status() model.FullStatus { return s.st }
func (s *statusMock) RecentLogs(n int) []model.LogEntry {
	return s.logs[max(0, len(s.logs)-n):]
}

// Whoever talks must not show up on a remote console.
func TestRemoteStatusNamesNobody(t *testing.T) {
	now := time.Now()
	person := func(e model.LastHeardEntry) model.LastHeardEntry {
		e.SrcID, e.SrcCallsign, e.SrcName, e.SrcPlace, e.TalkerAlias, e.SrcCountry = 7654321, "SECRET1", "SECRET2", "SECRET3", "SECRET4", "SECRET5"
		return e
	}
	slot := func(e model.LastHeardEntry) model.SlotActivity {
		e = person(e)
		return model.SlotActivity{Slot: e.Slot, Active: true, Mode: e.Mode, Direction: e.Direction, Network: e.Network, FLCO: e.FLCO, DstID: e.DstID, DstName: e.DstName, DstText: e.DstText,
			SrcID: e.SrcID, SrcCallsign: e.SrcCallsign, SrcName: e.SrcName, SrcPlace: e.SrcPlace, TalkerAlias: e.TalkerAlias, SrcCountry: e.SrcCountry, BER: 1.5, RSSI: -80, StartedAt: now.Add(-3 * time.Second)}
	}
	last := person(model.LastHeardEntry{Slot: 1, Direction: model.DirNet, Network: "BrandMeister", FLCO: "Group", DstID: 3100, DstName: "USA", Timestamp: now.Add(-70 * time.Second), DurationSec: 10})
	rf := person(model.LastHeardEntry{Slot: 1, Direction: model.DirRF, FLCO: "Private", DstID: 7654322, Timestamp: now.Add(-1000 * time.Second), BERPercent: 0.4, RSSIdBm: -71})
	b := &statusMock{mockBackend: newMockBackend()}
	h := NewServer(b, ":0").RemoteHandler()
	get := func() (string, []remoteSlot) {
		t.Helper()
		body := remoteDo(h, "GET", "/api/status", "").Body.String()
		for _, bad := range []string{"SECRET", "765432", "last_heard", "src_", "alias"} {
			if strings.Contains(body, bad) {
				t.Errorf("%q in %s", bad, body)
			}
		}
		var st struct{ Slots []remoteSlot }
		if err := json.Unmarshal([]byte(body), &st); err != nil || len(st.Slots) != 2 {
			t.Fatal(err, body)
		}
		return body, st.Slots
	}

	b.st.LastHeard = []model.LastHeardEntry{last, rf}
	b.st.Recent[0] = model.RecentCalls{Last: &last, LastRF: &rf}
	_, s := get()
	if x := s[0]; x.Active || x.Mode != "DMR" || x.Direction != "NET" || x.Network != "BrandMeister" || x.Target != "TG 3100" || x.TargetName != "USA" || x.AgeSec < 59 || x.AgeSec > 62 ||
		x.Signal == nil || x.Signal.BER != 0.4 || x.Signal.RSSIdBm != -71 || x.Signal.AgeSec < 999 {
		t.Errorf("idle: %+v", x)
	}
	if x := s[1]; x != (remoteSlot{Slot: 2}) {
		t.Errorf("without a call: %+v", x)
	}

	b.st.Slots[0] = slot(rf)
	if _, s = get(); s[0].Target != "Private call" || !s[0].Active || s[0].Signal.BER != 1.5 || s[0].Signal.AgeSec != 0 || s[0].AgeSec < 3 {
		t.Errorf("private: %+v", s[0])
	}
	for _, m := range []struct {
		mode, text, want string
		id               uint32
	}{{"P25", "", "TG 10200", 10200}, {"NXDN", "", "TG 65000", 65000}, {"D-Star", "SECRET6", "", 0}, {"M17", "SECRET6", "", 0}, {"YSF", "SECRET6", "", 0}, {"POCSAG", "", "", 7654321}} {
		b.st.Slots[1] = slot(model.LastHeardEntry{Slot: 2, Mode: m.mode, Direction: model.DirNet, Network: "REF001 C", FLCO: "Group", DstID: m.id, DstText: m.text})
		if _, s = get(); s[1].Target != m.want || s[1].Mode != m.mode || s[1].Network != "REF001 C" {
			t.Errorf("%s: %+v", m.mode, s[1])
		}
	}

	// The hotspot's own page still has everything.
	if body := authedGet(NewServer(b, ":0"), "/api/status"); !strings.Contains(body, "SECRET1") || !strings.Contains(body, "last_heard") {
		t.Error("the local status lost the callers")
	}
}

func TestRemoteLogsLeaveOutCalls(t *testing.T) {
	b := &statusMock{mockBackend: newMockBackend()}
	b.logs = []model.LogEntry{{Level: "INFO", Message: "a"}, {Level: "WARN", Message: "b"}, {Level: "RF", Message: "SECRET"}, {Level: "NET", Message: "SECRET"}, {Level: "NET", Message: "SECRET"}}
	s := NewServer(b, ":0")
	body := remoteDo(s.RemoteHandler(), "GET", "/api/logs?limit=2", "").Body.String()
	if strings.Contains(body, "SECRET") || !strings.Contains(body, `"a"`) || !strings.Contains(body, `"b"`) {
		t.Error(body)
	}
	if body := authedGet(s, "/api/logs"); !strings.Contains(body, "SECRET") {
		t.Error("the local log lost the calls")
	}
}

func authedGet(s *Server, path string) string {
	rec := httptest.NewRecorder()
	authed(s).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Body.String()
}

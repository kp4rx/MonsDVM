package web

import (
	"strings"
	"time"

	"monsdvm/internal/model"
)

// remoteStatus is the answer of GET /api/status for remote consoles. It says what
// the radio does, but never who talks: no callsigns, IDs or names of callers, also
// not as the destination of a private call.
type remoteStatus struct {
	System   model.SystemStatus    `json:"system"`
	Modem    model.ModemStatus     `json:"modem"`
	Slots    []remoteSlot          `json:"slots"`
	Networks []model.NetworkStatus `json:"networks"`
	Modes    []model.ModeStatus    `json:"modes,omitempty"`
}

// remoteSlot is the running call of a timeslot or, while it is idle, the last one.
// Without any call yet it has only the slot number.
type remoteSlot struct {
	Slot       uint8               `json:"slot"`
	Active     bool                `json:"active"`
	Mode       string              `json:"mode,omitempty"`
	Direction  model.CallDirection `json:"direction,omitempty"`
	Network    string              `json:"network,omitempty"`
	Target     string              `json:"target,omitempty"` // "TG 91", "Private call" or nothing
	TargetName string              `json:"target_name,omitempty"`
	AgeSec     float64             `json:"age_sec,omitempty"` // since the call began or, if idle, ended
	Signal     *remoteSignal       `json:"signal,omitempty"`  // of the last call from a radio
}

type remoteSignal struct {
	BER     float64 `json:"ber"`
	RSSIdBm int     `json:"rssi_dbm,omitempty"` // 0 if the firmware does not send it
	AgeSec  float64 `json:"age_sec"`            // since the call ended, 0 during the call
}

func newRemoteStatus(st model.FullStatus) remoteStatus {
	out := remoteStatus{System: st.System, Modem: st.Modem, Networks: st.Networks, Modes: st.Modes, Slots: make([]remoteSlot, len(st.Slots))}
	if out.Networks == nil {
		out.Networks = []model.NetworkStatus{}
	}
	since := func(t time.Time) float64 { return float64(int(max(0, time.Since(t).Seconds())*10)) / 10 }
	for i, s := range st.Slots {
		r := remoteSlot{Slot: uint8(i + 1)}
		past := st.Recent[i]
		if s.Active {
			r.Active, r.Mode, r.Direction, r.Network = true, s.Mode, s.Direction, s.Network
			r.Target, r.TargetName = remoteTarget(s.Mode, s.FLCO, s.Target(), s.DstName)
			r.AgeSec = since(s.StartedAt)
		} else if e := past.Last; e != nil {
			r.Mode, r.Direction, r.Network = e.Mode, e.Direction, e.Network
			r.Target, r.TargetName = remoteTarget(e.Mode, e.FLCO, e.Target(), e.DstName)
			r.AgeSec = since(e.Ended())
		}
		if r.Direction != "" && r.Mode == "" {
			r.Mode = "DMR"
		}
		if s.Active && s.Direction == model.DirRF {
			r.Signal = &remoteSignal{BER: s.BER, RSSIdBm: s.RSSI}
		} else if e := past.LastRF; e != nil {
			r.Signal = &remoteSignal{BER: e.BERPercent, RSSIdBm: e.RSSIdBm, AgeSec: since(e.Ended())}
		}
		out.Slots[i] = r
	}
	return out
}

// remoteTarget names a talkgroup. In the modes without talkgroup numbers the
// destination can be a person's callsign, and in POCSAG it is somebody's pager.
func remoteTarget(mode, flco string, id uint32, name string) (string, string) {
	switch {
	case !strings.EqualFold(flco, model.FLCOGroup.String()):
		return "Private call", ""
	case id != 0 && (mode == "" || mode == "P25" || mode == "NXDN"):
		return model.LastHeardEntry{Mode: mode, FLCO: flco, DstID: id}.TargetLabel(), name
	}
	return "", ""
}

// remoteLogs leaves out the lines about calls, which name who was talking.
func remoteLogs(logs []model.LogEntry, limit int) []model.LogEntry {
	out := make([]model.LogEntry, 0, min(limit, len(logs)))
	for _, l := range logs {
		if l.Level != string(model.DirRF) && l.Level != string(model.DirNet) {
			out = append(out, l)
		}
	}
	return out[max(0, len(out)-limit):]
}

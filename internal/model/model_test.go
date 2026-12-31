package model

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestLastTalkerIsShownForAMoment(t *testing.T) {
	now := time.Now()
	call := LastHeardEntry{ID: 1, Slot: 1, SrcCallsign: "N0CALL", Timestamp: now.Add(-time.Hour), DurationSec: 5, EndedAt: now}
	for after, want := range map[time.Duration]bool{0: true, LastTalkerShown - 1: true, LastTalkerShown: false, time.Hour: false} {
		if got := LastOnSlot([]LastHeardEntry{call}, 1, now.Add(after)) != nil; got != want {
			t.Errorf("%v after the end: shown = %v", after, got)
		}
	}
	if LastOnSlot([]LastHeardEntry{call}, 2, now) != nil {
		t.Error("shown on the other timeslot")
	}
	running := LastHeardEntry{ID: 2, Slot: 1, Active: true}
	if e := LastOnSlot([]LastHeardEntry{running, call}, 1, now); e == nil || e.ID != 1 {
		t.Errorf("got %+v", e)
	}
	// An older call must not come back when the newest one has disappeared.
	old, newer := call, call
	old.ID, newer.EndedAt = 3, now.Add(-time.Minute)
	if e := LastOnSlot([]LastHeardEntry{newer, old}, 1, now); e != nil {
		t.Errorf("got %+v", e)
	}
	// Without the time of the end, it is worked out.
	call.EndedAt, call.Timestamp = time.Time{}, now.Add(-10*time.Second)
	if got := call.ShownFor(now); got != 10*time.Second {
		t.Errorf("shown for %v", got)
	}
}

func TestLastTalkerInJSON(t *testing.T) {
	text := func(e LastHeardEntry) string {
		raw, err := json.Marshal([]LastHeardEntry{e})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	e := LastHeardEntry{ID: 7, SrcCallsign: "N0CALL", EndedAt: time.Now()}
	s := text(e)
	var back []struct {
		ID      uint64  `json:"id"`
		ShowSec float64 `json:"show_sec"`
	}
	if err := json.Unmarshal([]byte(s), &back); err != nil || back[0].ID != 7 || back[0].ShowSec < 14 || back[0].ShowSec > 15 {
		t.Errorf("%v: %s", err, s)
	}
	e.EndedAt = time.Now().Add(-LastTalkerShown)
	if s := text(e); strings.Contains(s, "show_sec") {
		t.Errorf("an old call: %s", s)
	}
	e.EndedAt, e.Active = time.Now(), true
	if s := text(e); strings.Contains(s, "show_sec") {
		t.Errorf("a running call: %s", s)
	}
}

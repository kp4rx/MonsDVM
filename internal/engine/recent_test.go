package engine

import (
	"testing"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

func TestRecentCalls(t *testing.T) {
	e := New(config.DefaultConfig(), Options{})
	e.noteCall(model.LastHeardEntry{Slot: 1, Direction: model.DirRF, DstID: 9, BERPercent: 2})
	for range 100 { // more than the list of last callers holds
		e.noteCall(model.LastHeardEntry{Slot: 1, Direction: model.DirNet, DstID: 91})
	}
	e.noteCall(model.LastHeardEntry{Slot: 7})
	r := e.Status().Recent
	if r[0].Last == nil || r[0].Last.DstID != 91 || r[0].LastRF == nil || r[0].LastRF.BERPercent != 2 || r[1].Last != nil {
		t.Errorf("%+v", r)
	}
}

package engine

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/dmrid"
	"monsdvm/internal/mode"
	"monsdvm/internal/model"
)

const (
	maxHeard = 50
	maxPages = 20
	// firstCallID keeps the call IDs apart from those of the DMR controller.
	firstCallID = 1 << 40
)

// callLog turns the calls that the modes other than DMR report into what the
// displays show, and adds the talker's name and place.
type callLog struct {
	bus  *model.EventBus
	dmr  *dmrid.Lookup // DMR and P25 IDs, and callsigns
	nxdn *dmrid.Lookup
	in   chan mode.Call
	slot uint8 // the card that shows these calls

	mu     sync.Mutex
	cur    model.SlotActivity
	start  time.Time // of cur, as reported by the mode
	heard  []model.LastHeardEntry
	pages  []model.Page
	nextID uint64
}

func newCallLog(bus *model.EventBus, dmr, nxdn *dmrid.Lookup, slot uint8) *callLog {
	return &callLog{bus: bus, dmr: dmr, nxdn: nxdn, slot: slot, in: make(chan mode.Call, 256), nextID: firstCallID}
}

// report is called from the radio loop and returns at once.
func (l *callLog) report(c mode.Call) {
	select {
	case l.in <- c:
	default: // only if the program has hung for minutes
	}
}

func (l *callLog) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-l.in:
			l.add(c)
		}
	}
}

// callsign returns the callsign of a P25 or NXDN ID, "" if unknown.
func (l *callLog) callsign(kind mode.ID, id uint32) string {
	cs, _, _ := l.lookup(kind).Find(id)
	return cs
}

func (l *callLog) lookup(kind mode.ID) *dmrid.Lookup {
	if kind == mode.NXDN {
		return l.nxdn
	}
	return l.dmr
}

func (l *callLog) add(c mode.Call) {
	l.mu.Lock()
	defer l.mu.Unlock()
	same := l.cur.Mode == c.Mode.String() && l.start.Equal(c.Started) && !l.start.IsZero()

	s := model.SlotActivity{
		Mode: c.Mode.String(), Slot: l.slot, Active: c.Active, Direction: model.DirNet,
		SrcID: c.SrcID, SrcCallsign: strings.TrimSpace(c.Callsign), DstID: c.DstID, DstText: strings.TrimSpace(c.Dst),
		FLCO: "Group", Network: c.Network, TalkerAlias: strings.TrimSpace(c.Text),
		BER: c.BER, Loss: c.Loss, RSSI: c.RSSI, StartedAt: c.Started, DurationSec: c.Seconds,
	}
	if c.FromRF {
		s.Direction = model.DirRF
	}
	if c.Private {
		s.FLCO = "Private"
	}

	if c.Mode == mode.POCSAG {
		// The text is for the logged-in user only: the cards are public.
		s.TalkerAlias = ""
		if !c.Active {
			l.pages = append([]model.Page{{Time: time.Now(), RIC: c.DstID, Text: c.Text}}, l.pages...)
			l.pages = l.pages[:min(len(l.pages), maxPages)]
		}
		l.cur, l.start = s, c.Started
		l.bus.Publish(model.Event{Type: "slot", Data: s})
		return
	}

	if same && l.cur.SrcID == s.SrcID && (s.SrcCallsign == "" || s.SrcCallsign == l.cur.SrcCallsign) {
		s.SrcCallsign, s.SrcName = l.cur.SrcCallsign, l.cur.SrcName
		s.SrcCountry, s.SrcPlace = l.cur.SrcCountry, l.cur.SrcPlace
	} else {
		l.nameTalker(c.Mode, &s)
	}
	l.cur, l.start = s, c.Started
	l.bus.Publish(model.Event{Type: "slot", Data: s})

	if !same {
		l.nextID++
		l.heard = append([]model.LastHeardEntry{{ID: l.nextID, Timestamp: c.Started}}, l.heard...)
		l.heard = l.heard[:min(len(l.heard), maxHeard)]
	}
	e := &l.heard[0]
	*e = model.LastHeardEntry{
		ID: e.ID, Timestamp: e.Timestamp, Mode: s.Mode, Slot: s.Slot, Direction: s.Direction,
		SrcID: s.SrcID, SrcCallsign: s.SrcCallsign, SrcName: s.SrcName, SrcCountry: s.SrcCountry, SrcPlace: s.SrcPlace,
		DstID: s.DstID, DstText: s.DstText, FLCO: s.FLCO, Network: s.Network, TalkerAlias: s.TalkerAlias,
		DurationSec: s.DurationSec, LossPercent: s.Loss, BERPercent: s.BER, RSSIdBm: s.RSSI, Active: s.Active,
	}
	if !s.Active {
		e.EndedAt = time.Now()
	}
	if !same || !s.Active {
		l.bus.Publish(model.Event{Type: "last_heard", Data: *e})
	}
}

// nameTalker looks up who is talking, by ID or by callsign.
func (l *callLog) nameTalker(kind mode.ID, s *model.SlotActivity) {
	ids, id := l.lookup(kind), s.SrcID
	if id == 0 {
		ids = l.dmr
		if id, _ = ids.ByCallsign(s.SrcCallsign); id == 0 {
			return
		}
	}
	cs, name, country, ok := ids.FindDetailed(id)
	if !ok {
		return
	}
	if s.SrcCallsign == "" {
		s.SrcCallsign = cs
	}
	s.SrcName, s.SrcCountry, s.SrcPlace = name, country, ids.Place(id)
}

// apply adds these calls to the status of the DMR controller.
func (l *callLog) apply(slots *[2]model.SlotActivity, heard []model.LastHeardEntry) []model.LastHeardEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cur.Active {
		s := l.cur
		s.DurationSec = max(s.DurationSec, time.Since(s.StartedAt).Seconds())
		slots[l.slot-1] = s
	}
	if len(l.heard) == 0 {
		return heard
	}
	heard = append(append([]model.LastHeardEntry(nil), heard...), l.heard...)
	sort.SliceStable(heard, func(i, j int) bool { return heard[i].Timestamp.After(heard[j].Timestamp) })
	return heard[:min(len(heard), maxHeard)]
}

func (l *callLog) sentPages() []model.Page {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]model.Page{}, l.pages...)
}

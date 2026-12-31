package model

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
)

// FLCO represents the DMR Full Link Control Opcode (Group vs Unit/Private call).
type FLCO uint8

const (
	FLCOGroup       FLCO = 0x00
	FLCOUserUser    FLCO = 0x03
	FLCOTalkerAlias FLCO = 0x04 // 0x04..0x07
	FLCOGPSInfo     FLCO = 0x08
)

func (f FLCO) String() string {
	switch f {
	case FLCOGroup:
		return "Group"
	case FLCOUserUser:
		return "Private"
	default:
		return "Other"
	}
}

// DataType represents the DMR slot data type (matches MMDVMHost DT_* constants).
type DataType uint8

const (
	DTPIHeader         DataType = 0x00
	DTVoiceLCHeader    DataType = 0x01
	DTTerminatorWithLC DataType = 0x02
	DTCSBK             DataType = 0x03
	DTDataHeader       DataType = 0x06
	DTRate12Data       DataType = 0x07
	DTRate34Data       DataType = 0x08
	DTIdle             DataType = 0x09
	DTRate1Data        DataType = 0x0A
	DTVoiceSync        DataType = 0x10
	DTVoice            DataType = 0x11
)

// DMRFrame is the canonical 33-byte DMR frame exchanged between the DMR RF
// controller and the DMR multi-network gateway (mirrors MMDVMHost CDMRData).
type DMRFrame struct {
	SlotNo      uint8     // 1 or 2
	SrcID       uint32    // 24-bit DMR source ID
	DstID       uint32    // 24-bit DMR destination ID (TG or Private ID)
	FLCO        FLCO      // FLCOGroup or FLCOUserUser
	DataType    DataType  // DTVoiceLCHeader, DTVoiceSync, DTVoice, DTTerminatorWithLC, etc.
	N           uint8     // Voice burst sequence 0..5 (A..F)
	SeqNo       uint8     // Network packet sequence number 0..255
	StreamID    uint32    // 32-bit call stream identifier
	BER         uint8     // Bit errors count in frame
	RSSI        uint8     // Raw RSSI value
	Data        [33]byte  // 33-byte DMR burst payload
	NetworkName string    // Originating or destination network name (optional)
	Timestamp   time.Time // Receipt time
}

// CallDirection indicates whether traffic originated from RF or Network.
type CallDirection string

const (
	DirRF  CallDirection = "RF"
	DirNet CallDirection = "NET"
)

// SlotActivity describes the current live state of a DMR timeslot (1 or 2).
type SlotActivity struct {
	Mode        string        `json:"mode,omitempty"` // "" for DMR; other modes use any slot
	Slot        uint8         `json:"slot"`
	Active      bool          `json:"active"`
	Direction   CallDirection `json:"direction,omitempty"`
	SrcID       uint32        `json:"src_id,omitempty"`
	SrcCallsign string        `json:"src_callsign,omitempty"`
	SrcName     string        `json:"src_name,omitempty"`
	SrcCountry  string        `json:"src_country,omitempty"`
	SrcPlace    string        `json:"src_place,omitempty"` // where the ID is registered
	DstID       uint32        `json:"dst_id,omitempty"`
	DstShown    uint32        `json:"dst_shown,omitempty"` // DstID without its dialing prefix, if that is hidden
	DstName     string        `json:"dst_name,omitempty"`
	DstText     string        `json:"dst_text,omitempty"` // the destination in modes without numbers
	FLCO        string        `json:"flco,omitempty"`
	Network     string        `json:"network,omitempty"`
	TalkerAlias string        `json:"talker_alias,omitempty"`
	BER         float64       `json:"ber"`
	Loss        float64       `json:"loss"`
	RSSI        int           `json:"rssi,omitempty"`
	StartedAt   time.Time     `json:"started_at,omitempty"`
	DurationSec float64       `json:"duration_sec"`
}

// LastHeardEntry records a completed or in-progress DMR transmission.
type LastHeardEntry struct {
	Mode        string        `json:"mode,omitempty"` // "" for DMR
	ID          uint64        `json:"id"`
	Timestamp   time.Time     `json:"timestamp"`
	Slot        uint8         `json:"slot"`
	Direction   CallDirection `json:"direction"`
	SrcID       uint32        `json:"src_id"`
	SrcCallsign string        `json:"src_callsign"`
	SrcName     string        `json:"src_name,omitempty"`
	SrcCountry  string        `json:"src_country,omitempty"`
	SrcPlace    string        `json:"src_place,omitempty"` // where the ID is registered
	DstID       uint32        `json:"dst_id"`
	DstShown    uint32        `json:"dst_shown,omitempty"` // DstID without its dialing prefix, if that is hidden
	DstName     string        `json:"dst_name,omitempty"`
	DstText     string        `json:"dst_text,omitempty"` // the destination in modes without numbers
	FLCO        string        `json:"flco"`
	Network     string        `json:"network"`
	TalkerAlias string        `json:"talker_alias,omitempty"`
	DurationSec float64       `json:"duration_sec"`
	LossPercent float64       `json:"loss_percent"`
	BERPercent  float64       `json:"ber_percent"`
	RSSIdBm     int           `json:"rssi_dbm,omitempty"`
	Active      bool          `json:"active"`
	EndedAt     time.Time     `json:"-"` // when the hotspot noticed the end
}

// LastTalkerShown is how long the card of an idle timeslot keeps showing its last
// talker. This is the only place that says so: web pages are told what is left of
// it (show_sec), and the monitor asks LastOnSlot.
const LastTalkerShown = 15 * time.Second

// ShownFor returns how much longer a card shows this call as its last talker, 0 if
// not at all. It counts on the clock that runs evenly while the Pi, which has no
// clock of its own, corrects its time.
func (e LastHeardEntry) ShownFor(now time.Time) time.Duration {
	if e.Active {
		return 0
	}
	return min(max(LastTalkerShown-now.Sub(e.Ended()), 0), LastTalkerShown)
}

// MarshalJSON adds show_sec, the seconds left of LastTalkerShown. It is a duration
// because the clock of the browser can differ from ours.
func (e LastHeardEntry) MarshalJSON() ([]byte, error) {
	type plain LastHeardEntry
	return json.Marshal(struct {
		plain
		ShowSec float64 `json:"show_sec,omitempty"`
	}{plain(e), math.Ceil(e.ShownFor(time.Now()).Seconds()*10) / 10})
}

// Target returns the destination number to display.
func (s SlotActivity) Target() uint32 { return target(s.DstShown, s.DstID) }

// Ended returns when a finished call ended.
func (e LastHeardEntry) Ended() time.Time {
	if !e.EndedAt.IsZero() {
		return e.EndedAt
	}
	return e.Timestamp.Add(time.Duration(e.DurationSec * float64(time.Second)))
}

// Target returns the destination number to display.
func (e LastHeardEntry) Target() uint32 { return target(e.DstShown, e.DstID) }

// TargetLabel returns the destination to display, such as "TG 91" or "CQCQCQ".
func (s SlotActivity) TargetLabel() string { return targetLabel(s.Mode, s.DstText, s.FLCO, s.Target()) }

// TargetLabel returns the destination to display, such as "TG 91" or "CQCQCQ".
func (e LastHeardEntry) TargetLabel() string {
	return targetLabel(e.Mode, e.DstText, e.FLCO, e.Target())
}

func targetLabel(mode, text, flco string, id uint32) string {
	switch {
	case text != "":
		return text
	case mode != "" && id == 0:
		return "—"
	case mode == "POCSAG":
		return fmt.Sprintf("RIC %d", id)
	case strings.EqualFold(flco, "Private") || strings.EqualFold(flco, "PC"):
		return fmt.Sprintf("PC %d", id)
	}
	return fmt.Sprintf("TG %d", id)
}

// Known reports whether the card has a talker to show.
func (s SlotActivity) Known() bool { return s.SrcID != 0 || s.SrcCallsign != "" }

func target(shown, id uint32) uint32 {
	if shown != 0 {
		return shown
	}
	return id
}

// LastOnSlot returns the last talker that the card of an idle timeslot shows now,
// or nil if the last call ended too long ago. The list is sorted newest first.
func LastOnSlot(heard []LastHeardEntry, slot uint8, now time.Time) *LastHeardEntry {
	for i := range heard {
		if heard[i].Slot == slot && !heard[i].Active {
			if heard[i].ShownFor(now) > 0 {
				return &heard[i]
			}
			return nil
		}
	}
	return nil
}

// ModemStatus describes the live hardware modem state.
type ModemStatus struct {
	Connected       bool   `json:"connected"`
	Port            string `json:"port"`
	ProtocolVersion uint8  `json:"protocol_version"`
	Firmware        string `json:"firmware"`
	Mode            string `json:"mode"`
	TX              bool   `json:"tx"`
	ADC             bool   `json:"adc_overflow"`
	RXOverflow      bool   `json:"rx_overflow"`
	TXOverflow      bool   `json:"tx_overflow"`
	Lockout         bool   `json:"lockout"`
	DMRSpace1       uint8  `json:"dmr_space_1"`
	DMRSpace2       uint8  `json:"dmr_space_2"`
	RXFreqHz        uint32 `json:"rx_freq_hz"`
	TXFreqHz        uint32 `json:"tx_freq_hz"`
	Duplex          bool   `json:"duplex"`
	Slot1           bool   `json:"slot1"`
	Slot2           bool   `json:"slot2"`
	ColorCode       uint8  `json:"color_code"`
}

// NetworkStatus describes a single upstream DMR Homebrew master connection.
type NetworkStatus struct {
	Name        string    `json:"name"`
	Address     string    `json:"address"`
	Port        int       `json:"port"`
	Enabled     bool      `json:"enabled"`
	State       string    `json:"state"` // "disconnected", "authenticating", "configuring", "connected"
	Connected   bool      `json:"connected"`
	RTTMs       float64   `json:"rtt_ms"`
	LastPing    time.Time `json:"last_ping,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	Slot1TG     uint32    `json:"slot1_tg,omitempty"`
	Slot1TGName string    `json:"slot1_tg_name,omitempty"`
	Slot2TG     uint32    `json:"slot2_tg,omitempty"`
	Slot2TGName string    `json:"slot2_tg_name,omitempty"`
	TXFrames    uint64    `json:"tx_frames"`
	RXFrames    uint64    `json:"rx_frames"`
}

// SystemStatus describes host hardware & OS telemetry (Pi Zero W / Alpine).
type SystemStatus struct {
	Hostname  string `json:"hostname"`
	Callsign  string `json:"callsign"`
	DMRId     uint32 `json:"dmr_id"`
	Profile   string `json:"profile"` // name of the active profile
	ProfileID string `json:"profile_id,omitempty"`
	Profiles  int    `json:"profiles"` // how many there are; displays name the active one only if there are others
	Version   string `json:"version"`
	// The modes that are turned on, DMR included.
	Modes []string `json:"modes,omitempty"`
	// Newer version that is available, "" if none.
	UpdateVersion string  `json:"update_version,omitempty"`
	IPAddress     string  `json:"ip_address"`
	Interface     string  `json:"interface"`
	CPUTempC      float64 `json:"cpu_temp_c"`
	MemUsedMB     float64 `json:"mem_used_mb"`
	MemTotalMB    float64 `json:"mem_total_mb"`
	ProcMemMB     float64 `json:"proc_mem_mb"`
	LoadAvg1      float64 `json:"load_avg_1"`
	UptimeSec     uint64  `json:"uptime_sec"`
	DMRIdCount    int     `json:"dmr_id_count"`
	DMRIdUpdated  string  `json:"dmr_id_updated,omitempty"` // when they were downloaded, RFC 3339
	TGCount       int     `json:"tg_count"`                 // talkgroup names
	TGUpdated     string  `json:"tg_updated,omitempty"`     // when they were downloaded, RFC 3339
	OLEDEnabled   bool    `json:"oled_enabled"`
	OLEDType      int     `json:"oled_type"`
	Screen        string  `json:"screen,omitempty"` // state of the monitor output
	FSMode        string  `json:"fs_mode,omitempty"`
	FSReadOnly    bool    `json:"fs_read_only"`
}

// FullStatus aggregates the complete live dashboard snapshot.
type FullStatus struct {
	System    SystemStatus     `json:"system"`
	Modem     ModemStatus      `json:"modem"`
	Slots     [2]SlotActivity  `json:"slots"`
	Networks  []NetworkStatus  `json:"networks"`
	LastHeard []LastHeardEntry `json:"last_heard"`
	Modes     []ModeStatus     `json:"modes,omitempty"` // enabled modes other than DMR
	Recent    [2]RecentCalls   `json:"-"`               // by timeslot
}

// RecentCalls are the last finished calls of a timeslot, nil if there was none.
// LastHeard may have lost them after many calls on the other timeslot.
type RecentCalls struct {
	Last, LastRF *LastHeardEntry
}

// ModeStatus is the state of a digital mode other than DMR.
type ModeStatus struct {
	Mode      string `json:"mode"`
	Key       string `json:"key"`              // its name in the settings, e.g. "ysf"
	Supported bool   `json:"supported"`        // by the modem's firmware
	Target    string `json:"target,omitempty"` // linked reflector
	Name      string `json:"name,omitempty"`
	Connected bool   `json:"connected"`
	Detail    string `json:"detail,omitempty"`
}

// Page is a pager message that was sent.
type Page struct {
	Time time.Time `json:"time"`
	RIC  uint32    `json:"ric"`
	Text string    `json:"text"`
}

// LogEntry represents a structured log line streamed to SSE clients and ring buffer.
type LogEntry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"` // INFO, WARN, ERROR, DEBUG; RF and NET are about calls and stay on the hotspot
	Source  string    `json:"source"`
	Message string    `json:"message"`
}

// Event is pushed over the internal pub/sub EventBus to Display, Web SSE, etc.
type Event struct {
	Type string `json:"type"` // "slot", "last_heard", "modem", "network", "log", "update"
	Data any    `json:"data"`
}

// EventBus is a lightweight non-blocking fan-out pub/sub bus.
type EventBus struct {
	mu          sync.RWMutex
	subscribers map[uint64]chan Event
	nextID      uint64
}

func NewEventBus() *EventBus {
	return &EventBus{
		subscribers: make(map[uint64]chan Event),
	}
}

func (b *EventBus) Subscribe(bufSize int) (uint64, <-chan Event) {
	if bufSize <= 0 {
		bufSize = 64
	}
	ch := make(chan Event, bufSize)
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	b.subscribers[id] = ch
	b.mu.Unlock()
	return id, ch
}

func (b *EventBus) Unsubscribe(id uint64) {
	b.mu.Lock()
	if ch, ok := b.subscribers[id]; ok {
		delete(b.subscribers, id)
		close(ch)
	}
	b.mu.Unlock()
}

func (b *EventBus) Publish(ev Event) {
	b.mu.RLock()
	for _, ch := range b.subscribers {
		select {
		case ch <- ev:
		default:
			// Drop if subscriber is slow so RF/network loops never block.
		}
	}
	b.mu.RUnlock()
}

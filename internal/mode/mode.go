// Package mode defines what the digital modes other than DMR have in common: how
// the engine runs a mode, and what a mode gets from the engine.
//
// Only one mode uses the modem at a time. The engine picks it like MMDVMHost:
// the first mode with something to receive or send takes the modem and keeps it
// until it has been quiet for the hang time.
package mode

import (
	"context"
	"time"

	"monsdvm/internal/config"
)

// ID is a mode, numbered as in the MMDVM protocol.
type ID uint8

const (
	Idle   ID = 0
	DStar  ID = 1
	DMR    ID = 2
	YSF    ID = 3
	P25    ID = 4
	NXDN   ID = 5
	POCSAG ID = 6
	M17    ID = 7
)

func (id ID) String() string {
	switch id {
	case Idle:
		return "Idle"
	case DStar:
		return "D-Star"
	case DMR:
		return "DMR"
	case YSF:
		return "YSF"
	case P25:
		return "P25"
	case NXDN:
		return "NXDN"
	case POCSAG:
		return "POCSAG"
	case M17:
		return "M17"
	}
	return "Unknown"
}

// The first byte of a frame exchanged with the modem, except for POCSAG.
const (
	TagHeader byte = 0x00
	TagData   byte = 0x01
	TagLost   byte = 0x02
	TagEOT    byte = 0x03
)

// Handler is one mode: its radio side and its link to the network.
//
// WriteModem, ReadModem, Enable and Clock are called from the 5 ms radio loop.
// They must return at once: no network or file access, no name lookups, no
// waiting for a lock that is held during any of those. All methods may be called
// at the same time from different goroutines.
type Handler interface {
	ID() ID

	// Start begins the network side in the background and returns at once. A
	// network that cannot be reached is retried, not reported as an error.
	Start(ctx context.Context) error
	// Stop unlinks, ends the background work and waits for it, for 2 s at most.
	Stop()

	// WriteModem takes a frame received by the modem: a tag, then the payload
	// exactly as the modem sent it, with the RSSI bytes at the end if there are
	// any. It returns true if the frame belongs to a valid transmission, which
	// makes this the current mode.
	WriteModem(frame []byte) bool
	// ReadModem returns the next frame to transmit, or nil. It is called only
	// when the modem has room and this mode may transmit.
	ReadModem() []byte
	// Enable is called with false when another mode takes the modem: drop what
	// is queued, end the current call and ignore the network until true.
	Enable(on bool)
	// Clock advances the timers.
	Clock(ms uint32)
	// Busy reports a transmission in progress, from the radio or the network.
	Busy() bool

	// Link connects to a reflector or talkgroup, "" to disconnect. It returns an
	// error if the target is unknown; the connection itself is made later.
	Link(target string) error
	// Status describes the connection.
	Status() Status
}

// Status is the state of a mode's network connection.
type Status struct {
	Target    string `json:"target"` // as given to Link, "" if not linked
	Name      string `json:"name,omitempty"`
	Connected bool   `json:"connected"`
	Detail    string `json:"detail,omitempty"` // e.g. why it is not connected
}

// Call describes a transmission. A mode reports it when it starts, when
// something about it becomes known, about once a second, and when it ends.
type Call struct {
	Mode    ID
	FromRF  bool
	Active  bool // false in the last report
	Started time.Time

	Callsign string // without padding; "" if only the ID is known
	SrcID    uint32 // P25, NXDN; 0 if unknown
	Text     string // short text sent along, e.g. the D-Star message

	Dst     string // what is called if it is not a number: "CQCQCQ", "ALL"
	DstID   uint32 // talkgroup of P25 and NXDN
	Private bool
	Network string // the reflector it comes from or goes to, "" if not linked

	Seconds float64
	BER     float64 // percent
	Loss    float64 // percent
	RSSI    int     // dBm, 0 if unknown
}

// Reflector is an entry of a host list.
type Reflector struct {
	ID          string `json:"id"` // what Link takes, e.g. "US-KCWIDE", "REF030", "10200"
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Country     string `json:"country,omitempty"`
	Host        string `json:"host"` // name or IP address
	Port        int    `json:"port"`
}

// Kind is a host list.
type Kind string

const (
	KindYSF  Kind = "ysf"
	KindFCS  Kind = "fcs"
	KindREF  Kind = "ref" // D-Star DPlus
	KindXRF  Kind = "xrf" // D-Star DExtra
	KindDCS  Kind = "dcs" // D-Star DCS
	KindXLX  Kind = "xlx" // D-Star through an XLX reflector
	KindP25  Kind = "p25"
	KindNXDN Kind = "nxdn"
	KindM17  Kind = "m17"

	// Servers of the DMR networks, for the network settings.
	KindBM      Kind = "bm"
	KindTGIF    Kind = "tgif"
	KindFreeDMR Kind = "freedmr"
	KindSystemX Kind = "systemx"
)

// Deps is what a mode gets from the engine. All functions are set, are safe for
// concurrent use, and Report and Logf return at once. Log lines that name a person
// (callsign, ID, pager) or quote a message have the level "RF" or "NET": those do not
// go to remote consoles.
type Deps struct {
	Config *config.Config // read only

	Report func(Call)
	Logf   func(level, format string, args ...any) // "DEBUG", "INFO", "WARN", "ERROR", "RF", "NET"
	RSSI   func(raw uint16) int                    // dBm

	// Find looks up a reflector by ID, ignoring case.
	Find func(kind Kind, id string) (Reflector, bool)
	// List returns all entries of a list, sorted by ID. Do not change it.
	List func(kind Kind) []Reflector
	// Callsign returns the callsign of a DMR, P25 or NXDN ID, "" if unknown. It
	// is quick, but not for use in the radio loop.
	Callsign func(kind ID, id uint32) string
}

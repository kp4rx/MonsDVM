package config

import (
	"errors"
	"fmt"
	"strings"
)

// What DefaultConfig fills in where a configuration says nothing. Nobody may transmit
// with it.
const (
	placeholderCall = "N0CALL"
	placeholderID   = 1234567
)

// FirstSetup returns the defaults for a hotspot that nobody has set up yet: without
// callsign, DMR ID, frequencies and networks.
func FirstSetup() *Config {
	c := DefaultConfig()
	c.General.Callsign, c.General.ID, c.DMR.ID = "", 0, 0
	c.Info.RXFrequency, c.Info.TXFrequency = 0, 0
	c.Networks = []NetworkConfig{}
	return c
}

// SetupNeeded reports whether callsign, DMR ID or frequency are missing. The hotspot must
// not transmit or connect to anything until then. Without DMR, no DMR ID is needed.
func (c *Config) SetupNeeded() bool {
	return strings.TrimSpace(c.General.Callsign) == "" || c.DMR.Enable && c.General.ID == 0 && c.DMR.ID == 0 ||
		c.Info.RXFrequency == 0 || c.Info.TXFrequency == 0
}

// Placeholders reports whether callsign or DMR ID are only the examples of DefaultConfig.
func (c *Config) Placeholders() bool {
	return strings.EqualFold(strings.TrimSpace(c.General.Callsign), placeholderCall) || c.DMR.Enable && c.General.ID == placeholderID
}

// Station is what the first setup asks for.
type Station struct {
	Callsign    string `json:"callsign"`
	DMRID       uint32 `json:"dmr_id"`
	HotspotID   uint32 `json:"hotspot_id,omitempty"` // 0 is the DMR ID
	RXFrequency uint32 `json:"rx_frequency"`         // of the hotspot, Hz
	TXFrequency uint32 `json:"tx_frequency"`
	ColorCode   uint8  `json:"color_code"`
}

// Check makes the callsign uppercase and explains in plain words what is wrong.
func (s *Station) Check(duplex bool) error {
	s.Callsign = strings.ToUpper(strings.TrimSpace(s.Callsign))
	if s.DMRID > 99_999_999 && s.HotspotID == 0 { // the hotspot's ID typed as the DMR ID
		s.DMRID, s.HotspotID = s.DMRID/100, s.DMRID
	}
	if s.HotspotID == s.DMRID {
		s.HotspotID = 0
	}
	letters, digits := 0, 0
	for _, r := range s.Callsign {
		switch {
		case r >= 'A' && r <= 'Z':
			letters++
		case r >= '0' && r <= '9':
			digits++
		default:
			return errors.New("the callsign can only have letters and digits")
		}
	}
	switch {
	case s.Callsign == placeholderCall || letters == 0 || digits == 0 || len(s.Callsign) < 3 || len(s.Callsign) > 8:
		return errors.New("enter your own callsign")
	case s.DMRID == placeholderID || s.DMRID < 100_000 || s.DMRID > 9_999_999: // repeaters have six digits
		return errors.New("enter your DMR ID, which has 7 digits")
	// The networks let a person have several hotspots with two digits more.
	case s.HotspotID != 0 && (s.DMRID < 1_000_000 || s.HotspotID/100 != s.DMRID || s.HotspotID%100 == 0):
		return errors.New("the hotspot ID must be your DMR ID followed by two digits from 01 to 99")
	case s.ColorCode > 15:
		return errors.New("the color code must be between 0 and 15")
	}
	if !duplex {
		s.TXFrequency = s.RXFrequency
	}
	for _, f := range []uint32{s.RXFrequency, s.TXFrequency} {
		if err := checkFrequency(f); err != nil {
			return err
		}
	}
	if duplex && s.RXFrequency == s.TXFrequency {
		return errors.New("a duplex hotspot needs two different frequencies")
	}
	return nil
}

func checkFrequency(hz uint32) error {
	mhz := func(f uint32) string { return fmt.Sprintf("%.4f", float64(f)/1e6) }
	switch {
	case hz == 0:
		return errors.New("enter the frequency in MHz, for example 433.4500")
	// The modem boards refuse these, and every other one outside of their bands.
	case hz >= 145_800_000 && hz <= 146_000_000, hz >= 435_000_000 && hz <= 438_000_000:
		return fmt.Errorf("%s MHz is reserved for amateur radio satellites; choose another frequency", mhz(hz))
	case hz >= 144_000_000 && hz <= 148_000_000, hz >= 219_000_000 && hz <= 225_000_000,
		hz >= 420_000_000 && hz <= 450_000_000, hz >= 842_000_000 && hz <= 950_000_000:
		return nil
	}
	return fmt.Errorf("the modem cannot use %s MHz", mhz(hz))
}

// Apply writes the station into a configuration, for all its networks.
func (s Station) Apply(c *Config) {
	c.General.Callsign = s.Callsign
	id := s.HotspotID
	if id == 0 {
		id = s.DMRID
	}
	c.General.ID, c.DMR.ID = s.DMRID, id
	for i := range c.Networks {
		c.Networks[i].ID = id
	}
	c.Info.RXFrequency, c.Info.TXFrequency = s.RXFrequency, s.TXFrequency
	c.DMR.ColorCode = s.ColorCode
}

// ForImage returns the configuration of a distributed SD card image. It must not say
// anything about a person, a place or a network.
func ForImage() *Config {
	c := FirstSetup()
	c.Web.ListenAddr = ":80"
	// While nobody uses the setup Wi-Fi, look for the saved networks from time to time: a
	// router can be slower than the hotspot after a power cut.
	c.WiFi.APRetryIntervalSec = 600
	return c
}

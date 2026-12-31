package config

import (
	"strings"
	"testing"
)

func TestSetupNeeded(t *testing.T) {
	ready := DefaultConfig()
	ready.General.Callsign, ready.General.ID, ready.DMR.ID = "T3ST", 1000001, 1000001
	for name, c := range map[string]struct {
		change func(*Config)
		needed bool
	}{
		"complete":       {func(*Config) {}, false},
		"no callsign":    {func(c *Config) { c.General.Callsign = " " }, true},
		"no DMR ID":      {func(c *Config) { c.General.ID, c.DMR.ID = 0, 0 }, true},
		"no DMR, no ID":  {func(c *Config) { c.General.ID, c.DMR.ID, c.DMR.Enable = 0, 0, false }, false},
		"no frequencies": {func(c *Config) { c.Info.RXFrequency, c.Info.TXFrequency = 0, 0 }, true},
		"no transmit":    {func(c *Config) { c.Info.TXFrequency = 0 }, true},
	} {
		cfg := *ready
		c.change(&cfg)
		cfg.Normalize()
		if cfg.SetupNeeded() != c.needed {
			t.Errorf("%s: needed = %v", name, !c.needed)
		}
	}
	first := FirstSetup()
	first.Normalize()
	if !first.SetupNeeded() || first.Placeholders() {
		t.Error("a new hotspot must ask for its station data")
	}
	if !DefaultConfig().Placeholders() || ready.Placeholders() {
		t.Error("the examples are not recognized")
	}
}

func TestStationCheck(t *testing.T) {
	good := Station{Callsign: " t3st ", DMRID: 1000001, RXFrequency: 439_450_000, TXFrequency: 434_450_000, ColorCode: 1}
	s := good
	if err := s.Check(true); err != nil || s.Callsign != "T3ST" {
		t.Fatalf("%v %+v", err, s)
	}
	for name, c := range map[string]struct {
		change func(*Station)
		duplex bool
		want   string
	}{
		"example callsign":   {func(s *Station) { s.Callsign = "n0call" }, true, "own callsign"},
		"no callsign":        {func(s *Station) { s.Callsign = "" }, true, "own callsign"},
		"markup":             {func(s *Station) { s.Callsign = "T3<b>" }, true, "letters and digits"},
		"no ID":              {func(s *Station) { s.DMRID = 0 }, true, "DMR ID"},
		"ID with 8 digits":   {func(s *Station) { s.DMRID = 10000011 }, true, "DMR ID"},
		"ID with 9 digits":   {func(s *Station) { s.DMRID = 100000101 }, true, ""},
		"satellites":         {func(s *Station) { s.TXFrequency = 436_000_000 }, true, "satellites"},
		"satellites, 2 m":    {func(s *Station) { s.RXFrequency = 145_900_000 }, false, "satellites"},
		"no frequency":       {func(s *Station) { s.RXFrequency = 0 }, true, "433.4500"},
		"broadcast":          {func(s *Station) { s.RXFrequency = 100_000_000 }, true, "cannot use 100.0000"},
		"same frequency":     {func(s *Station) { s.TXFrequency = s.RXFrequency }, true, "two different"},
		"simplex needs one":  {func(s *Station) { s.TXFrequency = 0 }, false, ""},
		"color code too big": {func(s *Station) { s.ColorCode = 16 }, true, "color code"},
	} {
		s := good
		c.change(&s)
		err := s.Check(c.duplex)
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if err == nil && !c.duplex && s.TXFrequency != s.RXFrequency {
			t.Errorf("%s: simplex with two frequencies", name)
		}
	}
}

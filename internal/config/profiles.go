package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The active profile is the main configuration file. The others are complete
// configuration files in the folder "profiles" next to it, named after their ID.

const (
	MaxProfiles       = 20
	maxProfileNameLen = 24
	maxProfileIDLen   = 32
)

// ProfilePath returns the file of a profile that is not active. The ID must be valid.
func ProfilePath(configPath, id string) string {
	return filepath.Join(filepath.Dir(configPath), "profiles", id+".json")
}

// ValidProfileID reports whether id is safe to use as a file name.
func ValidProfileID(id string) bool {
	if id == "" || len(id) > maxProfileIDLen {
		return false
	}
	for _, c := range id {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// ProfileID makes an ID out of a name, e.g. "field-day" for "Field day". It is
// empty if the name has no usable characters.
func ProfileID(name string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(name) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
		} else if s := b.String(); s != "" && !strings.HasSuffix(s, "-") {
			b.WriteByte('-')
		}
		if b.Len() == maxProfileIDLen {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// CheckProfileName returns the name without surrounding spaces.
func CheckProfileName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n == 0 {
		return "", errors.New("enter a name for the profile")
	} else if n > maxProfileNameLen {
		return "", fmt.Errorf("the name of a profile can have up to %d characters", maxProfileNameLen)
	}
	if !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", errors.New("the name of a profile can only have printable characters")
	}
	return name, nil
}

// normalize repairs what someone may have typed into the file.
func (p *ProfileInfo) normalize() {
	if !ValidProfileID(p.ID) {
		if p.ID = ProfileID(p.ID); p.ID == "" {
			p.ID = BasicProfileID
		}
	}
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, p.Name))
	if r := []rune(name); len(r) > maxProfileNameLen {
		name = strings.TrimSpace(string(r[:maxProfileNameLen]))
	}
	if name == "" {
		name = basicProfileName
		if p.ID != BasicProfileID {
			name = p.ID[:min(len(p.ID), maxProfileNameLen)]
		}
	}
	p.Name = name
}

// NewProfile returns a configuration with the station, radio, hardware and
// display settings of basic, no networks and only the modes of a new hotspot.
func NewProfile(basic *Config, p ProfileInfo) *Config {
	c := DefaultConfig()
	c.Profile = p
	c.General, c.Info, c.Modem, c.DMR = basic.General, basic.Info, basic.Modem, basic.DMR
	c.OLED, c.Screen, c.Web, c.Log = basic.OLED, basic.Screen, basic.Web, basic.Log
	c.Networks = []NetworkConfig{}
	KeepDevice(c, basic)
	c.Normalize()
	return c
}

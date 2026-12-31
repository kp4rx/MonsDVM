package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // the hotspot has no list of time zones of its own
)

// UpdateConfig controls software updates (docs/updates.md).
type UpdateConfig struct {
	Auto     bool   `json:"auto"` // install an announced release at Day and Time
	Day      string `json:"day"`  // "daily" or "monday" to "sunday"
	Time     string `json:"time"` // "HH:MM" in TimeZone
	TimeZone string `json:"time_zone"`
	WaitIdle bool   `json:"wait_idle"` // until nobody talks on either timeslot
	Server   string `json:"server"`    // "" for DefaultUpdateServer

	// The first 0.9 had a switch for regular checks. Its files must still load, also
	// in the Advanced editor, which refuses unknown settings.
	OldCheck *bool `json:"check,omitempty"`
}

// Address returns the server to use, "" for none.
func (u UpdateConfig) Address() string {
	if u.Server != "" {
		return u.Server
	}
	return strings.TrimRight(DefaultUpdateServer, "/")
}

// UpdateDays are the values of UpdateConfig.Day; the weekdays are at the index of time.Weekday.
var UpdateDays = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "daily"}

func checkDay(s string) error {
	if !slices.Contains(UpdateDays, s) {
		return errors.New(`the day of updates must be "daily" or "monday" to "sunday"`)
	}
	return nil
}

func checkTime(s string) error {
	if t, err := time.Parse("15:04", s); err != nil || t.Format("15:04") != s {
		return errors.New("the time of updates must look like 04:00")
	}
	return nil
}

func checkZone(s string) error {
	if _, err := time.LoadLocation(s); err != nil || s == "" || s == "Local" {
		return fmt.Errorf("unknown time zone %q", s)
	}
	return nil
}

// Validate reports the first setting that cannot be used.
func (u UpdateConfig) Validate() error {
	if err := errors.Join(checkDay(u.Day), checkTime(u.Time), checkZone(u.TimeZone)); err != nil {
		return err
	}
	if u.Server != "" {
		return CheckUpdateServer(u.Server)
	}
	return nil
}

// CheckUpdateServer accepts https, and http only for this computer itself.
func CheckUpdateServer(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !UpdateURLAllowed(u) {
		return errors.New("the update server must look like https://host")
	}
	return nil
}

// UpdateURLAllowed also applies to redirects.
func UpdateURLAllowed(u *url.URL) bool {
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}

// normalize replaces what cannot be used by the default. A wrong server stays:
// using another one than the owner wanted would be a surprise.
func (u *UpdateConfig) normalize() {
	def := DefaultConfig().Update
	u.OldCheck = nil
	u.Day = strings.ToLower(strings.TrimSpace(u.Day))
	if checkDay(u.Day) != nil {
		u.Day = def.Day
	}
	u.Time = strings.TrimSpace(u.Time)
	if t, err := time.Parse("15:04", u.Time); err != nil {
		u.Time = def.Time
	} else {
		u.Time = t.Format("15:04") // "4:00"
	}
	u.TimeZone = strings.TrimSpace(u.TimeZone)
	if checkZone(u.TimeZone) != nil {
		u.TimeZone = def.TimeZone
	}
	u.Server = strings.TrimRight(strings.TrimSpace(u.Server), "/")
}

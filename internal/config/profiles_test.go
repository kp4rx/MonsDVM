package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileIDs(t *testing.T) {
	for name, want := range map[string]string{
		"Field day": "field-day", "  Home / 2 m!  ": "home-2-m", "Köln": "k-ln", "山田": "", "../../etc/passwd": "etc-passwd",
		strings.Repeat("ab ", 20): "ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab",
	} {
		if got := ProfileID(name); got != want {
			t.Errorf("ProfileID(%q) = %q, want %q", name, got, want)
		}
	}
	for _, id := range []string{"", "..", "a/b", "a.b", "A", "é", "a b", `a\b`, "a\x00", strings.Repeat("a", 33)} {
		if ValidProfileID(id) {
			t.Errorf("%q is accepted", id)
		}
	}
}

func TestProfileNames(t *testing.T) {
	if n, err := CheckProfileName("  Feld in Köln  "); err != nil || n != "Feld in Köln" {
		t.Errorf("got %q, %v", n, err)
	}
	for _, n := range []string{"", "   ", "a\nb", "a\x00", "\xff", strings.Repeat("x", 25)} {
		if _, err := CheckProfileName(n); err == nil {
			t.Errorf("%q is accepted", n)
		}
	}
	if _, err := CheckProfileName(strings.Repeat("ö", 24)); err != nil {
		t.Error(err)
	}
}

func TestProfileInfoIsRepaired(t *testing.T) {
	for in, want := range map[ProfileInfo]ProfileInfo{
		{}: {"basic", "Default"}, {ID: "../x"}: {"x", "x"}, {ID: "/", Name: "Hi\n"}: {"basic", "Hi"},
		{ID: "a", Name: strings.Repeat("y", 40)}: {"a", strings.Repeat("y", 24)},
	} {
		if in.normalize(); in != want {
			t.Errorf("got %+v, want %+v", in, want)
		}
	}
}

func TestNewProfileTakesBasics(t *testing.T) {
	b := DefaultConfig()
	b.General.Callsign, b.General.ID, b.Info.RXFrequency, b.DMR.ColorCode = "W1AW", 3101234, 433_000_000, 7
	b.Modem.RXOffset, b.OLED.Type, b.Screen.Theme, b.Web.BrandMeisterKey, b.Log.Level = -300, 6, "light", "key", "warn"
	b.Modes.YSF.Enable, b.Modes.POCSAG.AuthKey = true, "secret"
	b.Normalize()
	c := NewProfile(b, ProfileInfo{ID: "x", Name: "X"})
	if c.General != b.General || c.Info != b.Info || c.Modem != b.Modem || c.DMR != b.DMR || c.OLED != b.OLED ||
		c.Screen != b.Screen || c.Web != b.Web || c.Log != b.Log || c.Profile.ID != "x" {
		t.Errorf("basic settings not taken over: %+v", c)
	}
	if c.Networks == nil || len(c.Networks) != 0 || c.Modes.Any() || c.Modes.POCSAG.AuthKey != "" {
		t.Errorf("networks or modes taken over: %+v %+v", c.Networks, c.Modes)
	}
	path := filepath.Join(t.TempDir(), "p.json")
	if err := SaveJSON(path, c); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadJSON(path); err != nil || len(got.Networks) != 0 || got.Networks == nil {
		t.Errorf("networks after loading: %+v, %v", got.Networks, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
}

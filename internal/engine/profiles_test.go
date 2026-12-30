package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"monsdvm/internal/config"
	"monsdvm/internal/web"
)

func profileEngine(t *testing.T) *Engine {
	t.Helper()
	e := newTestEngine(t, Options{MockModem: true, ConfigPath: filepath.Join(t.TempDir(), "monsdvm.json")})
	e.cfg.General.Callsign = "W1AW"
	e.cfg.Networks = []config.NetworkConfig{{Name: "Club", Address: "192.0.2.1", Password: "net-secret"}}
	e.cfg.Web.Password, e.cfg.Web.BrandMeisterKey, e.cfg.Remote.Key = "web-secret", "bm-secret", "000102030405060708090a0b0c0d0e0f"
	e.cfg.Normalize()
	if err := config.SaveJSON(e.opts.ConfigPath, e.cfg); err != nil {
		t.Fatal(err)
	}
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantStatus(t *testing.T, what string, err error, status int) {
	t.Helper()
	var se *web.StatusError
	if !errors.As(err, &se) || se.Status != status {
		t.Errorf("%s: %v, want status %d", what, err, status)
	}
}

func onDisk(t *testing.T, path string) *config.Config {
	t.Helper()
	c, err := config.LoadJSON(path)
	must(t, err)
	return c
}

func names(e *Engine) string {
	var out []string
	for _, p := range e.Profiles() {
		out = append(out, p.Name)
	}
	return strings.Join(out, ",")
}

func TestProfileRoundTrip(t *testing.T) {
	e := profileEngine(t)
	path := e.opts.ConfigPath
	p, err := e.CreateProfile("  Field day ", "")
	must(t, err)
	if p != (config.ProfileInfo{ID: "field-day", Name: "Field day"}) {
		t.Fatalf("created %+v", p)
	}
	file := config.ProfilePath(path, p.ID)
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file: %v, %v", fi, err)
	}
	if c := onDisk(t, file); c.General.Callsign != "W1AW" || len(c.Networks) != 0 || c.Web.BrandMeisterKey != "bm-secret" {
		t.Errorf("new profile: %+v", c)
	}
	if e.activeProfile().ID != "basic" {
		t.Error("creating a profile switched to it")
	}

	// The login changes after the profile was made, and must not change back.
	cfg := e.Config()
	cfg.Web.Password, cfg.Telemetry.Enable, cfg.Remote.Enable, cfg.WiFi.APSSID = "new-login", false, true, "MyAP"
	must(t, e.SaveConfig(cfg))
	must(t, e.ActivateProfile("field-day"))
	waitFor(t, "modem", connected(e))
	st := e.Status().System
	if st.Profile != "Field day" || st.ProfileID != "field-day" {
		t.Errorf("status: %+v", st)
	}
	for _, c := range []*config.Config{e.Config(), onDisk(t, path)} {
		if c.Profile != p || len(c.Networks) != 0 || c.Web.Password != "new-login" || c.Telemetry.Enable || !c.Remote.Enable ||
			c.Remote.Key != "000102030405060708090a0b0c0d0e0f" || c.WiFi.APSSID != "MyAP" {
			t.Errorf("after the switch: %+v", c)
		}
	}

	cfg = e.Config()
	cfg.DMR.ColorCode = 9
	cfg.Profile.Name = "Hacked"
	must(t, e.SaveConfig(cfg))
	if n := e.activeProfile().Name; n != "Field day" {
		t.Errorf("saving settings renamed the profile to %q", n)
	}
	must(t, e.ActivateProfile("field-day")) // nothing to do
	must(t, e.ActivateProfile("basic"))
	if c := e.Config(); c.DMR.ColorCode != 1 || len(c.Networks) != 1 || c.Networks[0].Password != "net-secret" {
		t.Errorf("basic after the round trip: %+v", c)
	}
	must(t, e.ActivateProfile("field-day"))
	if c := e.Config(); c.DMR.ColorCode != 9 {
		t.Error("changes to the other profile were lost")
	}

	wantStatus(t, "deleting the active profile", e.DeleteProfile("field-day"), 409)
	wantStatus(t, "deleting the basic profile", e.DeleteProfile("basic"), 409)
	must(t, e.ActivateProfile("basic"))
	must(t, e.DeleteProfile("field-day"))
	wantStatus(t, "deleting it twice", e.DeleteProfile("field-day"), 404)
	wantStatus(t, "using a deleted profile", e.ActivateProfile("field-day"), 404)
	if n := names(e); n != "Default" {
		t.Errorf("left over: %s", n)
	}
}

func TestProfileCopyNamesAndOrder(t *testing.T) {
	e := profileEngine(t)
	_, err := e.CreateProfile("zoo", "basic")
	must(t, err)
	if c := onDisk(t, config.ProfilePath(e.opts.ConfigPath, "zoo")); len(c.Networks) != 1 || c.Networks[0].Password != "net-secret" || c.Profile.Name != "zoo" {
		t.Errorf("copy: %+v", c)
	}
	for _, name := range []string{"Alpha", "山田", "ZOO!"} {
		_, err := e.CreateProfile(name, "zoo")
		must(t, err)
	}
	if n := names(e); n != "Default,Alpha,zoo,ZOO!,山田" {
		t.Errorf("order: %s", n)
	}
	for _, id := range []string{"profile", "zoo-2"} {
		if _, err := os.Stat(config.ProfilePath(e.opts.ConfigPath, id)); err != nil {
			t.Error(err)
		}
	}
	_, err = e.CreateProfile("DEFAULT", "")
	wantStatus(t, "name in use", err, 409)
	_, err = e.CreateProfile("", "")
	wantStatus(t, "no name", err, 400)
	for _, id := range []string{"nope", "../monsdvm", "", "a/../../monsdvm"} {
		if id != "" {
			_, err = e.CreateProfile("New", id)
			wantStatus(t, "copy of "+id, err, 404)
		}
		wantStatus(t, "activate "+id, e.ActivateProfile(id), 404)
		wantStatus(t, "rename "+id, e.RenameProfile(id, "New"), 404)
		wantStatus(t, "delete "+id, e.DeleteProfile(id), 404)
	}

	radio := func() any { e.mu.RLock(); defer e.mu.RUnlock(); return e.modem }
	before, picture := radio(), e.OLEDSnapshot()
	must(t, e.RenameProfile("basic", "Home"))
	must(t, e.RenameProfile("zoo", "Park"))
	wantStatus(t, "rename to a name in use", e.RenameProfile("zoo", "alpha"), 409)
	must(t, e.RenameProfile("zoo", "PARK")) // only the case
	if radio() != before {
		t.Error("renaming restarted the radio")
	}
	waitFor(t, "the name on the OLED", func() bool { return e.OLEDSnapshot() != picture })
	if n := names(e); n != "Home,Alpha,PARK,ZOO!,山田" || onDisk(t, e.opts.ConfigPath).Profile.Name != "Home" {
		t.Errorf("after renaming: %s", n)
	}

	for i := len(e.Profiles()); i < config.MaxProfiles; i++ {
		_, err := e.CreateProfile(fmt.Sprint("P", i), "")
		must(t, err)
	}
	_, err = e.CreateProfile("One more", "")
	wantStatus(t, "too many", err, 409)
}

func TestDamagedProfileFiles(t *testing.T) {
	e := profileEngine(t)
	p, err := e.CreateProfile("Good", "")
	must(t, err)
	dir := filepath.Dir(config.ProfilePath(e.opts.ConfigPath, "x"))
	must(t, os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{oops"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "basic.json"), []byte("{old"), 0o600)) // of the active profile
	must(t, os.WriteFile(filepath.Join(dir, "good.json.tmp"), nil, 0o600))
	must(t, os.Mkdir(filepath.Join(dir, "folder.json"), 0o700))
	if n := names(e); n != "Default,Good" {
		t.Errorf("list: %s", n)
	}
	if e.ActivateProfile("bad") == nil || e.activeProfile().ID != "basic" {
		t.Error("switched to a damaged profile")
	}
	if q, err := e.CreateProfile("Bad", ""); err != nil || q.ID != "bad-2" {
		t.Errorf("created %+v, %v", q, err)
	}
	must(t, e.DeleteProfile("bad"))

	// A profile whose settings are refused when saved.
	c := onDisk(t, config.ProfilePath(e.opts.ConfigPath, p.ID))
	c.Info.RXFrequency = 0
	must(t, config.SaveJSON(config.ProfilePath(e.opts.ConfigPath, p.ID), c))
	wantStatus(t, "wrong setting", e.ActivateProfile(p.ID), 409)
	c.Info.RXFrequency = 439_000_000
	must(t, config.SaveJSON(config.ProfilePath(e.opts.ConfigPath, p.ID), c))

	// The basic profile's file disappears while another one is active.
	must(t, e.ActivateProfile(p.ID))
	must(t, os.Remove(filepath.Join(dir, "basic.json")))
	if n := names(e); n != "Default,Bad,Good" {
		t.Errorf("list without the basic file: %s", n)
	}
	must(t, os.WriteFile(filepath.Join(dir, "basic.json"), []byte("{oops"), 0o600))
	if _, err := e.CreateProfile("From active", ""); err != nil {
		t.Error(err)
	}
	must(t, os.Remove(filepath.Join(dir, "basic.json")))
	must(t, e.ActivateProfile("basic"))
	if c := e.Config(); c.General.Callsign != "W1AW" || c.Profile.Name != "Default" {
		t.Errorf("restored basic profile: %+v", c)
	}
}

func TestSwitchThatCannotBeSaved(t *testing.T) {
	e := profileEngine(t)
	p, err := e.CreateProfile("Other", "")
	must(t, err)
	// A folder in place of the file that the active profile would be kept in.
	block := config.ProfilePath(e.opts.ConfigPath, "basic")
	must(t, os.Mkdir(block, 0o700))
	before, _ := os.ReadFile(e.opts.ConfigPath)
	if err := e.ActivateProfile(p.ID); err == nil {
		t.Fatal("reported success")
	}
	after, _ := os.ReadFile(e.opts.ConfigPath)
	if e.activeProfile().ID != "basic" || len(e.Config().Networks) != 1 || string(before) != string(after) {
		t.Errorf("active: %+v", e.activeProfile())
	}
	waitFor(t, "modem", connected(e))
	must(t, os.Remove(block))
	must(t, e.ActivateProfile(p.ID))
}

func TestWriteKeepingPutsBackUncommittedChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	boom := errors.New("commit failed")
	write := func(s string) func() error {
		return func() error { must(t, os.WriteFile(path, []byte(s), 0o600)); return boom }
	}
	if err := writeKeeping(path, write("new")); err != boom {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a new file stayed")
	}
	must(t, os.WriteFile(path, []byte("old"), 0o600))
	_ = writeKeeping(path, write("new"))
	if b, _ := os.ReadFile(path); string(b) != "old" {
		t.Errorf("changed file: %q", b)
	}
	_ = writeKeeping(path, func() error { must(t, os.Remove(path)); return boom })
	if b, _ := os.ReadFile(path); string(b) != "old" {
		t.Errorf("removed file: %q", b)
	}
}

func TestSettingsOfAnotherProfileAreRefused(t *testing.T) {
	e := profileEngine(t)
	stale := e.Config()
	p, err := e.CreateProfile("Other", "")
	must(t, err)
	must(t, e.ActivateProfile(p.ID))
	wantStatus(t, "stale settings", e.SaveConfig(stale), 409)
	if len(e.Config().Networks) != 0 {
		t.Error("the other profile was overwritten")
	}
	stale.Profile.ID = "" // unknown: meant for the active one
	must(t, e.SaveConfig(stale))
	if e.activeProfile() != p {
		t.Errorf("active: %+v", e.activeProfile())
	}
}

func TestReloadEditedFile(t *testing.T) {
	e := profileEngine(t)
	c := onDisk(t, e.opts.ConfigPath)
	c.DMR.ColorCode = 5
	must(t, config.SaveJSON(e.opts.ConfigPath, c))
	must(t, e.ReloadConfig())
	if e.Config().DMR.ColorCode != 5 {
		t.Error("not reloaded")
	}
	// Someone puts another profile there: the one in use is not lost.
	c.Profile, c.DMR.ColorCode, c.Web.Password = config.ProfileInfo{ID: "guest", Name: "Guest"}, 6, "edited"
	must(t, config.SaveJSON(e.opts.ConfigPath, c))
	must(t, e.ReloadConfig())
	if got := e.Config(); got.Profile.ID != "guest" || got.DMR.ColorCode != 6 || got.Web.Password != "edited" {
		t.Errorf("reloaded: %+v", got)
	}
	if n := names(e); n != "Default,Guest" || onDisk(t, config.ProfilePath(e.opts.ConfigPath, "basic")).DMR.ColorCode != 5 {
		t.Errorf("profiles: %s", n)
	}
	must(t, os.WriteFile(e.opts.ConfigPath, []byte("{"), 0o600))
	if e.ReloadConfig() == nil || e.activeProfile().ID != "guest" {
		t.Error("a damaged file was used")
	}
}

func TestSwitchWhileModemIsBusy(t *testing.T) {
	e := profileEngine(t)
	p, err := e.CreateProfile("Other", "")
	must(t, err)
	must(t, e.holdPort())
	must(t, e.ActivateProfile(p.ID))
	if rfLoops() != 0 {
		t.Error("the engine runs while the port is held")
	}
	e.releasePort()
	waitFor(t, "modem", connected(e))
	if e.Status().System.ProfileID != p.ID {
		t.Error("resumed with the old profile")
	}
}

// Every profile has its own color code; whatever happens at the same time, no
// save may put one profile's settings into another.
func TestConcurrentSavesAndSwitches(t *testing.T) {
	e := profileEngine(t)
	for i := 2; i <= 3; i++ {
		p, err := e.CreateProfile(fmt.Sprint("P", i), "basic")
		must(t, err)
		must(t, e.ActivateProfile(p.ID))
		c := e.Config()
		c.DMR.ColorCode = uint8(i)
		must(t, e.SaveConfig(c))
	}
	want := map[string]uint8{"basic": 1, "p2": 2, "p3": 3}
	var wg sync.WaitGroup
	run := func(n int, fn func(i int)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n; i++ {
				fn(i)
			}
		}()
	}
	run(8, func(i int) { must2(t, e.ActivateProfile([]string{"basic", "p2", "p3"}[i%3])) })
	for w := 0; w < 2; w++ {
		run(15, func(i int) {
			c := e.Config()
			c.Screen.SaverMinutes = config.ScreenSaverMinutes[i%5]
			if err := e.SaveConfig(c); err != nil && !errors.Is(err, web.ErrOtherProfile) {
				t.Error(err)
			}
		})
	}
	run(15, func(i int) { _ = e.SetNetworkEnabled("Club", i%2 == 0) })
	run(10, func(i int) { must2(t, e.RenameProfile("p2", fmt.Sprint("Two ", i))) })
	run(15, func(int) { _ = e.Status(); _ = e.screenView() })
	run(15, func(int) {
		if len(e.Profiles()) < 1 {
			t.Error("empty list")
		}
	})
	wg.Wait()

	active := onDisk(t, e.opts.ConfigPath)
	if active.Profile != e.activeProfile() {
		t.Errorf("file has %+v, in use is %+v", active.Profile, e.activeProfile())
	}
	for _, c := range e.allProfiles() {
		if c.DMR.ColorCode != want[c.Profile.ID] {
			t.Errorf("%s has the settings of another profile: CC %d", c.Profile.ID, c.DMR.ColorCode)
		}
	}
	if len(e.allProfiles()) != 3 {
		t.Errorf("profiles: %s", names(e))
	}
}

func must2(t *testing.T, err error) {
	if err != nil {
		t.Error(err)
	}
}

func TestProfileListHasNoSecrets(t *testing.T) {
	e := profileEngine(t)
	_, err := e.CreateProfile("Copy", "basic")
	must(t, err)
	raw, _ := json.Marshal(e.Profiles())
	if strings.Contains(string(raw), "secret") {
		t.Errorf("leaks: %s", raw)
	}
}

func TestNameIsShownOnlyWithOtherProfiles(t *testing.T) {
	e := profileEngine(t)
	shown := func(want string, count int) {
		t.Helper()
		if v := e.screenView(); v.Status.System.Profile != want || e.Status().System.Profiles != count {
			t.Errorf("shows %q with %d profiles, want %q with %d", v.Status.System.Profile, e.Status().System.Profiles, want, count)
		}
	}
	shown("", 1)
	p, err := e.CreateProfile("Field day", "")
	must(t, err)
	shown("Default", 2)
	must(t, e.ActivateProfile(p.ID))
	shown("Field day", 2)
	must(t, e.ActivateProfile("basic"))
	must(t, e.DeleteProfile(p.ID))
	shown("", 1)
}

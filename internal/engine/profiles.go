package engine

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"monsdvm/internal/config"
	"monsdvm/internal/persist"
	"monsdvm/internal/web"
)

// Compile-time check that *Engine implements web.ProfileBackend.
var _ web.ProfileBackend = (*Engine)(nil)

var errNoProfile error = &web.StatusError{Status: http.StatusNotFound, Msg: "there is no such profile"}

func refuse(status int, format string, args ...any) error {
	return &web.StatusError{Status: status, Msg: fmt.Sprintf(format, args...)}
}

func (e *Engine) activeProfile() config.ProfileInfo {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.cfg.Profile
}

// countProfiles notes how many profiles there are, because the displays name the
// active one only if there are others. Call it after every change to the files.
func (e *Engine) countProfiles() {
	e.profileCount.Store(int32(len(e.profileIDs())))
	e.mu.RLock()
	oled, cfg := e.oled, e.cfg
	e.mu.RUnlock()
	if oled != nil {
		oled.SetProfile(e.shownProfile(cfg))
	}
}

// shownProfile is the name for the displays, "" if there is only one profile.
func (e *Engine) shownProfile(cfg *config.Config) string {
	if e.profileCount.Load() < 2 {
		return ""
	}
	return cfg.Profile.Name
}

// loadProfile reads a profile other than the active one.
func (e *Engine) loadProfile(id string) (*config.Config, error) {
	if !config.ValidProfileID(id) || e.opts.ConfigPath == "" {
		return nil, errNoProfile
	}
	path := config.ProfilePath(e.opts.ConfigPath, id)
	cfg, err := config.LoadJSON(path)
	switch {
	case err == nil:
		if cfg.Profile.ID != id { // the file name decides
			cfg.Profile.ID = id
		}
		return cfg, nil
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("cannot read the profile %s: %w", path, err)
	case id == config.BasicProfileID:
		// Someone removed the file. The default profile always exists.
		return config.NewProfile(e.Config(), config.ProfileInfo{ID: id}), nil
	}
	return nil, errNoProfile
}

// profileIDs looks at the file names only.
func (e *Engine) profileIDs() map[string]bool {
	ids := map[string]bool{config.BasicProfileID: true, e.activeProfile().ID: true}
	if e.opts.ConfigPath != "" {
		files, _ := os.ReadDir(filepath.Dir(config.ProfilePath(e.opts.ConfigPath, "x")))
		for _, f := range files {
			if id, ok := strings.CutSuffix(f.Name(), ".json"); ok && config.ValidProfileID(id) {
				ids[id] = true
			}
		}
	}
	return ids
}

// allProfiles returns every readable profile, the default one first, then by
// name. The active one comes from memory; an old file with its ID is ignored.
func (e *Engine) allProfiles() []*config.Config {
	active := e.Config()
	out := []*config.Config{active}
	ids := e.profileIDs()
	delete(ids, active.Profile.ID)
	for id := range ids {
		cfg, err := e.loadProfile(id)
		if err != nil {
			if !errors.Is(err, errNoProfile) { // else it was just deleted
				e.logf("WARN", "profiles", "Left out of the list: %v", err)
			}
			continue
		}
		out = append(out, cfg)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Profile, out[j].Profile
		if (a.ID == config.BasicProfileID) != (b.ID == config.BasicProfileID) {
			return a.ID == config.BasicProfileID
		}
		if x, y := strings.ToLower(a.Name), strings.ToLower(b.Name); x != y {
			return x < y
		}
		return a.ID < b.ID
	})
	return out
}

func (e *Engine) Profiles() []web.ProfileSummary {
	active := e.activeProfile().ID
	all := e.allProfiles()
	out := make([]web.ProfileSummary, len(all))
	for i, c := range all {
		out[i] = web.ProfileSummary{
			ID: c.Profile.ID, Name: c.Profile.Name, Active: c.Profile.ID == active,
			Callsign: c.General.Callsign, DMRID: c.General.ID, Duplex: c.General.Duplex,
			RXFrequency: c.Info.RXFrequency, TXFrequency: c.Info.TXFrequency, Networks: []string{},
		}
		for _, n := range c.Networks {
			if n.Enabled {
				out[i].Networks = append(out[i].Networks, n.Name)
			}
		}
	}
	return out
}

// checkName returns the name to use for the profile id ("" for a new one).
func checkName(name, id string, all []*config.Config) (string, error) {
	name, err := config.CheckProfileName(name)
	if err != nil {
		return "", refuse(http.StatusBadRequest, "%v", err)
	}
	for _, c := range all {
		if c.Profile.ID != id && strings.EqualFold(c.Profile.Name, name) {
			return "", refuse(http.StatusConflict, "there is already a profile named %q", c.Profile.Name)
		}
	}
	return name, nil
}

// writeKeeping changes the file at path with fn. If that cannot be saved on the
// SD card, the file gets its old content back, so that what the hotspot shows
// is what it will have after a restart.
func writeKeeping(path string, fn func() error) error {
	old, readErr := os.ReadFile(path)
	err := persist.WithWrite(fn)
	if err == nil {
		return nil
	}
	now, nowErr := os.ReadFile(path)
	switch {
	case readErr != nil:
		if errors.Is(readErr, os.ErrNotExist) && nowErr == nil {
			_ = os.Remove(path)
		}
	case nowErr != nil || !bytes.Equal(old, now): // written, but not committed
		_ = os.WriteFile(path, old, 0o600)
	}
	return err
}

func (e *Engine) saveProfile(cfg *config.Config) error {
	path := config.ProfilePath(e.opts.ConfigPath, cfg.Profile.ID)
	return writeKeeping(path, func() error { return writeProfile(path, cfg) })
}

func writeProfile(path string, cfg *config.Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return config.SaveJSON(path, cfg)
}

func (e *Engine) CreateProfile(name, copyFrom string) (config.ProfileInfo, error) {
	return e.createProfile(name, copyFrom, false)
}

// CreateProfileRemotely also keeps the hotspot's own file and device paths.
func (e *Engine) CreateProfileRemotely(name, copyFrom string) (config.ProfileInfo, error) {
	return e.createProfile(name, copyFrom, true)
}

func (e *Engine) createProfile(name, copyFrom string, keepPaths bool) (config.ProfileInfo, error) {
	var none config.ProfileInfo
	if e.opts.ConfigPath == "" {
		return none, errors.New("profiles need a configuration file")
	}
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()

	all := e.allProfiles()
	name, err := checkName(name, "", all)
	if err != nil {
		return none, err
	}
	if len(all) >= config.MaxProfiles {
		return none, refuse(http.StatusConflict, "there can be up to %d profiles; delete one first", config.MaxProfiles)
	}
	active := e.Config()
	get := func(id string) (*config.Config, error) {
		if id == active.Profile.ID {
			return active, nil
		}
		return e.loadProfile(id)
	}

	p := config.ProfileInfo{ID: e.freeProfileID(name, active.Profile.ID), Name: name}
	var cfg *config.Config
	if copyFrom != "" {
		if cfg, err = get(copyFrom); err != nil {
			return none, err
		}
		config.KeepDevice(cfg, active)
		cfg.Profile = p
	} else {
		basic, err := get(config.BasicProfileID)
		if err != nil {
			e.logf("WARN", "profiles", "%v; the new profile starts from the active one", err)
			basic = active
		}
		cfg = config.NewProfile(basic, p)
		config.KeepDevice(cfg, active)
	}
	if keepPaths {
		config.KeepPaths(cfg, active)
	}
	if err := web.ValidateConfig(cfg); err != nil {
		return none, refuse(http.StatusBadRequest, "%v", err)
	}
	if err := e.saveProfile(cfg); err != nil {
		return none, err
	}
	e.countProfiles()
	e.logf("INFO", "profiles", "Created profile %q", name)
	return p, nil
}

// freeProfileID makes an ID out of the name that no profile has, not even one
// whose file is damaged.
func (e *Engine) freeProfileID(name, active string) string {
	base := config.ProfileID(name)
	if base == "" {
		base = "profile"
	}
	for id, n := base, 2; ; id, n = fmt.Sprintf("%s-%d", base, n), n+1 {
		if id == config.BasicProfileID || id == active {
			continue
		}
		if _, err := os.Lstat(config.ProfilePath(e.opts.ConfigPath, id)); errors.Is(err, os.ErrNotExist) || n > 1000 {
			return id
		}
	}
}

func (e *Engine) RenameProfile(id, name string) error {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	active := id == e.activeProfile().ID
	cfg := e.Config()
	if !active {
		var err error
		if cfg, err = e.loadProfile(id); err != nil {
			return err
		}
	}
	name, err := checkName(name, id, e.allProfiles())
	if err != nil || name == cfg.Profile.Name {
		return err
	}
	cfg.Profile.Name = name
	if active {
		return e.saveConfig(cfg) // does not restart the radio for this
	}
	return e.saveProfile(cfg)
}

func (e *Engine) DeleteProfile(id string) error {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	switch id {
	case config.BasicProfileID:
		return refuse(http.StatusConflict, "the default profile cannot be deleted")
	case e.activeProfile().ID:
		return refuse(http.StatusConflict, "this profile is in use; switch to another one first")
	}
	if !config.ValidProfileID(id) || e.opts.ConfigPath == "" {
		return errNoProfile
	}
	path := config.ProfilePath(e.opts.ConfigPath, id)
	if _, err := os.Lstat(path); err != nil {
		return errNoProfile
	}
	if err := writeKeeping(path, func() error { return os.Remove(path) }); err != nil {
		return err
	}
	e.countProfiles()
	e.logf("INFO", "profiles", "Deleted profile %s", id)
	return nil
}

func (e *Engine) ActivateProfile(id string) error { return e.activateProfile(id, false) }

// ActivateProfileRemotely also keeps the hotspot's own file and device paths.
func (e *Engine) ActivateProfileRemotely(id string) error { return e.activateProfile(id, true) }

func (e *Engine) activateProfile(id string, keepPaths bool) error {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	active := e.Config()
	if id == active.Profile.ID {
		return nil
	}
	cfg, err := e.loadProfile(id)
	if err != nil {
		return err
	}
	config.KeepDevice(cfg, active)
	if keepPaths {
		config.KeepPaths(cfg, active)
	}
	if err := web.ValidateConfig(cfg); err != nil {
		return refuse(http.StatusConflict, "this profile has a wrong setting: %v", err)
	}
	return e.switchProfile(cfg)
}

// switchProfile puts cfg into use and keeps the active profile in its own file.
// It requires cfgMu. The radio changes over first, because writing to the SD
// card can take 20 seconds on a Pi Zero; if that fails, it changes back.
func (e *Engine) switchProfile(cfg *config.Config) error {
	defer e.countProfiles()
	e.mu.RLock()
	old := e.cfg
	e.mu.RUnlock()
	ensureRemoteKey(cfg)
	e.logf("INFO", "profiles", "Switching from profile %q to %q", old.Profile.Name, cfg.Profile.Name)
	err := e.applyConfig(cfg)
	if err == nil && e.opts.ConfigPath != "" {
		// The active profile is safe in its own file before the main file, which
		// holds the only current copy of it, is replaced. Until then a power cut
		// changes nothing. The new profile's file stays; it is ignored from now on.
		err = writeKeeping(e.opts.ConfigPath, func() error {
			if err := writeProfile(config.ProfilePath(e.opts.ConfigPath, old.Profile.ID), old); err != nil {
				return err
			}
			return config.SaveJSON(e.opts.ConfigPath, cloneConfig(cfg)) // cfg is in use by now
		})
	}
	if err != nil {
		e.logf("ERROR", "profiles", "Could not switch, going back to profile %q: %v", old.Profile.Name, err)
		if back := e.applyConfig(old); back != nil {
			e.logf("ERROR", "profiles", "%v", back)
		}
		return fmt.Errorf("the profile was not switched: %w", err)
	}
	return nil
}

// ReloadConfig puts the configuration file into use after someone edited it. If
// it now holds another profile, the one used until now is kept in its own file.
func (e *Engine) ReloadConfig() error {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	defer e.countProfiles() // someone may also have added or removed files
	cfg, err := config.LoadJSON(e.opts.ConfigPath)
	if err != nil {
		return err
	}
	if cfg.Profile.ID != e.activeProfile().ID {
		return e.switchProfile(cfg)
	}
	return e.saveConfig(cfg)
}

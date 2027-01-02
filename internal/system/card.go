// Package system keeps Alpine Linux on the SD card up to date. A new system goes into a
// folder of its own, next to the one that runs, and is started once on trial. Only if it
// works does it become the one that the Pi starts from then on; until then any restart,
// crash or power cut brings the old one back.
//
// The card has up to three systems: the one it was flashed with, in the main folder, which
// is never changed, and systems/a and systems/b, which take turns.
//
// This package runs in the root part and trusts nothing that it is given: signature,
// checksums and version are checked here.
//
// SPDX-License-Identifier: GPL-2.0-only
package system

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"monsdvm/internal/release"
)

const (
	piece     = 4 << 20 // written to the card at once; it is read-only in between
	reserve   = 8 << 20 // stays free on the card
	sector    = 512
	openLimit = 180 // seconds until MonsDVM must run in a system on trial

	describe  = "system.json" // the signed description, in the folder of the system
	trialFile = "systems/trial.json"
	lastFile  = "systems/last.json"
)

// Card is the SD card.
type Card struct {
	Dir     string                   // where it is mounted
	App     string                   // version of MonsDVM
	OnCard  func(func() error) error // makes the card writable while the function runs
	Free    func(dir string) (int64, error)
	Cmdline string // of the running kernel
	Trial   bool   // whether the firmware started this system on trial
	Reboot  func() error
	Breathe func() // called between pieces of work, because the radio needs the only processor

	mu      sync.Mutex // one job at a time; Info does not wait for it
	next    *install
	settled atomic.Bool // the trial has ended
	once    sync.Once
	current func() (release.System, bool)
}

type install struct {
	signed release.Signed
	desc   release.System
	slot   string
	done   map[string]bool
}

// Result is how the last system update ended.
type Result struct {
	From  string `json:"from"`
	To    string `json:"to"`
	At    int64  `json:"at"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type trial struct {
	Slot string `json:"slot"`
	From string `json:"from"`
	To   string `json:"to"`
	At   int64  `json:"at"`
	Had  Had    `json:"had"`
}

// Had is what worked before the restart, and must work in the new system too.
type Had struct {
	Modem   bool `json:"modem"`
	Network bool `json:"network"`
}

// Info is what the other part of MonsDVM may know about the system.
type Info struct {
	Error   string  `json:"error,omitempty"` // why it cannot be updated
	Version string  `json:"version"`         // "original" for the one of the image
	Alpine  string  `json:"alpine,omitempty"`
	Trial   bool    `json:"trial,omitempty"`
	Had     Had     `json:"had"`
	Last    *Result `json:"last,omitempty"`
}

func (c *Card) Info() Info {
	i := Info{Version: c.version(), Trial: c.OnTrial(), Last: c.Last()}
	if d, ok := c.Current(); ok {
		i.Alpine = d.Alpine
	}
	if t, ok := c.readTrial(); ok && i.Trial {
		i.Had = t.Had
	}
	return i
}

var slotOption = regexp.MustCompile(`(?:^|\s)mdvm_system=([ab])(?:\s|$)`)

// Running is the folder of the running system: "a", "b" or "" for the main folder.
func (c *Card) Running() string {
	if m := slotOption.FindStringSubmatch(c.Cmdline); m != nil {
		return m[1]
	}
	return ""
}

func (c *Card) path(elem ...string) string {
	return filepath.Join(append([]string{c.Dir}, elem...)...)
}

func (c *Card) slot(s string, elem ...string) string {
	return c.path(append([]string{"systems", s}, elem...)...)
}

// Current describes the running system. ok is false for the one the card was flashed with.
func (c *Card) Current() (d release.System, ok bool) {
	if c.Running() == "" {
		return d, false
	}
	c.once.Do(func() {
		c.current = sync.OnceValues(func() (release.System, bool) { return c.describe(c.Running()) })
	})
	return c.current()
}

func (c *Card) describe(slot string) (d release.System, ok bool) {
	b, err := os.ReadFile(c.slot(slot, describe))
	var s release.Signed
	if err != nil || json.Unmarshal(b, &s) != nil {
		return d, false
	}
	d, err = s.OpenSystem()
	return d, err == nil
}

// Newer checks a release and tells why it cannot be installed, nil if it can.
func (c *Card) Newer(s release.Signed) (release.System, error) {
	d, err := s.OpenSystem()
	if err != nil {
		return d, err
	}
	if cur, ok := c.Current(); ok && !release.Newer(d.Version, cur.Version) {
		return d, fmt.Errorf("system %s is not newer than %s", d.Version, cur.Version)
	}
	if d.MinApp != "" && release.Newer(d.MinApp, c.App) {
		return d, fmt.Errorf("system %s needs MonsDVM %s first", d.Version, d.MinApp)
	}
	return d, nil
}

// Begin prepares the folder for a new system. It returns the parts that must be
// downloaded; the others are the same as now and are copied.
func (c *Card) Begin(s release.Signed) (download []release.Part, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, err := c.Newer(s)
	if err != nil {
		return nil, err
	}
	if c.Trial && !c.settled.Load() {
		return nil, errors.New("the running system is still on trial")
	}
	n := &install{signed: s, desc: d, slot: "a", done: map[string]bool{}}
	if c.Running() == "a" {
		n.slot = "b"
	}
	// The Pi must not be set to start what is about to be replaced.
	if def, err := c.starts(); err != nil {
		return nil, err
	} else if def != c.Running() {
		return nil, errors.New("the Pi does not run the system that it is set to start; restart it first")
	}
	c.next = nil
	need := int64(reserve)
	for _, p := range d.Parts {
		need += p.Size
	}
	err = c.OnCard(func() error {
		// Without tryboot.txt the half-written system cannot be started by accident.
		for _, f := range []string{"tryboot.txt", trialFile} {
			if err := os.Remove(c.path(f)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := os.RemoveAll(c.slot(n.slot)); err != nil {
			return err
		}
		if free, err := c.Free(c.Dir); err != nil {
			return err
		} else if free < need {
			return fmt.Errorf("the SD card needs %d MB of free space, it has %d MB", need>>20, free>>20)
		}
		return os.MkdirAll(c.slot(n.slot), 0o755)
	})
	if err != nil {
		return nil, err
	}
	c.next = n
	for _, p := range d.Parts {
		if !c.same(p) {
			download = append(download, p)
		}
	}
	return download, nil
}

func indexFile(part string) string { return "INDEX." + part }

// same reports whether the running system has the same content.
func (c *Card) same(p release.Part) bool {
	if c.Running() == "" {
		return false
	}
	b, err := os.ReadFile(c.slot(c.Running(), indexFile(p.Name)))
	sum := sha256.Sum256(b)
	return err == nil && hex.EncodeToString(sum[:]) == p.Index
}

func (c *Card) part(name string) (*install, release.Part, error) {
	if c.next != nil {
		for _, p := range c.next.desc.Parts {
			if p.Name == name {
				return c.next, p, nil
			}
		}
	}
	return nil, release.Part{}, errors.New("no such system is being installed")
}

// AddPart checks a downloaded part and writes it to the card.
func (c *Card) AddPart(name string, r io.Reader) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, p, err := c.part(name)
	if err != nil {
		return err
	}
	w := &writer{c: c, dir: c.slot(n.slot)}
	err = release.ReadPart(r, p, func(list []byte) error { return w.put(indexFile(name), list) }, w.put)
	return c.finishPart(n, name, w, err)
}

// CopyPart takes a part from the running system, and checks it in the same way.
func (c *Card) CopyPart(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, p, err := c.part(name)
	if err != nil {
		return err
	}
	if !c.same(p) {
		return errors.New("the running system does not have this part")
	}
	from := c.slot(c.Running())
	list, err := os.ReadFile(filepath.Join(from, indexFile(name)))
	if err != nil {
		return err
	}
	files, err := release.ParseIndex(name, list)
	if err != nil {
		return err
	}
	w := &writer{c: c, dir: c.slot(n.slot)}
	err = w.put(indexFile(name), list)
	buf := make([]byte, 64<<10)
	for i := 0; i < len(files) && err == nil; i++ {
		var f *os.File
		if f, err = os.Open(filepath.Join(from, files[i].Name)); err == nil {
			err = release.CopyChecked(f, files[i], buf, w.put)
			f.Close()
		}
	}
	return c.finishPart(n, name, w, err)
}

func (c *Card) finishPart(n *install, name string, w *writer, err error) error {
	if err == nil {
		err = w.flush()
	}
	if err != nil {
		c.discard()
		return err
	}
	n.done[name] = true
	return nil
}

// Discard gives up the installation.
func (c *Card) Discard() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.discard()
}

func (c *Card) discard() {
	if n := c.next; n != nil {
		c.next = nil
		_ = c.OnCard(func() error { return os.RemoveAll(c.slot(n.slot)) })
	}
}

// verify reads everything back from the card.
func (c *Card) verify(n *install) error {
	dropCaches()
	buf := make([]byte, 64<<10)
	for _, p := range n.desc.Parts {
		list, err := os.ReadFile(c.slot(n.slot, indexFile(p.Name)))
		if err != nil {
			return err
		}
		if sum := sha256.Sum256(list); hex.EncodeToString(sum[:]) != p.Index {
			return errors.New("the SD card did not keep what was written to it")
		}
		files, err := release.ParseIndex(p.Name, list)
		if err != nil {
			return err
		}
		for _, file := range files {
			f, err := os.Open(c.slot(n.slot, file.Name))
			if err != nil {
				return err
			}
			err = release.CopyChecked(f, file, buf, func(string, []byte) error { return nil })
			f.Close()
			if err != nil {
				return fmt.Errorf("the SD card did not keep what was written to it: %w", err)
			}
		}
	}
	return nil
}

// Start restarts the Pi with the new system, on trial. It returns only if that fails.
func (c *Card) Start(had Had) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.next
	if n == nil || !n.done[release.PartBoot] || !n.done[release.PartPackages] {
		return errors.New("there is no complete system to start")
	}
	if err := c.verify(n); err != nil {
		c.discard()
		return err
	}
	base, err := os.ReadFile(c.path("cmdline.txt"))
	if err != nil {
		return err
	}
	line := cmdline(string(base), n.slot)
	desc, err := json.Marshal(n.signed)
	if err != nil {
		return err
	}
	t := trial{Slot: n.slot, From: c.version(), To: n.desc.Version, At: time.Now().Unix(), Had: had}
	tb, err := json.Marshal(t)
	if err != nil {
		return err
	}
	err = c.OnCard(func() error {
		for _, f := range []struct {
			name string
			data string
		}{
			{c.slot(n.slot, "cmdline.txt"), line + "\n"},
			// The firmware starts the watchdog, and the kernel restarts the Pi if nobody takes
			// it over in time. So a system in which MonsDVM does not even start goes away too.
			{c.slot(n.slot, "trial.txt"), line + fmt.Sprintf(" panic=10 watchdog.open_timeout=%d\n", openLimit)},
			// Without this file the firmware would take the overlays of the main folder.
			{c.slot(n.slot, "overlays", "README"), "Device settings of this system.\n"},
			{c.slot(n.slot, describe), string(desc)},
			{c.path(trialFile), string(tb)},
			{c.path("tryboot.txt"), bootConfig(n.slot, true)}, // last: now it can be started
		} {
			if err := writeSynced(f.name, []byte(f.data)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		c.discard()
		return err
	}
	return c.Reboot()
}

func (c *Card) version() string {
	if d, ok := c.Current(); ok {
		return d.Version
	}
	return "original"
}

// OnTrial reports whether the running system still has to prove that it works.
func (c *Card) OnTrial() bool {
	t, ok := c.readTrial()
	return ok && c.Trial && !c.settled.Load() && t.Slot == c.Running()
}

func (c *Card) readTrial() (t trial, ok bool) {
	b, err := os.ReadFile(c.path(trialFile))
	return t, err == nil && json.Unmarshal(b, &t) == nil && (t.Slot == "a" || t.Slot == "b")
}

// Confirm makes the running system the one that the Pi starts from now on.
func (c *Card) Confirm() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.readTrial()
	if !ok || !c.OnTrial() {
		return errors.New("no system is on trial")
	}
	return c.OnCard(func() error {
		if err := c.setStart(t.Slot); err != nil {
			return err
		}
		c.settled.Store(true)
		return c.end(Result{From: t.From, To: t.To, At: time.Now().Unix(), OK: true})
	})
}

// Settle notes that a trial failed, if the Pi came back with the old system. It must run
// at every start.
func (c *Card) Settle() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.readTrial()
	if !ok || c.OnTrial() {
		return nil
	}
	// The clock is not set yet, so soon after the start.
	at := max(time.Now().Unix(), t.At)
	return c.OnCard(func() error {
		if c.Running() == t.Slot { // a power cut between the two steps of Confirm
			return c.end(Result{From: t.From, To: t.To, At: at, OK: true})
		}
		return c.end(Result{From: t.From, To: t.To, At: at, Error: "the new system did not work, so the Pi went back to the previous one"})
	})
}

func (c *Card) end(r Result) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := writeSynced(c.path(lastFile), b); err != nil {
		return err
	}
	for _, f := range []string{"tryboot.txt", trialFile} {
		if err := os.Remove(c.path(f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Last is the result of the last system update, nil if there was none.
func (c *Card) Last() *Result {
	b, err := os.ReadFile(c.path(lastFile))
	var r Result
	if err != nil || json.Unmarshal(b, &r) != nil {
		return nil
	}
	return &r
}

var prefixLine = regexp.MustCompile(`(?m)^\s*os_prefix=(\S*)\s*$`)

// starts is the system that config.txt names.
func (c *Card) starts() (string, error) {
	b, err := os.ReadFile(c.path("config.txt"))
	if err != nil {
		return "", err
	}
	m := prefixLine.FindAllSubmatch(b, -1)
	switch {
	case len(m) == 0:
		return "", nil
	case len(m) == 1 && string(m[0][1]) == "systems/a/":
		return "a", nil
	case len(m) == 1 && string(m[0][1]) == "systems/b/":
		return "b", nil
	}
	return "", errors.New("config.txt was changed by hand; the system cannot be updated")
}

// setStart changes config.txt in place. The file never gets shorter and stays within one
// sector, so this is a single write to the card: a power cut leaves the old or the new
// content, and never a card without this file.
func (c *Card) setStart(slot string) error {
	f, err := os.OpenFile(c.path("config.txt"), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	b := []byte(bootConfig(slot, false))
	if fi.Size() > sector || len(b) > sector {
		return errors.New("config.txt is too long to be changed safely")
	}
	if n := int(fi.Size()) - len(b); n > 0 {
		b = append(b, bytes.Repeat([]byte("#"), n)...)
	}
	if _, err := f.WriteAt(b, 0); err != nil {
		return err
	}
	return f.Sync()
}

func bootConfig(slot string, onTrial bool) string {
	s := "os_prefix=systems/" + slot + "/\nkernel=boot/vmlinuz-rpi\ninitramfs boot/initramfs-rpi\narm_64bit=0\n"
	if onTrial {
		s += "cmdline=trial.txt\nkernel_watchdog_timeout=15\n"
	}
	return s + "include usercfg.txt\n"
}

// cmdline is the owner's line with what this system needs.
func cmdline(base, slot string) string {
	var keep []string
	for _, f := range strings.Fields(base) {
		name, _, _ := strings.Cut(f, "=")
		switch name {
		case "modloop", "alpine_repo", "mdvm_system", "panic", "watchdog.open_timeout":
		default:
			keep = append(keep, f)
		}
	}
	return strings.Join(append(keep, "modloop=/systems/"+slot+"/boot/modloop-rpi",
		"alpine_repo=/media/mmcblk0p1/systems/"+slot+"/apks", "mdvm_system="+slot), " ")
}

// writer collects pieces, so that the card is writable only for short moments and the
// settings can be saved in between.
type writer struct {
	c    *Card
	dir  string
	wait []chunk
	size int
}

type chunk struct {
	name string
	data []byte
}

func (w *writer) put(name string, b []byte) error {
	if n := len(w.wait); n > 0 && w.wait[n-1].name == name {
		w.wait[n-1].data = append(w.wait[n-1].data, b...)
	} else {
		w.wait = append(w.wait, chunk{name, bytes.Clone(b)})
	}
	if w.c.Breathe != nil {
		w.c.Breathe()
	}
	if w.size += len(b); w.size >= piece {
		return w.flush()
	}
	return nil
}

func (w *writer) flush() error {
	err := w.c.OnCard(func() error {
		for _, k := range w.wait {
			path := filepath.Join(w.dir, k.name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
			if err != nil {
				return err
			}
			_, err = f.Write(k.data)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	w.wait, w.size = nil, 0
	return err
}

func writeSynced(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func dropCaches() { _ = os.WriteFile("/proc/sys/vm/drop_caches", []byte("1\n"), 0o200) }

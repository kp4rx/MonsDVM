// Package device gives the hotspot its identity towards an MQTT server: an ID
// that follows from the hardware and a secret that proves it is the same
// hotspot as before. See docs/remote-protocol.md.
//
// SPDX-License-Identifier: GPL-2.0-only
package device

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"monsdvm/internal/persist"
	"monsdvm/internal/securelink"
)

const (
	fileName  = "device.json"
	idSalt    = "monsdvm device id v1"
	idRounds  = 50000 // about a quarter second on a Pi Zero W
	secretLen = 32
)

// Identity is who the hotspot is for an MQTT server.
type Identity struct {
	ID     string `json:"id"`     // 20 hexadecimal digits, not a secret
	Secret string `json:"secret"` // 64 hexadecimal digits
	// Check ties the file to the hardware, so that a card in another Pi gets a
	// new identity. Keyed with the secret: it does not reveal the serial number.
	Check string `json:"check"`
}

// Password is the hotspot's password for one server ("host:port").
func (i Identity) Password(server string) string {
	return i.mac(strings.ToLower(server))
}

func (i Identity) mac(msg string) string {
	key, _ := hex.DecodeString(i.Secret)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

func (i Identity) check(hw string) string { return i.mac("monsdvm hardware\x00" + hw) }

// matches reports whether the identity was made on this hardware.
func (i Identity) matches(hw []string) bool {
	for _, h := range hw {
		if hmac.Equal([]byte(i.Check), []byte(i.check(h))) {
			return true
		}
	}
	// Without a hardware ID nothing can be compared: keep what there is.
	return len(hw) == 0
}

func (i Identity) valid() bool {
	return isHex(i.ID, securelink.IDLen) && isHex(i.Secret, secretLen)
}

func isHex(s string, n int) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == n
}

func newIdentity(hw []string) (Identity, error) {
	secret := make([]byte, secretLen)
	rand.Read(secret)
	i := Identity{Secret: hex.EncodeToString(secret)}
	id := make([]byte, securelink.IDLen)
	if len(hw) == 0 {
		rand.Read(id)
		i.Check = i.check("")
	} else {
		key, err := pbkdf2.Key(sha256.New, hw[0], []byte(idSalt), idRounds, 32)
		if err != nil {
			return i, err
		}
		copy(id, key)
		i.Check = i.check(hw[0])
	}
	i.ID = hex.EncodeToString(id)
	return i, nil
}

// Store keeps the identity in a file next to the configuration.
type Store struct {
	path     string // "" keeps it in memory only
	hardware func() []string
	write    func(func() error) error

	mu    sync.Mutex
	ident Identity
	saved bool
}

func NewStore(configPath string) *Store {
	s := &Store{hardware: hardwareIDs, write: persist.WithWrite}
	if configPath != "" {
		s.path = filepath.Join(filepath.Dir(configPath), fileName)
	}
	return s
}

// Peek returns the identity without writing anything to the SD card.
func (s *Store) Peek() (Identity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ident, s.load()
}

// Get returns the identity and saves it first if it is new.
func (s *Store) Get() (Identity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return Identity{}, err
	}
	if s.saved || s.path == "" {
		return s.ident, nil
	}
	if err := s.write(s.save); err != nil {
		// It may be in the RAM disk only. Remove it, so that it is written again
		// and not lost at the next start.
		_ = os.Remove(s.path)
		return Identity{}, fmt.Errorf("save the device ID: %w", err)
	}
	s.saved = true
	return s.ident, nil
}

func (s *Store) load() error {
	if s.ident.ID != "" {
		return nil
	}
	hw := s.hardware()
	if s.path != "" {
		var i Identity
		b, err := os.ReadFile(s.path)
		if err == nil && json.Unmarshal(b, &i) == nil && i.valid() && i.matches(hw) {
			s.ident, s.saved = i, true
			return nil
		}
	}
	i, err := newIdentity(hw)
	if err == nil {
		s.ident = i
	}
	return err
}

func (s *Store) save() error {
	b, err := json.MarshalIndent(s.ident, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// hardwareIDs returns the Pi's serial number, or without one the MAC addresses.
// The first is used for a new identity; any of them confirms an existing one.
func hardwareIDs() []string {
	b, _ := os.ReadFile("/proc/device-tree/serial-number")
	cpu, _ := os.ReadFile("/proc/cpuinfo")
	if s := serial(string(b), string(cpu)); s != "" {
		return []string{s}
	}
	var out []string
	for _, name := range []string{"wlan0", "eth0"} {
		// A locally administered address (bit 1) can be a random one.
		if i, err := net.InterfaceByName(name); err == nil && len(i.HardwareAddr) == 6 && i.HardwareAddr[0]&2 == 0 {
			if mac := i.HardwareAddr.String(); mac != "00:00:00:00:00:00" {
				out = append(out, mac)
			}
		}
	}
	return out
}

func serial(deviceTree, cpuinfo string) string {
	cands := []string{deviceTree}
	for line := range strings.Lines(cpuinfo) {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "Serial" {
			cands = append(cands, v)
		}
	}
	for _, s := range cands {
		s = strings.ToLower(strings.Trim(s, " \t\r\n\x00"))
		if len(s) >= 8 && strings.Trim(s, "0") != "" {
			return s
		}
	}
	return ""
}

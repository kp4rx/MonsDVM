package wifi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ParseCardFile reads wifi.txt, which the user puts on the SD card before the first boot
// (alpine/wifi-example.txt explains it). Nothing of it is copied as it is: every value
// must pass the checks for wpa_supplicant.conf.
func ParseCardFile(b []byte) (AddNetworkRequest, error) {
	req := AddNetworkRequest{Priority: 10}
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 || bytes.HasPrefix(b, []byte(`{\rtf`)) {
		return req, errors.New("save it as plain text (UTF-8)")
	}
	seen := map[string]bool{}
	for i, line := range strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(b)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		// Quotes keep spaces at the ends.
		if n := len(value); n >= 2 && value[0] == '"' && value[n-1] == '"' {
			value = value[1 : n-1]
		}
		if ok && seen[key] {
			return req, fmt.Errorf("line %d: %q is there twice", i+1, key)
		}
		seen[key] = true
		// The line may hold the password, so do not repeat it.
		switch {
		case !ok:
			return req, fmt.Errorf("line %d is not like name=value", i+1)
		case key == "ssid":
			req.SSID = value
		case key == "password":
			req.PSK = value
		case key == "country":
			req.Country = strings.ToUpper(value)
		case key == "hidden":
			req.Hidden = strings.EqualFold(value, "yes")
		default:
			return req, fmt.Errorf("line %d: only ssid, password, country and hidden are possible", i+1)
		}
	}
	if err := ValidateSSID(req.SSID); err != nil {
		return req, err
	}
	if _, err := ValidatePSK(req.PSK); err != nil {
		return req, err
	}
	if req.Country != "" {
		return req, ValidateCountry(req.Country)
	}
	return req, nil
}

// Import saves a network while the system starts. In contrast to AddOrUpdateNetwork, it
// is no error if the Wi-Fi client is not running yet: it reads the file when it starts.
func (m *Manager) Import(ctx context.Context, req AddNetworkRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, err := m.loadOrInitConf()
	if err != nil {
		return err
	}
	if err := cfg.UpsertNetwork(req); err != nil {
		return err
	}
	if err := WriteWPAConf(m.confPath, cfg); err != nil {
		return err
	}
	_ = m.reconfigure(ctx)
	return nil
}

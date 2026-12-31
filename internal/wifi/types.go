package wifi

import (
	"context"
	"errors"
	"strings"
	"time"
)

var (
	// ErrInvalidSSID is returned when an SSID fails validation.
	ErrInvalidSSID = errors.New("invalid SSID")
	// ErrInvalidPSK is returned when a PSK fails validation.
	ErrInvalidPSK = errors.New("invalid PSK")
	// ErrInvalidCountry is returned when a country code is not a 2-letter uppercase ISO code.
	ErrInvalidCountry = errors.New("invalid country code")
	// ErrNetworkNotFound is returned when a requested SSID does not exist.
	ErrNetworkNotFound = errors.New("network not found")
)

// Status describes the current Wi-Fi interface state and active connection.
type Status struct {
	Interface     string `json:"interface"`
	Available     bool   `json:"available"`
	Connected     bool   `json:"connected"`
	State         string `json:"state"`
	SSID          string `json:"ssid"`
	BSSID         string `json:"bssid"`
	IPAddress     string `json:"ip_address"`
	FreqMHz       int    `json:"freq_mhz"`
	Channel       int    `json:"channel"`
	RSSIdBm       int    `json:"rssi_dbm"`
	SignalPercent int    `json:"signal_percent"`
	Country       string `json:"country"`
}

// ScanResult describes a single discovered Wi-Fi access point.
type ScanResult struct {
	SSID          string `json:"ssid"`
	BSSID         string `json:"bssid"`
	FreqMHz       int    `json:"freq_mhz"`
	Channel       int    `json:"channel"`
	RSSIdBm       int    `json:"rssi_dbm"`
	SignalPercent int    `json:"signal_percent"`
	Security      string `json:"security"`
	Connected     bool   `json:"connected"`
}

// SavedNetwork describes a configured network block in wpa_supplicant.conf.
// Plaintext PSKs are intentionally never exposed.
type SavedNetwork struct {
	Index    int    `json:"index"`
	SSID     string `json:"ssid"`
	HasPSK   bool   `json:"has_psk"`
	KeyMgmt  string `json:"key_mgmt"`
	Priority int    `json:"priority"`
	Hidden   bool   `json:"hidden"`
	Disabled bool   `json:"disabled"`
}

// AddNetworkRequest specifies a Wi-Fi network to add or update in wpa_supplicant.conf.
type AddNetworkRequest struct {
	SSID     string `json:"ssid"`
	PSK      string `json:"psk,omitempty"`
	Priority int    `json:"priority,omitempty"`
	Hidden   bool   `json:"hidden,omitempty"`
	Country  string `json:"country,omitempty"`
}

// CmdRunner executes external commands (e.g. wpa_cli, iw, lbu).
// Supplying a mock implementation allows full unit testing without shelling out.
type CmdRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Control is what the program does with the Wi-Fi of the system: a Manager, or the
// root part that runs one.
type Control interface {
	Interface() string
	IsMock() bool
	Status(ctx context.Context) (Status, error)
	Scan(ctx context.Context) ([]ScanResult, error)
	ListSaved() ([]SavedNetwork, error)
	AddOrUpdateNetwork(ctx context.Context, req AddNetworkRequest) error
	DeleteNetwork(ctx context.Context, ssid string) error
	Connect(ctx context.Context, ssid string) error
	SetCountry(ctx context.Context, country string) error
	// APUp makes the interface an access point, APDown a client again.
	APUp(ctx context.Context, cfg APConfig) error
	APDown(ctx context.Context) error
}

var _ Control = (*Manager)(nil)

// Options configures a Wi-Fi Manager.
type Options struct {
	// Interface is the wireless interface name (default: "wlan0").
	Interface string
	// ConfPath is the path to wpa_supplicant.conf
	// (default: "/etc/wpa_supplicant/wpa_supplicant.conf").
	ConfPath string
	// Mock forces safe in-memory mock mode even on Linux.
	Mock bool
	// Runner overrides OS command execution. When nil on non-Linux hosts,
	// Manager automatically runs in Mock mode.
	Runner CmdRunner
	// PersistLBU triggers "lbu commit -d" after configuration writes on
	// Alpine Linux diskless installations.
	PersistLBU bool
	// ScanWait overrides the pause between `wpa_cli scan` and `scan_results`.
	// When zero, defaults to 1500ms for real OS execution and 0 for injected Runners.
	ScanWait time.Duration
}

// RSSIToPercent converts a Wi-Fi RSSI value in dBm to a 0..100 quality percentage.
// Standard mapping: <= -100 dBm -> 0%, >= -50 dBm -> 100%, linear in between.
// A zero or positive value (indicating unknown/unreported RSSI) returns 0.
func RSSIToPercent(rssi int) int {
	if rssi >= 0 || rssi <= -100 {
		return 0
	}
	if rssi >= -50 {
		return 100
	}
	return 2 * (rssi + 100)
}

// FreqToChannel converts a Wi-Fi center frequency in MHz (2.4 GHz, 5 GHz, or 6 GHz)
// to its IEEE 802.11 channel number. Returns 0 for unrecognized frequencies.
func FreqToChannel(freqMHz int) int {
	switch {
	case freqMHz >= 2412 && freqMHz <= 2472:
		if (freqMHz-2407)%5 == 0 {
			return (freqMHz - 2407) / 5
		}
		return 0
	case freqMHz == 2484:
		return 14
	case freqMHz >= 5180 && freqMHz <= 5885:
		if (freqMHz-5000)%5 == 0 {
			return (freqMHz - 5000) / 5
		}
		return 0
	case freqMHz == 5935:
		return 2
	case freqMHz >= 5955 && freqMHz <= 7115:
		if (freqMHz-5950)%5 == 0 {
			return (freqMHz - 5950) / 5
		}
		return 0
	default:
		return 0
	}
}

// ParseSecurityFlags maps wpa_cli scan_results flags (e.g. "[WPA2-PSK-CCMP][ESS]")
// to a normalized security label: "WPA3", "WPA2", "WPA", "WEP", or "OPEN".
func ParseSecurityFlags(flags string) string {
	upper := strings.ToUpper(flags)
	switch {
	case strings.Contains(upper, "WPA3") || strings.Contains(upper, "SAE"):
		return "WPA3"
	case strings.Contains(upper, "WPA2") || strings.Contains(upper, "RSN"):
		return "WPA2"
	case strings.Contains(upper, "WPA"):
		return "WPA"
	case strings.Contains(upper, "WEP"):
		return "WEP"
	default:
		return "OPEN"
	}
}

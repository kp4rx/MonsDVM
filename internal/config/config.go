package config

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Config holds the complete unified configuration for MonsDVM (combining
// MMDVMHost, DMRGateway, OLED display, and the embedded web dashboard).
type Config struct {
	Profile  ProfileInfo     `json:"profile"`
	General  GeneralConfig   `json:"general"`
	Info     InfoConfig      `json:"info"`
	Modem    ModemConfig     `json:"modem"`
	DMR      DMRConfig       `json:"dmr"`
	Modes    ModesConfig     `json:"modes"`
	Beacon   BeaconConfig    `json:"beacon"`
	OLED     OLEDConfig      `json:"oled"`
	Screen   ScreenConfig    `json:"screen"`
	Networks []NetworkConfig `json:"networks"`
	Web      WebConfig       `json:"web"`
	WiFi     WiFiConfig      `json:"wifi"`
	Flasher  FlasherConfig   `json:"flasher"`

	Telemetry TelemetryConfig `json:"telemetry"`
	Remote    RemoteConfig    `json:"remote"`
	Update    UpdateConfig    `json:"update"`

	Log LogConfig `json:"log"`
}

type GeneralConfig struct {
	Callsign string `json:"callsign"`
	ID       uint32 `json:"id"`
	Timeout  int    `json:"timeout"` // Transmit timeout seconds (default 240)
	Duplex   bool   `json:"duplex"`  // True for dual-hat full duplex

	// Memory cleanup, 20-400: lower uses less memory and more processor.
	// 0 = automatic (50), 100 = Go's standard behaviour. See docs/memory.md.
	GCPercent int `json:"gc_percent,omitempty"`
}

type InfoConfig struct {
	RXFrequency uint32  `json:"rx_frequency"` // Hz (e.g. 439450000)
	TXFrequency uint32  `json:"tx_frequency"` // Hz (e.g. 434450000)
	Power       uint32  `json:"power"`        // Watts
	Latitude    float64 `json:"latitude"`
	Longitude   float64 `json:"longitude"`
	Height      int     `json:"height"`
	Location    string  `json:"location"`
	Description string  `json:"description"`
	URL         string  `json:"url"`
}

type ModemConfig struct {
	Hardware        string  `json:"hardware,omitempty"` // Preset ID e.g. "lshsdualhatgpio", "mmdvmhshat", "zumspotgpio", "custom"
	Protocol        string  `json:"protocol"`           // "uart" or "mock"
	Port            string  `json:"port"`               // e.g. "/dev/ttyAMA0", "/dev/ttyACM0", "/dev/ttyUSB0"
	Speed           int     `json:"speed"`              // e.g. 115200
	RXInvert        bool    `json:"rx_invert"`
	TXInvert        bool    `json:"tx_invert"`
	PTTInvert       bool    `json:"ptt_invert"`
	TXDelay         int     `json:"tx_delay"`     // ms (e.g. 100)
	RXOffset        int     `json:"rx_offset"`    // Hz
	TXOffset        int     `json:"tx_offset"`    // Hz
	DMRDelay        int     `json:"dmr_delay"`    // samples
	RXLevel         float64 `json:"rx_level"`     // 0..100
	TXLevel         float64 `json:"tx_level"`     // 0..100
	DMRTXLevel      float64 `json:"dmr_tx_level"` // 0..100
	RFLevel         float64 `json:"rf_level"`     // 0..100
	RXDCOffset      int     `json:"rx_dc_offset"`
	TXDCOffset      int     `json:"tx_dc_offset"`
	UseCOSAsLockout bool    `json:"use_cos_as_lockout"`
	RSSIMappingFile string  `json:"rssi_mapping_file"`
	Debug           bool    `json:"debug"`
}

// MinListHours is the shortest time between automatic downloads of a list: 7 days.
const MinListHours = 7 * 24

// BeaconConfig is the station's callsign in Morse code, which FM radios can hear.
type BeaconConfig struct {
	Enable bool `json:"enable"`
	// Minutes is from versions before 1.0. It is read, so that old files and pages
	// still work, and dropped by Normalize.
	Minutes any `json:"minutes,omitempty"`
}

type DMRConfig struct {
	Enable         bool   `json:"enable"`
	ID             uint32 `json:"id"`
	ColorCode      uint8  `json:"color_code"` // 0..15
	SelfOnly       bool   `json:"self_only"`
	EmbeddedLCOnly bool   `json:"embedded_lc_only"`
	DumpTAData     bool   `json:"dump_ta_data"`
	CallHang       int    `json:"call_hang"` // seconds (default 3)
	TXHang         int    `json:"tx_hang"`   // seconds (default 4)
	Slot1          bool   `json:"slot1"`
	Slot2          bool   `json:"slot2"`
	Jitter         int    `json:"jitter"` // ms (default 360)
	OVCM           uint8  `json:"ovcm"`   // 0=off, 1=RX, 2=TX, 3=both
	DMRIdFile      string `json:"dmr_id_file"`
	DMRIdURL       string `json:"dmr_id_url,omitempty"`
	DMRIdReloadHrs int    `json:"dmr_id_reload_hrs"`
	RFTimeout      int    `json:"rf_timeout"`
	NetTimeout     int    `json:"net_timeout"`
}

// ScreenConfig controls the home page shown on a monitor (HDMI).
type ScreenConfig struct {
	Enable bool   `json:"enable"`
	Theme  string `json:"theme"` // "dark" or "light"
	// SaverMinutes is the idle time before the screensaver, one of
	// ScreenSaverMinutes. 0 turns it off.
	SaverMinutes int `json:"screensaver_minutes"`
}

// ScreenSaverMinutes are the choices offered in the settings.
var ScreenSaverMinutes = []int{0, 1, 3, 5, 15, 25, 30, 45, 60}

type OLEDConfig struct {
	Preset          string `json:"preset,omitempty"` // e.g. "oled-ssd1306-096-rot", "oled-sh1106-130", "none", "custom"
	Enable          bool   `json:"enable"`
	Type            int    `json:"type"`        // 3 = SSD1306 0.96" 128x64, 6 = SH1106 1.3" 128x64
	I2CBus          string `json:"i2c_bus"`     // "/dev/i2c-1"
	I2CAddress      uint8  `json:"i2c_address"` // 0x3C (60)
	Brightness      uint8  `json:"brightness"`  // 0..255 (0 uses default contrast)
	Invert          bool   `json:"invert"`
	Scroll          bool   `json:"scroll"`
	Rotate          bool   `json:"rotate"` // 180-degree flip
	LogoScreensaver bool   `json:"logo_screensaver"`
}

// RewriteRule models DMRGateway TGRewrite, PCRewrite, TypeRewrite, SrcRewrite.
type RewriteRule struct {
	FromSlot uint8  `json:"from_slot"`
	FromID   uint32 `json:"from_id"`
	ToSlot   uint8  `json:"to_slot"`
	ToID     uint32 `json:"to_id"`
	Range    uint32 `json:"range"` // Used by TGRewrite, PCRewrite, SrcRewrite (default 1)
}

// SlotList represents a list of DMR timeslots (1 and/or 2).
// Unlike raw []uint8 (which encoding/json base64-encodes as []byte), SlotList
// always marshals as a standard JSON number array (e.g. [1,2]) and unmarshals
// both JSON number arrays and legacy base64 strings (e.g. "AQI=").
type SlotList []uint8

func (s SlotList) MarshalJSON() ([]byte, error) {
	if s == nil {
		return []byte("null"), nil
	}
	ints := make([]int, len(s))
	for i, v := range s {
		ints[i] = int(v)
	}
	return json.Marshal(ints)
}

func (s *SlotList) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*s = nil
		return nil
	}
	// Accept standard JSON array of numbers: [1, 2]
	if trimmed[0] == '[' {
		var ints []int
		if err := json.Unmarshal(data, &ints); err != nil {
			return err
		}
		out := make(SlotList, 0, len(ints))
		for _, v := range ints {
			if v >= 0 && v <= 255 {
				out = append(out, uint8(v))
			}
		}
		*s = out
		return nil
	}
	// Backwards compatibility: accept legacy Go []uint8 base64 string (e.g. "AQI=")
	var b64 string
	if err := json.Unmarshal(data, &b64); err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return err
	}
	*s = SlotList(raw)
	return nil
}

type NetworkConfig struct {
	Name         string        `json:"name"`
	Enabled      bool          `json:"enabled"`
	Address      string        `json:"address"`
	Port         int           `json:"port"`
	LocalPort    int           `json:"local_port,omitempty"` // 0 = ephemeral
	Password     string        `json:"password"`
	ID           uint32        `json:"id,omitempty"`          // Overrides DMR.ID if non-zero
	Options      string        `json:"options,omitempty"`     // Optional RPTO string
	TGListURL    string        `json:"tg_list_url,omitempty"` // Optional custom TG directory JSON/CSV URL
	Location     bool          `json:"location"`              // Send GPS/Info in RPTC
	Debug        bool          `json:"debug"`
	HidePrefix   bool          `json:"hide_prefix,omitempty"` // Show talkgroups without the dialing prefix
	TGRewrites   []RewriteRule `json:"tg_rewrites,omitempty"`
	PCRewrites   []RewriteRule `json:"pc_rewrites,omitempty"`
	TypeRewrites []RewriteRule `json:"type_rewrites,omitempty"`
	SrcRewrites  []RewriteRule `json:"src_rewrites,omitempty"`
	PassAllTG    SlotList      `json:"pass_all_tg"` // Slots (1 and/or 2)
	PassAllPC    SlotList      `json:"pass_all_pc"` // Slots (1 and/or 2)
}

type WebConfig struct {
	Enable          bool   `json:"enable"`
	ListenAddr      string `json:"listen_addr"` // e.g. ":8080" or ":80"
	Username        string `json:"username,omitempty"`
	Password        string `json:"password,omitempty"`
	BrandMeisterKey string `json:"brandmeister_api_key,omitempty"`
	BMFavoritesFile string `json:"bm_favorites_file,omitempty"`
	TGIFTGFile      string `json:"tgif_tg_file,omitempty"`
	TGIFStaticToken string `json:"tgif_static_token,omitempty"` // belongs to one hotspot ID
}

type WiFiConfig struct {
	Interface          string `json:"interface,omitempty"`             // default "wlan0"
	ConfPath           string `json:"conf_path,omitempty"`             // default "/etc/wpa_supplicant/wpa_supplicant.conf"
	APEnable           *bool  `json:"ap_enable,omitempty"`             // nil or true = Auto-AP fallback enabled when Wi-Fi unreachable
	APSSID             string `json:"ap_ssid,omitempty"`               // default "MonsDVM-Setup"
	APPassword         string `json:"ap_password"`                     // "" = open network (default); 8..63 chars for WPA2
	APChannel          int    `json:"ap_channel,omitempty"`            // default 6 (1..11)
	APIP               string `json:"ap_ip,omitempty"`                 // default "192.168.50.1" (/24)
	APTimeoutSec       int    `json:"ap_timeout_sec,omitempty"`        // default 60s before falling back to AP
	APRetryIntervalSec int    `json:"ap_retry_interval_sec,omitempty"` // default 0 (off); >0 retries client Wi-Fi periodically
}

// EffectiveAPEnable returns whether Auto-AP captive portal fallback is enabled
// (defaults to true when omitted from older config files).
func (w WiFiConfig) EffectiveAPEnable() bool {
	if w.APEnable == nil {
		return true
	}
	return *w.APEnable
}

// BoolPtr is a small helper returning a pointer to a bool value.
func BoolPtr(v bool) *bool { return &v }

type FlasherConfig struct {
	STM32FlashPath   string `json:"stm32flash_path,omitempty"`
	Boot0Pin         int    `json:"boot0_pin,omitempty"` // default 20
	ResetPin         int    `json:"reset_pin,omitempty"` // default 21
	AutoSwapPolarity bool   `json:"auto_swap_polarity"`
}

type LogConfig struct {
	Level string `json:"level"` // "debug", "info", "warn", "error"
}

// DefaultConfig returns sensible defaults tuned for a Raspberry Pi Zero W +
// LoneStar Dual MMDVM Hat + 0.96" SSD1306 I2C OLED.
func DefaultConfig() *Config {
	return &Config{
		General: GeneralConfig{
			Callsign: "N0CALL",
			ID:       1234567,
			Timeout:  240,
			Duplex:   true,
		},
		Info: InfoConfig{
			RXFrequency: 439450000,
			TXFrequency: 434450000,
			Power:       1,
			Location:    "Earth",
			Description: "MonsDVM Hotspot",
			URL:         DefaultInfoURL,
		},
		Modem: ModemConfig{
			Protocol:        "uart",
			Port:            "/dev/ttyAMA0",
			Speed:           115200,
			RXInvert:        false,
			TXInvert:        true,
			PTTInvert:       false,
			TXDelay:         100,
			RXLevel:         50,
			TXLevel:         50,
			DMRTXLevel:      50,
			RFLevel:         100,
			RSSIMappingFile: "/etc/monsdvm/RSSI.dat",
		},
		Modes: ModesConfig{ // all off
			DStar: DStarConfig{AckReply: true, URCallLinks: true},
			YSF:   YSFConfig{WiresX: true},
			NXDN:  NXDNConfig{RAN: 1},
		},
		DMR: DMRConfig{
			Enable:         true,
			ID:             1234567,
			ColorCode:      1,
			SelfOnly:       true,
			CallHang:       3,
			TXHang:         4,
			Slot1:          true,
			Slot2:          true,
			Jitter:         360,
			DMRIdFile:      "/var/lib/monsdvm/DMRIds.dat",
			DMRIdURL:       "https://radioid.net/static/user.csv",
			DMRIdReloadHrs: MinListHours,
			RFTimeout:      20,
			NetTimeout:     20,
		},
		OLED: OLEDConfig{
			Enable:          true,
			Type:            3, // 0.96" SSD1306
			I2CBus:          "/dev/i2c-1",
			I2CAddress:      0x3C,
			Brightness:      0,
			Invert:          false,
			Scroll:          true,
			Rotate:          true,
			LogoScreensaver: true,
		},
		Screen: ScreenConfig{Enable: true, Theme: "dark", SaverMinutes: 15}, // idle until a monitor is connected
		Networks: []NetworkConfig{
			{
				Name:     "BrandMeister",
				Enabled:  false,
				Address:  "3102.master.brandmeister.network",
				Port:     62031,
				Password: "passw0rd",
				Location: true,
				TGRewrites: []RewriteRule{
					{FromSlot: 2, FromID: 9, ToSlot: 2, ToID: 9, Range: 1},
				},
				PCRewrites: []RewriteRule{
					{FromSlot: 2, FromID: 94000, ToSlot: 2, ToID: 4000, Range: 1001},
				},
				TypeRewrites: []RewriteRule{
					{FromSlot: 2, FromID: 9990, ToSlot: 2, ToID: 9990, Range: 1},
				},
				SrcRewrites: []RewriteRule{
					{FromSlot: 2, FromID: 4000, ToSlot: 2, ToID: 9, Range: 1001},
				},
				PassAllTG: []uint8{1, 2},
				PassAllPC: []uint8{1, 2},
			},
		},
		Web: WebConfig{
			Enable:          true,
			ListenAddr:      ":8080",
			BMFavoritesFile: "/etc/monsdvm/bm-favorites.json",
			TGIFTGFile:      "/var/lib/monsdvm/tgif-talkgroups.txt",
		},
		WiFi: WiFiConfig{
			Interface:          "wlan0",
			ConfPath:           "/etc/wpa_supplicant/wpa_supplicant.conf",
			APEnable:           BoolPtr(true),
			APSSID:             "MonsDVM-Setup",
			APChannel:          6,
			APIP:               "192.168.50.1",
			APTimeoutSec:       60,
			APRetryIntervalSec: 0,
		},
		Flasher: FlasherConfig{
			Boot0Pin:         20,
			ResetPin:         21,
			AutoSwapPolarity: true,
		},
		Telemetry: TelemetryConfig{Enable: true}, // the user can opt out
		Update:    UpdateConfig{Day: "sunday", Time: "04:00", TimeZone: "UTC", WaitIdle: true},
		Log: LogConfig{
			Level: "info",
		},
	}
}

// LoadJSON reads a MonsDVM JSON config file, applying defaults for omitted fields.
func LoadJSON(path string) (*Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// encoding/json decodes into existing slice elements, so a default network
	// left in place would lend its password and rewrites to the user's first one.
	defaultNetworks := cfg.Networks
	cfg.Networks = nil
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	var present struct {
		Networks json.RawMessage `json:"networks"`
	}
	if err := json.Unmarshal(data, &present); err == nil && len(present.Networks) == 0 {
		cfg.Networks = defaultNetworks
	}
	// Older versions left empty pass-all lists out of the file and then ran the
	// first network with the default lists. Keep those hotspots routing the same
	// way. Current versions always write both keys, so "off" is explicit.
	var keys []map[string]json.RawMessage
	if err := json.Unmarshal(present.Networks, &keys); err == nil && len(keys) > 0 {
		if _, ok := keys[0]["pass_all_tg"]; !ok {
			cfg.Networks[0].PassAllTG = defaultNetworks[0].PassAllTG
		}
		if _, ok := keys[0]["pass_all_pc"]; !ok {
			cfg.Networks[0].PassAllPC = defaultNetworks[0].PassAllPC
		}
	}
	cfg.Normalize()
	return cfg, nil
}

// SaveJSON writes the configuration atomically to path. It does not change cfg,
// which may already be in use.
func SaveJSON(path string, cfg *Config) error {
	cp := *cfg
	cp.Networks = slices.Clone(cfg.Networks)
	cfg = &cp
	cfg.Normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync() // a power cut must not leave an empty file behind
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// DefaultInfoURL is the website that the networks show for a hotspot, until its owner enters one.
const DefaultInfoURL = "https://monsdvm.kp4rx.com"

// oldInfoURL was the default up to the first 1.1. Nobody has that account.
const oldInfoURL = "https://github.com/monsdvm"

// Normalize fills derived defaults and clamps values to valid ranges.
func (c *Config) Normalize() {
	c.Profile.normalize()
	c.Telemetry.Server = strings.TrimSpace(c.Telemetry.Server)
	c.Remote.Server = strings.TrimSpace(c.Remote.Server)
	c.Update.normalize()
	if g := &c.General; g.GCPercent < 0 {
		g.GCPercent = 0
	} else if g.GCPercent > 0 {
		g.GCPercent = min(max(g.GCPercent, 20), 400)
	}
	if c.Screen.Theme = strings.ToLower(strings.TrimSpace(c.Screen.Theme)); c.Screen.Theme != "light" {
		c.Screen.Theme = "dark"
	}
	// Other values become the next longer choice.
	saver := ScreenSaverMinutes[len(ScreenSaverMinutes)-1]
	for _, m := range ScreenSaverMinutes {
		if c.Screen.SaverMinutes <= m {
			saver = m
			break
		}
	}
	c.Screen.SaverMinutes = saver
	c.Modes.normalize()
	c.Beacon.Minutes = nil
	if c.Info.URL == oldInfoURL {
		c.Info.URL = DefaultInfoURL
	}
	if c.General.Timeout <= 0 {
		c.General.Timeout = 240
	}
	if c.DMR.ID == 0 {
		c.DMR.ID = c.General.ID
	}
	if c.General.ID == 0 {
		c.General.ID = c.DMR.ID
	}
	if c.DMR.ColorCode > 15 {
		c.DMR.ColorCode = 1
	}
	if c.DMR.CallHang <= 0 {
		c.DMR.CallHang = 3
	}
	if c.DMR.TXHang <= 0 {
		c.DMR.TXHang = 4
	}
	if c.DMR.Jitter <= 0 {
		c.DMR.Jitter = 360
	}
	if c.DMR.RFTimeout <= 0 {
		c.DMR.RFTimeout = 20
	}
	if c.DMR.NetTimeout <= 0 {
		c.DMR.NetTimeout = 20
	}
	if c.DMR.DMRIdReloadHrs < 0 {
		c.DMR.DMRIdReloadHrs = 0
	} else if c.DMR.DMRIdReloadHrs > 0 {
		c.DMR.DMRIdReloadHrs = max(c.DMR.DMRIdReloadHrs, MinListHours)
	}
	if c.DMR.DMRIdURL == "" {
		c.DMR.DMRIdURL = "https://radioid.net/static/user.csv"
	}
	if c.Modem.Speed <= 0 {
		c.Modem.Speed = 115200
	}
	if c.Modem.Protocol == "" {
		c.Modem.Protocol = "uart"
	}
	if c.OLED.I2CBus == "" {
		c.OLED.I2CBus = "/dev/i2c-1"
	}
	if c.OLED.I2CAddress == 0 {
		c.OLED.I2CAddress = 0x3C
	}
	if c.OLED.Type == 0 {
		c.OLED.Type = 3
	}
	if c.Web.ListenAddr == "" {
		c.Web.ListenAddr = ":8080"
	}
	if c.WiFi.Interface == "" {
		c.WiFi.Interface = "wlan0"
	}
	if c.WiFi.ConfPath == "" {
		c.WiFi.ConfPath = "/etc/wpa_supplicant/wpa_supplicant.conf"
	}
	if c.Flasher.Boot0Pin == 0 && c.Flasher.ResetPin == 0 {
		c.Flasher.Boot0Pin = 20
		c.Flasher.ResetPin = 21
		c.Flasher.AutoSwapPolarity = true
	}
	if c.Log.Level == "" {
		c.Log.Level = "info"
	}
	for i := range c.Networks {
		if c.Networks[i].Port <= 0 {
			c.Networks[i].Port = 62031
		}
		if c.Networks[i].ID == 0 {
			c.Networks[i].ID = c.DMR.ID
		}
		for j := range c.Networks[i].TGRewrites {
			if c.Networks[i].TGRewrites[j].Range == 0 {
				c.Networks[i].TGRewrites[j].Range = 1
			}
		}
		for j := range c.Networks[i].PCRewrites {
			if c.Networks[i].PCRewrites[j].Range == 0 {
				c.Networks[i].PCRewrites[j].Range = 1
			}
		}
		for j := range c.Networks[i].SrcRewrites {
			if c.Networks[i].SrcRewrites[j].Range == 0 {
				c.Networks[i].SrcRewrites[j].Range = 1
			}
		}
		for j := range c.Networks[i].TypeRewrites {
			if c.Networks[i].TypeRewrites[j].Range == 0 {
				c.Networks[i].TypeRewrites[j].Range = 1
			}
		}
	}
}

// ImportWPSD imports existing WPSD/Pi-Star /etc/mmdvmhost and /etc/dmrgateway INI files.
func ImportWPSD(mmdvmHostPath, dmrGatewayPath string) (*Config, error) {
	cfg := DefaultConfig()
	cfg.Networks = nil

	if mmdvmHostPath != "" {
		sec, err := parseINI(mmdvmHostPath)
		if err != nil {
			return nil, fmt.Errorf("read mmdvmhost INI: %w", err)
		}
		applyMMDVMHostINI(cfg, sec)
	}
	if dmrGatewayPath != "" {
		sec, err := parseINI(dmrGatewayPath)
		if err != nil {
			return nil, fmt.Errorf("read dmrgateway INI: %w", err)
		}
		applyDMRGatewayINI(cfg, sec)
	}
	cfg.Normalize()
	return cfg, nil
}

type iniKV struct {
	Key string
	Val string
}

func parseINI(path string) (map[string][]iniKV, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	sections := make(map[string][]iniKV)
	cur := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			cur = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		k := strings.TrimSpace(line[:eq])
		v := strings.TrimSpace(line[eq+1:])
		v = strings.Trim(v, `"`)
		sections[cur] = append(sections[cur], iniKV{Key: k, Val: v})
	}
	return sections, sc.Err()
}

func parseBool(s string) bool {
	return s == "1" || strings.EqualFold(s, "true") || strings.EqualFold(s, "yes")
}

func parseInt(s string, def int) int {
	v, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return v
}

func parseUint32(s string, def uint32) uint32 {
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return def
	}
	return uint32(v)
}

func parseFloat(s string, def float64) float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return def
	}
	return v
}

func applyMMDVMHostINI(cfg *Config, sections map[string][]iniKV) {
	for _, kv := range sections["General"] {
		switch kv.Key {
		case "Callsign":
			cfg.General.Callsign = kv.Val
		case "Id":
			cfg.General.ID = parseUint32(kv.Val, cfg.General.ID)
		case "Timeout":
			cfg.General.Timeout = parseInt(kv.Val, cfg.General.Timeout)
		case "Duplex":
			cfg.General.Duplex = parseBool(kv.Val)
		case "Display":
			cfg.OLED.Enable = strings.EqualFold(kv.Val, "OLED")
		}
	}
	for _, kv := range sections["CW Id"] {
		switch kv.Key {
		case "Enable":
			cfg.Beacon.Enable = parseBool(kv.Val) // its interval is not taken over
		}
	}
	for _, kv := range sections["Info"] {
		switch kv.Key {
		case "RXFrequency":
			cfg.Info.RXFrequency = parseUint32(kv.Val, cfg.Info.RXFrequency)
		case "TXFrequency":
			cfg.Info.TXFrequency = parseUint32(kv.Val, cfg.Info.TXFrequency)
		case "Power":
			cfg.Info.Power = parseUint32(kv.Val, cfg.Info.Power)
		case "Latitude":
			cfg.Info.Latitude = parseFloat(kv.Val, cfg.Info.Latitude)
		case "Longitude":
			cfg.Info.Longitude = parseFloat(kv.Val, cfg.Info.Longitude)
		case "Height":
			cfg.Info.Height = parseInt(kv.Val, cfg.Info.Height)
		case "Location":
			cfg.Info.Location = kv.Val
		case "Description":
			cfg.Info.Description = kv.Val
		case "URL":
			cfg.Info.URL = kv.Val
		}
	}
	for _, kv := range sections["DMR Id Lookup"] {
		switch kv.Key {
		case "File":
			cfg.DMR.DMRIdFile = kv.Val
		case "Time":
			cfg.DMR.DMRIdReloadHrs = parseInt(kv.Val, cfg.DMR.DMRIdReloadHrs)
		}
	}
	for _, kv := range sections["Modem"] {
		switch kv.Key {
		case "Hardware":
			cfg.Modem.Hardware = kv.Val
		case "Protocol":
			cfg.Modem.Protocol = kv.Val
		case "Port", "UARTPort":
			if kv.Val != "" {
				cfg.Modem.Port = kv.Val
			}
		case "UARTSpeed":
			cfg.Modem.Speed = parseInt(kv.Val, cfg.Modem.Speed)
		case "RXInvert":
			cfg.Modem.RXInvert = parseBool(kv.Val)
		case "TXInvert":
			cfg.Modem.TXInvert = parseBool(kv.Val)
		case "PTTInvert":
			cfg.Modem.PTTInvert = parseBool(kv.Val)
		case "TXDelay":
			cfg.Modem.TXDelay = parseInt(kv.Val, cfg.Modem.TXDelay)
		case "RXOffset":
			cfg.Modem.RXOffset = parseInt(kv.Val, cfg.Modem.RXOffset)
		case "TXOffset":
			cfg.Modem.TXOffset = parseInt(kv.Val, cfg.Modem.TXOffset)
		case "DMRDelay":
			cfg.Modem.DMRDelay = parseInt(kv.Val, cfg.Modem.DMRDelay)
		case "RXLevel":
			cfg.Modem.RXLevel = parseFloat(kv.Val, cfg.Modem.RXLevel)
		case "TXLevel":
			cfg.Modem.TXLevel = parseFloat(kv.Val, cfg.Modem.TXLevel)
		case "DMRTXLevel":
			cfg.Modem.DMRTXLevel = parseFloat(kv.Val, cfg.Modem.DMRTXLevel)
		case "RFLevel":
			cfg.Modem.RFLevel = parseFloat(kv.Val, cfg.Modem.RFLevel)
		case "RXDCOffset":
			cfg.Modem.RXDCOffset = parseInt(kv.Val, cfg.Modem.RXDCOffset)
		case "TXDCOffset":
			cfg.Modem.TXDCOffset = parseInt(kv.Val, cfg.Modem.TXDCOffset)
		case "UseCOSAsLockout":
			cfg.Modem.UseCOSAsLockout = parseBool(kv.Val)
		case "RSSIMappingFile":
			cfg.Modem.RSSIMappingFile = kv.Val
		case "Debug":
			cfg.Modem.Debug = parseBool(kv.Val)
		}
	}
	for _, kv := range sections["DMR"] {
		switch kv.Key {
		case "Enable":
			cfg.DMR.Enable = parseBool(kv.Val)
		case "Id":
			cfg.DMR.ID = parseUint32(kv.Val, cfg.DMR.ID)
		case "ColorCode":
			cfg.DMR.ColorCode = uint8(parseInt(kv.Val, int(cfg.DMR.ColorCode)))
		case "SelfOnly":
			cfg.DMR.SelfOnly = parseBool(kv.Val)
		case "EmbeddedLCOnly":
			cfg.DMR.EmbeddedLCOnly = parseBool(kv.Val)
		case "DumpTAData":
			cfg.DMR.DumpTAData = parseBool(kv.Val)
		case "CallHang":
			cfg.DMR.CallHang = parseInt(kv.Val, cfg.DMR.CallHang)
		case "TXHang":
			cfg.DMR.TXHang = parseInt(kv.Val, cfg.DMR.TXHang)
		case "OVCM":
			cfg.DMR.OVCM = uint8(parseInt(kv.Val, 0))
		}
	}
	for _, kv := range sections["DMR Network"] {
		switch kv.Key {
		case "Slot1":
			cfg.DMR.Slot1 = parseBool(kv.Val)
		case "Slot2":
			cfg.DMR.Slot2 = parseBool(kv.Val)
		case "Jitter":
			cfg.DMR.Jitter = parseInt(kv.Val, cfg.DMR.Jitter)
		}
	}
	for _, kv := range sections["OLED"] {
		switch kv.Key {
		case "Type":
			cfg.OLED.Type = parseInt(kv.Val, cfg.OLED.Type)
		case "Brightness":
			cfg.OLED.Brightness = uint8(parseInt(kv.Val, int(cfg.OLED.Brightness)))
		case "Invert":
			cfg.OLED.Invert = parseBool(kv.Val)
		case "Scroll":
			cfg.OLED.Scroll = parseBool(kv.Val)
		case "Rotate":
			cfg.OLED.Rotate = parseBool(kv.Val)
		case "LogoScreensaver":
			cfg.OLED.LogoScreensaver = parseBool(kv.Val)
		}
	}
}

func parseRewriteRule(val string, hasRange bool) (RewriteRule, bool) {
	parts := strings.Split(val, ",")
	need := 4
	if hasRange {
		need = 5
	}
	if len(parts) < need {
		// Some INI entries omit Range (default 1)
		if len(parts) < 4 {
			return RewriteRule{}, false
		}
	}
	r := RewriteRule{
		FromSlot: uint8(parseInt(strings.TrimSpace(parts[0]), 0)),
		FromID:   parseUint32(strings.TrimSpace(parts[1]), 0),
		ToSlot:   uint8(parseInt(strings.TrimSpace(parts[2]), 0)),
		ToID:     parseUint32(strings.TrimSpace(parts[3]), 0),
		Range:    1,
	}
	if len(parts) >= 5 {
		r.Range = parseUint32(strings.TrimSpace(parts[4]), 1)
	}
	if r.FromSlot < 1 || r.FromSlot > 2 || r.ToSlot < 1 || r.ToSlot > 2 {
		return RewriteRule{}, false
	}
	return r, true
}

func applyDMRGatewayINI(cfg *Config, sections map[string][]iniKV) {
	for _, kv := range sections["General"] {
		switch kv.Key {
		case "RFTimeout":
			cfg.DMR.RFTimeout = parseInt(kv.Val, cfg.DMR.RFTimeout)
		case "NetTimeout":
			cfg.DMR.NetTimeout = parseInt(kv.Val, cfg.DMR.NetTimeout)
		}
	}
	for n := 1; n <= 6; n++ {
		secName := fmt.Sprintf("DMR Network %d", n)
		kvs, ok := sections[secName]
		if !ok {
			continue
		}
		net := NetworkConfig{
			Name: secName,
			Port: 62031,
		}
		for _, kv := range kvs {
			switch {
			case kv.Key == "Enabled":
				net.Enabled = parseBool(kv.Val)
			case kv.Key == "Name":
				net.Name = kv.Val
			case kv.Key == "Address":
				net.Address = kv.Val
			case kv.Key == "Port":
				net.Port = parseInt(kv.Val, 62031)
			case kv.Key == "Local":
				net.LocalPort = parseInt(kv.Val, 0)
			case kv.Key == "Password":
				net.Password = kv.Val
			case kv.Key == "Id":
				net.ID = parseUint32(kv.Val, 0)
			case kv.Key == "Options":
				net.Options = kv.Val
			case kv.Key == "Location":
				net.Location = parseBool(kv.Val)
			case kv.Key == "Debug":
				net.Debug = parseBool(kv.Val)
			case strings.HasPrefix(kv.Key, "TGRewrite"):
				if r, ok := parseRewriteRule(kv.Val, true); ok {
					net.TGRewrites = append(net.TGRewrites, r)
				}
			case strings.HasPrefix(kv.Key, "PCRewrite"):
				if r, ok := parseRewriteRule(kv.Val, true); ok {
					net.PCRewrites = append(net.PCRewrites, r)
				}
			case strings.HasPrefix(kv.Key, "TypeRewrite"):
				if r, ok := parseRewriteRule(kv.Val, false); ok {
					net.TypeRewrites = append(net.TypeRewrites, r)
				}
			case strings.HasPrefix(kv.Key, "SrcRewrite"):
				if r, ok := parseRewriteRule(kv.Val, true); ok {
					net.SrcRewrites = append(net.SrcRewrites, r)
				}
			case strings.HasPrefix(kv.Key, "PassAllTG"):
				slot := uint8(parseInt(kv.Val, 0))
				if slot == 1 || slot == 2 {
					net.PassAllTG = append(net.PassAllTG, slot)
				}
			case strings.HasPrefix(kv.Key, "PassAllPC"):
				slot := uint8(parseInt(kv.Val, 0))
				if slot == 1 || slot == 2 {
					net.PassAllPC = append(net.PassAllPC, slot)
				}
			}
		}
		cfg.Networks = append(cfg.Networks, net)
	}
}

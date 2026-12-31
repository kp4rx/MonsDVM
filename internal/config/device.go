package config

// DefaultMQTTServer receives telemetry and carries remote management if the
// configuration names no other server. Set at build time:
//
//	-ldflags "-X monsdvm/internal/config.DefaultMQTTServer=wss://host"
//
// While it is empty and none is configured, nothing is sent.
var DefaultMQTTServer = ""

// DefaultUpdateServer offers the signed updates if the configuration names no
// other server, e.g. "https://host". Set at build time like DefaultMQTTServer.
var DefaultUpdateServer = ""

// UpdateConfig controls software updates (docs/updates.md).
type UpdateConfig struct {
	Check    bool   `json:"check"` // look for updates regularly
	Auto     bool   `json:"auto"`  // install them at Day and Time
	Day      string `json:"day"`   // "daily" or "monday" to "sunday"
	Time     string `json:"time"`  // "HH:MM" in TimeZone
	TimeZone string `json:"time_zone"`
	Server   string `json:"server"` // "" for DefaultUpdateServer
}

// Address returns the server to use, "" for none.
func (u UpdateConfig) Address() string {
	if u.Server != "" {
		return u.Server
	}
	return DefaultUpdateServer
}

// The profile that new profiles take their station data from. It always exists.
const (
	BasicProfileID   = "basic"
	basicProfileName = "Default"
)

// ProfileInfo tells which profile a configuration belongs to.
type ProfileInfo struct {
	ID   string `json:"id"` // also its file name
	Name string `json:"name"`
}

// MQTTServer is the server for telemetry or remote management.
type MQTTServer struct {
	Server string `json:"server"` // "wss://host", "mqtts://host:8883" or "mqtt://host:1883"; "" for DefaultMQTTServer
	// Only for servers with their own accounts; normally the hotspot's own ID
	// and secret are used.
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// Address returns the server to use, "" for none.
func (s MQTTServer) Address() string {
	if s.Server != "" {
		return s.Server
	}
	return DefaultMQTTServer
}

// TelemetryConfig controls the usage statistics (docs/telemetry.md).
type TelemetryConfig struct {
	Enable bool `json:"enable"`
	MQTTServer
}

// RemoteConfig controls remote management (docs/remote-protocol.md).
type RemoteConfig struct {
	Enable bool `json:"enable"`
	MQTTServer
	Key string `json:"key,omitempty"` // secret shared with the consoles, hexadecimal
}

// KeepDevice copies to dst what belongs to the hotspot and not to a profile:
// login, Wi-Fi, firmware flasher, telemetry, remote management and updates. Switching
// profiles or a remote change must never lock the owner out or change what they
// agreed to.
func KeepDevice(dst, src *Config) {
	dst.Web.Enable = src.Web.Enable
	dst.Web.ListenAddr = src.Web.ListenAddr
	dst.Web.Username = src.Web.Username
	dst.Web.Password = src.Web.Password
	dst.WiFi = src.WiFi
	if src.WiFi.APEnable != nil {
		dst.WiFi.APEnable = BoolPtr(*src.WiFi.APEnable)
	}
	dst.Flasher = src.Flasher
	dst.Telemetry = src.Telemetry
	dst.Remote = src.Remote
	dst.Update = src.Update
}

// KeepPaths copies the file and device paths. A remote change must not choose
// which files this program, running as root, writes to.
func KeepPaths(dst, src *Config) {
	dst.Modem.Port = src.Modem.Port
	dst.Modem.Protocol = src.Modem.Protocol
	dst.Modem.RSSIMappingFile = src.Modem.RSSIMappingFile
	dst.OLED.I2CBus = src.OLED.I2CBus
	dst.DMR.DMRIdFile = src.DMR.DMRIdFile
	dst.Web.BMFavoritesFile = src.Web.BMFavoritesFile
	dst.Web.TGIFTGFile = src.Web.TGIFTGFile
}

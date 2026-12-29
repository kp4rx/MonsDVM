package wifi

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// HeaderDirective represents a top-level or extra key=value line in wpa_supplicant.conf.
type HeaderDirective struct {
	Key   string
	Value string
}

// WPAConfig represents a parsed wpa_supplicant.conf file.
type WPAConfig struct {
	Headers  []HeaderDirective
	Networks []WPANetwork
}

// WPANetwork represents a single network={ ... } block in wpa_supplicant.conf.
type WPANetwork struct {
	SSID     string
	PSK      string
	PSKIsHex bool
	KeyMgmt  string
	Priority int
	HasPrio  bool
	ScanSSID int
	Disabled int
	Extra    []HeaderDirective
}

// ValidateSSID verifies that ssid is non-empty, <= 32 bytes, valid UTF-8,
// and free of control characters, quotes, or backslashes that could corrupt
// or inject directives into wpa_supplicant.conf.
func ValidateSSID(ssid string) error {
	if len(ssid) == 0 {
		return fmt.Errorf("%w: must not be empty", ErrInvalidSSID)
	}
	if len(ssid) > 32 {
		return fmt.Errorf("%w: length %d exceeds 32 bytes", ErrInvalidSSID, len(ssid))
	}
	if !utf8.ValidString(ssid) {
		return fmt.Errorf("%w: must be valid UTF-8", ErrInvalidSSID)
	}
	for i := 0; i < len(ssid); i++ {
		b := ssid[i]
		if b < 0x20 || b == 0x7f || b == '"' || b == '\\' {
			return fmt.Errorf("%w: contains disallowed character 0x%02x", ErrInvalidSSID, b)
		}
	}
	return nil
}

// ValidatePSK checks that psk is either:
//   - empty (open network),
//   - 64 hexadecimal characters (pre-computed 256-bit PSK), or
//   - 8..63 printable ASCII characters without quotes or backslashes.
//
// It returns isHex=true when psk is a 64-character hex PSK.
func ValidatePSK(psk string) (isHex bool, err error) {
	if psk == "" {
		return false, nil
	}
	if len(psk) == 64 && isHexString(psk) {
		return true, nil
	}
	if len(psk) < 8 || len(psk) > 63 {
		return false, fmt.Errorf("%w: must be 8..63 ASCII characters or 64 hex characters", ErrInvalidPSK)
	}
	for i := 0; i < len(psk); i++ {
		b := psk[i]
		if b < 0x20 || b > 0x7e || b == '"' || b == '\\' {
			return false, fmt.Errorf("%w: contains disallowed character 0x%02x", ErrInvalidPSK, b)
		}
	}
	return false, nil
}

// ValidateCountry checks that country is a 2-letter uppercase ISO 3166-1 alpha-2 code (e.g. "US").
func ValidateCountry(country string) error {
	if len(country) != 2 || country[0] < 'A' || country[0] > 'Z' || country[1] < 'A' || country[1] > 'Z' {
		return fmt.Errorf("%w: %q (must be 2 uppercase ASCII letters)", ErrInvalidCountry, country)
	}
	return nil
}

func isHexString(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}

// DefaultWPAConfig returns a clean baseline configuration compatible with both
// Alpine Linux and Raspberry Pi OS.
func DefaultWPAConfig() *WPAConfig {
	return &WPAConfig{
		Headers: []HeaderDirective{
			{Key: "ctrl_interface", Value: "/var/run/wpa_supplicant"},
			{Key: "ap_scan", Value: "1"},
			{Key: "update_config", Value: "1"},
		},
	}
}

// EnsureDefaultHeaders inserts standard wpa_supplicant header directives if missing.
func (c *WPAConfig) EnsureDefaultHeaders() {
	defaults := []HeaderDirective{
		{Key: "ctrl_interface", Value: "/var/run/wpa_supplicant"},
		{Key: "ap_scan", Value: "1"},
		{Key: "update_config", Value: "1"},
	}
	for _, d := range defaults {
		if _, ok := c.GetHeader(d.Key); !ok {
			c.Headers = append(c.Headers, d)
		}
	}
}

// GetHeader returns the value of a top-level directive, if present.
func (c *WPAConfig) GetHeader(key string) (string, bool) {
	for _, h := range c.Headers {
		if h.Key == key {
			return h.Value, true
		}
	}
	return "", false
}

// SetHeader updates an existing top-level directive or appends a new one.
func (c *WPAConfig) SetHeader(key, value string) {
	for i := range c.Headers {
		if c.Headers[i].Key == key {
			c.Headers[i].Value = value
			return
		}
	}
	c.Headers = append(c.Headers, HeaderDirective{Key: key, Value: value})
}

// Country returns the configured regulatory domain country code, if any.
func (c *WPAConfig) Country() string {
	v, _ := c.GetHeader("country")
	return v
}

// SavedNetworks converts the config's network blocks into safe SavedNetwork summaries
// without exposing PSK values.
func (c *WPAConfig) SavedNetworks() []SavedNetwork {
	out := make([]SavedNetwork, 0, len(c.Networks))
	for i, n := range c.Networks {
		km := n.KeyMgmt
		if km == "" {
			if n.PSK != "" {
				km = "WPA-PSK"
			} else {
				km = "NONE"
			}
		}
		out = append(out, SavedNetwork{
			Index:    i,
			SSID:     n.SSID,
			HasPSK:   n.PSK != "",
			KeyMgmt:  km,
			Priority: n.Priority,
			Hidden:   n.ScanSSID == 1,
			Disabled: n.Disabled == 1,
		})
	}
	return out
}

// UpsertNetwork updates an existing network block matching req.SSID or appends a new one.
func (c *WPAConfig) UpsertNetwork(req AddNetworkRequest) error {
	if err := ValidateSSID(req.SSID); err != nil {
		return err
	}
	isHex, err := ValidatePSK(req.PSK)
	if err != nil {
		return err
	}
	if req.Country != "" {
		if err := ValidateCountry(req.Country); err != nil {
			return err
		}
		c.SetHeader("country", req.Country)
	}

	net := WPANetwork{
		SSID:     req.SSID,
		PSK:      req.PSK,
		PSKIsHex: isHex,
		Priority: req.Priority,
		HasPrio:  req.Priority != 0,
	}
	if req.PSK == "" {
		net.KeyMgmt = "NONE"
	} else {
		net.KeyMgmt = "WPA-PSK"
	}
	if req.Hidden {
		net.ScanSSID = 1
	}

	for i := range c.Networks {
		if c.Networks[i].SSID == req.SSID {
			net.Extra = c.Networks[i].Extra
			c.Networks[i] = net
			return nil
		}
	}
	c.Networks = append(c.Networks, net)
	return nil
}

// DeleteNetwork removes all network blocks matching ssid. Returns true if at least one was removed.
func (c *WPAConfig) DeleteNetwork(ssid string) bool {
	kept := c.Networks[:0]
	removed := false
	for _, n := range c.Networks {
		if n.SSID == ssid {
			removed = true
			continue
		}
		kept = append(kept, n)
	}
	c.Networks = kept
	return removed
}

// Format serializes WPAConfig to canonical wpa_supplicant.conf text.
func (c *WPAConfig) Format() string {
	var b strings.Builder
	for _, h := range c.Headers {
		fmt.Fprintf(&b, "%s=%s\n", h.Key, h.Value)
	}
	for _, n := range c.Networks {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("network={\n")
		fmt.Fprintf(&b, "\tssid=\"%s\"\n", n.SSID)
		if n.PSK != "" {
			if n.PSKIsHex {
				fmt.Fprintf(&b, "\tpsk=%s\n", n.PSK)
			} else {
				fmt.Fprintf(&b, "\tpsk=\"%s\"\n", n.PSK)
			}
			km := n.KeyMgmt
			if km == "" {
				km = "WPA-PSK"
			}
			fmt.Fprintf(&b, "\tkey_mgmt=%s\n", km)
		} else {
			km := n.KeyMgmt
			if km == "" {
				km = "NONE"
			}
			fmt.Fprintf(&b, "\tkey_mgmt=%s\n", km)
		}
		if n.HasPrio || n.Priority != 0 {
			fmt.Fprintf(&b, "\tpriority=%d\n", n.Priority)
		}
		if n.ScanSSID == 1 {
			b.WriteString("\tscan_ssid=1\n")
		}
		if n.Disabled == 1 {
			b.WriteString("\tdisabled=1\n")
		}
		for _, e := range n.Extra {
			fmt.Fprintf(&b, "\t%s=%s\n", e.Key, e.Value)
		}
		b.WriteString("}\n")
	}
	return b.String()
}

// ParseWPAConf parses wpa_supplicant.conf content into a WPAConfig.
func ParseWPAConf(content string) (*WPAConfig, error) {
	cfg := &WPAConfig{}
	var cur *WPANetwork

	sc := bufio.NewScanner(strings.NewReader(content))
	lineNum := 0
	for sc.Scan() {
		lineNum++
		line := strings.TrimSpace(stripComment(sc.Text()))
		if line == "" {
			continue
		}

		if cur == nil {
			if isNetworkStart(line) {
				cur = &WPANetwork{}
				// Handle optional inline content after '{'
				rest := strings.TrimSpace(line[strings.IndexByte(line, '{')+1:])
				if rest != "" {
					if idx := strings.IndexByte(rest, '}'); idx >= 0 {
						inner := strings.TrimSpace(rest[:idx])
						if inner != "" {
							parseNetworkKV(cur, inner)
						}
						cfg.Networks = append(cfg.Networks, *cur)
						cur = nil
					} else {
						parseNetworkKV(cur, rest)
					}
				}
				continue
			}

			eq := strings.IndexByte(line, '=')
			if eq <= 0 {
				continue
			}
			key := strings.TrimSpace(line[:eq])
			val := strings.TrimSpace(line[eq+1:])
			if key != "" {
				cfg.SetHeader(key, val)
			}
			continue
		}

		// Inside network={ ... } block.
		if line == "}" {
			cfg.Networks = append(cfg.Networks, *cur)
			cur = nil
			continue
		}

		// Handle trailing '}' on the same line as a directive.
		closing := false
		if strings.HasSuffix(line, "}") && !isInsideQuotes(line, len(line)-1) {
			line = strings.TrimSpace(line[:len(line)-1])
			closing = true
		}
		if line != "" {
			parseNetworkKV(cur, line)
		}
		if closing {
			cfg.Networks = append(cfg.Networks, *cur)
			cur = nil
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if cur != nil {
		return nil, fmt.Errorf("unterminated network block near line %d", lineNum)
	}
	return cfg, nil
}

// ReadWPAConf reads and parses a wpa_supplicant.conf file from disk.
func ReadWPAConf(path string) (*WPAConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseWPAConf(string(data))
}

// WriteWPAConf atomically writes cfg to path with 0600 permissions using a
// temporary file in the same directory followed by Sync and os.Rename.
func WriteWPAConf(path string, cfg *WPAConfig) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create wpa_supplicant dir: %w", err)
	}

	tmpFile, err := os.CreateTemp(dir, ".wpa_supplicant.conf.*.tmp")
	if err != nil {
		return fmt.Errorf("create temp wpa_supplicant.conf: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("chmod temp wpa_supplicant.conf: %w", err)
	}
	if _, err := tmpFile.WriteString(cfg.Format()); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write temp wpa_supplicant.conf: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("sync temp wpa_supplicant.conf: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp wpa_supplicant.conf: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename wpa_supplicant.conf: %w", err)
	}
	cleanup = false
	return nil
}

func isNetworkStart(line string) bool {
	eq := strings.IndexByte(line, '=')
	if eq <= 0 {
		return false
	}
	if strings.TrimSpace(line[:eq]) != "network" {
		return false
	}
	rest := strings.TrimSpace(line[eq+1:])
	return strings.HasPrefix(rest, "{")
}

func parseNetworkKV(n *WPANetwork, line string) {
	eq := strings.IndexByte(line, '=')
	if eq <= 0 {
		return
	}
	key := strings.TrimSpace(line[:eq])
	rawVal := strings.TrimSpace(line[eq+1:])
	val, quoted := unquoteWPA(rawVal)

	switch key {
	case "ssid":
		n.SSID = val
	case "psk":
		n.PSK = val
		n.PSKIsHex = !quoted && len(val) == 64 && isHexString(val)
	case "key_mgmt":
		n.KeyMgmt = val
	case "priority":
		if p, err := strconv.Atoi(val); err == nil {
			n.Priority = p
			n.HasPrio = true
		}
	case "scan_ssid":
		if v, err := strconv.Atoi(val); err == nil {
			n.ScanSSID = v
		}
	case "disabled":
		if v, err := strconv.Atoi(val); err == nil {
			n.Disabled = v
		}
	default:
		n.Extra = append(n.Extra, HeaderDirective{Key: key, Value: rawVal})
	}
}

func stripComment(line string) string {
	inQuotes := false
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inQuotes {
			escaped = true
			continue
		}
		if c == '"' {
			inQuotes = !inQuotes
			continue
		}
		if c == '#' && !inQuotes {
			return line[:i]
		}
	}
	return line
}

func isInsideQuotes(line string, pos int) bool {
	inQuotes := false
	escaped := false
	for i := 0; i < pos && i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inQuotes {
			escaped = true
			continue
		}
		if c == '"' {
			inQuotes = !inQuotes
		}
	}
	return inQuotes
}

func unquoteWPA(s string) (string, bool) {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return s, false
	}
	inner := s[1 : len(s)-1]
	if !strings.ContainsRune(inner, '\\') {
		return inner, true
	}
	var b strings.Builder
	b.Grow(len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && i+1 < len(inner) {
			i++
			b.WriteByte(inner[i])
			continue
		}
		b.WriteByte(inner[i])
	}
	return b.String(), true
}

package wifi

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultInterface = "wlan0"
	defaultConfPath  = "/etc/wpa_supplicant/wpa_supplicant.conf"
	defaultScanWait  = 1500 * time.Millisecond
)

// ExecRunner executes commands on the host OS using os/exec.
type ExecRunner struct{}

// Run executes name with args using exec.CommandContext and returns combined output.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// Manager controls Wi-Fi scanning, connection state, and wpa_supplicant.conf persistence.
type Manager struct {
	iface      string
	confPath   string
	mock       bool
	runner     CmdRunner
	ownRunner  bool
	persistLBU bool
	scanWait   time.Duration
	ipLookup   func(iface string) string

	mu          sync.Mutex
	mockConf    *WPAConfig
	mockCurrent string
}

// NewManager creates a Wi-Fi Manager from opts.
// When opts.Mock is true, or when running on a non-Linux OS with opts.Runner == nil,
// Manager operates in safe in-memory mock mode.
func NewManager(opts Options) *Manager {
	iface := opts.Interface
	if iface == "" {
		iface = defaultInterface
	}
	confPath := opts.ConfPath
	if confPath == "" {
		confPath = defaultConfPath
	}

	mock := opts.Mock || (opts.Runner == nil && runtime.GOOS != "linux")
	runner := opts.Runner
	ownRunner := false
	if !mock && runner == nil {
		runner = ExecRunner{}
		ownRunner = true
	}

	scanWait := opts.ScanWait
	if scanWait == 0 && ownRunner {
		scanWait = defaultScanWait
	}

	m := &Manager{
		iface:      iface,
		confPath:   confPath,
		mock:       mock,
		runner:     runner,
		ownRunner:  ownRunner,
		persistLBU: opts.PersistLBU,
		scanWait:   scanWait,
		ipLookup:   lookupInterfaceIPv4,
	}

	if mock {
		m.initMockState()
	}
	return m
}

// Interface returns the name of the wireless interface.
func (m *Manager) Interface() string { return m.iface }

// IsMock reports whether the manager is running in mock mode.
func (m *Manager) IsMock() bool {
	return m.mock
}

func (m *Manager) initMockState() {
	cfg := DefaultWPAConfig()
	cfg.SetHeader("country", "US")
	cfg.Networks = []WPANetwork{
		{
			SSID:     "ShackWiFi",
			PSK:      "mockpassphrase1",
			KeyMgmt:  "WPA-PSK",
			Priority: 10,
			HasPrio:  true,
		},
		{
			SSID:     "FieldHotspot",
			PSK:      "mockpassphrase2",
			KeyMgmt:  "WPA-PSK",
			Priority: 5,
			HasPrio:  true,
		},
	}
	m.mockConf = cfg
	m.mockCurrent = "ShackWiFi"
}

// Status returns the current Wi-Fi link status, RSSI, frequency, IP address, and country code.
func (m *Manager) Status(ctx context.Context) (Status, error) {
	if m.mock {
		m.mu.Lock()
		defer m.mu.Unlock()
		st := Status{
			Interface: m.iface,
			Available: true,
			State:     "MOCK",
			Country:   m.mockConf.Country(),
		}
		if m.mockCurrent != "" {
			st.Connected = true
			st.SSID = m.mockCurrent
			st.BSSID = "dc:a6:32:01:23:45"
			st.IPAddress = "192.168.1.42"
			st.FreqMHz = 2437
			st.Channel = FreqToChannel(2437)
			st.RSSIdBm = -54
			st.SignalPercent = RSSIToPercent(-54)
		} else {
			st.State = "DISCONNECTED"
		}
		return st, nil
	}

	st := Status{
		Interface: m.iface,
		Country:   m.readCountry(),
	}

	out, err := m.runner.Run(ctx, "wpa_cli", "-i", m.iface, "status")
	if err != nil {
		st.Available = false
		st.State = "UNAVAILABLE"
		if m.ipLookup != nil {
			st.IPAddress = m.ipLookup(m.iface)
		}
		return st, err
	}

	st.Available = true
	parseWPAStatus(string(out), &st)
	st.Connected = st.State == "COMPLETED" && st.SSID != ""

	if pollOut, pollErr := m.runner.Run(ctx, "wpa_cli", "-i", m.iface, "signal_poll"); pollErr == nil {
		parseSignalPoll(string(pollOut), &st)
	}

	if st.FreqMHz > 0 && st.Channel == 0 {
		st.Channel = FreqToChannel(st.FreqMHz)
	}
	if st.RSSIdBm != 0 {
		st.SignalPercent = RSSIToPercent(st.RSSIdBm)
	}
	if st.IPAddress == "" && m.ipLookup != nil {
		st.IPAddress = m.ipLookup(m.iface)
	}
	return st, nil
}

// Scan discovers nearby Wi-Fi networks using wpa_cli (falling back to iw dev scan).
// Hidden/empty SSIDs are skipped, duplicate SSIDs are deduplicated keeping the strongest RSSI,
// results are sorted descending by RSSI, and the currently connected SSID is flagged.
func (m *Manager) Scan(ctx context.Context) ([]ScanResult, error) {
	if m.mock {
		m.mu.Lock()
		current := m.mockCurrent
		m.mu.Unlock()

		samples := []ScanResult{
			{SSID: "ShackWiFi", BSSID: "dc:a6:32:01:23:45", FreqMHz: 2437, RSSIdBm: -54, Security: "WPA2"},
			{SSID: "HamClub5G", BSSID: "aa:bb:cc:11:22:33", FreqMHz: 5180, RSSIdBm: -63, Security: "WPA3"},
			{SSID: "FieldHotspot", BSSID: "02:1a:11:ff:ee:01", FreqMHz: 2462, RSSIdBm: -72, Security: "WPA2"},
			{SSID: "CoffeeGuest", BSSID: "44:55:66:77:88:99", FreqMHz: 2412, RSSIdBm: -81, Security: "OPEN"},
		}
		return finalizeScanResults(samples, current), nil
	}

	currentSSID := ""
	if statusOut, err := m.runner.Run(ctx, "wpa_cli", "-i", m.iface, "status"); err == nil {
		var tmp Status
		parseWPAStatus(string(statusOut), &tmp)
		if tmp.State == "COMPLETED" {
			currentSSID = tmp.SSID
		}
	}

	raw, wpaErr := m.scanViaWPACLI(ctx)
	if wpaErr == nil {
		return finalizeScanResults(raw, currentSSID), nil
	}

	// Fallback to `iw dev <iface> scan`.
	iwOut, iwErr := m.runner.Run(ctx, "iw", "dev", m.iface, "scan")
	if iwErr != nil {
		return nil, fmt.Errorf("wifi scan failed (wpa_cli: %v; iw: %w)", wpaErr, iwErr)
	}
	return finalizeScanResults(parseIWScan(string(iwOut)), currentSSID), nil
}

func (m *Manager) scanViaWPACLI(ctx context.Context) ([]ScanResult, error) {
	out, err := m.runner.Run(ctx, "wpa_cli", "-i", m.iface, "scan")
	trimmed := strings.TrimSpace(string(out))
	if err != nil && !strings.Contains(trimmed, "FAIL-BUSY") {
		return nil, err
	}
	if err == nil && strings.HasPrefix(trimmed, "FAIL") && !strings.Contains(trimmed, "FAIL-BUSY") {
		return nil, fmt.Errorf("wpa_cli scan failed: %s", trimmed)
	}

	if m.scanWait > 0 {
		t := time.NewTimer(m.scanWait)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		}
	}

	resOut, err := m.runner.Run(ctx, "wpa_cli", "-i", m.iface, "scan_results")
	if err != nil {
		return nil, err
	}
	resTrimmed := strings.TrimSpace(string(resOut))
	if strings.HasPrefix(resTrimmed, "FAIL") {
		return nil, fmt.Errorf("wpa_cli scan_results failed: %s", resTrimmed)
	}
	return parseWPAScanResults(string(resOut)), nil
}

// ListSaved returns all networks stored in wpa_supplicant.conf without exposing PSKs.
func (m *Manager) ListSaved() ([]SavedNetwork, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.mock {
		return m.mockConf.SavedNetworks(), nil
	}

	cfg, err := ReadWPAConf(m.confPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []SavedNetwork{}, nil
		}
		return nil, err
	}
	return cfg.SavedNetworks(), nil
}

// AddOrUpdateNetwork validates and writes a network into wpa_supplicant.conf,
// reloads wpa_supplicant via `wpa_cli reconfigure`, and optionally persists with `lbu`.
func (m *Manager) AddOrUpdateNetwork(ctx context.Context, req AddNetworkRequest) error {
	if err := ValidateSSID(req.SSID); err != nil {
		return err
	}
	if _, err := ValidatePSK(req.PSK); err != nil {
		return err
	}
	if req.Country != "" {
		if err := ValidateCountry(req.Country); err != nil {
			return err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.mock {
		return m.mockConf.UpsertNetwork(req)
	}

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
	if err := m.reconfigure(ctx); err != nil {
		return err
	}
	m.maybePersistLBU(ctx)
	return nil
}

// DeleteNetwork removes the named SSID from wpa_supplicant.conf, reloads wpa_supplicant,
// and optionally persists with `lbu`.
func (m *Manager) DeleteNetwork(ctx context.Context, ssid string) error {
	if ssid == "" {
		return fmt.Errorf("%w: must not be empty", ErrInvalidSSID)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.mock {
		if !m.mockConf.DeleteNetwork(ssid) {
			return fmt.Errorf("%w: %q", ErrNetworkNotFound, ssid)
		}
		if m.mockCurrent == ssid {
			m.mockCurrent = ""
		}
		return nil
	}

	cfg, err := ReadWPAConf(m.confPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %q", ErrNetworkNotFound, ssid)
		}
		return err
	}
	if !cfg.DeleteNetwork(ssid) {
		return fmt.Errorf("%w: %q", ErrNetworkNotFound, ssid)
	}
	if err := WriteWPAConf(m.confPath, cfg); err != nil {
		return err
	}
	if err := m.reconfigure(ctx); err != nil {
		return err
	}
	m.maybePersistLBU(ctx)
	return nil
}

// Connect switches the interface to a saved network by finding its network id via
// `wpa_cli list_networks` and calling `select_network <id>`, falling back to `reconfigure`.
func (m *Manager) Connect(ctx context.Context, ssid string) error {
	if ssid == "" {
		return fmt.Errorf("%w: must not be empty", ErrInvalidSSID)
	}

	if m.mock {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, n := range m.mockConf.Networks {
			if n.SSID == ssid {
				m.mockCurrent = ssid
				return nil
			}
		}
		return fmt.Errorf("%w: %q", ErrNetworkNotFound, ssid)
	}

	id, found, listErr := m.findNetworkID(ctx, ssid)
	if listErr == nil && found {
		return m.selectNetwork(ctx, id)
	}

	// Fall back to reconfigure (either list_networks failed or conf was updated externally).
	if err := m.reconfigure(ctx); err != nil {
		return err
	}
	if listErr != nil {
		return nil
	}

	id, found, err := m.findNetworkID(ctx, ssid)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: %q", ErrNetworkNotFound, ssid)
	}
	return m.selectNetwork(ctx, id)
}

// SetCountry validates a 2-letter uppercase ISO country code, updates country= in
// wpa_supplicant.conf, reloads wpa_supplicant, and optionally persists with `lbu`.
func (m *Manager) SetCountry(ctx context.Context, country string) error {
	if err := ValidateCountry(country); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.mock {
		m.mockConf.SetHeader("country", country)
		return nil
	}

	cfg, err := m.loadOrInitConf()
	if err != nil {
		return err
	}
	cfg.SetHeader("country", country)
	if err := WriteWPAConf(m.confPath, cfg); err != nil {
		return err
	}
	if err := m.reconfigure(ctx); err != nil {
		return err
	}
	m.maybePersistLBU(ctx)
	return nil
}

func (m *Manager) loadOrInitConf() (*WPAConfig, error) {
	cfg, err := ReadWPAConf(m.confPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultWPAConfig(), nil
		}
		return nil, err
	}
	cfg.EnsureDefaultHeaders()
	return cfg, nil
}

func (m *Manager) readCountry() string {
	cfg, err := ReadWPAConf(m.confPath)
	if err != nil {
		return ""
	}
	return cfg.Country()
}

func (m *Manager) reconfigure(ctx context.Context) error {
	// While the interface is an access point, wpa_supplicant runs with other settings.
	// Reloading would disconnect the phone that is just sending the new ones; the client
	// reads them when it starts.
	if _, err := os.Stat(apConfPath); err == nil {
		return nil
	}
	out, err := m.runner.Run(ctx, "wpa_cli", "-i", m.iface, "reconfigure")
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(string(out))
	if strings.HasPrefix(trimmed, "FAIL") {
		return fmt.Errorf("wpa_cli reconfigure failed: %s", trimmed)
	}
	return nil
}

func (m *Manager) selectNetwork(ctx context.Context, id int) error {
	out, err := m.runner.Run(ctx, "wpa_cli", "-i", m.iface, "select_network", strconv.Itoa(id))
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(string(out))
	if strings.HasPrefix(trimmed, "FAIL") {
		return fmt.Errorf("wpa_cli select_network %d failed: %s", id, trimmed)
	}
	return nil
}

func (m *Manager) findNetworkID(ctx context.Context, ssid string) (int, bool, error) {
	out, err := m.runner.Run(ctx, "wpa_cli", "-i", m.iface, "list_networks")
	if err != nil {
		return 0, false, err
	}
	return parseListNetworks(string(out), ssid)
}

func (m *Manager) maybePersistLBU(ctx context.Context) {
	if !m.persistLBU || m.runner == nil {
		return
	}
	if m.ownRunner {
		if _, err := exec.LookPath("lbu"); err != nil {
			return
		}
	}
	lbuCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, _ = m.runner.Run(lbuCtx, "lbu", "commit", "-d")
}

func parseWPAStatus(out string, st *Status) {
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := line[:eq]
		val := line[eq+1:]
		switch key {
		case "wpa_state":
			st.State = val
		case "ssid":
			st.SSID = decodeWPASSID(val)
		case "bssid":
			st.BSSID = strings.ToLower(val)
		case "ip_address":
			st.IPAddress = val
		case "freq":
			if f, err := strconv.Atoi(val); err == nil {
				st.FreqMHz = f
				st.Channel = FreqToChannel(f)
			}
		}
	}
}

func parseSignalPoll(out string, st *Status) {
	trimmed := strings.TrimSpace(out)
	if strings.HasPrefix(trimmed, "FAIL") {
		return
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := line[:eq]
		val := line[eq+1:]
		switch key {
		case "RSSI":
			if r, err := strconv.Atoi(val); err == nil {
				st.RSSIdBm = r
				st.SignalPercent = RSSIToPercent(r)
			}
		case "FREQUENCY":
			if f, err := strconv.Atoi(val); err == nil && f > 0 && st.FreqMHz == 0 {
				st.FreqMHz = f
				st.Channel = FreqToChannel(f)
			}
		}
	}
}

func parseWPAScanResults(out string) []ScanResult {
	var results []ScanResult
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "bssid /") || strings.HasPrefix(trimmed, "Selected interface") {
			continue
		}
		cols := strings.SplitN(line, "\t", 5)
		if len(cols) < 5 {
			continue
		}
		ssid := decodeWPASSID(strings.TrimRight(cols[4], "\r\n"))
		if ssid == "" {
			continue
		}
		freq, _ := strconv.Atoi(strings.TrimSpace(cols[1]))
		rssi, _ := strconv.Atoi(strings.TrimSpace(cols[2]))
		results = append(results, ScanResult{
			SSID:     ssid,
			BSSID:    strings.ToLower(strings.TrimSpace(cols[0])),
			FreqMHz:  freq,
			RSSIdBm:  rssi,
			Security: ParseSecurityFlags(cols[3]),
		})
	}
	return results
}

func parseIWScan(out string) []ScanResult {
	type iwEntry struct {
		bssid      string
		freq       int
		rssi       int
		ssid       string
		hasSAE     bool
		hasRSN     bool
		hasWPA     bool
		hasPrivacy bool
	}

	var entries []iwEntry
	var cur *iwEntry
	inRSN := false

	flush := func() {
		if cur != nil {
			entries = append(entries, *cur)
			cur = nil
		}
	}

	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		raw := sc.Text()
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "BSS ") {
			flush()
			inRSN = false
			bssid := strings.TrimPrefix(line, "BSS ")
			if idx := strings.IndexAny(bssid, "( \t"); idx > 0 {
				bssid = bssid[:idx]
			}
			cur = &iwEntry{bssid: strings.ToLower(strings.TrimSpace(bssid))}
			continue
		}
		if cur == nil {
			continue
		}

		// Reset section flag on non-nested bullet lines.
		if !strings.HasPrefix(line, "*") {
			inRSN = false
		}

		switch {
		case strings.HasPrefix(line, "freq:"):
			fStr := strings.TrimSpace(strings.TrimPrefix(line, "freq:"))
			if f, err := strconv.ParseFloat(fStr, 64); err == nil {
				cur.freq = int(math.Round(f))
			}
		case strings.HasPrefix(line, "signal:"):
			sStr := strings.TrimSpace(strings.TrimPrefix(line, "signal:"))
			fields := strings.Fields(sStr)
			if len(fields) > 0 {
				if r, err := strconv.ParseFloat(fields[0], 64); err == nil {
					cur.rssi = int(math.Round(r))
				}
			}
		case strings.HasPrefix(line, "SSID:"):
			cur.ssid = decodeWPASSID(strings.TrimSpace(strings.TrimPrefix(line, "SSID:")))
		case strings.HasPrefix(line, "capability:"):
			if strings.Contains(line, "Privacy") {
				cur.hasPrivacy = true
			}
		case strings.HasPrefix(line, "RSN:"):
			cur.hasRSN = true
			inRSN = true
		case strings.HasPrefix(line, "WPA:"):
			cur.hasWPA = true
		case inRSN && strings.Contains(strings.ToUpper(line), "SAE"):
			cur.hasSAE = true
		}
	}
	flush()

	results := make([]ScanResult, 0, len(entries))
	for _, e := range entries {
		if e.ssid == "" {
			continue
		}
		sec := "OPEN"
		switch {
		case e.hasSAE:
			sec = "WPA3"
		case e.hasRSN:
			sec = "WPA2"
		case e.hasWPA:
			sec = "WPA"
		case e.hasPrivacy:
			sec = "WEP"
		}
		results = append(results, ScanResult{
			SSID:     e.ssid,
			BSSID:    e.bssid,
			FreqMHz:  e.freq,
			RSSIdBm:  e.rssi,
			Security: sec,
		})
	}
	return results
}

func finalizeScanResults(raw []ScanResult, currentSSID string) []ScanResult {
	bestBySSID := make(map[string]ScanResult, len(raw))
	for _, r := range raw {
		if r.SSID == "" {
			continue
		}
		r.Channel = FreqToChannel(r.FreqMHz)
		r.SignalPercent = RSSIToPercent(r.RSSIdBm)
		r.Connected = currentSSID != "" && r.SSID == currentSSID

		if existing, ok := bestBySSID[r.SSID]; !ok || r.RSSIdBm > existing.RSSIdBm {
			bestBySSID[r.SSID] = r
		}
	}

	out := make([]ScanResult, 0, len(bestBySSID))
	for _, r := range bestBySSID {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RSSIdBm != out[j].RSSIdBm {
			return out[i].RSSIdBm > out[j].RSSIdBm
		}
		return out[i].SSID < out[j].SSID
	})
	return out
}

func parseListNetworks(out, targetSSID string) (int, bool, error) {
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "network id") || strings.HasPrefix(trimmed, "Selected interface") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) < 2 {
			continue
		}
		id, err := strconv.Atoi(strings.TrimSpace(cols[0]))
		if err != nil {
			continue
		}
		ssid := decodeWPASSID(cols[1])
		if ssid == targetSSID {
			return id, true, nil
		}
	}
	return 0, false, sc.Err()
}

// decodeWPASSID decodes wpa_supplicant printf-encoded SSID strings (e.g. \xHH escapes).
// All-NUL hidden SSIDs (e.g. \x00\x00\x00\x00) decode to the empty string.
func decodeWPASSID(s string) string {
	if s == "" {
		return ""
	}
	var buf []byte
	if !strings.ContainsRune(s, '\\') {
		buf = []byte(s)
	} else {
		buf = make([]byte, 0, len(s))
		for i := 0; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				switch s[i+1] {
				case 'x':
					if i+3 < len(s) {
						if b, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
							buf = append(buf, byte(b))
							i += 3
							continue
						}
					}
				case '\\':
					buf = append(buf, '\\')
					i++
					continue
				case '"':
					buf = append(buf, '"')
					i++
					continue
				case 'n':
					buf = append(buf, '\n')
					i++
					continue
				case 'r':
					buf = append(buf, '\r')
					i++
					continue
				case 't':
					buf = append(buf, '\t')
					i++
					continue
				}
			}
			buf = append(buf, s[i])
		}
	}
	allZero := true
	for _, b := range buf {
		if b != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return ""
	}
	return string(buf)
}

func lookupInterfaceIPv4(ifaceName string) string {
	iface, err := net.InterfaceByName(ifaceName)
	if err != nil {
		return ""
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if ip4 := ipNet.IP.To4(); ip4 != nil {
			return ip4.String()
		}
	}
	return ""
}

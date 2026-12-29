package wifi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
)

type cmdCall struct {
	name string
	args []string
}

type mockRunner struct {
	mu      sync.Mutex
	calls   []cmdCall
	handler func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func (r *mockRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	cp := make([]string, len(args))
	copy(cp, args)
	r.calls = append(r.calls, cmdCall{name: name, args: cp})
	h := r.handler
	r.mu.Unlock()
	if h == nil {
		return []byte("OK\n"), nil
	}
	return h(ctx, name, args...)
}

func (r *mockRunner) hasCall(name string, args ...string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if c.name == name && reflect.DeepEqual(c.args, args) {
			return true
		}
	}
	return false
}

func TestHelpers(t *testing.T) {
	// RSSIToPercent
	rssiCases := []struct {
		rssi int
		want int
	}{
		{0, 0},
		{10, 0},
		{-110, 0},
		{-100, 0},
		{-90, 20},
		{-75, 50},
		{-60, 80},
		{-50, 100},
		{-35, 100},
	}
	for _, tc := range rssiCases {
		if got := RSSIToPercent(tc.rssi); got != tc.want {
			t.Errorf("RSSIToPercent(%d) = %d, want %d", tc.rssi, got, tc.want)
		}
	}

	// FreqToChannel
	freqCases := []struct {
		freq int
		want int
	}{
		{2412, 1},
		{2437, 6},
		{2462, 11},
		{2472, 13},
		{2484, 14},
		{5180, 36},
		{5200, 40},
		{5745, 149},
		{5825, 165},
		{5955, 1},
		{2413, 0},
		{0, 0},
	}
	for _, tc := range freqCases {
		if got := FreqToChannel(tc.freq); got != tc.want {
			t.Errorf("FreqToChannel(%d) = %d, want %d", tc.freq, got, tc.want)
		}
	}

	// ParseSecurityFlags
	flagCases := []struct {
		flags string
		want  string
	}{
		{"[WPA2-PSK+SAE-CCMP][SAE-H2E][ESS]", "WPA3"},
		{"[WPA3-SAE-CCMP][ESS]", "WPA3"},
		{"[WPA2-PSK-CCMP][ESS]", "WPA2"},
		{"[RSN-PSK-CCMP][ESS]", "WPA2"},
		{"[WPA-PSK-TKIP][ESS]", "WPA"},
		{"[WEP][ESS]", "WEP"},
		{"[ESS]", "OPEN"},
		{"", "OPEN"},
	}
	for _, tc := range flagCases {
		if got := ParseSecurityFlags(tc.flags); got != tc.want {
			t.Errorf("ParseSecurityFlags(%q) = %q, want %q", tc.flags, got, tc.want)
		}
	}
}

func TestWPAConfParseRoundTripAndMutation(t *testing.T) {
	hexPSK := strings.Repeat("a1b2c3d4", 8) // 64 hex chars
	sample := fmt.Sprintf(`# MonsDVM wpa_supplicant config
ctrl_interface=DIR=/var/run/wpa_supplicant GROUP=netdev
ap_scan=1
update_config=1
country=US

network={
	ssid="Home WiFi" # inline comment
	psk="my#secret!pass"
	key_mgmt=WPA-PSK
	priority=10
	proto=RSN
}

network={
	ssid="HexNet"
	psk=%s
	key_mgmt=WPA-PSK
	scan_ssid=1
	disabled=1
}

network={
	ssid="OpenCafe"
	key_mgmt=NONE
}
`, hexPSK)

	cfg, err := ParseWPAConf(sample)
	if err != nil {
		t.Fatalf("ParseWPAConf failed: %v", err)
	}

	if got, ok := cfg.GetHeader("ctrl_interface"); !ok || got != "DIR=/var/run/wpa_supplicant GROUP=netdev" {
		t.Fatalf("ctrl_interface = %q (%v)", got, ok)
	}
	if cfg.Country() != "US" {
		t.Fatalf("country = %q, want US", cfg.Country())
	}
	if len(cfg.Networks) != 3 {
		t.Fatalf("len(Networks) = %d, want 3", len(cfg.Networks))
	}

	// Verify first network
	n0 := cfg.Networks[0]
	if n0.SSID != "Home WiFi" || n0.PSK != "my#secret!pass" || n0.PSKIsHex || n0.Priority != 10 {
		t.Fatalf("unexpected network[0]: %+v", n0)
	}
	if len(n0.Extra) != 1 || n0.Extra[0].Key != "proto" || n0.Extra[0].Value != "RSN" {
		t.Fatalf("extra directives not preserved: %+v", n0.Extra)
	}

	// Verify hex PSK network
	n1 := cfg.Networks[1]
	if n1.SSID != "HexNet" || n1.PSK != hexPSK || !n1.PSKIsHex || n1.ScanSSID != 1 || n1.Disabled != 1 {
		t.Fatalf("unexpected network[1]: %+v", n1)
	}

	// Verify open network
	n2 := cfg.Networks[2]
	if n2.SSID != "OpenCafe" || n2.PSK != "" || n2.KeyMgmt != "NONE" {
		t.Fatalf("unexpected network[2]: %+v", n2)
	}

	// Atomic write + round-trip read
	confPath := filepath.Join(t.TempDir(), "wpa_supplicant.conf")
	if err := WriteWPAConf(confPath, cfg); err != nil {
		t.Fatalf("WriteWPAConf failed: %v", err)
	}
	info, err := os.Stat(confPath)
	if err != nil {
		t.Fatalf("stat conf: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("file mode = %04o, want 0600", perm)
	}

	rawBytes, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatalf("read conf: %v", err)
	}
	// Hex PSK must remain unquoted on disk.
	if !strings.Contains(string(rawBytes), "\tpsk="+hexPSK+"\n") {
		t.Fatalf("hex PSK should be written unquoted:\n%s", string(rawBytes))
	}

	cfg2, err := ReadWPAConf(confPath)
	if err != nil {
		t.Fatalf("ReadWPAConf failed: %v", err)
	}
	if !reflect.DeepEqual(cfg.Headers, cfg2.Headers) {
		t.Fatalf("headers mismatch after round-trip:\ngot:  %+v\nwant: %+v", cfg2.Headers, cfg.Headers)
	}
	if !reflect.DeepEqual(cfg.Networks, cfg2.Networks) {
		t.Fatalf("networks mismatch after round-trip:\ngot:  %+v\nwant: %+v", cfg2.Networks, cfg.Networks)
	}

	// Upsert existing network (preserves Extra, updates PSK & Priority)
	if err := cfg2.UpsertNetwork(AddNetworkRequest{
		SSID:     "Home WiFi",
		PSK:      "updatedpassword99",
		Priority: 20,
		Hidden:   true,
	}); err != nil {
		t.Fatalf("UpsertNetwork update failed: %v", err)
	}
	if len(cfg2.Networks) != 3 {
		t.Fatalf("expected 3 networks after update, got %d", len(cfg2.Networks))
	}
	if cfg2.Networks[0].PSK != "updatedpassword99" || cfg2.Networks[0].Priority != 20 || cfg2.Networks[0].ScanSSID != 1 {
		t.Fatalf("updated network mismatch: %+v", cfg2.Networks[0])
	}
	if len(cfg2.Networks[0].Extra) != 1 {
		t.Fatalf("expected Extra preserved on update, got %+v", cfg2.Networks[0].Extra)
	}

	// Upsert new network
	if err := cfg2.UpsertNetwork(AddNetworkRequest{
		SSID:    "FieldNet",
		PSK:     "fieldsecret1",
		Country: "GB",
	}); err != nil {
		t.Fatalf("UpsertNetwork add failed: %v", err)
	}
	if len(cfg2.Networks) != 4 || cfg2.Country() != "GB" {
		t.Fatalf("add network failed: len=%d country=%q", len(cfg2.Networks), cfg2.Country())
	}

	// Delete network
	if !cfg2.DeleteNetwork("HexNet") {
		t.Fatalf("expected DeleteNetwork(HexNet) to return true")
	}
	if cfg2.DeleteNetwork("DoesNotExist") {
		t.Fatalf("expected DeleteNetwork(DoesNotExist) to return false")
	}
	if len(cfg2.Networks) != 3 {
		t.Fatalf("expected 3 networks after delete, got %d", len(cfg2.Networks))
	}

	// Unterminated block should error
	if _, err := ParseWPAConf("network={\n\tssid=\"broken\"\n"); err == nil {
		t.Fatalf("expected error on unterminated network block")
	}
}

func TestValidationAndInjectionRejection(t *testing.T) {
	badSSIDs := []string{
		"",
		strings.Repeat("a", 33),
		"evil\nnetwork={\n\tssid=\"pwn\"",
		"evil\r\nfoo",
		`bad"quote`,
		`bad\slash`,
		"null\x00byte",
		"tab\tchar",
	}
	for _, s := range badSSIDs {
		if err := ValidateSSID(s); !errors.Is(err, ErrInvalidSSID) {
			t.Errorf("ValidateSSID(%q) = %v, want ErrInvalidSSID", s, err)
		}
	}

	goodSSIDs := []string{
		"HomeWiFi",
		"My Shack 2.4GHz!",
		"Café WiFi",
		strings.Repeat("x", 32),
	}
	for _, s := range goodSSIDs {
		if err := ValidateSSID(s); err != nil {
			t.Errorf("ValidateSSID(%q) unexpected error: %v", s, err)
		}
	}

	badPSKs := []string{
		"short7!",                 // < 8 chars
		strings.Repeat("z", 64),   // 64 chars but not hex
		strings.Repeat("a", 65),   // > 64 chars
		"validlen\nkey_mgmt=NONE", // newline injection
		"validlen\rkey_mgmt=NONE", // CR injection
		`valid"quote123`,          // quote injection
		`valid\backslash1`,        // backslash injection
		"nonascii_é12345",         // non-ASCII
		"nullbyte\x0012345",       // control char
	}
	for _, p := range badPSKs {
		if _, err := ValidatePSK(p); !errors.Is(err, ErrInvalidPSK) {
			t.Errorf("ValidatePSK(%q) = %v, want ErrInvalidPSK", p, err)
		}
	}

	// Valid PSKs
	if isHex, err := ValidatePSK(""); err != nil || isHex {
		t.Errorf("ValidatePSK(empty) = (%v, %v), want (false, nil)", isHex, err)
	}
	if isHex, err := ValidatePSK("12345678"); err != nil || isHex {
		t.Errorf("ValidatePSK(8-char) = (%v, %v), want (false, nil)", isHex, err)
	}
	if isHex, err := ValidatePSK(strings.Repeat("p", 63)); err != nil || isHex {
		t.Errorf("ValidatePSK(63-char) = (%v, %v), want (false, nil)", isHex, err)
	}
	if isHex, err := ValidatePSK(strings.Repeat("0f", 32)); err != nil || !isHex {
		t.Errorf("ValidatePSK(64-hex) = (%v, %v), want (true, nil)", isHex, err)
	}

	// Country validation
	for _, bad := range []string{"", "U", "USA", "us", "U1", "US\n"} {
		if err := ValidateCountry(bad); !errors.Is(err, ErrInvalidCountry) {
			t.Errorf("ValidateCountry(%q) = %v, want ErrInvalidCountry", bad, err)
		}
	}
	for _, good := range []string{"US", "GB", "DE", "JP"} {
		if err := ValidateCountry(good); err != nil {
			t.Errorf("ValidateCountry(%q) unexpected error: %v", good, err)
		}
	}
}

func TestManagerStatus(t *testing.T) {
	confPath := filepath.Join(t.TempDir(), "wpa_supplicant.conf")
	cfg := DefaultWPAConfig()
	cfg.SetHeader("country", "US")
	if err := WriteWPAConf(confPath, cfg); err != nil {
		t.Fatalf("write conf: %v", err)
	}

	runner := &mockRunner{
		handler: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			cmd := strings.Join(args, " ")
			switch cmd {
			case "-i wlan0 status":
				return []byte(strings.Join([]string{
					"bssid=AA:BB:CC:DD:EE:FF",
					"freq=2437",
					"ssid=ShackWiFi",
					"id=0",
					"mode=station",
					"key_mgmt=WPA2-PSK",
					"wpa_state=COMPLETED",
				}, "\n")), nil
			case "-i wlan0 signal_poll":
				return []byte("RSSI=-62\nLINKSPEED=72\nNOISE=-95\nFREQUENCY=2437\n"), nil
			default:
				return nil, fmt.Errorf("unexpected cmd: %s %s", name, cmd)
			}
		},
	}

	mgr := NewManager(Options{
		Interface: "wlan0",
		ConfPath:  confPath,
		Runner:    runner,
	})
	mgr.ipLookup = func(iface string) string {
		if iface == "wlan0" {
			return "10.0.0.55"
		}
		return ""
	}

	st, err := mgr.Status(context.Background())
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if !st.Available || !st.Connected || st.State != "COMPLETED" {
		t.Fatalf("unexpected state: %+v", st)
	}
	if st.SSID != "ShackWiFi" || st.BSSID != "aa:bb:cc:dd:ee:ff" || st.IPAddress != "10.0.0.55" {
		t.Fatalf("unexpected identity/ip: %+v", st)
	}
	if st.FreqMHz != 2437 || st.Channel != 6 || st.RSSIdBm != -62 || st.SignalPercent != 76 || st.Country != "US" {
		t.Fatalf("unexpected RF/country fields: %+v", st)
	}

	// Unavailable interface returns Available=false and error.
	unavailMgr := NewManager(Options{
		Interface: "wlan0",
		ConfPath:  confPath,
		Runner: &mockRunner{
			handler: func(ctx context.Context, name string, args ...string) ([]byte, error) {
				return nil, errors.New("Failed to connect to non-global ctrl_ifname")
			},
		},
	})
	st, err = unavailMgr.Status(context.Background())
	if err == nil || st.Available || st.State != "UNAVAILABLE" || st.Country != "US" {
		t.Fatalf("expected unavailable status with error, got (%+v, %v)", st, err)
	}

	// Disconnected state handles signal_poll FAIL gracefully.
	discMgr := NewManager(Options{
		Interface: "wlan0",
		ConfPath:  confPath,
		Runner: &mockRunner{
			handler: func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if strings.Join(args, " ") == "-i wlan0 status" {
					return []byte("wpa_state=SCANNING\n"), nil
				}
				return []byte("FAIL\n"), nil
			},
		},
	})
	st, err = discMgr.Status(context.Background())
	if err != nil || !st.Available || st.Connected || st.State != "SCANNING" {
		t.Fatalf("unexpected disconnected status: (%+v, %v)", st, err)
	}
}

func TestManagerScanWPACLI(t *testing.T) {
	scanOutput := strings.Join([]string{
		"bssid / frequency / signal level / flags / ssid",
		"aa:bb:cc:dd:ee:01\t2437\t-70\t[WPA2-PSK-CCMP][ESS]\tHomeWiFi",
		"aa:bb:cc:dd:ee:02\t5180\t-52\t[WPA2-PSK-CCMP][ESS]\tHomeWiFi",
		"11:22:33:44:55:66\t5200\t-58\t[WPA2-PSK+SAE-CCMP][SAE-H2E][ESS]\tModernWPA3",
		"22:33:44:55:66:77\t2412\t-80\t[ESS]\tGuestOpen",
		"33:44:55:66:77:88\t2462\t-65\t[WPA-PSK-TKIP][ESS]\tLegacyWPA",
		"44:55:66:77:88:99\t2412\t-60\t[WPA2-PSK-CCMP][ESS]\t",
		"55:66:77:88:99:aa\t2412\t-55\t[WPA2-PSK-CCMP][ESS]\t\\x00\\x00\\x00\\x00",
		"66:77:88:99:aa:bb\t2437\t-75\t[WEP][ESS]\tCaf\\xc3\\xa9",
	}, "\n")

	runner := &mockRunner{
		handler: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			cmd := strings.Join(args, " ")
			switch cmd {
			case "-i wlan0 status":
				return []byte("wpa_state=COMPLETED\nssid=HomeWiFi\n"), nil
			case "-i wlan0 scan":
				return []byte("FAIL-BUSY\n"), nil // should proceed gracefully to scan_results
			case "-i wlan0 scan_results":
				return []byte(scanOutput), nil
			default:
				return nil, fmt.Errorf("unexpected cmd: %s %s", name, cmd)
			}
		},
	}

	mgr := NewManager(Options{
		Interface: "wlan0",
		Runner:    runner,
	})

	results, err := mgr.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}

	// Hidden/empty and all-NUL SSIDs skipped; HomeWiFi deduplicated -> 5 unique networks.
	if len(results) != 5 {
		t.Fatalf("len(results) = %d, want 5: %+v", len(results), results)
	}

	// Sorted descending by RSSI:
	// 0: HomeWiFi (-52, ch 36, WPA2, Connected=true)
	// 1: ModernWPA3 (-58, ch 40, WPA3)
	// 2: LegacyWPA (-65, ch 11, WPA)
	// 3: Café (-75, ch 6, WEP)
	// 4: GuestOpen (-80, ch 1, OPEN)
	wantOrder := []struct {
		ssid      string
		rssi      int
		channel   int
		security  string
		connected bool
	}{
		{"HomeWiFi", -52, 36, "WPA2", true},
		{"ModernWPA3", -58, 40, "WPA3", false},
		{"LegacyWPA", -65, 11, "WPA", false},
		{"Café", -75, 6, "WEP", false},
		{"GuestOpen", -80, 1, "OPEN", false},
	}
	for i, w := range wantOrder {
		g := results[i]
		if g.SSID != w.ssid || g.RSSIdBm != w.rssi || g.Channel != w.channel || g.Security != w.security || g.Connected != w.connected {
			t.Errorf("result[%d] = %+v, want %+v", i, g, w)
		}
		if g.SignalPercent != RSSIToPercent(w.rssi) {
			t.Errorf("result[%d].SignalPercent = %d, want %d", i, g.SignalPercent, RSSIToPercent(w.rssi))
		}
	}
}

func TestManagerScanFallbackIW(t *testing.T) {
	iwOut := `BSS aa:bb:cc:dd:ee:01(on wlan0)
	freq: 2437
	signal: -56.00 dBm
	SSID: ShackAP
	RSN:	 * Version: 1
		 * Authentication suites: PSK
BSS 11:22:33:44:55:66(on wlan0)
	freq: 5180
	signal: -64.00 dBm
	SSID: Lab5G
	RSN:	 * Version: 1
		 * Authentication suites: SAE
BSS 22:33:44:55:66:77(on wlan0)
	freq: 2412
	signal: -82.00 dBm
	capability: ESS (0x0401)
	SSID: OpenAP
`
	runner := &mockRunner{
		handler: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "wpa_cli" {
				return nil, errors.New("wpa_cli not available")
			}
			if name == "iw" && strings.Join(args, " ") == "dev wlan0 scan" {
				return []byte(iwOut), nil
			}
			return nil, fmt.Errorf("unexpected cmd: %s %v", name, args)
		},
	}

	mgr := NewManager(Options{Interface: "wlan0", Runner: runner})
	results, err := mgr.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan with iw fallback failed: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("len(results) = %d, want 3: %+v", len(results), results)
	}
	if results[0].SSID != "ShackAP" || results[0].Security != "WPA2" || results[0].Channel != 6 {
		t.Errorf("unexpected results[0]: %+v", results[0])
	}
	if results[1].SSID != "Lab5G" || results[1].Security != "WPA3" || results[1].Channel != 36 {
		t.Errorf("unexpected results[1]: %+v", results[1])
	}
	if results[2].SSID != "OpenAP" || results[2].Security != "OPEN" || results[2].Channel != 1 {
		t.Errorf("unexpected results[2]: %+v", results[2])
	}
}

func TestManagerCRUDConnectAndCountry(t *testing.T) {
	ctx := context.Background()
	confPath := filepath.Join(t.TempDir(), "wpa_supplicant.conf")

	listCalls := 0
	runner := &mockRunner{
		handler: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "lbu" {
				return []byte("Committed\n"), nil
			}
			cmd := strings.Join(args, " ")
			switch cmd {
			case "-i wlan0 reconfigure":
				return []byte("OK\n"), nil
			case "-i wlan0 list_networks":
				listCalls++
				if listCalls == 1 {
					return []byte("network id / ssid / bssid / flags\n0\tHomeWiFi\tany\t[CURRENT]\n1\tFieldNet\tany\t\n"), nil
				}
				return []byte("network id / ssid / bssid / flags\n0\tHomeWiFi\tany\t\n1\tFieldNet\tany\t\n2\tLateNet\tany\t\n"), nil
			case "-i wlan0 select_network 1", "-i wlan0 select_network 2":
				return []byte("OK\n"), nil
			default:
				return nil, fmt.Errorf("unexpected cmd: %s %s", name, cmd)
			}
		},
	}

	mgr := NewManager(Options{
		Interface:  "wlan0",
		ConfPath:   confPath,
		Runner:     runner,
		PersistLBU: true,
	})

	// Empty list before file exists
	saved, err := mgr.ListSaved()
	if err != nil || len(saved) != 0 {
		t.Fatalf("initial ListSaved = (%+v, %v), want empty", saved, err)
	}

	// Add network + country
	if err := mgr.AddOrUpdateNetwork(ctx, AddNetworkRequest{
		SSID:     "HomeWiFi",
		PSK:      "supersecret123",
		Priority: 10,
		Hidden:   true,
		Country:  "US",
	}); err != nil {
		t.Fatalf("AddOrUpdateNetwork failed: %v", err)
	}
	if !runner.hasCall("wpa_cli", "-i", "wlan0", "reconfigure") {
		t.Fatalf("expected wpa_cli reconfigure call")
	}
	if !runner.hasCall("lbu", "commit", "-d") {
		t.Fatalf("expected lbu commit -d call")
	}

	// Add open network
	if err := mgr.AddOrUpdateNetwork(ctx, AddNetworkRequest{
		SSID: "FieldNet",
	}); err != nil {
		t.Fatalf("AddOrUpdateNetwork open failed: %v", err)
	}

	// ListSaved checks
	saved, err = mgr.ListSaved()
	if err != nil {
		t.Fatalf("ListSaved failed: %v", err)
	}
	if len(saved) != 2 {
		t.Fatalf("len(saved) = %d, want 2", len(saved))
	}
	if saved[0].Index != 0 || saved[0].SSID != "HomeWiFi" || !saved[0].HasPSK || saved[0].KeyMgmt != "WPA-PSK" || saved[0].Priority != 10 || !saved[0].Hidden {
		t.Fatalf("unexpected saved[0]: %+v", saved[0])
	}
	if saved[1].Index != 1 || saved[1].SSID != "FieldNet" || saved[1].HasPSK || saved[1].KeyMgmt != "NONE" {
		t.Fatalf("unexpected saved[1]: %+v", saved[1])
	}

	// Connect to existing network (id=1)
	if err := mgr.Connect(ctx, "FieldNet"); err != nil {
		t.Fatalf("Connect(FieldNet) failed: %v", err)
	}
	if !runner.hasCall("wpa_cli", "-i", "wlan0", "select_network", "1") {
		t.Fatalf("expected select_network 1")
	}

	// Connect to newly added network not in first list_networks -> triggers reconfigure + retry -> select_network 2
	listCalls = 0 // reset so first call misses LateNet, second call finds LateNet at id 2
	if err := mgr.Connect(ctx, "LateNet"); err != nil {
		t.Fatalf("Connect(LateNet) failed: %v", err)
	}
	if !runner.hasCall("wpa_cli", "-i", "wlan0", "select_network", "2") {
		t.Fatalf("expected select_network 2 after reconfigure retry")
	}

	// SetCountry
	if err := mgr.SetCountry(ctx, "JP"); err != nil {
		t.Fatalf("SetCountry(JP) failed: %v", err)
	}
	cfg, err := ReadWPAConf(confPath)
	if err != nil {
		t.Fatalf("ReadWPAConf failed: %v", err)
	}
	if cfg.Country() != "JP" {
		t.Fatalf("country = %q, want JP", cfg.Country())
	}

	// DeleteNetwork
	if err := mgr.DeleteNetwork(ctx, "FieldNet"); err != nil {
		t.Fatalf("DeleteNetwork failed: %v", err)
	}
	if err := mgr.DeleteNetwork(ctx, "NoSuchSSID"); !errors.Is(err, ErrNetworkNotFound) {
		t.Fatalf("DeleteNetwork(NoSuchSSID) = %v, want ErrNetworkNotFound", err)
	}
	saved, err = mgr.ListSaved()
	if err != nil || len(saved) != 1 || saved[0].SSID != "HomeWiFi" {
		t.Fatalf("saved after delete = (%+v, %v)", saved, err)
	}
}

func TestMockMode(t *testing.T) {
	ctx := context.Background()

	// On non-Linux with Runner == nil, Mock mode should activate automatically.
	autoMgr := NewManager(Options{})
	if runtime.GOOS != "linux" && !autoMgr.IsMock() {
		t.Fatalf("expected automatic mock mode on %s when Runner == nil", runtime.GOOS)
	}

	mgr := NewManager(Options{Mock: true, Interface: "wlan0"})
	if !mgr.IsMock() {
		t.Fatalf("expected IsMock() == true")
	}

	st, err := mgr.Status(ctx)
	if err != nil {
		t.Fatalf("mock Status failed: %v", err)
	}
	if !st.Available || !st.Connected || st.State != "MOCK" || st.SSID != "ShackWiFi" || st.Country != "US" {
		t.Fatalf("unexpected mock status: %+v", st)
	}

	aps, err := mgr.Scan(ctx)
	if err != nil || len(aps) < 3 {
		t.Fatalf("mock Scan = (%+v, %v)", aps, err)
	}
	if !aps[0].Connected || aps[0].SSID != "ShackWiFi" {
		t.Fatalf("expected ShackWiFi connected in mock scan, got %+v", aps[0])
	}

	// Validation must still be enforced in mock mode.
	if err := mgr.AddOrUpdateNetwork(ctx, AddNetworkRequest{SSID: "bad\nssid", PSK: "12345678"}); !errors.Is(err, ErrInvalidSSID) {
		t.Fatalf("expected ErrInvalidSSID in mock mode, got %v", err)
	}
	if err := mgr.AddOrUpdateNetwork(ctx, AddNetworkRequest{SSID: "GoodNet", PSK: "short"}); !errors.Is(err, ErrInvalidPSK) {
		t.Fatalf("expected ErrInvalidPSK in mock mode, got %v", err)
	}

	// Add, Connect, SetCountry, Delete in memory.
	if err := mgr.AddOrUpdateNetwork(ctx, AddNetworkRequest{SSID: "MobileHotspot", PSK: "hotspot123", Priority: 20}); err != nil {
		t.Fatalf("mock AddOrUpdateNetwork failed: %v", err)
	}
	if err := mgr.Connect(ctx, "MobileHotspot"); err != nil {
		t.Fatalf("mock Connect failed: %v", err)
	}
	if err := mgr.SetCountry(ctx, "CA"); err != nil {
		t.Fatalf("mock SetCountry failed: %v", err)
	}
	st, err = mgr.Status(ctx)
	if err != nil || st.SSID != "MobileHotspot" || st.Country != "CA" {
		t.Fatalf("unexpected status after mock connect/country: %+v (%v)", st, err)
	}
	if err := mgr.DeleteNetwork(ctx, "MobileHotspot"); err != nil {
		t.Fatalf("mock DeleteNetwork failed: %v", err)
	}
	st, err = mgr.Status(ctx)
	if err != nil || st.Connected || st.State != "DISCONNECTED" {
		t.Fatalf("expected disconnected after deleting active mock network: %+v (%v)", st, err)
	}
	if err := mgr.Connect(ctx, "UnknownNet"); !errors.Is(err, ErrNetworkNotFound) {
		t.Fatalf("expected ErrNetworkNotFound, got %v", err)
	}
}

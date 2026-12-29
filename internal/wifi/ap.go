package wifi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	DefaultAPSSID       = "MonsDVM-Setup"
	DefaultAPPassword   = "monsdvm1"
	DefaultAPChannel    = 6
	DefaultAPIP         = "192.168.50.1"
	DefaultAPTimeoutSec = 60

	apConfPath = "/var/run/monsdvm-ap.conf"
	apPIDPath  = "/var/run/monsdvm-ap.pid"
)

// APConfig configures the automatic Wi-Fi Setup Access Point & Captive Portal.
type APConfig struct {
	Enabled          bool   `json:"enabled"`
	SSID             string `json:"ssid"`
	Password         string `json:"password"`
	Channel          int    `json:"channel"`
	IP               string `json:"ip"`
	TimeoutSec       int    `json:"timeout_sec"`
	RetryIntervalSec int    `json:"retry_interval_sec"`
}

// APStatus reports the live runtime state of the Setup AP & Captive Portal.
type APStatus struct {
	Config       APConfig  `json:"config"`
	Active       bool      `json:"active"`
	Reason       string    `json:"reason,omitempty"`
	PortalURL    string    `json:"portal_url"`
	StartedAt    time.Time `json:"started_at,omitempty"`
	LeaseCount   int       `json:"lease_count"`
	LastError    string    `json:"last_error,omitempty"`
	HasPassword  bool      `json:"has_password"`
	CachedScanAt time.Time `json:"cached_scan_at,omitempty"`
}

// NormalizeAPConfig fills defaults for omitted AP fields.
func NormalizeAPConfig(cfg APConfig) APConfig {
	cfg.SSID = strings.TrimSpace(cfg.SSID)
	if cfg.SSID == "" {
		cfg.SSID = DefaultAPSSID
	}
	if cfg.Channel <= 0 {
		cfg.Channel = DefaultAPChannel
	}
	cfg.IP = strings.TrimSpace(cfg.IP)
	if cfg.IP == "" {
		cfg.IP = DefaultAPIP
	}
	if cfg.TimeoutSec <= 0 {
		cfg.TimeoutSec = DefaultAPTimeoutSec
	}
	if cfg.RetryIntervalSec < 0 {
		cfg.RetryIntervalSec = 0
	}
	return cfg
}

// ValidateAPConfig validates user-supplied Setup AP & Captive Portal settings.
func ValidateAPConfig(cfg APConfig) error {
	if err := ValidateSSID(cfg.SSID); err != nil {
		return fmt.Errorf("ap_ssid: %w", err)
	}
	if cfg.Password != "" {
		if len(cfg.Password) < 8 || len(cfg.Password) > 63 {
			return fmt.Errorf("ap_password: %w (must be 8-63 characters, or blank for open AP)", ErrInvalidPSK)
		}
		for i := 0; i < len(cfg.Password); i++ {
			if cfg.Password[i] < 0x20 || cfg.Password[i] == 0x7f {
				return fmt.Errorf("ap_password: %w (invalid control character)", ErrInvalidPSK)
			}
		}
	}
	if cfg.Channel < 1 || cfg.Channel > 11 {
		return fmt.Errorf("ap_channel must be between 1 and 11 (2.4 GHz), got %d", cfg.Channel)
	}
	ip := net.ParseIP(cfg.IP)
	if ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsMulticast() || ip.IsUnspecified() {
		return fmt.Errorf("ap_ip %q must be a valid IPv4 address (e.g. 192.168.50.1)", cfg.IP)
	}
	if cfg.TimeoutSec < 15 || cfg.TimeoutSec > 3600 {
		return fmt.Errorf("ap_timeout_sec must be between 15 and 3600 seconds")
	}
	if cfg.RetryIntervalSec != 0 && (cfg.RetryIntervalSec < 60 || cfg.RetryIntervalSec > 86400) {
		return fmt.Errorf("ap_retry_interval_sec must be 0 (off) or between 60 and 86400 seconds")
	}
	return nil
}

// APController manages automatic Wi-Fi fallback into SoftAP + Captive Portal mode
// using Alpine's built-in wpa_supplicant AP mode (mode=2) plus pure-Go DHCP and DNS.
type APController struct {
	mgr    *Manager
	runner CmdRunner
	mock   bool
	iface  string

	mu            sync.Mutex
	cfg           APConfig
	active        bool
	reason        string
	startedAt     time.Time
	lastErr       string
	dhcp          *DHCPServer
	dns           *CaptiveDNS
	apCancel      context.CancelFunc
	cachedScan    []ScanResult
	cachedScanAt  time.Time
	onStateChange func(APStatus)
	logf          func(level, comp, format string, args ...any)

	watchCancel context.CancelFunc
	watchDone   chan struct{}

	// Optional overrides for unit tests
	apConfFile string
	apPIDFile  string
	dhcpListen string
	dnsListen  string
}

// NewAPController constructs an APController bound to a Wi-Fi Manager.
func NewAPController(mgr *Manager, cfg APConfig, onStateChange func(APStatus), logf func(level, comp, format string, args ...any)) *APController {
	norm := NormalizeAPConfig(cfg)
	iface := defaultInterface
	mock := runtime.GOOS != "linux"
	var runner CmdRunner
	if mgr != nil {
		if mgr.iface != "" {
			iface = mgr.iface
		}
		mock = mgr.mock
		runner = mgr.runner
	}
	if runner == nil {
		runner = ExecRunner{}
	}
	return &APController{
		mgr:           mgr,
		runner:        runner,
		mock:          mock,
		iface:         iface,
		cfg:           norm,
		onStateChange: onStateChange,
		logf:          logf,
		apConfFile:    apConfPath,
		apPIDFile:     apPIDPath,
	}
}

func (a *APController) emitLog(level, format string, args ...any) {
	if a.logf != nil {
		a.logf(level, "wifi-ap", format, args...)
	}
}

// Status returns a snapshot of the current AP & Captive Portal status.
func (a *APController) Status() APStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.statusLocked()
}

func (a *APController) statusLocked() APStatus {
	leases := 0
	if a.dhcp != nil {
		leases = a.dhcp.LeaseCount()
	}
	return APStatus{
		Config:       a.cfg,
		Active:       a.active,
		Reason:       a.reason,
		PortalURL:    fmt.Sprintf("http://%s/portal", a.cfg.IP),
		StartedAt:    a.startedAt,
		LeaseCount:   leases,
		LastError:    a.lastErr,
		HasPassword:  a.cfg.Password != "",
		CachedScanAt: a.cachedScanAt,
	}
}

// IsActive returns true when Setup AP / Captive Portal mode is currently running.
func (a *APController) IsActive() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.active
}

// PortalIP returns the configured Setup AP IPv4 address (e.g. "192.168.50.1").
func (a *APController) PortalIP() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.IP
}

// CachedScan returns the Wi-Fi scan list captured prior to entering AP mode.
func (a *APController) CachedScan() []ScanResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]ScanResult, len(a.cachedScan))
	copy(out, a.cachedScan)
	return out
}

// UpdateConfig updates the Setup AP configuration.
func (a *APController) UpdateConfig(cfg APConfig) error {
	norm := NormalizeAPConfig(cfg)
	if err := ValidateAPConfig(norm); err != nil {
		return err
	}
	a.mu.Lock()
	a.cfg = norm
	a.mu.Unlock()
	return nil
}

// StartWatchdog launches the background connectivity watchdog that falls back
// to Setup AP mode when Wi-Fi cannot connect for TimeoutSec.
func (a *APController) StartWatchdog(parent context.Context) {
	a.mu.Lock()
	if a.watchCancel != nil {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	a.watchCancel = cancel
	a.watchDone = done
	a.mu.Unlock()

	go func() {
		defer close(done)
		if a.mock {
			<-ctx.Done()
			return
		}
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()

		var disconnectedSince time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.mu.Lock()
				cfg := a.cfg
				active := a.active
				startedAt := a.startedAt
				leases := 0
				if a.dhcp != nil {
					leases = a.dhcp.LeaseCount()
				}
				a.mu.Unlock()

				if active {
					disconnectedSince = time.Time{}
					// Optional periodic retry when no setup client is connected.
					if cfg.RetryIntervalSec > 0 && leases == 0 && !startedAt.IsZero() &&
						time.Since(startedAt) >= time.Duration(cfg.RetryIntervalSec)*time.Second {
						a.emitLog("INFO", "Retrying client Wi-Fi after %ds in Setup AP mode", cfg.RetryIntervalSec)
						_ = a.StopAP(ctx)
					}
					continue
				}

				if !cfg.Enabled {
					disconnectedSince = time.Time{}
					continue
				}

				if a.hasClientConnectivity(ctx, cfg.IP) {
					disconnectedSince = time.Time{}
					continue
				}

				if disconnectedSince.IsZero() {
					disconnectedSince = time.Now()
					continue
				}

				if time.Since(disconnectedSince) >= time.Duration(cfg.TimeoutSec)*time.Second {
					a.emitLog("WARN", "No Wi-Fi connection for %ds; starting Setup AP %q (%s)", cfg.TimeoutSec, cfg.SSID, cfg.IP)
					if err := a.StartAP(ctx, "wifi-unreachable"); err != nil {
						a.emitLog("ERROR", "Failed to start Setup AP: %v", err)
					}
					disconnectedSince = time.Time{}
				}
			}
		}
	}()
}

// Stop stops the background watchdog and tears down AP mode if active.
func (a *APController) Stop() {
	a.mu.Lock()
	cancel := a.watchCancel
	done := a.watchDone
	a.watchCancel = nil
	a.watchDone = nil
	wasActive := a.active
	a.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	if wasActive {
		ctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = a.StopAP(ctx)
	}
}

// StartAP switches the wireless interface into SoftAP + Captive Portal mode.
func (a *APController) StartAP(ctx context.Context, reason string) error {
	a.mu.Lock()
	if a.active {
		a.mu.Unlock()
		return nil
	}
	cfg := NormalizeAPConfig(a.cfg)
	if err := ValidateAPConfig(cfg); err != nil {
		a.lastErr = err.Error()
		a.mu.Unlock()
		return err
	}
	if reason == "" {
		reason = "manual"
	}
	a.mu.Unlock()

	// Capture nearby Wi-Fi networks before taking wlan0 out of station mode so
	// the captive portal can immediately display an SSID picker.
	if a.mgr != nil {
		scanCtx, scanCancel := context.WithTimeout(ctx, 5*time.Second)
		nets, err := a.mgr.Scan(scanCtx)
		scanCancel()
		if err == nil && len(nets) > 0 {
			a.mu.Lock()
			a.cachedScan = nets
			a.cachedScanAt = time.Now()
			a.mu.Unlock()
		}
	}

	apIP := net.ParseIP(cfg.IP).To4()
	if apIP == nil {
		return fmt.Errorf("invalid AP IP %q", cfg.IP)
	}
	portalURL := fmt.Sprintf("http://%s/portal", cfg.IP)

	if a.mock {
		a.mu.Lock()
		a.active = true
		a.reason = reason
		a.startedAt = time.Now()
		a.lastErr = ""
		st := a.statusLocked()
		cb := a.onStateChange
		a.mu.Unlock()
		a.emitLog("INFO", "Setup AP %q active (mock) at %s", cfg.SSID, portalURL)
		if cb != nil {
			cb(st)
		}
		return nil
	}

	// Determine country code from existing wpa_supplicant.conf if available
	country := "US"
	if a.mgr != nil {
		if st, err := a.mgr.Status(ctx); err == nil && st.Country != "" {
			country = st.Country
		}
	}

	confContent := BuildWPASupplicantAPConf(cfg, country)
	if err := os.MkdirAll(filepath.Dir(a.apConfFile), 0o755); err != nil {
		return fmt.Errorf("create AP conf dir: %w", err)
	}
	if err := os.WriteFile(a.apConfFile, []byte(confContent), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", a.apConfFile, err)
	}

	// Tear down client Wi-Fi daemons cleanly before switching wlan0 to AP mode.
	// --nodeps: otherwise OpenRC also stops services that need the network,
	// including MonsDVM itself.
	_, _ = a.runner.Run(ctx, "rc-service", "--nodeps", "dhcpcd", "stop")
	_, _ = a.runner.Run(ctx, "rc-service", "--nodeps", "wpa_supplicant", "stop")
	_, _ = a.runner.Run(ctx, "pkill", "-f", a.apConfFile)
	_, _ = a.runner.Run(ctx, "ip", "addr", "flush", "dev", a.iface)
	if out, err := a.runner.Run(ctx, "ip", "addr", "add", cfg.IP+"/24", "dev", a.iface); err != nil {
		a.setErr(fmt.Sprintf("ip addr add: %v (%s)", err, strings.TrimSpace(string(out))))
		return fmt.Errorf("assign AP IP %s: %w (%s)", cfg.IP, err, strings.TrimSpace(string(out)))
	}
	if out, err := a.runner.Run(ctx, "ip", "link", "set", a.iface, "up"); err != nil {
		a.setErr(fmt.Sprintf("ip link up: %v (%s)", err, strings.TrimSpace(string(out))))
		return fmt.Errorf("bring up %s: %w (%s)", a.iface, err, strings.TrimSpace(string(out)))
	}

	if out, err := a.runner.Run(ctx, "wpa_supplicant", "-B", "-i", a.iface, "-c", a.apConfFile, "-P", a.apPIDFile); err != nil {
		a.setErr(fmt.Sprintf("wpa_supplicant AP: %v (%s)", err, strings.TrimSpace(string(out))))
		// Best-effort restore client services so device isn't stranded
		_, _ = a.runner.Run(ctx, "ip", "addr", "flush", "dev", a.iface)
		_, _ = a.runner.Run(ctx, "rc-service", "--nodeps", "wpa_supplicant", "start")
		_, _ = a.runner.Run(ctx, "rc-service", "--nodeps", "dhcpcd", "start")
		return fmt.Errorf("start wpa_supplicant AP: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	apCtx, apCancel := context.WithCancel(context.Background())

	dhcpSrv, err := NewDHCPServer(apIP, portalURL)
	if err != nil {
		apCancel()
		return err
	}
	if err := dhcpSrv.Start(apCtx, a.dhcpListen); err != nil {
		a.emitLog("WARN", "Embedded DHCP server could not bind :67: %v", err)
		dhcpSrv = nil
	}

	dnsSrv, err := NewCaptiveDNS(apIP)
	if err != nil {
		if dhcpSrv != nil {
			dhcpSrv.Stop()
		}
		apCancel()
		return err
	}
	if err := dnsSrv.Start(apCtx, a.dnsListen); err != nil {
		a.emitLog("WARN", "Embedded captive DNS could not bind :53: %v", err)
		dnsSrv = nil
	}

	a.mu.Lock()
	a.active = true
	a.reason = reason
	a.startedAt = time.Now()
	a.lastErr = ""
	a.dhcp = dhcpSrv
	a.dns = dnsSrv
	a.apCancel = apCancel
	st := a.statusLocked()
	cb := a.onStateChange
	a.mu.Unlock()

	a.emitLog("INFO", "Setup AP %q started on %s (ch %d, %s)", cfg.SSID, a.iface, cfg.Channel, portalURL)
	if cb != nil {
		cb(st)
	}
	return nil
}

// StopAP tears down Setup AP mode and restores normal Wi-Fi client mode.
func (a *APController) StopAP(ctx context.Context) error {
	a.mu.Lock()
	if !a.active {
		a.mu.Unlock()
		return nil
	}
	dhcpSrv := a.dhcp
	dnsSrv := a.dns
	apCancel := a.apCancel
	a.dhcp = nil
	a.dns = nil
	a.apCancel = nil
	a.active = false
	a.reason = ""
	a.startedAt = time.Time{}
	a.mu.Unlock()

	if apCancel != nil {
		apCancel()
	}
	if dhcpSrv != nil {
		dhcpSrv.Stop()
	}
	if dnsSrv != nil {
		dnsSrv.Stop()
	}

	if !a.mock {
		if pidBytes, err := os.ReadFile(a.apPIDFile); err == nil {
			pid := strings.TrimSpace(string(pidBytes))
			if pid != "" {
				_, _ = a.runner.Run(ctx, "kill", pid)
			}
		}
		_, _ = a.runner.Run(ctx, "pkill", "-f", a.apConfFile)
		_ = os.Remove(a.apConfFile)
		_ = os.Remove(a.apPIDFile)
		_, _ = a.runner.Run(ctx, "ip", "addr", "flush", "dev", a.iface)
		_, _ = a.runner.Run(ctx, "rc-service", "--nodeps", "wpa_supplicant", "start")
		_, _ = a.runner.Run(ctx, "rc-service", "--nodeps", "dhcpcd", "start")
	}

	a.mu.Lock()
	st := a.statusLocked()
	cb := a.onStateChange
	a.mu.Unlock()

	a.emitLog("INFO", "Setup AP stopped; restoring Wi-Fi client mode on %s", a.iface)
	if cb != nil {
		cb(st)
	}
	return nil
}

func (a *APController) setErr(msg string) {
	a.mu.Lock()
	a.lastErr = msg
	a.mu.Unlock()
}

// hasClientConnectivity returns true if the hotspot currently has a usable
// non-loopback, non-AP IPv4 address on wlan0 or another LAN interface.
func (a *APController) hasClientConnectivity(ctx context.Context, apIP string) bool {
	if a.mgr != nil {
		if st, err := a.mgr.Status(ctx); err == nil && st.Connected && st.IPAddress != "" && st.IPAddress != apIP {
			return true
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			if ip4.String() != apIP {
				return true
			}
		}
	}
	return false
}

// BuildWPASupplicantAPConf renders a wpa_supplicant mode=2 SoftAP configuration
// compatible with Alpine Linux's wpa_supplicant and Raspberry Pi Zero W brcmfmac.
func BuildWPASupplicantAPConf(cfg APConfig, country string) string {
	cfg = NormalizeAPConfig(cfg)
	if len(country) != 2 {
		country = "US"
	}
	freq := 2407 + cfg.Channel*5
	var b strings.Builder
	b.WriteString("ctrl_interface=/var/run/wpa_supplicant\n")
	b.WriteString("ap_scan=2\n")
	fmt.Fprintf(&b, "country=%s\n\n", strings.ToUpper(country))
	b.WriteString("network={\n")
	fmt.Fprintf(&b, "\tssid=%q\n", cfg.SSID)
	b.WriteString("\tmode=2\n")
	fmt.Fprintf(&b, "\tfrequency=%d\n", freq)
	if cfg.Password == "" {
		b.WriteString("\tkey_mgmt=NONE\n")
	} else {
		b.WriteString("\tproto=RSN\n")
		b.WriteString("\tkey_mgmt=WPA-PSK\n")
		b.WriteString("\tpairwise=CCMP\n")
		b.WriteString("\tgroup=CCMP\n")
		fmt.Fprintf(&b, "\tpsk=%q\n", cfg.Password)
	}
	b.WriteString("}\n")
	return b.String()
}

// ErrAPNotActive is returned when a portal-only action is invoked outside AP mode.
var ErrAPNotActive = errors.New("setup AP is not active")

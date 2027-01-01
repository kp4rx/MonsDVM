package engine

import (
	"context"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/display"
	"monsdvm/internal/hardware"
	"monsdvm/internal/hostname"
	"monsdvm/internal/mdns"
	"monsdvm/internal/persist"
	"monsdvm/internal/qr"
	"monsdvm/internal/screen"
	"monsdvm/internal/sysinfo"
	"monsdvm/internal/web"
)

// The first setup: what the hotspot does and shows until it has a callsign, a DMR ID and
// a frequency, and while its own Wi-Fi is on.

var _ web.SetupBackend = (*Engine)(nil)

// portalReadTime is how long the access point stays on after the user chose a network.
// The phone shows how to go on meanwhile.
var portalReadTime = 12 * time.Second

func (e *Engine) initSetup() {
	e.mdns = &mdns.Responder{
		Host: func() string { h, _ := os.Hostname(); return h },
		Address: func() (string, string) {
			if e.WiFiAPStatus().Active { // its own name server answers there
				return "", ""
			}
			si := sysinfo.Collect()
			return si.Interface, si.IPAddress
		},
	}
}

// startNetwork starts what makes the hotspot reachable. It runs until ctx ends.
func (e *Engine) startNetwork(ctx context.Context) {
	e.wifiAPController().StartWatchdog(ctx)
	if !e.opts.MockModem {
		go e.mdns.Run(ctx)
	}
}

// needsSetup reports whether the hotspot must stay silent. Only the virtual modem may run
// with the example callsign and ID. It must not take locks.
func (e *Engine) needsSetup(cfg *config.Config) bool {
	return cfg.SetupNeeded() || !e.opts.MockModem && cfg.Placeholders()
}

func (e *Engine) SetupStatus() web.SetupStatus {
	cfg := e.Config()
	st := web.SetupStatus{
		Needed:   e.needsSetup(cfg),
		Board:    cfg.Modem.Hardware,
		Hostname: currentHostname(),
		Station: config.Station{
			Callsign: cfg.General.Callsign, DMRID: cfg.General.ID, ColorCode: cfg.DMR.ColorCode,
			RXFrequency: cfg.Info.RXFrequency, TXFrequency: cfg.Info.TXFrequency,
		},
	}
	if cfg.DMR.ID != cfg.General.ID {
		st.Station.HotspotID = cfg.DMR.ID
	}
	if cfg.Placeholders() {
		st.Station = config.Station{ColorCode: cfg.DMR.ColorCode}
	}
	return st
}

// SaveSetup stores the answers of the first setup and starts the radio.
func (e *Engine) SaveSetup(req web.SetupRequest) error {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	cfg := e.Config()
	if req.Board == "" && cfg.Modem.Hardware == "" {
		return refuse(http.StatusBadRequest, "choose your radio board")
	}
	if req.Board != "" && req.Board != cfg.Modem.Hardware {
		if _, err := hardware.ApplyPresetWithOptions(cfg, req.Board, hardware.ApplyOptions{}); err != nil {
			return refuse(http.StatusBadRequest, "%v", err)
		}
	}
	if err := req.Station.Check(cfg.General.Duplex); err != nil {
		return refuse(http.StatusBadRequest, "%v", err)
	}
	if req.Hostname != "" { // saved to the SD card together with the configuration
		if _, err := e.applyHostname(req.Hostname); err != nil {
			return err
		}
	}
	req.Station.Apply(cfg)
	e.logf("INFO", "setup", "First setup finished; the radio starts now")
	return e.saveConfig(cfg)
}

func currentHostname() string {
	h, _ := os.Hostname()
	return mdns.Label(h)
}

// SetHostname changes the name of the hotspot in the network and saves it.
func (e *Engine) SetHostname(name string) error {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	changed, err := e.applyHostname(name)
	if err != nil || !changed {
		return err
	}
	return persist.Commit()
}

// applyHostname changes the name without saving it to the SD card.
func (e *Engine) applyHostname(name string) (changed bool, err error) {
	name, err = hostname.Clean(name)
	if err != nil {
		return false, refuse(http.StatusBadRequest, "%v", err)
	}
	if name == currentHostname() {
		return false, nil
	}
	set := hostname.Set
	if e.opts.System != nil {
		set = e.opts.System.SetHostname
	}
	if e.opts.MockModem { // a test on some computer, whose name must stay
		return false, refuse(http.StatusNotImplemented, "the name cannot be changed with the virtual modem")
	}
	if err := set(name); err != nil {
		return false, err
	}
	e.logf("INFO", "system", "The hotspot is now called %s", name)
	return true, nil
}

// webURL returns the address of the web interface on a host.
func webURL(cfg *config.Config, host string) string {
	if _, port, err := net.SplitHostPort(cfg.Web.ListenAddr); err == nil && port != "80" && port != "" {
		host = net.JoinHostPort(host, port)
	}
	return "http://" + host
}

// lanAddress is the hotspot's address in the local network, "" if it has none.
func lanAddress() string {
	ip := net.ParseIP(sysinfo.Collect().IPAddress)
	if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return ""
	}
	return ip.String()
}

// oledSetup returns the instructions for the small display, nil if there are none to show.
func (e *Engine) oledSetup(cfg *config.Config) *display.Setup {
	if ap := e.WiFiAPStatus(); ap.Active {
		s := &display.Setup{
			Lines: [4]string{"1. Join this Wi-Fi:", ap.Config.SSID, "2. Open in a browser:", strings.TrimPrefix(ap.PortalURL, "http://")},
			Hint:  [4]string{"Scan this", "with your", "phone to", "join Wi-Fi"},
		}
		if !ap.HasPassword {
			s.Code = qr.WiFi(ap.Config.SSID)
		}
		return s
	}
	if !e.needsSetup(cfg) {
		return nil
	}
	addr := lanAddress()
	if addr == "" {
		return &display.Setup{Lines: [4]string{"Welcome to MonsDVM", "Please wait..."}}
	}
	s := &display.Setup{
		Lines: [4]string{"Open in a browser:", webURL(cfg, addr)},
		Code:  webURL(cfg, addr),
		Hint:  [4]string{"Scan this", "with your", "phone to", "go on"},
	}
	if name := e.mdns.Name(); name != "" {
		s.Lines[2], s.Lines[3] = "or:", webURL(cfg, name)
	}
	return s
}

// screenSetup does the same for a monitor.
func (e *Engine) screenSetup(cfg *config.Config) *screen.Setup {
	needed := e.needsSetup(cfg)
	if ap := e.WiFiAPStatus(); ap.Active {
		s := &screen.Setup{Title: "Set up your hotspot", Intro: "Use your phone. It takes about five minutes."}
		if !needed {
			s.Title, s.Intro = "Connect your hotspot to Wi-Fi", "It has no connection to a network. Use your phone to choose one."
		}
		join := screen.SetupStep{Head: "Join the Wi-Fi of the hotspot", Value: ap.Config.SSID}
		if ap.HasPassword {
			join.Text = "Pick this name in the Wi-Fi settings of your phone and enter the password that you chose for it."
		} else {
			join.Text = "Point the camera of your phone at the code, or pick this name in its Wi-Fi settings. There is no password."
			join.Code, join.Label = qr.WiFi(ap.Config.SSID), "1. Join Wi-Fi"
		}
		s.Steps = []screen.SetupStep{join, {
			Head: "The setup page opens by itself", Value: ap.PortalURL,
			Text: "If it does not, scan this code or type the address in a browser.",
			Code: ap.PortalURL, Label: "2. Open page",
		}, {
			Head: "Choose your home Wi-Fi there", Text: "This screen then shows how to go on.",
		}}
		return s
	}
	if !needed {
		return nil
	}
	addr := lanAddress()
	if addr == "" {
		return &screen.Setup{Title: "Welcome to MonsDVM", Intro: "The hotspot is getting ready.", Steps: []screen.SetupStep{
			{Head: "Please wait a minute", Text: "The next steps appear here. If the hotspot finds no known Wi-Fi, it opens its own."},
		}}
	}
	open := screen.SetupStep{Head: "Open the hotspot's page", Value: webURL(cfg, addr),
		Text: "Scan the code or type the address in a browser.", Code: webURL(cfg, addr), Label: "Open page"}
	if name := e.mdns.Name(); name != "" {
		open.Text += " " + webURL(cfg, name) + " works on most devices too."
	}
	same := screen.SetupStep{Head: "Connect your phone to the same network", Value: e.wifiAPController().Joined()}
	return &screen.Setup{Title: "Almost done", Intro: "The hotspot is connected to your network.", Steps: []screen.SetupStep{
		same, open, {Head: "Choose a password and enter your callsign", Text: "The transmitter stays off until then."},
	}}
}

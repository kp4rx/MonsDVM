// Package telemetry sends usage statistics to an MQTT server. See
// docs/telemetry.md for what is sent and docs/remote-protocol.md for how.
//
// SPDX-License-Identifier: GPL-2.0-only
package telemetry

import (
	"math"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/hardware"
	"monsdvm/internal/hosts"
	"monsdvm/internal/mode"
	"monsdvm/internal/model"
	"monsdvm/internal/sysinfo"
)

// Report is everything that is sent. Never add an ID, name, address, frequency,
// location or any other text that a user typed in. The callsign is the only
// exception.
type Report struct {
	V         int       `json:"v"`
	ID        string    `json:"id"`
	Callsign  string    `json:"callsign,omitempty"`
	Version   string    `json:"version"`
	AppUptime int64     `json:"app_uptime_sec"`
	Host      Host      `json:"host"`
	Modem     Modem     `json:"modem"`
	Modes     []string  `json:"modes"`
	Networks  []Network `json:"networks"`
	Profiles  int       `json:"profiles"`
	Displays  Displays  `json:"displays"`
	Counts    Counts    `json:"counts"`
}

type Host struct {
	Model      string  `json:"model"`
	OS         string  `json:"os"`
	Arch       string  `json:"arch"`
	UptimeSec  uint64  `json:"uptime_sec"`
	CPUTempC   float64 `json:"cpu_temp_c"`
	Load1      float64 `json:"load1"`
	MemUsedMB  float64 `json:"mem_used_mb"`
	MemTotalMB float64 `json:"mem_total_mb"`
	ProcMemMB  float64 `json:"proc_mem_mb"`
}

type Modem struct {
	Hardware  string `json:"hardware"`
	Firmware  string `json:"firmware"`
	Connected bool   `json:"connected"`
	Duplex    bool   `json:"duplex"`
}

type Network struct {
	Kind      string `json:"kind"`
	Connected bool   `json:"connected"`
}

type Displays struct {
	OLED    bool `json:"oled"`
	Monitor bool `json:"monitor"`
}

// Counts are totals since the program started.
type Counts struct {
	CallsRF      uint32 `json:"calls_rf"`
	CallsNet     uint32 `json:"calls_net"`
	EngineStarts uint32 `json:"engine_starts"`
	Warnings     uint32 `json:"warnings"`
	Errors       uint32 `json:"errors"`
}

// Counters count what happens. Safe and cheap to use anywhere.
type Counters struct {
	CallsRF, CallsNet, EngineStarts, Warnings, Errors atomic.Uint32
}

func (c *Counters) read() Counts {
	return Counts{c.CallsRF.Load(), c.CallsNet.Load(), c.EngineStarts.Load(), c.Warnings.Load(), c.Errors.Load()}
}

// Input is what a report is made from.
type Input struct {
	ID       string
	Version  string
	Config   *config.Config
	Modem    model.ModemStatus
	Networks []model.NetworkStatus
	Monitor  bool // a monitor shows the home page
	Profiles int
	System   string // version of a system update that is in use (docs/system-updates.md), or ""
	Counters *Counters
}

var started = time.Now()

// Collect makes a report.
func Collect(in Input) Report {
	cfg := in.Config
	si := sysinfo.Collect()
	r := Report{
		V: 1, ID: in.ID, Callsign: callsign(cfg.General.Callsign), Version: in.Version,
		AppUptime: int64(time.Since(started).Seconds()),
		Host: Host{
			Model: hostModel(), OS: osName(), Arch: runtime.GOARCH, UptimeSec: si.UptimeSec,
			CPUTempC: round(si.CPUTempC, 10), Load1: round(si.LoadAvg1, 100),
			MemUsedMB: round(si.MemUsedMB, 1), MemTotalMB: round(si.MemTotalMB, 1), ProcMemMB: round(si.ProcMemMB, 10),
		},
		Modem: Modem{
			Hardware: board(cfg.Modem.Hardware), Firmware: firmware(in.Modem.Firmware),
			Connected: in.Modem.Connected, Duplex: cfg.General.Duplex,
		},
		Modes:    []string{},
		Networks: []Network{},
		Profiles: in.Profiles,
		Displays: Displays{OLED: cfg.OLED.Enable, Monitor: in.Monitor},
		Counts:   in.Counters.read(),
	}
	if in.System != "" {
		r.Host.OS = clip(r.Host.OS + ", system " + in.System)
	}
	m := &cfg.Modes
	for _, e := range []struct {
		on   bool
		name string
	}{
		{cfg.DMR.Enable, "dmr"}, {m.DStar.Enable, "dstar"}, {m.YSF.Enable, "ysf"}, {m.P25.Enable, "p25"},
		{m.NXDN.Enable, "nxdn"}, {m.M17.Enable, "m17"}, {m.POCSAG.Enable, "pocsag"},
	} {
		if e.on {
			r.Modes = append(r.Modes, e.name)
		}
	}
	for _, n := range in.Networks {
		if n.Enabled {
			r.Networks = append(r.Networks, Network{networkKind(n.Address), n.Connected})
		}
	}
	return r
}

// callsign returns nothing for text that cannot be one.
func callsign(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if len(s) < 3 || len(s) > 12 || strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/-") != "" {
		return ""
	}
	return s
}

func round(v, f float64) float64 { return math.Round(v*f) / f }

// networkKind uses the address only: the name is the user's own text.
func networkKind(host string) string {
	switch hosts.DMRKind(host) {
	case mode.KindBM:
		return "brandmeister"
	case mode.KindTGIF:
		return "tgif"
	case mode.KindFreeDMR:
		return "freedmr"
	case mode.KindSystemX:
		return "systemx"
	}
	return "other"
}

// board returns the ID of a known board. The setting can hold any text.
func board(id string) string {
	if id == "" {
		return ""
	}
	if b, ok := hardware.ByID(id); ok {
		return b.ID
	}
	return "other"
}

// firmware shortens the modem's own description, such as
// "MMDVM_HS_Dual_Hat-v1.6.1 20240101 14.7456MHz ADF7021 FW by CA6JAU", to name
// and version, because the rest can hold the callsign of whoever compiled it.
func firmware(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	if len(f) > 1 && len(f[1]) == 8 && strings.Trim(f[1], "0123456789") == "" {
		f[0] += " " + f[1]
	}
	return clip(f[0])
}

func hostModel() string {
	b, _ := os.ReadFile("/proc/device-tree/model")
	return clip(strings.Trim(string(b), "\x00\r\n "))
}

func osName() string {
	b, _ := os.ReadFile("/etc/os-release")
	return clip(parseOSRelease(string(b)))
}

func parseOSRelease(s string) string {
	v := map[string]string{}
	for line := range strings.Lines(s) {
		if k, val, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			v[k] = strings.Trim(val, `"'`)
		}
	}
	if v["NAME"] == "" {
		return runtime.GOOS
	}
	return strings.TrimSpace(v["NAME"] + " " + v["VERSION_ID"])
}

func clip(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.ToValidUTF8(s, "")
}

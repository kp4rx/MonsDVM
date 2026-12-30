package sysinfo

import (
	"bufio"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var startTime = time.Now()

// Info captures host OS and process telemetry (optimized for Linux/Alpine on Pi Zero W).
type Info struct {
	Hostname   string
	IPAddress  string
	Interface  string
	CPUTempC   float64
	MemUsedMB  float64
	MemTotalMB float64
	ProcMemMB  float64
	LoadAvg1   float64
	UptimeSec  uint64
}

func Collect() Info {
	var info Info
	info.Hostname, _ = os.Hostname()
	info.Interface, info.IPAddress = primaryIPv4()
	info.CPUTempC = readCPUTempC()
	info.MemUsedMB, info.MemTotalMB = readMemMB()
	info.LoadAvg1 = readLoadAvg1()
	info.UptimeSec = readUptimeSec()

	info.ProcMemMB = readProcMemMB()
	return info
}

func primaryIPv4() (string, string) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", "127.0.0.1"
	}
	fallbackIface, fallbackIP := "", "127.0.0.1"
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil {
				continue
			}
			// Prefer wlan0 / eth0
			if strings.HasPrefix(iface.Name, "wlan") || strings.HasPrefix(iface.Name, "eth") || strings.HasPrefix(iface.Name, "en") {
				return iface.Name, ip4.String()
			}
			if fallbackIface == "" {
				fallbackIface = iface.Name
				fallbackIP = ip4.String()
			}
		}
	}
	return fallbackIface, fallbackIP
}

func readCPUTempC() float64 {
	b, err := os.ReadFile("/sys/class/thermal/thermal_zone0/temp")
	if err != nil {
		return 0
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	if err != nil {
		return 0
	}
	if v > 1000 {
		return v / 1000.0
	}
	return v
}

func readMemMB() (used, total float64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	var totalKB, availKB uint64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalKB, _ = strconv.ParseUint(fields[1], 10, 64)
		case "MemAvailable:":
			availKB, _ = strconv.ParseUint(fields[1], 10, 64)
		}
	}
	if totalKB > 0 {
		total = float64(totalKB) / 1024.0
		if availKB <= totalKB {
			used = float64(totalKB-availKB) / 1024.0
		}
	}
	return used, total
}

// readProcMemMB returns the physical memory this process occupies, as in top.
func readProcMemMB() float64 {
	b, err := os.ReadFile("/proc/self/statm")
	if f := strings.Fields(string(b)); err == nil && len(f) > 1 {
		if pages, err := strconv.ParseUint(f[1], 10, 64); err == nil {
			return float64(pages) * float64(os.Getpagesize()) / (1024 * 1024)
		}
	}
	var ms runtime.MemStats // not Linux: memory in use by Go
	runtime.ReadMemStats(&ms)
	return float64(ms.Alloc) / (1024 * 1024)
}

func readLoadAvg1() float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return v
}

func readUptimeSec() uint64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return uint64(time.Since(startTime).Seconds())
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return uint64(time.Since(startTime).Seconds())
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return uint64(time.Since(startTime).Seconds())
	}
	return uint64(v)
}

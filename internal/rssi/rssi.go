package rssi

import (
	"bufio"
	"os"
	"sort"
	"strconv"
	"strings"
)

type point struct {
	raw uint16
	dbm int
}

// Interpolator maps raw modem RSSI readings to dBm via piecewise linear interpolation.
type Interpolator struct {
	points []point
}

// DefaultMMDVMHS returns the standard MMDVM_HS / ADF7021 RSSI table.
func DefaultMMDVMHS() *Interpolator {
	return &Interpolator{
		points: []point{
			{43, -43}, {53, -53}, {63, -63}, {73, -73},
			{83, -83}, {93, -93}, {99, -99}, {105, -105},
			{111, -111}, {117, -117}, {123, -123}, {129, -129},
			{135, -135}, {141, -141},
		},
	}
}

// LoadFile loads an MMDVMHost RSSI.dat mapping file; falls back to DefaultMMDVMHS on error.
func LoadFile(path string) (*Interpolator, error) {
	if path == "" {
		return DefaultMMDVMHS(), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return DefaultMMDVMHS(), err
	}
	defer f.Close()

	var pts []point
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		raw, err1 := strconv.Atoi(fields[0])
		dbm, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || raw < 0 || raw > 65535 {
			continue
		}
		pts = append(pts, point{raw: uint16(raw), dbm: dbm})
	}
	if err := sc.Err(); err != nil {
		return DefaultMMDVMHS(), err
	}
	if len(pts) == 0 {
		return DefaultMMDVMHS(), nil
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].raw < pts[j].raw })
	return &Interpolator{points: pts}, nil
}

// Interpolate converts a raw RSSI value into dBm.
func (r *Interpolator) Interpolate(raw uint16) int {
	if r == nil || len(r.points) == 0 || raw == 0 {
		return 0
	}
	if raw <= r.points[0].raw {
		return r.points[0].dbm
	}
	last := r.points[len(r.points)-1]
	if raw >= last.raw {
		return last.dbm
	}
	for i := 1; i < len(r.points); i++ {
		hi := r.points[i]
		lo := r.points[i-1]
		if raw <= hi.raw {
			if hi.raw == lo.raw {
				return lo.dbm
			}
			frac := float64(raw-lo.raw) / float64(hi.raw-lo.raw)
			return int(float64(lo.dbm) + frac*float64(hi.dbm-lo.dbm))
		}
	}
	return last.dbm
}

package dmrid

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultURL is the full RadioID user.csv database containing DMR ID, callsign, and operator name.
const DefaultURL = "https://radioid.net/static/user.csv"

// Entry represents a single DMR user record.
type Entry struct {
	ID       uint32
	Callsign string
	Name     string
	Country  string // ISO 3166-1 alpha-2 country code (e.g. "US", "PR", "PH")
}

// compactEntry stores offsets into a single byte arena so 320,000+ entries take
// only ~12-16 MB on a 512MB Raspberry Pi Zero W instead of >140 MB in Go maps.
// Field ordering packs cleanly to 20 bytes with zero wasted padding. Many users
// share a place, so each place is stored once, after a byte with its length.
type compactEntry struct {
	id      uint32
	csOff   uint32
	nameOff uint32
	place   uint32 // offset in the arena; 0 = unknown
	csLen   uint8
	nameLen uint8
	country [2]byte
}

// Lookup provides fast thread-safe DMR ID -> Callsign/Name resolution.
type Lookup struct {
	mu      sync.RWMutex
	entries []compactEntry
	arena   []byte
	path    string
}

func NewLookup(path string) *Lookup {
	return &Lookup{path: path}
}

// Load parses a DMRIds.dat (tab/space-separated) or RadioID user.csv file.
func (l *Lookup) Load() error {
	if l.path == "" {
		return nil
	}
	f, err := os.Open(l.path)
	if err != nil {
		return err
	}
	defer f.Close()
	return l.LoadReader(f)
}

// LoadReader parses r and replaces the in-memory database.
func (l *Lookup) LoadReader(r io.Reader) error {
	db, err := parse(r)
	if err != nil {
		return err
	}
	l.swap(db)
	return nil
}

// placeInfo is what parse remembers about a place it has already seen.
type placeInfo struct {
	off     uint32
	country [2]byte
}

// database is a parsed DMR ID list, sorted by ID.
type database struct {
	entries []compactEntry
	arena   []byte
	lines   int // non-blank, non-comment lines seen
}

func (l *Lookup) swap(db database) {
	l.mu.Lock()
	l.entries = db.entries
	l.arena = db.arena
	l.mu.Unlock()
}

func parse(r io.Reader) (database, error) {
	lines := 0
	var entries []compactEntry
	arena := make([]byte, 1, 1024*1024) // offset 0 is never used
	places := map[string]placeInfo{}
	var fields []string // reused for each line

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 256*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		lines++

		var idStr, call, name, countryStr string
		var place []string
		if strings.ContainsRune(line, ';') {
			parts := strings.Split(line, ";")
			if len(parts) < 2 {
				continue
			}
			idStr = strings.TrimSpace(parts[0])
			call = strings.TrimSpace(parts[1])
			if len(parts) >= 3 {
				name = strings.TrimSpace(parts[2])
			}
			if len(parts) >= 7 {
				countryStr = strings.TrimSpace(parts[len(parts)-1])
			}
		} else if strings.ContainsRune(line, '\t') {
			parts := strings.Split(line, "\t")
			if len(parts) < 2 {
				continue
			}
			idStr = strings.TrimSpace(parts[0])
			call = strings.TrimSpace(parts[1])
			if len(parts) >= 3 {
				name = strings.TrimSpace(parts[2])
			}
		} else if strings.ContainsRune(line, ',') {
			fields = fields[:0]
			for rest, more := line, true; more; {
				var part string
				part, rest, more = strings.Cut(rest, ",")
				fields = append(fields, part)
			}
			parts := fields
			if len(parts) < 2 {
				continue
			}
			idStr = strings.Trim(strings.TrimSpace(parts[0]), `"`)
			call = strings.Trim(strings.TrimSpace(parts[1]), `"`)
			if len(parts) >= 3 {
				first := strings.Trim(strings.TrimSpace(parts[2]), `"`)
				last := ""
				if len(parts) >= 4 {
					last = strings.Trim(strings.TrimSpace(parts[3]), `"`)
				}
				if first != "" && last != "" {
					name = first + " " + last
				} else if first != "" {
					name = first
				} else {
					name = last
				}
			}
			if len(parts) >= 7 {
				countryStr = strings.Trim(strings.TrimSpace(parts[len(parts)-1]), `"`)
				place = parts[4:]
			}
		} else {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			idStr = fields[0]
			call = fields[1]
			if len(fields) >= 3 {
				name = strings.Join(fields[2:], " ")
			}
		}

		id64, err := strconv.ParseUint(idStr, 10, 32)
		if err != nil || id64 == 0 {
			continue
		}
		if len(call) > 255 {
			call = call[:255]
		}
		if len(name) > 255 {
			name = name[:255]
		}

		csOff := uint32(len(arena))
		arena = append(arena, call...)
		nameOff := uint32(len(arena))
		arena = append(arena, name...)

		var at placeInfo
		if len(place) > 0 {
			// The end of the line identifies the place. Most lines name a
			// place seen before, which saves a lot of time on a Pi Zero.
			n := len(place) - 1 // commas
			for _, p := range place {
				n += len(p)
			}
			raw := line[len(line)-n:]
			known := false
			if at, known = places[raw]; !known {
				at.country = CountryCodeFromName(countryStr)
				if s := joinPlace(place[0], place[len(place)-2], countryStr); s != "" {
					at.off = uint32(len(arena))
					arena = append(append(arena, uint8(len(s))), s...)
				}
				places[strings.Clone(raw)] = at
			}
		} else {
			at.country = CountryCodeFromName(countryStr)
		}

		cc := at.country
		if cc[0] == 0 {
			cc = CountryCodeFromMCC(uint32(id64))
		}

		entries = append(entries, compactEntry{
			id:      uint32(id64),
			csOff:   csOff,
			nameOff: nameOff,
			place:   at.off,
			csLen:   uint8(len(call)),
			nameLen: uint8(len(name)),
			country: cc,
		})
	}
	if err := sc.Err(); err != nil {
		return database{}, err
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].id < entries[j].id
	})

	return database{entries: entries, arena: arena, lines: lines}, nil
}

// joinPlace writes a place as "City, State, Country", leaving out blank and
// repeated parts.
func joinPlace(parts ...string) string {
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(strings.Trim(strings.TrimSpace(p), `"`))
		if p != "" && (len(out) == 0 || !strings.EqualFold(out[len(out)-1], p)) {
			out = append(out, p)
		}
	}
	s := strings.Join(out, ", ")
	if len(s) > 255 {
		s = strings.ToValidUTF8(s[:255], "")
	}
	return s
}

// Place returns where the user of a DMR ID is registered, such as
// "Cornwall, Ontario, Canada", or "" if unknown.
func (l *Lookup) Place(id uint32) string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	i := sort.Search(len(l.entries), func(i int) bool { return l.entries[i].id >= id })
	if i == len(l.entries) || l.entries[i].id != id || l.entries[i].place == 0 {
		return ""
	}
	off := l.entries[i].place
	return string(l.arena[off+1 : off+1+uint32(l.arena[off])])
}

// Find returns the callsign and name for a DMR ID, or ("", "", false) if unknown.
func (l *Lookup) Find(id uint32) (callsign string, name string, ok bool) {
	cs, nm, _, found := l.FindDetailed(id)
	return cs, nm, found
}

// FindDetailed returns the callsign, operator name, and ISO 3166-1 alpha-2 country
// code for a DMR ID. If the ID is not in the database, ok is false and country
// falls back to the ITU E.212 MCC prefix when recognizable.
func (l *Lookup) FindDetailed(id uint32) (callsign string, name string, country string, ok bool) {
	l.mu.RLock()
	n := len(l.entries)
	idx := sort.Search(n, func(i int) bool {
		return l.entries[i].id >= id
	})
	if idx < n && l.entries[idx].id == id {
		e := l.entries[idx]
		cs := string(l.arena[e.csOff : e.csOff+uint32(e.csLen)])
		nm := string(l.arena[e.nameOff : e.nameOff+uint32(e.nameLen)])
		cc := formatCountryCode(e.country)
		l.mu.RUnlock()
		if cc == "" {
			cc = formatCountryCode(CountryCodeFromMCC(id))
		}
		return cs, nm, cc, true
	}
	l.mu.RUnlock()
	return "", "", formatCountryCode(CountryCodeFromMCC(id)), false
}

// FindCallsign returns the callsign or the numeric ID string if not found.
func (l *Lookup) FindCallsign(id uint32) string {
	if cs, _, ok := l.Find(id); ok && cs != "" {
		return cs
	}
	return strconv.FormatUint(uint64(id), 10)
}

// Count returns the number of loaded DMR ID records.
func (l *Lookup) Count() int {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return len(l.entries)
}

// ErrNotSaved means the new database is in use but could not be written to disk.
var ErrNotSaved = errors.New("DMR IDs updated in RAM but not saved")

// UpdateFromURL downloads a fresh DMR ID database (default RadioID user.csv) and
// reloads it. The download goes to the temp directory (RAM on the hotspot);
// withWrite wraps only the final copy, so the SD card is unlocked briefly.
func (l *Lookup) UpdateFromURL(ctx context.Context, url string, withWrite func(func() error) error) (int, error) {
	if url == "" {
		url = DefaultURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("download DMRIds: HTTP %d", resp.StatusCode)
	}

	if l.path == "" {
		db, err := parseDownload(resp.Body)
		if err != nil {
			return 0, err
		}
		l.swap(db)
		return len(db.entries), nil
	}

	// Validate the download before it replaces the working database.
	dl, err := os.CreateTemp("", "dmrids-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(dl.Name())
	defer dl.Close()
	db, err := parseDownload(io.TeeReader(resp.Body, dl))
	if err != nil {
		return 0, err
	}
	l.swap(db)
	if err := withWrite(func() error { return l.save(dl) }); err != nil {
		return len(db.entries), fmt.Errorf("%w: %v", ErrNotSaved, err)
	}
	return len(db.entries), nil
}

// save atomically replaces the database file with the contents of src.
func (l *Lookup) save(src io.ReadSeeker) error {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return err
	}
	tmp := l.path + ".tmp"
	defer os.Remove(tmp) // no-op once renamed
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, src)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, l.path)
}

// parseDownload parses a downloaded database and rejects content that is not
// one, such as an HTML error page served with HTTP 200.
func parseDownload(r io.Reader) (database, error) {
	db, err := parse(r)
	if err != nil {
		return database{}, fmt.Errorf("download DMRIds: %w", err)
	}
	if len(db.entries) == 0 || len(db.entries)*2 < db.lines {
		return database{}, fmt.Errorf("download DMRIds: not a DMR ID database (%d valid records in %d lines); keeping the current one", len(db.entries), db.lines)
	}
	return db, nil
}

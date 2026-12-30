package tglist

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/config"
)

const (
	BrandMeisterURL = "https://api.brandmeister.network/v2/talkgroup"
	TGIFURL         = "https://api.tgif.network/dmr/talkgroups/json"
	FreeDMRURL      = "http://downloads.freedmr.uk/downloads/talkgroup_ids.json"
)

// DefaultURLForNetwork returns the official public talkgroup directory URL
// for a configured DMR network, or "" if unknown.
func DefaultURLForNetwork(netCfg config.NetworkConfig) string {
	if u := strings.TrimSpace(netCfg.TGListURL); u != "" {
		return u
	}
	hay := strings.ToLower(netCfg.Name + " " + netCfg.Address)
	switch {
	case strings.Contains(hay, "brandmeister") || strings.HasPrefix(strings.ToLower(netCfg.Name), "bm_"):
		return BrandMeisterURL
	case strings.Contains(hay, "tgif"):
		return TGIFURL
	case strings.Contains(hay, "freedmr"):
		return FreeDMRURL
	default:
		return ""
	}
}

// Manager caches per-network talkgroup names in RAM and resolves prefixed
// DMRGateway talkgroups back to their native network talkgroup names.
type Manager struct {
	mu       sync.RWMutex
	networks []config.NetworkConfig
	byNet    map[string]map[uint32]string // networkName -> (nativeTG -> name)
	client   *http.Client
}

func NewManager(networks []config.NetworkConfig) *Manager {
	cp := append([]config.NetworkConfig(nil), networks...)
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSHandshakeTimeout = 30 * time.Second
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &Manager{
		networks: cp,
		byNet:    make(map[string]map[uint32]string),
		client: &http.Client{
			Timeout:   45 * time.Second,
			Transport: tr,
		},
	}
}

// UpdateNetworks replaces the network list used for rewrite prefix resolution.
func (m *Manager) UpdateNetworks(networks []config.NetworkConfig) {
	m.mu.Lock()
	m.networks = append([]config.NetworkConfig(nil), networks...)
	m.mu.Unlock()
}

// SetNetworkMap directly loads a talkgroup map for a network (useful for tests/offline).
func (m *Manager) SetNetworkMap(netName string, tgs map[uint32]string) {
	m.mu.Lock()
	m.byNet[netName] = tgs
	m.mu.Unlock()
}

// Count returns total loaded talkgroup names across all networks.
func (m *Manager) Count() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	total := 0
	for _, tgs := range m.byNet {
		total += len(tgs)
	}
	return total
}

// RefreshEnabled downloads talkgroup directories for all enabled networks in parallel.
// Returns a map of networkName -> loaded TG count and any non-fatal per-network errors.
func (m *Manager) RefreshEnabled(ctx context.Context) (map[string]int, map[string]error) {
	return m.refresh(ctx, false)
}

// RefreshMissing downloads talkgroup directories only for enabled networks that
// have not yet loaded any talkgroups (useful for boot retry after CPU/Wi-Fi settle).
func (m *Manager) RefreshMissing(ctx context.Context) (map[string]int, map[string]error) {
	return m.refresh(ctx, true)
}

func (m *Manager) refresh(ctx context.Context, missingOnly bool) (map[string]int, map[string]error) {
	m.mu.RLock()
	nets := append([]config.NetworkConfig(nil), m.networks...)
	loaded := make(map[string]bool, len(m.byNet))
	for k, v := range m.byNet {
		if len(v) > 0 {
			loaded[k] = true
		}
	}
	m.mu.RUnlock()

	var (
		wg     sync.WaitGroup
		resMu  sync.Mutex
		counts = make(map[string]int)
		errs   = make(map[string]error)
	)

	for _, n := range nets {
		if !n.Enabled {
			continue
		}
		if missingOnly && loaded[n.Name] {
			continue
		}
		url := DefaultURLForNetwork(n)
		if url == "" {
			continue
		}
		wg.Add(1)
		go func(netCfg config.NetworkConfig, u string) {
			defer wg.Done()
			tgs, err := m.fetchURL(ctx, u)
			resMu.Lock()
			defer resMu.Unlock()
			if err != nil {
				errs[netCfg.Name] = err
				return
			}
			m.mu.Lock()
			m.byNet[netCfg.Name] = tgs
			m.mu.Unlock()
			counts[netCfg.Name] = len(tgs)
		}(n, url)
	}

	wg.Wait()
	return counts, errs
}

func (m *Manager) fetchURL(ctx context.Context, url string) (map[uint32]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "MonsDVM/1.0")
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}
	// Cap download at 8 MiB to protect 512MB Pi Zero W RAM.
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	tgs := Parse(data)
	if len(tgs) == 0 {
		return nil, fmt.Errorf("no talkgroups parsed from %s", url)
	}
	return tgs, nil
}

// Resolve looks up the talkgroup name for (networkName, slot, dstID), automatically
// stripping/mapping DMRGateway rewrite prefixes (e.g. TGIF 5047265 -> 47265).
func (m *Manager) Resolve(networkName string, slot uint8, dstID uint32) string {
	if m == nil || dstID == 0 {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	// 1. If a specific network is known, resolve directly or via its rewrite rules.
	if networkName != "" {
		if tgs, ok := m.byNet[networkName]; ok {
			if name := lookupWithRewrites(tgs, m.findNetLocked(networkName), slot, dstID); name != "" {
				return name
			}
		}
	} else {
		// 2. RF call without network tag yet: match explicit rewrites first across enabled networks,
		//    then PassAllTG networks.
		for _, n := range m.networks {
			if !n.Enabled {
				continue
			}
			if native, matched := mapRFToNativeTG(n, slot, dstID); matched {
				if tgs, ok := m.byNet[n.Name]; ok {
					if name := tgs[native]; name != "" {
						return name
					}
				}
				if name := specialTGName(native); name != "" {
					return name
				}
			}
		}
		for _, n := range m.networks {
			if !n.Enabled {
				continue
			}
			if hasPassAll(n.PassAllTG, slot) || hasPassAll(n.PassAllPC, slot) {
				if tgs, ok := m.byNet[n.Name]; ok {
					if name := tgs[dstID]; name != "" {
						return name
					}
				}
			}
		}
	}

	return specialTGName(dstID)
}

// WithoutPrefix returns a dialed talkgroup without the prefix digits of its
// network, if that network hides them, or else 0. An empty networkName means a
// call from the radio; it belongs to the first network whose rules match.
func (m *Manager) WithoutPrefix(networkName string, slot uint8, dstID uint32, private bool) uint32 {
	if m == nil || dstID == 0 || (private && networkName != "") {
		return 0 // a private call from a network is addressed to a plain DMR ID
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for i := range m.networks {
		n := &m.networks[i]
		if networkName != "" && n.Name != networkName || networkName == "" && !n.Enabled {
			continue
		}
		groups := [][]config.RewriteRule{n.TGRewrites, n.TypeRewrites}
		if private {
			groups = [][]config.RewriteRule{n.PCRewrites}
		}
		for _, rules := range groups {
			for _, r := range rules {
				if r.FromSlot != slot || dstID < r.FromID || dstID-r.FromID >= max(r.Range, 1) {
					continue
				}
				if n.HidePrefix && isPrefix(r) {
					return dstID - r.FromID + r.ToID
				}
				return 0
			}
		}
	}
	return 0
}

// isPrefix reports whether a rule removes leading digits, such as 5000091 -> 91,
// rather than mapping one talkgroup to another.
func isPrefix(r config.RewriteRule) bool {
	return r.FromID > r.ToID && (r.FromID-r.ToID)%10000 == 0
}

// ResolveNative resolves a raw unprefixed TG ID directly on a specific network.
func (m *Manager) ResolveNative(networkName string, nativeTG uint32) string {
	if m == nil || nativeTG == 0 {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if tgs, ok := m.byNet[networkName]; ok {
		if name := tgs[nativeTG]; name != "" {
			return name
		}
	}
	return specialTGName(nativeTG)
}

func (m *Manager) findNetLocked(name string) *config.NetworkConfig {
	for i := range m.networks {
		if m.networks[i].Name == name {
			return &m.networks[i]
		}
	}
	return nil
}

func lookupWithRewrites(tgs map[uint32]string, netCfg *config.NetworkConfig, slot uint8, dstID uint32) string {
	if netCfg != nil {
		if native, matched := mapRFToNativeTG(*netCfg, slot, dstID); matched {
			if name := tgs[native]; name != "" {
				return name
			}
			if name := specialTGName(native); name != "" {
				return name
			}
		}
	}
	if name := tgs[dstID]; name != "" {
		return name
	}
	return ""
}

func mapRFToNativeTG(n config.NetworkConfig, slot uint8, id uint32) (uint32, bool) {
	check := func(rules []config.RewriteRule) (uint32, bool) {
		for _, r := range rules {
			if slot != 0 && r.FromSlot != slot {
				continue
			}
			rng := r.Range
			if rng == 0 {
				rng = 1
			}
			if id >= r.FromID && id < r.FromID+rng {
				return (id - r.FromID) + r.ToID, true
			}
		}
		return 0, false
	}
	if native, ok := check(n.TGRewrites); ok {
		return native, true
	}
	if native, ok := check(n.PCRewrites); ok {
		return native, true
	}
	if native, ok := check(n.TypeRewrites); ok {
		return native, true
	}
	return 0, false
}

func hasPassAll(slots []uint8, slot uint8) bool {
	for _, s := range slots {
		if s == slot {
			return true
		}
	}
	return false
}

func specialTGName(tg uint32) string {
	switch tg {
	case 4000:
		return "Disconnect / Unlink"
	case 9990:
		return "Parrot"
	case 9:
		return "Local"
	default:
		return ""
	}
}

// Parse decodes BrandMeister JSON maps, TGIF JSON arrays, FreeDMR JSON envelopes,
// or CSV/semicolon/colon talkgroup files into a native TG -> Name map.
func Parse(data []byte) map[uint32]string {
	out := make(map[uint32]string)
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return out
	}

	// JSON array (e.g. TGIF: [{"id":"101","name":"Tac-101"}])
	if trimmed[0] == '[' {
		var items []map[string]any
		if err := json.Unmarshal(trimmed, &items); err == nil {
			parseJSONItems(items, out)
			return out
		}
	}

	// JSON object (BrandMeister map OR FreeDMR {"results":[...]} / {"talkgroups":[...]})
	if trimmed[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err == nil {
			for _, key := range []string{"results", "talkgroups", "data"} {
				if raw, ok := obj[key]; ok {
					var items []map[string]any
					if err := json.Unmarshal(raw, &items); err == nil {
						parseJSONItems(items, out)
						if len(out) > 0 {
							return out
						}
					}
				}
			}
			// BrandMeister flat map: {"91": "World-wide", ...}
			for k, rawVal := range obj {
				id, err := strconv.ParseUint(strings.TrimSpace(k), 10, 32)
				if err != nil || id == 0 {
					continue
				}
				var name string
				if err := json.Unmarshal(rawVal, &name); err == nil {
					name = strings.TrimSpace(name)
					if name != "" {
						out[uint32(id)] = name
					}
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}

	// Fallback text formats (CSV "TG,Name", WPSD "TG;0;Name", "Name:TG")
	sc := bufio.NewScanner(bytes.NewReader(trimmed))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var idStr, name string
		switch {
		case strings.ContainsRune(line, ';'):
			parts := strings.Split(line, ";")
			if len(parts) >= 3 {
				idStr = parts[0]
				name = parts[2]
			} else if len(parts) == 2 {
				idStr = parts[0]
				name = parts[1]
			}
		case strings.ContainsRune(line, ','):
			parts := strings.SplitN(line, ",", 2)
			idStr = parts[0]
			name = parts[1]
		case strings.ContainsRune(line, ':'):
			parts := strings.SplitN(line, ":", 2)
			name = parts[0]
			idStr = parts[1]
		default:
			continue
		}
		id, err := strconv.ParseUint(strings.Trim(strings.TrimSpace(idStr), `"`), 10, 32)
		if err != nil || id == 0 {
			continue
		}
		name = strings.Trim(strings.TrimSpace(name), `"`)
		if name != "" {
			out[uint32(id)] = name
		}
	}
	return out
}

func parseJSONItems(items []map[string]any, out map[uint32]string) {
	for _, it := range items {
		var id uint32
		for _, k := range []string{"id", "tgid", "tg", "talkgroup"} {
			if v, ok := it[k]; ok {
				if parsed := anyToUint32(v); parsed > 0 {
					id = parsed
					break
				}
			}
		}
		if id == 0 {
			continue
		}
		var name string
		for _, k := range []string{"name", "callsign", "title", "description"} {
			if v, ok := it[k]; ok {
				if s, ok := v.(string); ok {
					s = strings.TrimSpace(s)
					if s != "" {
						name = s
						break
					}
				}
			}
		}
		if name != "" {
			out[id] = name
		}
	}
}

func anyToUint32(v any) uint32 {
	switch x := v.(type) {
	case float64:
		if x > 0 {
			return uint32(x)
		}
	case string:
		n, err := strconv.ParseUint(strings.TrimSpace(x), 10, 32)
		if err == nil {
			return uint32(n)
		}
	}
	return 0
}

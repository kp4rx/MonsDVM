package brandmeister

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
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

const (
	// DefaultBaseURL is the BrandMeister API v2 base URL.
	DefaultBaseURL = "https://api.brandmeister.network/v2/"

	// DefaultTimeout is the default HTTP request timeout.
	DefaultTimeout = 10 * time.Second

	// DefaultTGNameTTL is how long cached talkgroup names remain fresh.
	DefaultTGNameTTL = 7 * 24 * time.Hour

	// minAPIKeyLen is the minimum length of a valid BrandMeister API v2 key (> 20 chars).
	minAPIKeyLen = 21

	maxProfileBytes = 1 << 20  // 1 MiB
	maxTGListBytes  = 16 << 20 // 16 MiB
	maxErrorBytes   = 4096
	maxErrorSnippet = 256
)

var (
	// ErrMissingAPIKey is returned when an authenticated operation is attempted
	// without a valid BrandMeister API v2 key (> 20 chars).
	ErrMissingAPIKey = errors.New("brandmeister: API key is missing or invalid (v2 key required)")

	// ErrInvalidDMRID is returned when the configured DMR ID is zero.
	ErrInvalidDMRID = errors.New("brandmeister: DMR ID must be greater than 0")

	// ErrInvalidSlot is returned when a timeslot argument is out of range.
	ErrInvalidSlot = errors.New("brandmeister: invalid timeslot")

	// ErrInvalidTG is returned when a talkgroup argument is zero.
	ErrInvalidTG = errors.New("brandmeister: talkgroup must be greater than 0")
)

// APIError represents a non-2xx HTTP response from the BrandMeister API.
type APIError struct {
	Method     string
	Endpoint   string
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("brandmeister: %s %s returned HTTP %d: %s", e.Method, e.Endpoint, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("brandmeister: %s %s returned HTTP %d", e.Method, e.Endpoint, e.StatusCode)
}

// Subscription represents a BrandMeister static, dynamic, or favorite talkgroup entry.
type Subscription struct {
	Talkgroup uint32 `json:"talkgroup"`
	Slot      uint8  `json:"slot"`
	Name      string `json:"name,omitempty"`
	Timeout   int    `json:"timeout,omitempty"`
	Linked    bool   `json:"linked,omitempty"`
}

// Profile holds a hotspot's BrandMeister subscriptions merged with local favorites.
type Profile struct {
	DMRID     uint32         `json:"dmr_id"`
	HasAPIKey bool           `json:"has_api_key"`
	Static    []Subscription `json:"static"`
	Dynamic   []Subscription `json:"dynamic"`
	Favorites []Subscription `json:"favorites"`
	Raw       map[string]any `json:"raw,omitempty"`
}

// FavoriteTG represents a locally persisted favorite static talkgroup.
type FavoriteTG struct {
	Talkgroup uint32 `json:"talkgroup"`
	Slot      uint8  `json:"slot"`
	Name      string `json:"name,omitempty"`
}

// Client interacts with the BrandMeister API v2 and manages local favorite TGs.
type Client struct {
	// Names, if set, knows more talkgroups. Set it before use.
	Names func(tg uint32) string

	mu         sync.RWMutex
	dmrID      uint32
	apiKey     string
	baseURL    string
	httpClient *http.Client

	favMu     sync.Mutex
	favPath   string
	favorites []FavoriteTG

	tgNames    map[uint32]string
	tgNamesAt  time.Time
	tgNamesTTL time.Duration
}

// NewClient creates a BrandMeister API v2 client. If favPath is non-empty and
// the file already exists, saved favorites are loaded automatically.
func NewClient(dmrID uint32, apiKey string, favPath string) *Client {
	c := &Client{
		dmrID:      dmrID,
		apiKey:     strings.TrimSpace(apiKey),
		baseURL:    DefaultBaseURL,
		httpClient: &http.Client{Timeout: DefaultTimeout},
		favPath:    favPath,
		tgNamesTTL: DefaultTGNameTTL,
	}
	if favPath != "" {
		_ = c.loadFavorites()
	}
	return c
}

// SetBaseURL overrides the BrandMeister API base URL (primarily for testing).
func (c *Client) SetBaseURL(url string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	url = strings.TrimSpace(url)
	if url == "" {
		c.baseURL = DefaultBaseURL
		return
	}
	c.baseURL = strings.TrimRight(url, "/") + "/"
}

// SetHTTPClient overrides the underlying HTTP client.
func (c *Client) SetHTTPClient(hc *http.Client) {
	if hc == nil {
		return
	}
	c.mu.Lock()
	c.httpClient = hc
	c.mu.Unlock()
}

// SetTGNameTTL sets the cache TTL used by EnsureTGNames.
func (c *Client) SetTGNameTTL(ttl time.Duration) {
	c.mu.Lock()
	c.tgNamesTTL = ttl
	c.mu.Unlock()
}

// UpdateCredentials updates the DMR ID and BrandMeister API v2 key.
func (c *Client) UpdateCredentials(dmrID uint32, apiKey string) {
	c.mu.Lock()
	c.dmrID = dmrID
	c.apiKey = strings.TrimSpace(apiKey)
	c.mu.Unlock()
}

// HasAPIKey reports whether a valid BrandMeister API v2 key (> 20 chars) is set.
func (c *Client) HasAPIKey() bool {
	c.mu.RLock()
	ok := len(c.apiKey) >= minAPIKeyLen
	c.mu.RUnlock()
	return ok
}

// DMRID returns the currently configured DMR ID.
func (c *Client) DMRID() uint32 {
	c.mu.RLock()
	id := c.dmrID
	c.mu.RUnlock()
	return id
}

// Favorites returns a copy of the saved favorite talkgroups.
func (c *Client) Favorites() []FavoriteTG {
	c.favMu.Lock()
	defer c.favMu.Unlock()
	out := make([]FavoriteTG, len(c.favorites))
	copy(out, c.favorites)
	return out
}

func (c *Client) snapshotConfig() (dmrID uint32, apiKey, baseURL string, hc *http.Client) {
	c.mu.RLock()
	dmrID = c.dmrID
	apiKey = c.apiKey
	baseURL = c.baseURL
	hc = c.httpClient
	c.mu.RUnlock()
	return
}

func (c *Client) doRequest(ctx context.Context, method, endpoint string, body any, auth bool, maxRespBytes int64) ([]byte, error) {
	dmrID, apiKey, baseURL, hc := c.snapshotConfig()
	if auth && len(apiKey) < minAPIKeyLen {
		return nil, ErrMissingAPIKey
	}

	var bodyReader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("brandmeister: marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(payload)
	}

	fullURL := baseURL + strings.TrimLeft(endpoint, "/")
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("brandmeister: create request: %w", err)
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("MonsDVM/%d", dmrID))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("brandmeister: %s %s: %w", method, endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
		snippet := strings.TrimSpace(string(rawErr))
		if len(snippet) > maxErrorSnippet {
			snippet = snippet[:maxErrorSnippet] + "..."
		}
		return nil, &APIError{
			Method:     method,
			Endpoint:   endpoint,
			StatusCode: resp.StatusCode,
			Body:       snippet,
		}
	}

	if maxRespBytes <= 0 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBytes))
		return nil, nil
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return nil, fmt.Errorf("brandmeister: read response for %s %s: %w", method, endpoint, err)
	}
	return data, nil
}

// GetProfile fetches the device profile from BrandMeister, resolves cached TG
// names, and merges locally saved favorites with their current linked state.
func (c *Client) GetProfile(ctx context.Context) (*Profile, error) {
	dmrID, apiKey, _, _ := c.snapshotConfig()
	if dmrID == 0 {
		return nil, ErrInvalidDMRID
	}

	endpoint := fmt.Sprintf("device/%d/profile", dmrID)
	data, err := c.doRequest(ctx, http.MethodGet, endpoint, nil, false, maxProfileBytes)
	if err != nil {
		return nil, err
	}

	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("brandmeister: parse profile JSON: %w", err)
	}

	var parsed bmProfileResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("brandmeister: parse profile subscriptions: %w", err)
	}

	type slotTG struct {
		slot uint8
		tg   uint32
	}
	linkedStatic := make(map[slotTG]struct{}, len(parsed.StaticSubscriptions))

	statics := make([]Subscription, 0, len(parsed.StaticSubscriptions))
	for _, s := range parsed.StaticSubscriptions {
		tg := uint32(s.Talkgroup)
		slot := uint8(s.Slot)
		if tg == 0 {
			continue
		}
		linkedStatic[slotTG{slot: slot, tg: tg}] = struct{}{}
		statics = append(statics, Subscription{
			Talkgroup: tg,
			Slot:      slot,
			Name:      c.ResolveTGName(tg),
			Linked:    true,
		})
	}

	dynamics := make([]Subscription, 0, len(parsed.DynamicSubscriptions))
	for _, d := range parsed.DynamicSubscriptions {
		tg := uint32(d.Talkgroup)
		slot := uint8(d.Slot)
		if tg == 0 {
			continue
		}
		dynamics = append(dynamics, Subscription{
			Talkgroup: tg,
			Slot:      slot,
			Name:      c.ResolveTGName(tg),
			Timeout:   int(d.Timeout),
		})
	}

	savedFavs := c.Favorites()
	favorites := make([]Subscription, 0, len(savedFavs))
	for _, f := range savedFavs {
		name := f.Name
		if name == "" {
			name = c.ResolveTGName(f.Talkgroup)
		}
		_, isLinked := linkedStatic[slotTG{slot: f.Slot, tg: f.Talkgroup}]
		favorites = append(favorites, Subscription{
			Talkgroup: f.Talkgroup,
			Slot:      f.Slot,
			Name:      name,
			Linked:    isLinked,
		})
	}

	return &Profile{
		DMRID:     dmrID,
		HasAPIKey: len(apiKey) >= minAPIKeyLen,
		Static:    statics,
		Dynamic:   dynamics,
		Favorites: favorites,
		Raw:       raw,
	}, nil
}

// LinkStaticTG adds a static talkgroup on the specified timeslot (0 = Simplex, 1 = TS1, 2 = TS2).
func (c *Client) LinkStaticTG(ctx context.Context, slot uint8, tg uint32) error {
	dmrID := c.DMRID()
	if dmrID == 0 {
		return ErrInvalidDMRID
	}
	if slot > 2 {
		return fmt.Errorf("%w: static TG slot must be 0, 1, or 2, got %d", ErrInvalidSlot, slot)
	}
	if tg == 0 {
		return ErrInvalidTG
	}

	payload := struct {
		Group uint32 `json:"group"`
		Slot  uint8  `json:"slot"`
	}{
		Group: tg,
		Slot:  slot,
	}
	endpoint := fmt.Sprintf("device/%d/talkgroup", dmrID)
	_, err := c.doRequest(ctx, http.MethodPost, endpoint, payload, true, 0)
	return err
}

// DropStaticTG removes a static talkgroup from the specified timeslot (0 = Simplex, 1 = TS1, 2 = TS2).
func (c *Client) DropStaticTG(ctx context.Context, slot uint8, tg uint32) error {
	dmrID := c.DMRID()
	if dmrID == 0 {
		return ErrInvalidDMRID
	}
	if slot > 2 {
		return fmt.Errorf("%w: static TG slot must be 0, 1, or 2, got %d", ErrInvalidSlot, slot)
	}
	if tg == 0 {
		return ErrInvalidTG
	}

	endpoint := fmt.Sprintf("device/%d/talkgroup/%d/%d", dmrID, slot, tg)
	_, err := c.doRequest(ctx, http.MethodDelete, endpoint, nil, true, 0)
	return err
}

// DropDynamicTGs drops dynamic talkgroups on slot (0 = both, 1 = TS1, 2 = TS2).
func (c *Client) DropDynamicTGs(ctx context.Context, slot uint8) error {
	dmrID := c.DMRID()
	if dmrID == 0 {
		return ErrInvalidDMRID
	}
	if slot > 2 {
		return fmt.Errorf("%w: dropDynamicGroups slot must be 0, 1, or 2, got %d", ErrInvalidSlot, slot)
	}

	endpoint := fmt.Sprintf("device/%d/action/dropDynamicGroups/%d", dmrID, slot)
	_, err := c.doRequest(ctx, http.MethodGet, endpoint, nil, true, 0)
	return err
}

// DropQSO drops the active call route / QSO on slot (0 = both, 1 = TS1, 2 = TS2).
func (c *Client) DropQSO(ctx context.Context, slot uint8) error {
	dmrID := c.DMRID()
	if dmrID == 0 {
		return ErrInvalidDMRID
	}
	if slot > 2 {
		return fmt.Errorf("%w: dropCallRoute slot must be 0, 1, or 2, got %d", ErrInvalidSlot, slot)
	}

	endpoint := fmt.Sprintf("device/%d/action/dropCallRoute/%d", dmrID, slot)
	_, err := c.doRequest(ctx, http.MethodGet, endpoint, nil, true, 0)
	return err
}

// AddFavorite saves a favorite talkgroup (slot 0 = Simplex, 1 = TS1, or 2 = TS2)
// and optionally links it immediately on BrandMeister.
func (c *Client) AddFavorite(ctx context.Context, slot uint8, tg uint32, linkNow bool) error {
	if slot > 2 {
		return fmt.Errorf("%w: favorite slot must be 0, 1, or 2, got %d", ErrInvalidSlot, slot)
	}
	if tg == 0 {
		return ErrInvalidTG
	}

	if linkNow {
		if err := c.LinkStaticTG(ctx, slot, tg); err != nil {
			return err
		}
	}

	name := c.ResolveTGName(tg)

	c.favMu.Lock()
	defer c.favMu.Unlock()

	updated := false
	for i := range c.favorites {
		if c.favorites[i].Slot == slot && c.favorites[i].Talkgroup == tg {
			if c.favorites[i].Name == "" && name != "" {
				c.favorites[i].Name = name
			}
			updated = true
			break
		}
	}
	if !updated {
		c.favorites = append(c.favorites, FavoriteTG{
			Talkgroup: tg,
			Slot:      slot,
			Name:      name,
		})
		sortFavorites(c.favorites)
	}

	return c.saveFavoritesLocked()
}

// RemoveFavorite deletes a favorite talkgroup (slot 0 = Simplex, 1 = TS1, or 2 = TS2)
// and optionally drops it from BrandMeister static subscriptions immediately.
func (c *Client) RemoveFavorite(ctx context.Context, slot uint8, tg uint32, dropNow bool) error {
	if slot > 2 {
		return fmt.Errorf("%w: favorite slot must be 0, 1, or 2, got %d", ErrInvalidSlot, slot)
	}
	if tg == 0 {
		return ErrInvalidTG
	}

	if dropNow {
		if err := c.DropStaticTG(ctx, slot, tg); err != nil {
			return err
		}
	}

	c.favMu.Lock()
	defer c.favMu.Unlock()

	filtered := c.favorites[:0]
	for _, f := range c.favorites {
		if f.Slot == slot && f.Talkgroup == tg {
			continue
		}
		filtered = append(filtered, f)
	}
	c.favorites = filtered

	return c.saveFavoritesLocked()
}

// LinkAllFavorites links every saved favorite static talkgroup on BrandMeister.
func (c *Client) LinkAllFavorites(ctx context.Context) error {
	if c.DMRID() == 0 {
		return ErrInvalidDMRID
	}
	if !c.HasAPIKey() {
		return ErrMissingAPIKey
	}

	favs := c.Favorites()
	var errs []error
	for _, f := range favs {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if err := c.LinkStaticTG(ctx, f.Slot, f.Talkgroup); err != nil {
			errs = append(errs, fmt.Errorf("link TS%d TG%d: %w", f.Slot, f.Talkgroup, err))
		}
	}
	return errors.Join(errs...)
}

// DropAllStatic fetches all currently linked static talkgroups and drops each
// of them on BrandMeister. If clearFavorites is true and all drops succeed,
// local saved favorites are also cleared.
func (c *Client) DropAllStatic(ctx context.Context, clearFavorites bool) error {
	if c.DMRID() == 0 {
		return ErrInvalidDMRID
	}
	if !c.HasAPIKey() {
		return ErrMissingAPIKey
	}

	prof, err := c.GetProfile(ctx)
	if err != nil {
		return err
	}

	var errs []error
	for _, s := range prof.Static {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if err := c.DropStaticTG(ctx, s.Slot, s.Talkgroup); err != nil {
			errs = append(errs, fmt.Errorf("drop TS%d TG%d: %w", s.Slot, s.Talkgroup, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	if clearFavorites {
		c.favMu.Lock()
		c.favorites = nil
		err = c.saveFavoritesLocked()
		c.favMu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

// RefreshTGNames fetches the full BrandMeister talkgroup directory from
// GET /v2/talkgroup and updates the thread-safe in-memory cache.
func (c *Client) RefreshTGNames(ctx context.Context) (int, error) {
	data, err := c.doRequest(ctx, http.MethodGet, "talkgroup", nil, false, maxTGListBytes)
	if err != nil {
		return 0, err
	}

	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return 0, fmt.Errorf("brandmeister: parse talkgroup directory: %w", err)
	}

	names := make(map[uint32]string, len(raw))
	for k, v := range raw {
		tg64, err := strconv.ParseUint(strings.TrimSpace(k), 10, 32)
		if err != nil || tg64 == 0 {
			continue
		}
		name, ok := v.(string)
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name != "" {
			names[uint32(tg64)] = name
		}
	}

	c.mu.Lock()
	c.tgNames = names
	c.tgNamesAt = time.Now()
	c.mu.Unlock()

	return len(names), nil
}

// EnsureTGNames refreshes the talkgroup directory cache only if it is empty
// or older than the configured TTL.
func (c *Client) EnsureTGNames(ctx context.Context) error {
	c.mu.RLock()
	fresh := len(c.tgNames) > 0 && time.Since(c.tgNamesAt) < c.tgNamesTTL
	c.mu.RUnlock()
	if fresh {
		return nil
	}
	_, err := c.RefreshTGNames(ctx)
	return err
}

// ResolveTGName returns the cached talkgroup name for tg, or "" if unknown.
func (c *Client) ResolveTGName(tg uint32) string {
	c.mu.RLock()
	name := c.tgNames[tg]
	c.mu.RUnlock()
	if name == "" && c.Names != nil {
		name = c.Names(tg)
	}
	return name
}

// LoadAPIKeyFromINI parses a WPSD/Pi-Star BrandMeister key file (typically
// /etc/bmapi.key) containing an INI [key] section with apikey=... .
func LoadAPIKeyFromINI(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	section := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 64*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if section != "" && !strings.EqualFold(section, "key") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		k := strings.TrimSpace(line[:eq])
		if !strings.EqualFold(k, "apikey") {
			continue
		}
		v := strings.TrimSpace(line[eq+1:])
		v = strings.Trim(v, `"'`)
		v = strings.TrimSpace(v)
		if v != "" {
			return v, nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("brandmeister: apikey not found in %s", path)
}

func (c *Client) loadFavorites() error {
	c.favMu.Lock()
	defer c.favMu.Unlock()

	if c.favPath == "" {
		return nil
	}
	data, err := os.ReadFile(c.favPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		c.favorites = nil
		return nil
	}

	var favs []FavoriteTG
	if err := json.Unmarshal(data, &favs); err != nil {
		return fmt.Errorf("brandmeister: parse favorites %s: %w", c.favPath, err)
	}

	// Deduplicate and sanitize loaded favorites.
	type key struct {
		slot uint8
		tg   uint32
	}
	seen := make(map[key]struct{}, len(favs))
	cleaned := make([]FavoriteTG, 0, len(favs))
	for _, f := range favs {
		if (f.Slot != 1 && f.Slot != 2) || f.Talkgroup == 0 {
			continue
		}
		k := key{slot: f.Slot, tg: f.Talkgroup}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		cleaned = append(cleaned, f)
	}
	sortFavorites(cleaned)
	c.favorites = cleaned
	return nil
}

func (c *Client) saveFavoritesLocked() error {
	if c.favPath == "" {
		return nil
	}
	dir := filepath.Dir(c.favPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("brandmeister: create favorites dir: %w", err)
	}

	list := c.favorites
	if list == nil {
		list = []FavoriteTG{}
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return fmt.Errorf("brandmeister: marshal favorites: %w", err)
	}
	data = append(data, '\n')

	tmpFile, err := os.CreateTemp(dir, ".bm-favorites-*.tmp")
	if err != nil {
		return fmt.Errorf("brandmeister: create temp favorites file: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("brandmeister: write temp favorites file: %w", err)
	}
	if err := tmpFile.Chmod(0o644); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("brandmeister: chmod temp favorites file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("brandmeister: close temp favorites file: %w", err)
	}
	if err := os.Rename(tmpPath, c.favPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("brandmeister: rename favorites file: %w", err)
	}
	return nil
}

func sortFavorites(favs []FavoriteTG) {
	sort.Slice(favs, func(i, j int) bool {
		if favs[i].Slot != favs[j].Slot {
			return favs[i].Slot < favs[j].Slot
		}
		return favs[i].Talkgroup < favs[j].Talkgroup
	})
}

// --- Flexible JSON unmarshaling for BrandMeister API responses ---

type bmProfileResponse struct {
	StaticSubscriptions  flexSubList `json:"staticSubscriptions"`
	DynamicSubscriptions flexSubList `json:"dynamicSubscriptions"`
}

type bmRawSubscription struct {
	Talkgroup flexUint32 `json:"talkgroup"`
	Slot      flexUint8  `json:"slot"`
	Timeout   flexInt    `json:"timeout"`
}

// flexSubList handles both JSON arrays [...] and PHP-style objects {...} or null.
type flexSubList []bmRawSubscription

func (l *flexSubList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*l = nil
		return nil
	}
	if trimmed[0] == '[' {
		var items []bmRawSubscription
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return err
		}
		*l = items
		return nil
	}
	if trimmed[0] == '{' {
		var obj map[string]bmRawSubscription
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return err
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		items := make([]bmRawSubscription, 0, len(keys))
		for _, k := range keys {
			items = append(items, obj[k])
		}
		*l = items
		return nil
	}
	return fmt.Errorf("unexpected subscription list JSON: %s", string(trimmed))
}

type flexUint32 uint32

func (u *flexUint32) UnmarshalJSON(data []byte) error {
	v, err := parseFlexInt64(data)
	if err != nil {
		return err
	}
	if v < 0 {
		v = 0
	}
	*u = flexUint32(v)
	return nil
}

type flexUint8 uint8

func (u *flexUint8) UnmarshalJSON(data []byte) error {
	v, err := parseFlexInt64(data)
	if err != nil {
		return err
	}
	if v < 0 {
		v = 0
	}
	*u = flexUint8(v)
	return nil
}

type flexInt int

func (i *flexInt) UnmarshalJSON(data []byte) error {
	v, err := parseFlexInt64(data)
	if err != nil {
		return err
	}
	*i = flexInt(v)
	return nil
}

func parseFlexInt64(data []byte) (int64, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			f, ferr := strconv.ParseFloat(s, 64)
			if ferr != nil {
				return 0, err
			}
			return int64(f), nil
		}
		return v, nil
	}
	if v, err := strconv.ParseInt(string(trimmed), 10, 64); err == nil {
		return v, nil
	}
	f, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil {
		return 0, err
	}
	return int64(f), nil
}

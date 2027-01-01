package tgif

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBaseURL is the TGIF Network API base URL.
	DefaultBaseURL = "http://tgif.network:5040/api/"

	// DefaultTimeout is the default HTTP request timeout.
	DefaultTimeout = 10 * time.Second

	// DefaultTGNameTTL is how long cached talkgroup names remain fresh.
	DefaultTGNameTTL = 7 * 24 * time.Hour

	// UnlinkTG is the TGIF talkgroup ID representing an unlinked slot.
	UnlinkTG uint32 = 4000

	maxSessionsBytes = 16 << 20 // 16 MiB
	maxTGListBytes   = 16 << 20 // 16 MiB
	maxErrorBytes    = 4096
	maxErrorSnippet  = 256
)

var (
	// ErrInvalidDMRID is returned when the configured DMR ID is zero.
	ErrInvalidDMRID = errors.New("tgif: DMR ID must be greater than 0")

	// ErrInvalidSlot is returned when a timeslot argument is not 1 or 2.
	ErrInvalidSlot = errors.New("tgif: invalid timeslot (must be 1 or 2)")

	// ErrInvalidTG is returned when a talkgroup argument is zero.
	ErrInvalidTG = errors.New("tgif: talkgroup must be greater than 0")
)

// APIError represents a non-2xx HTTP response from the TGIF Network API.
type APIError struct {
	Method     string
	Endpoint   string
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("tgif: %s %s returned HTTP %d: %s", e.Method, e.Endpoint, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("tgif: %s %s returned HTTP %d", e.Method, e.Endpoint, e.StatusCode)
}

// Session represents a hotspot/repeater's current TGIF Network session state.
type Session struct {
	DMRID     uint32         `json:"dmr_id"`
	Found     bool           `json:"found"`
	Slot1TG   uint32         `json:"slot1_tg"`
	Slot1Name string         `json:"slot1_name,omitempty"`
	Slot2TG   uint32         `json:"slot2_tg"`
	Slot2Name string         `json:"slot2_name,omitempty"`
	Raw       map[string]any `json:"raw,omitempty"`
}

// Client interacts with the TGIF Network API and caches talkgroup names.
type Client struct {
	// Names, if set, knows more talkgroups. Set it before use.
	Names func(tg uint32) string

	mu         sync.RWMutex
	dmrID      uint32
	baseURL    string
	httpClient *http.Client
	tgFilePath string

	tgNames    map[uint32]string
	tgNamesAt  time.Time
	tgNamesTTL time.Duration

	static staticState
}

// NewClient creates a TGIF Network API client. If tgFilePath is non-empty and
// readable, talkgroup names are loaded into the in-memory cache immediately.
func NewClient(dmrID uint32, tgFilePath string) *Client {
	c := &Client{
		dmrID:      dmrID,
		baseURL:    DefaultBaseURL,
		httpClient: &http.Client{Timeout: DefaultTimeout},
		tgFilePath: strings.TrimSpace(tgFilePath),
		tgNamesTTL: DefaultTGNameTTL,
	}
	if c.tgFilePath != "" {
		_, _ = c.LoadTGFile(c.tgFilePath)
	}
	return c
}

// SetBaseURL overrides the TGIF API base URL (primarily for testing).
// Passing an empty string resets it to DefaultBaseURL.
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

// UpdateDMRID updates the repeater/hotspot DMR ID used for API requests.
func (c *Client) UpdateDMRID(dmrID uint32) {
	c.mu.Lock()
	c.dmrID = dmrID
	c.mu.Unlock()
}

// DMRID returns the currently configured DMR ID.
func (c *Client) DMRID() uint32 {
	c.mu.RLock()
	id := c.dmrID
	c.mu.RUnlock()
	return id
}

func (c *Client) snapshotConfig() (dmrID uint32, baseURL string, hc *http.Client) {
	c.mu.RLock()
	dmrID = c.dmrID
	baseURL = c.baseURL
	hc = c.httpClient
	c.mu.RUnlock()
	return
}

func (c *Client) doRequest(ctx context.Context, method, endpoint string, maxRespBytes int64) ([]byte, error) {
	dmrID, baseURL, hc := c.snapshotConfig()

	fullURL := baseURL + strings.TrimLeft(endpoint, "/")
	req, err := http.NewRequestWithContext(ctx, method, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("tgif: create request: %w", err)
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("MonsDVM/%d", dmrID))

	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tgif: %s %s: %w", method, endpoint, err)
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
		return nil, fmt.Errorf("tgif: read response for %s %s: %w", method, endpoint, err)
	}
	return data, nil
}

// GetSession queries GET sessions and returns the active session matching the
// configured DMR ID. Talkgroup 4000 (unlinked) is normalized to 0.
func (c *Client) GetSession(ctx context.Context) (*Session, error) {
	dmrID := c.DMRID()
	if dmrID == 0 {
		return nil, ErrInvalidDMRID
	}

	data, err := c.doRequest(ctx, http.MethodGet, "sessions", maxSessionsBytes)
	if err != nil {
		return nil, err
	}

	rawSessions, err := extractRawSessions(data)
	if err != nil {
		return nil, err
	}

	for _, item := range rawSessions {
		var idCheck struct {
			RepeaterID flexUint32 `json:"repeater_id"`
		}
		if err := json.Unmarshal(item, &idCheck); err != nil {
			continue
		}
		if uint32(idCheck.RepeaterID) != dmrID {
			continue
		}

		var parsed struct {
			TG0 flexUint32 `json:"tg0"`
			TG  flexUint32 `json:"tg"`
		}
		if err := json.Unmarshal(item, &parsed); err != nil {
			return nil, fmt.Errorf("tgif: parse session for DMR ID %d: %w", dmrID, err)
		}

		var raw map[string]any
		if err := json.Unmarshal(item, &raw); err != nil {
			return nil, fmt.Errorf("tgif: parse raw session for DMR ID %d: %w", dmrID, err)
		}

		slot1TG := normalizeTG(uint32(parsed.TG0))
		slot2TG := normalizeTG(uint32(parsed.TG))

		sess := &Session{
			DMRID:   dmrID,
			Found:   true,
			Slot1TG: slot1TG,
			Slot2TG: slot2TG,
			Raw:     raw,
		}
		if slot1TG > 0 {
			sess.Slot1Name = c.ResolveTGName(slot1TG)
		}
		if slot2TG > 0 {
			sess.Slot2Name = c.ResolveTGName(slot2TG)
		}
		return sess, nil
	}

	return &Session{
		DMRID: dmrID,
		Found: false,
	}, nil
}

// LinkTG links a talkgroup on the specified timeslot (1 or 2).
// Slot 1 maps to TGIF slotIndex 0; Slot 2 maps to TGIF slotIndex 1.
func (c *Client) LinkTG(ctx context.Context, slot uint8, tg uint32) error {
	dmrID := c.DMRID()
	if dmrID == 0 {
		return ErrInvalidDMRID
	}
	if slot != 1 && slot != 2 {
		return fmt.Errorf("%w: got %d", ErrInvalidSlot, slot)
	}
	if tg == 0 {
		return ErrInvalidTG
	}

	slotIndex := slot - 1
	endpoint := fmt.Sprintf("sessions/update/%d/%d/%d", dmrID, slotIndex, tg)
	_, err := c.doRequest(ctx, http.MethodGet, endpoint, 0)
	return err
}

// UnlinkSlot unlinks the active talkgroup on the specified timeslot (1 or 2)
// by sending talkgroup 4000 to TGIF.
func (c *Client) UnlinkSlot(ctx context.Context, slot uint8) error {
	dmrID := c.DMRID()
	if dmrID == 0 {
		return ErrInvalidDMRID
	}
	if slot != 1 && slot != 2 {
		return fmt.Errorf("%w: got %d", ErrInvalidSlot, slot)
	}

	slotIndex := slot - 1
	endpoint := fmt.Sprintf("sessions/update/%d/%d/%d", dmrID, slotIndex, UnlinkTG)
	_, err := c.doRequest(ctx, http.MethodGet, endpoint, 0)
	return err
}

// LoadTGFile loads talkgroup names from a local text file (such as
// tgif-talkgroups.txt or WPSD TGList_TGIF.txt) supporting "Name:TG",
// "TG;Name", and "TG;slot;Name" line formats, and merges them into the
// thread-safe in-memory cache.
func (c *Client) LoadTGFile(path string) (int, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0, errors.New("tgif: talkgroup file path is empty")
	}

	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("tgif: open talkgroup file: %w", err)
	}
	defer f.Close()

	parsed := make(map[uint32]string)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 256*1024)
	firstLine := true
	for sc.Scan() {
		line := sc.Text()
		if firstLine {
			line = strings.TrimPrefix(line, "\ufeff")
			firstLine = false
		}
		tg, name, ok := parseTGFileLine(line)
		if !ok {
			continue
		}
		parsed[tg] = name
	}
	if err := sc.Err(); err != nil {
		return 0, fmt.Errorf("tgif: read talkgroup file: %w", err)
	}

	c.mergeTGNames(parsed, false)
	return len(parsed), nil
}

// RefreshTGNames fetches talkgroup names from GET talkgroups (supporting both
// JSON arrays and {"talkgroups": [...]} envelopes) and updates the thread-safe
// in-memory cache.
func (c *Client) RefreshTGNames(ctx context.Context) (int, error) {
	data, err := c.doRequest(ctx, http.MethodGet, "talkgroups", maxTGListBytes)
	if err != nil {
		return 0, err
	}

	parsed, err := parseTalkgroupsJSON(data)
	if err != nil {
		return 0, err
	}

	c.mergeTGNames(parsed, true)
	return len(parsed), nil
}

// EnsureTGNames refreshes the talkgroup directory cache from GET talkgroups
// only if it is empty or older than the configured TTL.
func (c *Client) EnsureTGNames(ctx context.Context) error {
	c.mu.RLock()
	fresh := len(c.tgNames) > 0 && !c.tgNamesAt.IsZero() && time.Since(c.tgNamesAt) < c.tgNamesTTL
	c.mu.RUnlock()
	if fresh {
		return nil
	}
	_, err := c.RefreshTGNames(ctx)
	return err
}

// ResolveTGName returns the cached talkgroup name for tg, or "" if unknown.
func (c *Client) ResolveTGName(tg uint32) string {
	if tg == 0 {
		return ""
	}
	c.mu.RLock()
	name := c.tgNames[tg]
	c.mu.RUnlock()
	if name == "" && c.Names != nil {
		name = c.Names(tg)
	}
	return name
}

func (c *Client) mergeTGNames(entries map[uint32]string, markRefreshed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tgNames == nil {
		c.tgNames = make(map[uint32]string, len(entries))
	}
	for tg, name := range entries {
		c.tgNames[tg] = name
	}
	if markRefreshed {
		c.tgNamesAt = time.Now()
	}
}

func normalizeTG(tg uint32) uint32 {
	if tg == UnlinkTG {
		return 0
	}
	return tg
}

func parseTGFileLine(line string) (uint32, string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "//") {
		return 0, "", false
	}

	// Format 1: semicolon-delimited ("TG;Name" or WPSD "TG;0;Name").
	if strings.ContainsRune(line, ';') {
		parts := strings.Split(line, ";")
		first := cleanField(parts[0])
		if tg, ok := parsePositiveUint32(first); ok && len(parts) >= 2 {
			nameIdx := 1
			if len(parts) >= 3 && isSmallNumericSlot(cleanField(parts[1])) {
				nameIdx = 2
			}
			name := cleanField(parts[nameIdx])
			if name != "" {
				return tg, name, true
			}
		}
		// Fallback: "Name;TG".
		if len(parts) == 2 {
			if tg, ok := parsePositiveUint32(cleanField(parts[1])); ok {
				name := cleanField(parts[0])
				if name != "" {
					return tg, name, true
				}
			}
		}
	}

	// Format 2: colon-delimited ("Name:TG", allowing colons inside Name, or "TG:Name").
	if lastColon := strings.LastIndexByte(line, ':'); lastColon > 0 {
		right := cleanField(line[lastColon+1:])
		if tg, ok := parsePositiveUint32(right); ok {
			name := cleanField(line[:lastColon])
			if name != "" {
				return tg, name, true
			}
		}
	}
	if firstColon := strings.IndexByte(line, ':'); firstColon > 0 {
		left := cleanField(line[:firstColon])
		if tg, ok := parsePositiveUint32(left); ok {
			name := cleanField(line[firstColon+1:])
			if name != "" {
				return tg, name, true
			}
		}
	}

	return 0, "", false
}

func cleanField(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"'`)
	return strings.TrimSpace(s)
}

func parsePositiveUint32(s string) (uint32, bool) {
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil || v == 0 {
		return 0, false
	}
	return uint32(v), true
}

func isSmallNumericSlot(s string) bool {
	if s == "" || len(s) > 2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// --- Flexible JSON unmarshaling for TGIF API responses ---

func extractRawSessions(data []byte) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("tgif: empty sessions response")
	}

	switch trimmed[0] {
	case '[':
		var list []json.RawMessage
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("tgif: parse sessions array: %w", err)
		}
		return list, nil

	case '{':
		var env struct {
			Sessions json.RawMessage `json:"sessions"`
		}
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return nil, fmt.Errorf("tgif: parse sessions JSON: %w", err)
		}
		s := bytes.TrimSpace(env.Sessions)
		if len(s) == 0 || bytes.Equal(s, []byte("null")) {
			return nil, nil
		}
		var list []json.RawMessage
		if err := json.Unmarshal(s, &list); err != nil {
			return nil, fmt.Errorf("tgif: parse sessions list: %w", err)
		}
		return list, nil

	default:
		return nil, errors.New("tgif: unexpected sessions JSON format")
	}
}

type rawTalkgroupEntry struct {
	ID          flexUint32 `json:"id"`
	Talkgroup   flexUint32 `json:"talkgroup"`
	TG          flexUint32 `json:"tg"`
	Name        string     `json:"name"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
}

func (e rawTalkgroupEntry) resolved() (uint32, string) {
	tg := uint32(e.ID)
	if tg == 0 {
		tg = uint32(e.Talkgroup)
	}
	if tg == 0 {
		tg = uint32(e.TG)
	}
	name := strings.TrimSpace(e.Name)
	if name == "" {
		name = strings.TrimSpace(e.Title)
	}
	if name == "" {
		name = strings.TrimSpace(e.Description)
	}
	return tg, name
}

func parseTalkgroupsJSON(data []byte) (map[uint32]string, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("tgif: empty talkgroups response")
	}

	switch trimmed[0] {
	case '[':
		var items []rawTalkgroupEntry
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, fmt.Errorf("tgif: parse talkgroups array: %w", err)
		}
		return collectTalkgroupEntries(items), nil

	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, fmt.Errorf("tgif: parse talkgroups object: %w", err)
		}
		if rawList, ok := obj["talkgroups"]; ok {
			s := bytes.TrimSpace(rawList)
			if len(s) == 0 || bytes.Equal(s, []byte("null")) {
				return map[uint32]string{}, nil
			}
			return parseTalkgroupsJSON(s)
		}

		// Fallback: {"31665": "TGIF", ...} or {"31665": {"name": "TGIF"}}
		names := make(map[uint32]string, len(obj))
		for k, v := range obj {
			tg, ok := parsePositiveUint32(strings.TrimSpace(k))
			if !ok {
				continue
			}
			var s string
			if err := json.Unmarshal(v, &s); err == nil {
				if s = strings.TrimSpace(s); s != "" {
					names[tg] = s
				}
				continue
			}
			var entry rawTalkgroupEntry
			if err := json.Unmarshal(v, &entry); err == nil {
				_, name := entry.resolved()
				if name != "" {
					names[tg] = name
				}
			}
		}
		return names, nil

	default:
		return nil, errors.New("tgif: unexpected talkgroups JSON format")
	}
}

func collectTalkgroupEntries(items []rawTalkgroupEntry) map[uint32]string {
	names := make(map[uint32]string, len(items))
	for _, item := range items {
		tg, name := item.resolved()
		if tg == 0 || name == "" {
			continue
		}
		names[tg] = name
	}
	return names
}

type flexUint32 uint32

func (u *flexUint32) UnmarshalJSON(data []byte) error {
	v, err := parseFlexUint32(data)
	if err != nil {
		return err
	}
	*u = flexUint32(v)
	return nil
}

func parseFlexUint32(data []byte) (uint32, error) {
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
		if s == "" || strings.EqualFold(s, "none") || strings.EqualFold(s, "n/a") {
			return 0, nil
		}
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			if v < 0 {
				return 0, nil
			}
			if v > math.MaxUint32 {
				return 0, fmt.Errorf("value %d overflows uint32", v)
			}
			return uint32(v), nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, err
		}
		if f < 0 {
			return 0, nil
		}
		if f > math.MaxUint32 {
			return 0, fmt.Errorf("value %v overflows uint32", f)
		}
		return uint32(f), nil
	}

	if v, err := strconv.ParseInt(string(trimmed), 10, 64); err == nil {
		if v < 0 {
			return 0, nil
		}
		if v > math.MaxUint32 {
			return 0, fmt.Errorf("value %d overflows uint32", v)
		}
		return uint32(v), nil
	}

	f, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil {
		return 0, err
	}
	if f < 0 {
		return 0, nil
	}
	if f > math.MaxUint32 {
		return 0, fmt.Errorf("value %v overflows uint32", f)
	}
	return uint32(f), nil
}

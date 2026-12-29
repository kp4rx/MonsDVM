package brandmeister

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testAPIKey = "eyJ0eXAiOiJKV1QiLCJhbGciOiJSUzI1NiJ9.test-v2-api-key-payload"

func TestGetProfileAndTGNameResolutionAndFavoritesMerge(t *testing.T) {
	var profileCalls int32
	var tgCalls int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "MonsDVM/3101234" {
			t.Errorf("unexpected User-Agent: %q", got)
		}
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Errorf("public endpoint %s should not send Authorization header, got %q", r.URL.Path, auth)
		}

		switch r.URL.Path {
		case "/device/3101234/profile":
			atomic.AddInt32(&profileCalls, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"callsign": "K1ABC",
				"blocked": false,
				"master": 3102,
				"last_seen": "2026-12-28 21:00:00",
				"staticSubscriptions": [
					{"talkgroup": 3100, "slot": 2},
					{"talkgroup": "91", "slot": "1"}
				],
				"dynamicSubscriptions": [
					{"talkgroup": "31665", "slot": "2", "timeout": "540"}
				]
			}`))
		case "/talkgroup":
			atomic.AddInt32(&tgCalls, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"91": "World-wide",
				"3100": "USA Nationwide",
				"31665": "RedditNet",
				"93": "North America"
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	favPath := filepath.Join(t.TempDir(), "bm-favorites.json")
	c := NewClient(3101234, testAPIKey, favPath)
	c.SetBaseURL(srv.URL)

	ctx := context.Background()

	// Add two favorites offline: one that is linked (TS2 TG 3100) and one unlinked (TS1 TG 93).
	if err := c.AddFavorite(ctx, 2, 3100, false); err != nil {
		t.Fatalf("AddFavorite(2, 3100): %v", err)
	}
	if err := c.AddFavorite(ctx, 1, 93, false); err != nil {
		t.Fatalf("AddFavorite(1, 93): %v", err)
	}

	// Populate TG name cache and verify TTL caching via EnsureTGNames.
	n, err := c.RefreshTGNames(ctx)
	if err != nil {
		t.Fatalf("RefreshTGNames: %v", err)
	}
	if n != 4 {
		t.Fatalf("expected 4 TG names, got %d", n)
	}
	if err := c.EnsureTGNames(ctx); err != nil {
		t.Fatalf("EnsureTGNames: %v", err)
	}
	if got := atomic.LoadInt32(&tgCalls); got != 1 {
		t.Fatalf("expected EnsureTGNames to use cache (1 fetch), got %d fetches", got)
	}
	if got := c.ResolveTGName(3100); got != "USA Nationwide" {
		t.Fatalf("ResolveTGName(3100) = %q, want %q", got, "USA Nationwide")
	}

	prof, err := c.GetProfile(ctx)
	if err != nil {
		t.Fatalf("GetProfile: %v", err)
	}
	if prof.DMRID != 3101234 || !prof.HasAPIKey {
		t.Fatalf("unexpected profile header: dmr_id=%d has_api_key=%v", prof.DMRID, prof.HasAPIKey)
	}
	if prof.Raw["callsign"] != "K1ABC" {
		t.Fatalf("expected raw callsign K1ABC, got %v", prof.Raw["callsign"])
	}

	if len(prof.Static) != 2 {
		t.Fatalf("expected 2 static subs, got %d", len(prof.Static))
	}
	if prof.Static[0].Talkgroup != 3100 || prof.Static[0].Slot != 2 || prof.Static[0].Name != "USA Nationwide" || !prof.Static[0].Linked {
		t.Fatalf("unexpected static[0]: %+v", prof.Static[0])
	}
	if prof.Static[1].Talkgroup != 91 || prof.Static[1].Slot != 1 || prof.Static[1].Name != "World-wide" || !prof.Static[1].Linked {
		t.Fatalf("unexpected static[1]: %+v", prof.Static[1])
	}

	if len(prof.Dynamic) != 1 {
		t.Fatalf("expected 1 dynamic sub, got %d", len(prof.Dynamic))
	}
	if prof.Dynamic[0].Talkgroup != 31665 || prof.Dynamic[0].Slot != 2 || prof.Dynamic[0].Timeout != 540 || prof.Dynamic[0].Name != "RedditNet" {
		t.Fatalf("unexpected dynamic[0]: %+v", prof.Dynamic[0])
	}

	if len(prof.Favorites) != 2 {
		t.Fatalf("expected 2 merged favorites, got %d", len(prof.Favorites))
	}
	// Sorted by (Slot, Talkgroup): TS1 TG93 (unlinked), TS2 TG3100 (linked).
	if prof.Favorites[0].Slot != 1 || prof.Favorites[0].Talkgroup != 93 || prof.Favorites[0].Name != "North America" || prof.Favorites[0].Linked {
		t.Fatalf("unexpected favorites[0]: %+v", prof.Favorites[0])
	}
	if prof.Favorites[1].Slot != 2 || prof.Favorites[1].Talkgroup != 3100 || prof.Favorites[1].Name != "USA Nationwide" || !prof.Favorites[1].Linked {
		t.Fatalf("unexpected favorites[1]: %+v", prof.Favorites[1])
	}
	if atomic.LoadInt32(&profileCalls) != 1 {
		t.Fatalf("expected 1 profile fetch, got %d", profileCalls)
	}
}

func TestGetProfilePHPObjectAndEmptyLists(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"staticSubscriptions": {"0": {"talkgroup": "91", "slot": 1}},
			"dynamicSubscriptions": {}
		}`))
	}))
	defer srv.Close()

	c := NewClient(3101234, "", "")
	c.SetBaseURL(srv.URL)

	prof, err := c.GetProfile(context.Background())
	if err != nil {
		t.Fatalf("GetProfile: %v", err)
	}
	if prof.HasAPIKey {
		t.Fatal("expected HasAPIKey=false for empty key")
	}
	if len(prof.Static) != 1 || prof.Static[0].Talkgroup != 91 || prof.Static[0].Slot != 1 {
		t.Fatalf("unexpected static: %+v", prof.Static)
	}
	if prof.Dynamic == nil || len(prof.Dynamic) != 0 {
		t.Fatalf("expected non-nil empty dynamic slice, got %#v", prof.Dynamic)
	}
	if prof.Favorites == nil || len(prof.Favorites) != 0 {
		t.Fatalf("expected non-nil empty favorites slice, got %#v", prof.Favorites)
	}
}

func TestLinkAndDropStaticTG(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotCT string
	var gotBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		gotBody = nil
		if r.Body != nil && r.ContentLength != 0 {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	c := NewClient(3101234, testAPIKey, "")
	c.SetBaseURL(srv.URL)
	ctx := context.Background()

	if err := c.LinkStaticTG(ctx, 2, 3100); err != nil {
		t.Fatalf("LinkStaticTG: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/device/3101234/talkgroup" {
		t.Fatalf("unexpected POST request: %s %s", gotMethod, gotPath)
	}
	if gotAuth != "Bearer "+testAPIKey {
		t.Fatalf("unexpected Authorization header: %q", gotAuth)
	}
	if !strings.HasPrefix(gotCT, "application/json") {
		t.Fatalf("unexpected Content-Type: %q", gotCT)
	}
	if gotBody["group"] != float64(3100) || gotBody["slot"] != float64(2) {
		t.Fatalf("unexpected POST JSON body: %#v", gotBody)
	}

	if err := c.DropStaticTG(ctx, 1, 91); err != nil {
		t.Fatalf("DropStaticTG: %v", err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/device/3101234/talkgroup/1/91" {
		t.Fatalf("unexpected DELETE request: %s %s", gotMethod, gotPath)
	}
	if gotAuth != "Bearer "+testAPIKey {
		t.Fatalf("unexpected Authorization header on DELETE: %q", gotAuth)
	}

	// Simplex slot 0 is valid on BrandMeister API v2
	if err := c.LinkStaticTG(ctx, 0, 3100); err != nil {
		t.Fatalf("LinkStaticTG(slot 0 simplex): %v", err)
	}
	if err := c.DropStaticTG(ctx, 0, 3100); err != nil {
		t.Fatalf("DropStaticTG(slot 0 simplex): %v", err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/device/3101234/talkgroup/0/3100" {
		t.Fatalf("unexpected simplex DELETE request: %s %s", gotMethod, gotPath)
	}

	// Input validation
	if err := c.LinkStaticTG(ctx, 3, 3100); !errors.Is(err, ErrInvalidSlot) {
		t.Fatalf("expected ErrInvalidSlot for slot 3, got %v", err)
	}
	if err := c.LinkStaticTG(ctx, 2, 0); !errors.Is(err, ErrInvalidTG) {
		t.Fatalf("expected ErrInvalidTG for tg 0, got %v", err)
	}
	if err := c.DropStaticTG(ctx, 3, 3100); !errors.Is(err, ErrInvalidSlot) {
		t.Fatalf("expected ErrInvalidSlot for drop slot 3, got %v", err)
	}
	if err := c.DropStaticTG(ctx, 2, 0); !errors.Is(err, ErrInvalidTG) {
		t.Fatalf("expected ErrInvalidTG for drop tg 0, got %v", err)
	}
}

func TestDropDynamicTGsAndDropQSO(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		if r.Header.Get("Authorization") != "Bearer "+testAPIKey {
			t.Errorf("missing/wrong Bearer header: %q", r.Header.Get("Authorization"))
		}
		paths = append(paths, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewClient(3105555, testAPIKey, "")
	c.SetBaseURL(srv.URL)
	ctx := context.Background()

	for _, slot := range []uint8{0, 1, 2} {
		if err := c.DropDynamicTGs(ctx, slot); err != nil {
			t.Fatalf("DropDynamicTGs(%d): %v", slot, err)
		}
		if err := c.DropQSO(ctx, slot); err != nil {
			t.Fatalf("DropQSO(%d): %v", slot, err)
		}
	}

	want := []string{
		"/device/3105555/action/dropDynamicGroups/0",
		"/device/3105555/action/dropCallRoute/0",
		"/device/3105555/action/dropDynamicGroups/1",
		"/device/3105555/action/dropCallRoute/1",
		"/device/3105555/action/dropDynamicGroups/2",
		"/device/3105555/action/dropCallRoute/2",
	}
	if len(paths) != len(want) {
		t.Fatalf("got %d paths, want %d: %v", len(paths), len(want), paths)
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Fatalf("path[%d] = %q, want %q", i, paths[i], want[i])
		}
	}

	if err := c.DropDynamicTGs(ctx, 3); !errors.Is(err, ErrInvalidSlot) {
		t.Fatalf("expected ErrInvalidSlot for DropDynamicTGs(3), got %v", err)
	}
	if err := c.DropQSO(ctx, 3); !errors.Is(err, ErrInvalidSlot) {
		t.Fatalf("expected ErrInvalidSlot for DropQSO(3), got %v", err)
	}
}

func TestFavoritesWorkflowAndPersistence(t *testing.T) {
	var mu sync.Mutex
	linked := make(map[string]bool)
	var postCount, deleteCount int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/device/3109999/profile":
			subs := make([]map[string]any, 0, len(linked))
			for k := range linked {
				parts := strings.Split(k, ":")
				s, _ := strconv.Atoi(parts[0])
				g, _ := strconv.Atoi(parts[1])
				subs = append(subs, map[string]any{"slot": s, "talkgroup": g})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"staticSubscriptions":  subs,
				"dynamicSubscriptions": []any{},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/device/3109999/talkgroup":
			var req struct {
				Group uint32 `json:"group"`
				Slot  uint8  `json:"slot"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			postCount++
			linked[strconv.Itoa(int(req.Slot))+":"+strconv.Itoa(int(req.Group))] = true
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/device/3109999/talkgroup/"):
			rest := strings.TrimPrefix(r.URL.Path, "/device/3109999/talkgroup/")
			parts := strings.Split(rest, "/")
			if len(parts) != 2 {
				http.Error(w, "bad path", http.StatusBadRequest)
				return
			}
			deleteCount++
			delete(linked, parts[0]+":"+parts[1])
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	favPath := filepath.Join(t.TempDir(), "sub", "bm-favorites.json")
	c := NewClient(3109999, testAPIKey, favPath)
	c.SetBaseURL(srv.URL)
	ctx := context.Background()

	// AddFavorite with linkNow=true
	if err := c.AddFavorite(ctx, 2, 3100, true); err != nil {
		t.Fatalf("AddFavorite(2, 3100, true): %v", err)
	}
	// AddFavorite with linkNow=false
	if err := c.AddFavorite(ctx, 1, 91, false); err != nil {
		t.Fatalf("AddFavorite(1, 91, false): %v", err)
	}
	// Duplicate add should not create duplicate entry
	if err := c.AddFavorite(ctx, 1, 91, false); err != nil {
		t.Fatalf("duplicate AddFavorite: %v", err)
	}

	// Verify JSON persistence round-trip with a fresh Client instance
	c2 := NewClient(3109999, testAPIKey, favPath)
	c2.SetBaseURL(srv.URL)
	favs := c2.Favorites()
	if len(favs) != 2 {
		t.Fatalf("expected 2 persisted favorites, got %d: %+v", len(favs), favs)
	}
	if favs[0].Slot != 1 || favs[0].Talkgroup != 91 || favs[1].Slot != 2 || favs[1].Talkgroup != 3100 {
		t.Fatalf("unexpected persisted favorites: %+v", favs)
	}

	// LinkAllFavorites should link both TS1 TG91 and TS2 TG3100
	if err := c2.LinkAllFavorites(ctx); err != nil {
		t.Fatalf("LinkAllFavorites: %v", err)
	}
	mu.Lock()
	if !linked["1:91"] || !linked["2:3100"] {
		t.Fatalf("expected both favorites linked, got %v", linked)
	}
	mu.Unlock()

	// RemoveFavorite with dropNow=true drops TS1 TG91 and removes from JSON
	if err := c2.RemoveFavorite(ctx, 1, 91, true); err != nil {
		t.Fatalf("RemoveFavorite(1, 91, true): %v", err)
	}
	mu.Lock()
	if linked["1:91"] {
		t.Fatal("expected TS1 TG91 to be dropped")
	}
	mu.Unlock()
	if got := c2.Favorites(); len(got) != 1 || got[0].Talkgroup != 3100 {
		t.Fatalf("expected only TG3100 in favorites, got %+v", got)
	}

	// Link an extra non-favorite static TG, then DropAllStatic(ctx, false) preserves favorites
	if err := c2.LinkStaticTG(ctx, 1, 93); err != nil {
		t.Fatalf("LinkStaticTG(1, 93): %v", err)
	}
	if err := c2.DropAllStatic(ctx, false); err != nil {
		t.Fatalf("DropAllStatic(false): %v", err)
	}
	mu.Lock()
	if len(linked) != 0 {
		t.Fatalf("expected 0 linked TGs after DropAllStatic, got %v", linked)
	}
	mu.Unlock()
	if len(c2.Favorites()) != 1 {
		t.Fatalf("expected favorites preserved when clearFavorites=false, got %+v", c2.Favorites())
	}

	// Link favorites back, then DropAllStatic(ctx, true) drops & clears persisted favorites
	if err := c2.LinkAllFavorites(ctx); err != nil {
		t.Fatalf("LinkAllFavorites again: %v", err)
	}
	if err := c2.DropAllStatic(ctx, true); err != nil {
		t.Fatalf("DropAllStatic(true): %v", err)
	}
	if len(c2.Favorites()) != 0 {
		t.Fatalf("expected 0 favorites after DropAllStatic(true), got %+v", c2.Favorites())
	}

	// Confirm cleared favorites persisted to disk
	c3 := NewClient(3109999, testAPIKey, favPath)
	if len(c3.Favorites()) != 0 {
		t.Fatalf("expected 0 persisted favorites on reload, got %+v", c3.Favorites())
	}
}

func TestLoadAPIKeyFromINI(t *testing.T) {
	dir := t.TempDir()

	// Standard WPSD /etc/bmapi.key format with base64 '=' padding and comments
	keyPath := filepath.Join(dir, "bmapi.key")
	content := "# WPSD BrandMeister API Key\n[key]\napikey=eyJ0eXAiOiJKV1QiLCJhbGciOiJSUzI1NiJ9.abc==\n"
	if err := os.WriteFile(keyPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadAPIKeyFromINI(keyPath)
	if err != nil {
		t.Fatalf("LoadAPIKeyFromINI: %v", err)
	}
	if got != "eyJ0eXAiOiJKV1QiLCJhbGciOiJSUzI1NiJ9.abc==" {
		t.Fatalf("got key %q, want exact base64 token", got)
	}

	// Quoted value & spaces around '='
	quotedPath := filepath.Join(dir, "quoted.key")
	if err := os.WriteFile(quotedPath, []byte("[KEY]\n  APIKey = \"my-long-v2-brandmeister-api-key-value\" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = LoadAPIKeyFromINI(quotedPath)
	if err != nil {
		t.Fatalf("LoadAPIKeyFromINI(quoted): %v", err)
	}
	if got != "my-long-v2-brandmeister-api-key-value" {
		t.Fatalf("got quoted key %q", got)
	}

	// Missing apikey entry
	emptyPath := filepath.Join(dir, "empty.key")
	if err := os.WriteFile(emptyPath, []byte("[key]\n# no key yet\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAPIKeyFromINI(emptyPath); err == nil {
		t.Fatal("expected error when apikey is missing from INI")
	}

	// Missing file
	if _, err := LoadAPIKeyFromINI(filepath.Join(dir, "does-not-exist.key")); err == nil {
		t.Fatal("expected error for missing INI file")
	}
}

func TestErrorsMissingKeyAndHTTPStatus(t *testing.T) {
	var statusToReturn int32 = http.StatusUnauthorized
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := int(atomic.LoadInt32(&statusToReturn))
		w.WriteHeader(code)
		if code == http.StatusUnauthorized {
			_, _ = w.Write([]byte(`{"error":"invalid token"}`))
		} else {
			_, _ = w.Write([]byte(`upstream database error`))
		}
	}))
	defer srv.Close()

	// Missing or short (v1) key should fail locally before hitting network
	c := NewClient(3101234, "short-v1-key-12345", "")
	c.SetBaseURL(srv.URL)
	ctx := context.Background()

	if c.HasAPIKey() {
		t.Fatal("expected HasAPIKey=false for <= 20 char key")
	}
	if err := c.LinkStaticTG(ctx, 2, 3100); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("LinkStaticTG without valid key: got %v, want ErrMissingAPIKey", err)
	}
	if err := c.DropStaticTG(ctx, 2, 3100); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("DropStaticTG without valid key: got %v, want ErrMissingAPIKey", err)
	}
	if err := c.DropDynamicTGs(ctx, 0); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("DropDynamicTGs without valid key: got %v, want ErrMissingAPIKey", err)
	}
	if err := c.DropQSO(ctx, 0); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("DropQSO without valid key: got %v, want ErrMissingAPIKey", err)
	}

	// UpdateCredentials with valid v2 key -> test HTTP 401
	c.UpdateCredentials(3101234, testAPIKey)
	if !c.HasAPIKey() {
		t.Fatal("expected HasAPIKey=true after UpdateCredentials")
	}

	err := c.LinkStaticTG(ctx, 2, 3100)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError for 401, got %T: %v", err, err)
	}
	if apiErr.StatusCode != http.StatusUnauthorized || !strings.Contains(apiErr.Body, "invalid token") {
		t.Fatalf("unexpected 401 APIError: %+v", apiErr)
	}

	// Test HTTP 500 on GetProfile
	atomic.StoreInt32(&statusToReturn, http.StatusInternalServerError)
	_, err = c.GetProfile(ctx)
	apiErr = nil
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError for 500, got %T: %v", err, err)
	}
	if apiErr.StatusCode != http.StatusInternalServerError || !strings.Contains(apiErr.Body, "upstream database error") {
		t.Fatalf("unexpected 500 APIError: %+v", apiErr)
	}

	// Test DMRID == 0
	c.UpdateCredentials(0, testAPIKey)
	if _, err := c.GetProfile(ctx); !errors.Is(err, ErrInvalidDMRID) {
		t.Fatalf("expected ErrInvalidDMRID, got %v", err)
	}
}

func TestConcurrencySafety(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/talkgroup":
			_, _ = w.Write([]byte(`{"3100":"USA Nationwide","91":"World-wide"}`))
		default:
			_, _ = w.Write([]byte(`{"staticSubscriptions":[{"talkgroup":3100,"slot":2}],"dynamicSubscriptions":[]}`))
		}
	}))
	defer srv.Close()

	favPath := filepath.Join(t.TempDir(), "favs.json")
	c := NewClient(3101234, testAPIKey, favPath)
	c.SetBaseURL(srv.URL)
	c.SetTGNameTTL(1 * time.Millisecond)

	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = c.GetProfile(ctx)
			_ = c.EnsureTGNames(ctx)
			_ = c.ResolveTGName(3100)
			_ = c.AddFavorite(ctx, 2, uint32(3100+id), false)
			_ = c.Favorites()
		}(i)
	}
	wg.Wait()
}

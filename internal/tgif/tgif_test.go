package tgif

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGetSession_NumericFieldsAndNormalization(t *testing.T) {
	var gotPath, gotMethod, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotMethod = r.Method
		gotUA = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"sessions": [
				{"repeater_id": "bad-unrelated", "tg0": "oops", "tg": "oops"},
				{"repeater_id": 9999999, "tg0": 100, "tg": 200, "callsign": "W1AW"},
				{"repeater_id": 3123456, "tg0": 4000, "tg": 31665, "callsign": "N0CALL"}
			]
		}`))
	}))
	defer srv.Close()

	tgFile := filepath.Join(t.TempDir(), "tgif-talkgroups.txt")
	if err := os.WriteFile(tgFile, []byte("TGIF Network:31665\n4000;Unlink\n"), 0o644); err != nil {
		t.Fatalf("write tg file: %v", err)
	}

	c := NewClient(3123456, tgFile)
	c.SetBaseURL(srv.URL)

	sess, err := c.GetSession(context.Background())
	if err != nil {
		t.Fatalf("GetSession error: %v", err)
	}

	if gotMethod != http.MethodGet || gotPath != "/sessions" {
		t.Errorf("request = %s %s, want GET /sessions", gotMethod, gotPath)
	}
	if gotUA != "MonsDVM/3123456" {
		t.Errorf("User-Agent = %q, want %q", gotUA, "MonsDVM/3123456")
	}

	if !sess.Found {
		t.Fatalf("expected Found=true")
	}
	if sess.DMRID != 3123456 {
		t.Errorf("DMRID = %d, want 3123456", sess.DMRID)
	}
	if sess.Slot1TG != 0 || sess.Slot1Name != "" {
		t.Errorf("Slot1 = (%d, %q), want (0, \"\") after normalizing 4000", sess.Slot1TG, sess.Slot1Name)
	}
	if sess.Slot2TG != 31665 || sess.Slot2Name != "TGIF Network" {
		t.Errorf("Slot2 = (%d, %q), want (31665, \"TGIF Network\")", sess.Slot2TG, sess.Slot2Name)
	}
	if sess.Raw == nil || sess.Raw["callsign"] != "N0CALL" {
		t.Errorf("Raw = %#v, want callsign N0CALL", sess.Raw)
	}

	// Verify JSON tags on Session.
	encoded, err := json.Marshal(sess)
	if err != nil {
		t.Fatalf("json.Marshal(sess): %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(encoded, &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if m["dmr_id"] != float64(3123456) || m["found"] != true || m["slot1_tg"] != float64(0) || m["slot2_tg"] != float64(31665) || m["slot2_name"] != "TGIF Network" {
		t.Errorf("unexpected serialized Session JSON: %s", string(encoded))
	}
	if _, hasSlot1Name := m["slot1_name"]; hasSlot1Name {
		t.Errorf("expected slot1_name to be omitted when empty, got %s", string(encoded))
	}
}

func TestGetSession_StringFieldsAndUpdateDMRID(t *testing.T) {
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"sessions": [
				{"repeater_id": "3177777", "tg0": "100", "tg": "4000", "callsign": "K1TEST"},
				{"repeater_id": "3188888", "tg0": "None", "tg": "", "callsign": "K2NONE"}
			]
		}`))
	}))
	defer srv.Close()

	c := NewClient(3100001, "")
	c.SetBaseURL(srv.URL)
	c.UpdateDMRID(3177777)

	sess, err := c.GetSession(context.Background())
	if err != nil {
		t.Fatalf("GetSession error: %v", err)
	}
	if gotUA != "MonsDVM/3177777" {
		t.Errorf("User-Agent = %q, want %q", gotUA, "MonsDVM/3177777")
	}
	if !sess.Found || sess.DMRID != 3177777 || sess.Slot1TG != 100 || sess.Slot2TG != 0 {
		t.Errorf("unexpected session: %+v", sess)
	}

	// Verify "None" and "" normalize to 0.
	c.UpdateDMRID(3188888)
	sess2, err := c.GetSession(context.Background())
	if err != nil {
		t.Fatalf("GetSession(3188888) error: %v", err)
	}
	if !sess2.Found || sess2.Slot1TG != 0 || sess2.Slot2TG != 0 {
		t.Errorf("unexpected session2: %+v", sess2)
	}
}

func TestGetSession_NotFound(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"other repeaters only", `{"sessions": [{"repeater_id": 1111111, "tg0": 10, "tg": 20}]}`},
		{"empty sessions", `{"sessions": []}`},
		{"null sessions", `{"sessions": null}`},
		{"empty object", `{}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			c := NewClient(3123456, "")
			c.SetBaseURL(srv.URL)

			sess, err := c.GetSession(context.Background())
			if err != nil {
				t.Fatalf("GetSession error: %v", err)
			}
			if sess.Found {
				t.Errorf("expected Found=false, got %+v", sess)
			}
			if sess.DMRID != 3123456 || sess.Slot1TG != 0 || sess.Slot2TG != 0 || sess.Raw != nil {
				t.Errorf("unexpected not-found session: %+v", sess)
			}
		})
	}
}

func TestLinkTG_And_UnlinkSlot(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	var userAgents []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		userAgents = append(userAgents, r.Header.Get("User-Agent"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	c := NewClient(3123456, "")
	c.SetBaseURL(srv.URL + "/api")

	ctx := context.Background()
	if err := c.LinkTG(ctx, 1, 31665); err != nil {
		t.Fatalf("LinkTG TS1: %v", err)
	}
	if err := c.LinkTG(ctx, 2, 100); err != nil {
		t.Fatalf("LinkTG TS2: %v", err)
	}
	if err := c.UnlinkSlot(ctx, 1); err != nil {
		t.Fatalf("UnlinkSlot TS1: %v", err)
	}
	if err := c.UnlinkSlot(ctx, 2); err != nil {
		t.Fatalf("UnlinkSlot TS2: %v", err)
	}

	want := []string{
		"GET /api/sessions/update/3123456/0/31665",
		"GET /api/sessions/update/3123456/1/100",
		"GET /api/sessions/update/3123456/0/4000",
		"GET /api/sessions/update/3123456/1/4000",
	}
	if len(requests) != len(want) {
		t.Fatalf("got %d requests (%v), want %d (%v)", len(requests), requests, len(want), want)
	}
	for i := range want {
		if requests[i] != want[i] {
			t.Errorf("request[%d] = %q, want %q", i, requests[i], want[i])
		}
		if userAgents[i] != "MonsDVM/3123456" {
			t.Errorf("userAgents[%d] = %q, want %q", i, userAgents[i], "MonsDVM/3123456")
		}
	}
}

func TestLoadTGFile_Formats(t *testing.T) {
	content := "\ufeff# TGIF talkgroups comment\n" +
		"; semicolon comment\n" +
		"// slash comment\n" +
		"\n" +
		"TGIF:31665\n" +
		"USA: East Coast:31001\n" +
		"100;Tech Net\n" +
		"31656;0;America Link\n" +
		"\"500\";\"Quoted Group\"\n" +
		"InvalidLineWithoutSeparator\n" +
		"ZeroTG:0\n"

	tgPath := filepath.Join(t.TempDir(), "tgif-talkgroups.txt")
	if err := os.WriteFile(tgPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	c := NewClient(3123456, "")
	n, err := c.LoadTGFile(tgPath)
	if err != nil {
		t.Fatalf("LoadTGFile: %v", err)
	}
	if n != 5 {
		t.Errorf("LoadTGFile count = %d, want 5", n)
	}

	want := map[uint32]string{
		31665: "TGIF",
		31001: "USA: East Coast",
		100:   "Tech Net",
		31656: "America Link",
		500:   "Quoted Group",
		99999: "",
		0:     "",
	}
	for tg, wantName := range want {
		if got := c.ResolveTGName(tg); got != wantName {
			t.Errorf("ResolveTGName(%d) = %q, want %q", tg, got, wantName)
		}
	}

	if _, err := c.LoadTGFile(""); err == nil {
		t.Errorf("expected error for empty path")
	}
	if _, err := c.LoadTGFile(filepath.Join(t.TempDir(), "missing.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected ErrNotExist for missing file, got %v", err)
	}
}

func TestRefreshTGNames_JSONFormatsAndTTL(t *testing.T) {
	t.Run("array format", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if r.URL.Path != "/talkgroups" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"id": 31665, "name": "TGIF"},
				{"id": "100", "name": "Tech Chat"},
				{"id": 0, "name": "Ignored Zero"},
				{"id": 200, "name": ""}
			]`))
		}))
		defer srv.Close()

		c := NewClient(3123456, "")
		c.SetBaseURL(srv.URL)
		c.SetTGNameTTL(time.Hour)

		n, err := c.RefreshTGNames(context.Background())
		if err != nil {
			t.Fatalf("RefreshTGNames: %v", err)
		}
		if n != 2 {
			t.Errorf("count = %d, want 2", n)
		}
		if got := c.ResolveTGName(31665); got != "TGIF" {
			t.Errorf("TG 31665 = %q, want TGIF", got)
		}
		if got := c.ResolveTGName(100); got != "Tech Chat" {
			t.Errorf("TG 100 = %q, want Tech Chat", got)
		}

		// EnsureTGNames should use cache while within TTL.
		if err := c.EnsureTGNames(context.Background()); err != nil {
			t.Fatalf("EnsureTGNames: %v", err)
		}
		if hits.Load() != 1 {
			t.Errorf("expected 1 HTTP hit while cache fresh, got %d", hits.Load())
		}

		// Expiring TTL triggers a refresh.
		c.SetTGNameTTL(0)
		if err := c.EnsureTGNames(context.Background()); err != nil {
			t.Fatalf("EnsureTGNames after expiry: %v", err)
		}
		if hits.Load() != 2 {
			t.Errorf("expected 2 HTTP hits after TTL expiry, got %d", hits.Load())
		}
	})

	t.Run("envelope talkgroups array", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"talkgroups": [
					{"id": 777, "name": "Lucky Seven"},
					{"talkgroup": "888", "title": "Alt Schema"}
				]
			}`))
		}))
		defer srv.Close()

		c := NewClient(3123456, "")
		c.SetBaseURL(srv.URL)

		n, err := c.RefreshTGNames(context.Background())
		if err != nil {
			t.Fatalf("RefreshTGNames: %v", err)
		}
		if n != 2 {
			t.Errorf("count = %d, want 2", n)
		}
		if got := c.ResolveTGName(777); got != "Lucky Seven" {
			t.Errorf("TG 777 = %q, want Lucky Seven", got)
		}
		if got := c.ResolveTGName(888); got != "Alt Schema" {
			t.Errorf("TG 888 = %q, want Alt Schema", got)
		}
	})

	t.Run("envelope talkgroups map", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"talkgroups": {"31665": "TGIF Map"}}`))
		}))
		defer srv.Close()

		c := NewClient(3123456, "")
		c.SetBaseURL(srv.URL)

		n, err := c.RefreshTGNames(context.Background())
		if err != nil {
			t.Fatalf("RefreshTGNames: %v", err)
		}
		if n != 1 || c.ResolveTGName(31665) != "TGIF Map" {
			t.Errorf("unexpected result: n=%d name=%q", n, c.ResolveTGName(31665))
		}
	})
}

func TestValidationAndHTTPErrors(t *testing.T) {
	ctx := context.Background()

	// DMR ID == 0 validation
	cZero := NewClient(0, "")
	if _, err := cZero.GetSession(ctx); !errors.Is(err, ErrInvalidDMRID) {
		t.Errorf("GetSession with dmrID=0: got %v, want ErrInvalidDMRID", err)
	}
	if err := cZero.LinkTG(ctx, 1, 31665); !errors.Is(err, ErrInvalidDMRID) {
		t.Errorf("LinkTG with dmrID=0: got %v, want ErrInvalidDMRID", err)
	}
	if err := cZero.UnlinkSlot(ctx, 1); !errors.Is(err, ErrInvalidDMRID) {
		t.Errorf("UnlinkSlot with dmrID=0: got %v, want ErrInvalidDMRID", err)
	}

	// Slot & TG validation
	c := NewClient(3123456, "")
	for _, badSlot := range []uint8{0, 3, 255} {
		if err := c.LinkTG(ctx, badSlot, 31665); !errors.Is(err, ErrInvalidSlot) {
			t.Errorf("LinkTG slot=%d: got %v, want ErrInvalidSlot", badSlot, err)
		}
		if err := c.UnlinkSlot(ctx, badSlot); !errors.Is(err, ErrInvalidSlot) {
			t.Errorf("UnlinkSlot slot=%d: got %v, want ErrInvalidSlot", badSlot, err)
		}
	}
	if err := c.LinkTG(ctx, 1, 0); !errors.Is(err, ErrInvalidTG) {
		t.Errorf("LinkTG tg=0: got %v, want ErrInvalidTG", err)
	}

	// HTTP non-2xx error handling & truncation
	longBody := strings.Repeat("x", 400)
	srvErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(longBody))
		case "/talkgroups":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("not-valid-json"))
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("update failed"))
		}
	}))
	defer srvErr.Close()

	c.SetBaseURL(srvErr.URL)

	_, err := c.GetSession(ctx)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("GetSession HTTP 503: got %T (%v), want *APIError", err, err)
	}
	if apiErr.StatusCode != http.StatusServiceUnavailable || apiErr.Endpoint != "sessions" || !strings.HasSuffix(apiErr.Body, "...") {
		t.Errorf("unexpected APIError: %+v", apiErr)
	}
	if !strings.Contains(apiErr.Error(), "503") {
		t.Errorf("APIError.Error() = %q, want status 503", apiErr.Error())
	}

	err = c.LinkTG(ctx, 2, 31665)
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusInternalServerError || apiErr.Body != "update failed" {
		t.Errorf("LinkTG HTTP 500: got %v", err)
	}

	if _, err := c.RefreshTGNames(ctx); err == nil {
		t.Errorf("RefreshTGNames with invalid JSON: expected error")
	}

	// Malformed JSON on sessions
	srvBadJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"sessions": "not-an-array"}`))
	}))
	defer srvBadJSON.Close()
	c.SetBaseURL(srvBadJSON.URL)
	if _, err := c.GetSession(ctx); err == nil {
		t.Errorf("GetSession with malformed sessions JSON: expected error")
	}

	// Context cancellation
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.GetSession(cancelCtx); !errors.Is(err, context.Canceled) {
		t.Errorf("GetSession canceled ctx: got %v, want context.Canceled", err)
	}

	// SetBaseURL("") resets to DefaultBaseURL
	c.SetBaseURL("")
	_, base, _ := c.snapshotConfig()
	if base != DefaultBaseURL {
		t.Errorf("baseURL after reset = %q, want %q", base, DefaultBaseURL)
	}
}

func TestConcurrency(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/sessions":
			_, _ = w.Write([]byte(`{"sessions":[{"repeater_id":3123456,"tg0":100,"tg":31665}]}`))
		case r.URL.Path == "/talkgroups":
			_, _ = w.Write([]byte(`[{"id":100,"name":"Tech"},{"id":31665,"name":"TGIF"}]`))
		case strings.HasPrefix(r.URL.Path, "/sessions/update/"):
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tgFile := filepath.Join(t.TempDir(), "tgif-talkgroups.txt")
	if err := os.WriteFile(tgFile, []byte("TGIF:31665\n100;Tech\n"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	c := NewClient(3123456, tgFile)
	c.SetBaseURL(srv.URL)

	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if _, err := c.GetSession(ctx); err != nil {
					t.Errorf("GetSession: %v", err)
				}
				if err := c.LinkTG(ctx, 2, 31665); err != nil {
					t.Errorf("LinkTG: %v", err)
				}
				if err := c.UnlinkSlot(ctx, 1); err != nil {
					t.Errorf("UnlinkSlot: %v", err)
				}
				if _, err := c.RefreshTGNames(ctx); err != nil {
					t.Errorf("RefreshTGNames: %v", err)
				}
				if _, err := c.LoadTGFile(tgFile); err != nil {
					t.Errorf("LoadTGFile: %v", err)
				}
				_ = c.ResolveTGName(31665)
				c.UpdateDMRID(3123456)
			}
		}()
	}
	wg.Wait()
}

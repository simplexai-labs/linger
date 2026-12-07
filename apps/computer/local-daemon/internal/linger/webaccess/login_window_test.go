package webaccess

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/clicredential"
)

func TestLoggedInWindowBrowserArgsZeroCDPAndPersistent(t *testing.T) {
	args := loggedInWindowBrowserArgs("/tmp/agent-chrome", "https://github.com/org/private")
	for _, arg := range args {
		lower := strings.ToLower(arg)
		if strings.Contains(lower, "remote-debugging") {
			t.Fatalf("CH4 logged-in browser args must NEVER contain CDP flags: %v", args)
		}
		if lower == "--incognito" {
			t.Fatalf("CH4 logged-in browser args must NEVER contain --incognito: %v", args)
		}
	}
	if !slices.Contains(args, "--user-data-dir=/tmp/agent-chrome") {
		t.Fatalf("expected persistent --user-data-dir, got %v", args)
	}
	if !slices.Contains(args, "--force-renderer-accessibility") {
		t.Fatalf("expected --force-renderer-accessibility, got %v", args)
	}
}

func TestSiteBudgetTrackerTaskDailyAndPersistence(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tracker := NewSiteBudgetTracker(dir, SiteBudgetConfig{MaxPagesPerTask: 2, MaxPagesPerDay: 3}, func() time.Time { return now })

	if tu, du, err := tracker.Consume("agent_1", "task_a", "github.com"); err != nil || tu != 1 || du != 1 {
		t.Fatalf("consume 1 = (%d,%d,%v)", tu, du, err)
	}
	if tu, du, err := tracker.Consume("agent_1", "task_a", "github.com"); err != nil || tu != 2 || du != 2 {
		t.Fatalf("consume 2 = (%d,%d,%v)", tu, du, err)
	}
	// Task limit (2) exceeded on task_a.
	if _, _, err := tracker.Check("agent_1", "task_a", "github.com"); !errors.Is(err, ErrSiteBudgetExceeded) {
		t.Fatalf("expected task ErrSiteBudgetExceeded, got %v", err)
	}
	// Different task_b still has 1 daily page left.
	if tu, du, err := tracker.Consume("agent_1", "task_b", "github.com"); err != nil || tu != 1 || du != 3 {
		t.Fatalf("consume task_b = (%d,%d,%v)", tu, du, err)
	}
	// Reload tracker from disk: daily limit (3) persists across Daemon restarts.
	reloaded := NewSiteBudgetTracker(dir, SiteBudgetConfig{MaxPagesPerTask: 2, MaxPagesPerDay: 3}, func() time.Time { return now })
	if _, _, err := reloaded.Check("agent_1", "task_c", "github.com"); !errors.Is(err, ErrSiteBudgetExceeded) {
		t.Fatalf("expected persisted daily ErrSiteBudgetExceeded, got %v", err)
	}
	// Next day resets daily counter.
	now = now.Add(24 * time.Hour)
	if _, _, err := reloaded.Check("agent_1", "task_c", "github.com"); err != nil {
		t.Fatalf("expected reset on next day, got %v", err)
	}
}

func TestTeamHubSiteAuthorizerL5VerificationAndImpersonationGuard(t *testing.T) {
	dir := t.TempDir()
	store, err := clicredential.Open(filepath.Join(dir, "creds"))
	if err != nil {
		t.Fatal(err)
	}
	validToken := "th_agent_" + strings.Repeat("a", 43)
	otherToken := "th_agent_" + strings.Repeat("b", 43)

	var authorizedFlag atomic.Bool
	authorizedFlag.Store(true)
	var seenRequestIfMissing atomic.Bool
	teamhub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/v1/web/site-authorizations/check" {
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+validToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			URL              string `json:"url"`
			RequestIfMissing *bool  `json:"request_if_missing"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.RequestIfMissing != nil && !*req.RequestIfMissing {
			seenRequestIfMissing.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"authorized":  authorizedFlag.Load(),
			"site_domain": "github.com",
			"tenant_id":   "tenant_1",
			"agent_id":    "agent_1",
		})
	}))
	defer teamhub.Close()

	if _, err := store.Put("tenant_1", "agent_1", clicredential.Profile{
		URL: teamhub.URL, TenantID: "tenant_1", AgentID: "agent_1",
	}, validToken, 1); err != nil {
		t.Fatal(err)
	}

	auth := NewTeamHubSiteAuthorizer(store, teamhub.Client())

	// Impersonation attempt with wrong token is rejected BEFORE calling TeamHub.
	if _, ok, err := auth.Verify(context.Background(), "tenant_1", "agent_1", otherToken, "https://github.com/org/private"); !errors.Is(err, ErrSiteNotAuthorized) || ok {
		t.Fatalf("expected ErrSiteNotAuthorized for wrong token, got ok=%v err=%v", ok, err)
	}

	// Valid credential verifies cleanly with request_if_missing=false.
	domain, ok, err := auth.Verify(context.Background(), "tenant_1", "agent_1", validToken, "https://docs.github.com/private")
	if err != nil || !ok || domain != "github.com" || !seenRequestIfMissing.Load() {
		t.Fatalf("Verify valid = (%q, %v, %v) seenFlag=%v", domain, ok, err, seenRequestIfMissing.Load())
	}

	// Revoked grant returns authorized=false.
	authorizedFlag.Store(false)
	_, ok, err = auth.Verify(context.Background(), "tenant_1", "agent_1", validToken, "https://github.com/private")
	if err != nil || ok {
		t.Fatalf("Verify revoked = (ok=%v, err=%v)", ok, err)
	}
}

type fakeSiteAuthorizer struct {
	allowed map[string]bool
	calls   atomic.Int32
}

func (f *fakeSiteAuthorizer) Verify(_ context.Context, _, _, _, targetURL string) (string, bool, error) {
	f.calls.Add(1)
	domain := registrableDomainOfURL(targetURL)
	return domain, f.allowed[domain], nil
}

func TestBridgeLoginOpenFlowAndGuards(t *testing.T) {
	dir := t.TempDir()
	fakeBrowser := filepath.Join(dir, "chrome")
	if err := os.WriteFile(fakeBrowser, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	origLookup := lookupNetIP
	lookupNetIP = func(_ context.Context, host string) ([]netip.Addr, error) {
		if strings.HasSuffix(host, ".example") || host == "github.com" || strings.HasSuffix(host, ".github.com") {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	defer func() {
		lookupNetIP = origLookup
	}()

	auth := &fakeSiteAuthorizer{allowed: map[string]bool{"github.com": true}}
	var nextSnap atomic.Value
	nextSnap.Store(windowSnapshot{
		URL:   "https://github.com/org/private-repo",
		Title: "Private Repo",
		Text:  strings.Repeat("Authenticated private repository content for Linger PR4 verification. ", 6),
	})

	loginRunner := NewLoginWindowRunner(LoginWindowOptions{
		StateDirectory: dir,
		Environment:    []string{"LINGER_WEB_BROWSER_PATH=" + fakeBrowser},
		Authorizer:     auth,
		Budgets:        NewSiteBudgetTracker(dir, SiteBudgetConfig{MaxPagesPerTask: 1, MaxPagesPerDay: 5}, nil),
		DesktopCheck:   func([]string) error { return nil },
		PacePause:      func() time.Duration { return 0 },
		ReadWindow: func(_ context.Context, _, _, _ string, _ []string) (windowSnapshot, error) {
			return nextSnap.Load().(windowSnapshot), nil
		},
	})

	bridge, err := StartBridge(BridgeOptions{
		StateDirectory: dir,
		LoginWindow:    loginRunner,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bridge.Close() }()

	post := func(body map[string]any) (*http.Response, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, bridge.URL()+"/v1/web/login-open", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+bridge.token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var decoded map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&decoded)
		return resp, decoded
	}

	// 1. Capabilities advertise logged_in_window.
	capReq, _ := http.NewRequest(http.MethodGet, bridge.URL()+"/v1/web/capabilities", nil)
	capReq.Header.Set("Authorization", "Bearer "+bridge.token)
	capResp, err := http.DefaultClient.Do(capReq)
	if err != nil {
		t.Fatal(err)
	}
	var caps CapabilitiesResponse
	_ = json.NewDecoder(capResp.Body).Decode(&caps)
	_ = capResp.Body.Close()
	if !slices.Contains(caps.Capabilities, ChannelLoggedInWindow) {
		t.Fatalf("expected %q in capabilities %v", ChannelLoggedInWindow, caps.Capabilities)
	}

	// 2. Intranet URL is refused with 403 intranet_not_allowed BEFORE L5 auth.
	beforeCalls := auth.calls.Load()
	resp, decoded := post(map[string]any{
		"url":         "http://127.0.0.1:8080/admin",
		"tenant_id":   "t1",
		"agent_id":    "a1",
		"agent_token": "tok",
	})
	if resp.StatusCode != http.StatusForbidden || decoded["error"].(map[string]any)["code"] != "intranet_not_allowed" {
		t.Fatalf("intranet resp = %d %+v", resp.StatusCode, decoded)
	}
	if auth.calls.Load() != beforeCalls {
		t.Fatal("intranet URL should never invoke L5 authorizer")
	}

	// 3. Unauthorized public domain returns 403 site_not_authorized.
	resp, decoded = post(map[string]any{
		"url":         "https://private.example/dashboard",
		"tenant_id":   "t1",
		"agent_id":    "a1",
		"agent_token": "tok",
	})
	if resp.StatusCode != http.StatusForbidden || decoded["error"].(map[string]any)["code"] != "site_not_authorized" {
		t.Fatalf("unauthorized resp = %d %+v", resp.StatusCode, decoded)
	}

	// 4. Signed-out page in logged-in window returns SignalLogin without consuming budget or falling back to CDP.
	nextSnap.Store(windowSnapshot{
		URL:              "https://github.com/login",
		Title:            "Sign in",
		Text:             "Sign in",
		HasPasswordInput: true,
	})
	resp, decoded = post(map[string]any{
		"url":         "https://github.com/org/private-repo",
		"tenant_id":   "t1",
		"agent_id":    "a1",
		"agent_token": "tok",
		"task_id":     "task_1",
	})
	if resp.StatusCode != http.StatusOK || decoded["signal"] != string(SignalLogin) || decoded["task_pages_used"].(float64) != 0 {
		t.Fatalf("signed-out resp = %d %+v", resp.StatusCode, decoded)
	}

	// 5. Authorized readable page succeeds and consumes 1 page of budget.
	nextSnap.Store(windowSnapshot{
		URL:   "https://github.com/org/private-repo",
		Title: "Private Repo",
		Text:  strings.Repeat("Authenticated private repository content for Linger PR4 verification. ", 6),
	})
	resp, decoded = post(map[string]any{
		"url":         "https://github.com/org/private-repo",
		"tenant_id":   "t1",
		"agent_id":    "a1",
		"agent_token": "tok",
		"task_id":     "task_1",
	})
	if resp.StatusCode != http.StatusOK || decoded["signal"] != string(SignalOK) || decoded["task_pages_used"].(float64) != 1 {
		t.Fatalf("ok resp = %d %+v", resp.StatusCode, decoded)
	}

	// 6. Second read in same task hits 429 site_budget_exceeded (MaxPagesPerTask=1).
	resp, decoded = post(map[string]any{
		"url":         "https://github.com/org/private-repo/issues",
		"tenant_id":   "t1",
		"agent_id":    "a1",
		"agent_token": "tok",
		"task_id":     "task_1",
	})
	if resp.StatusCode != http.StatusTooManyRequests || decoded["error"].(map[string]any)["code"] != "site_budget_exceeded" {
		t.Fatalf("budget exceeded resp = %d %+v", resp.StatusCode, decoded)
	}
}

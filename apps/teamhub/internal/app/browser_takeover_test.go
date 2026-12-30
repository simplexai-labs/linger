package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestBrowserTakeoverRejectsCookieAndSpoofedHeaders(t *testing.T) {
	for _, tc := range []struct {
		name    string
		path    string
		handler func(*App, *gin.Context)
	}{
		{"state", "/v0/rooms/r/browser-takeover", (*App).browserTakeover},
		{"cover", "/v0/rooms/r/browser-takeover/to_1/cover", (*App).getBrowserTakeoverCover},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set("request_id", "test")
			c.Request = httptest.NewRequest(http.MethodGet, tc.path, nil)
			c.Request.Header.Set("X-Phone-Id", "phone")
			c.Request.Header.Set("X-Session-Id", "session")
			tc.handler(&App{}, c)
			if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected response: %d, cache control %q", w.Code, w.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestBrowserInputNeedsLeaseAndVersion(t *testing.T) {
	lease, version, x, y, bad := "lease", 1, 0.0, 1.0, 1.01
	force := true
	for _, tc := range []struct {
		command httpapi.BrowserTakeoverCommand
		ok      bool
	}{
		{httpapi.BrowserTakeoverCommand{Action: "claim"}, true},
		{httpapi.BrowserTakeoverCommand{Action: "claim", ForceForeground: &force}, true},
		{httpapi.BrowserTakeoverCommand{Action: "frame"}, false},
		{httpapi.BrowserTakeoverCommand{Action: "release"}, false},
		{httpapi.BrowserTakeoverCommand{Action: "refocus"}, false},
		{httpapi.BrowserTakeoverCommand{Action: "refocus", Lease: &lease}, true},
		{httpapi.BrowserTakeoverCommand{Action: "return"}, true},
		{httpapi.BrowserTakeoverCommand{Action: "cancel"}, true},
		{httpapi.BrowserTakeoverCommand{Action: "return", Lease: &lease}, true},
		{httpapi.BrowserTakeoverCommand{Action: "cancel", Lease: &lease}, true},
		{httpapi.BrowserTakeoverCommand{Action: "frame", Lease: &lease}, true},
		{httpapi.BrowserTakeoverCommand{Action: "enter", Lease: &lease}, false},
		{httpapi.BrowserTakeoverCommand{Action: "enter", Lease: &lease, Version: &version}, true},
		{httpapi.BrowserTakeoverCommand{Action: "escape", Lease: &lease}, false},
		{httpapi.BrowserTakeoverCommand{Action: "escape", Lease: &lease, Version: &version}, true},
		{httpapi.BrowserTakeoverCommand{Action: "tap", X: &x, Y: &bad, Lease: &lease, Version: &version}, false},
		{httpapi.BrowserTakeoverCommand{Action: "tap", X: &x, Y: &y, Lease: &lease, Version: &version}, true},
		{httpapi.BrowserTakeoverCommand{Action: "scroll", X: &x, Y: &y, Lease: &lease, Version: &version}, false},
		{httpapi.BrowserTakeoverCommand{Action: "drag", X: &x, Y: &y, ToX: &y, ToY: &x, Lease: &lease, Version: &version}, true},
		{httpapi.BrowserTakeoverCommand{Action: "script", Lease: &lease, Version: &version}, false},
	} {
		if validTakeoverCommand(tc.command) != tc.ok {
			t.Errorf("unexpected eligibility for %s", tc.command.Action)
		}
	}
}

func TestTakeoverLifecycleConsumerSkipsUnchangedSnapshotsAndReplaysAfterRestart(t *testing.T) {
	var ensured []string
	var settled []pendingTakeoverSettlement
	c := &takeoverLifecycleConsumer{
		ensureCard: func(_ context.Context, active takeoverLifecycleActive) error {
			ensured = append(ensured, active.ID)
			return nil
		},
		settleCard: func(_ context.Context, ev pendingTakeoverSettlement) error {
			settled = append(settled, ev)
			return nil
		},
	}

	active := &takeoverLifecycleActive{
		ID:        "to_1",
		RunID:     "run_1",
		Kind:      "login_required",
		Source:    "agent_browser",
		AppName:   "Google Chrome",
		ExpiresAt: time.Now().Add(time.Minute),
		Status:    "pending",
	}

	// 1. Initial sync creates the card once.
	c.mergeSnapshot(takeoverLifecycleSnapshot{Sequence: 1, Active: active})
	if !c.flushPending(t.Context()) {
		t.Fatal("initial flush failed")
	}
	c.syncedSeq = 1
	c.hasSynced = true
	if len(ensured) != 1 || ensured[0] != "to_1" {
		t.Fatalf("ensured after initial sync = %v, want [to_1]", ensured)
	}

	// 2. Unchanged 60s wait timeout with the same active takeover is a no-op.
	c.mergeSnapshot(takeoverLifecycleSnapshot{Sequence: 1, Active: active})
	if !c.flushPending(t.Context()) {
		t.Fatal("idle active flush failed")
	}
	if len(ensured) != 1 || len(settled) != 0 {
		t.Fatalf("unchanged active wait caused churn: ensured=%v settled=%v", ensured, settled)
	}

	// 3. Ending the takeover settles it once.
	ended := &takeoverLifecycleEnded{Sequence: 2, ID: "to_1", RunID: "run_1", Status: "returned"}
	c.mergeSnapshot(takeoverLifecycleSnapshot{
		Sequence:    2,
		Ended:       ended,
		EndedEvents: []takeoverLifecycleEnded{*ended},
	})
	if !c.flushPending(t.Context()) {
		t.Fatal("end flush failed")
	}
	c.syncedSeq = 2
	if len(settled) != 1 || settled[0].ID != "to_1" || settled[0].Status != "returned" {
		t.Fatalf("settled after end = %+v, want [to_1 returned]", settled)
	}

	// 4. Subsequent 60s idle timeout repeating snap.Ended (empty EndedEvents) is a no-op.
	c.mergeSnapshot(takeoverLifecycleSnapshot{Sequence: 2, Ended: ended})
	if !c.flushPending(t.Context()) {
		t.Fatal("idle ended flush failed")
	}
	if len(settled) != 1 {
		t.Fatalf("unchanged ended wait re-settled card: %+v", settled)
	}

	// 5. Sequence reset (daemon restart) still processes a new ended event.
	restartedEnded := &takeoverLifecycleEnded{Sequence: 1, ID: "to_2", RunID: "run_2", Status: "expired"}
	c.mergeSnapshot(takeoverLifecycleSnapshot{Sequence: 1, Ended: restartedEnded})
	if !c.flushPending(t.Context()) {
		t.Fatal("restart flush failed")
	}
	c.syncedSeq = 1
	if len(settled) != 2 || settled[1].ID != "to_2" {
		t.Fatalf("settled after restart = %+v, want to_2", settled)
	}

	// 6. Legacy daemon without Ended.Sequence settles once and deduplicates repeats.
	legacyEnded := &takeoverLifecycleEnded{ID: "to_legacy", RunID: "run_3", Status: "cancelled"}
	c.mergeSnapshot(takeoverLifecycleSnapshot{Sequence: 1, Ended: legacyEnded})
	if !c.flushPending(t.Context()) {
		t.Fatal("legacy flush failed")
	}
	c.mergeSnapshot(takeoverLifecycleSnapshot{Sequence: 1, Ended: legacyEnded})
	if !c.flushPending(t.Context()) {
		t.Fatal("legacy repeat flush failed")
	}
	if len(settled) != 3 || settled[2].ID != "to_legacy" {
		t.Fatalf("legacy ended dedup failed: %+v", settled)
	}
}

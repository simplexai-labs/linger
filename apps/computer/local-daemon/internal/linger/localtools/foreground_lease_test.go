package localtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/computerconfig"
)

func waitUntilLeaseWaiterBlocked(t *testing.T, lease *externalForegroundLease) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		lease.mu.Lock()
		blocked := lease.changed != nil
		lease.mu.Unlock()
		if blocked {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("timed out waiting for WaitUntilUnifiedMemoryFree to enter select")
}

func TestExternalForegroundLeaseLifecycleAndBoundaries(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	lease := &externalForegroundLease{
		now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	}

	// Non-drive modes are rejected fail-closed.
	if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
		HolderID: "skydive-1",
		Mode:     "guide",
	}); !errors.Is(err, ErrInvalidExternalLeaseMode) {
		t.Fatalf("guide mode err = %v, want ErrInvalidExternalLeaseMode", err)
	}

	// Acquire with default TTL (15s) and verify conflict for another holder.
	snap, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
		HolderID:                "skydive-1",
		OwnerKind:               "skydive",
		Mode:                    "drive",
		DeferLocalUnifiedMemory: true,
	})
	if err != nil {
		t.Fatalf("AcquireOrRenew: %v", err)
	}
	if !snap.Active || snap.HolderID != "skydive-1" || snap.RemainingMS != 15000 || !snap.DeferLocalUnifiedMemory {
		t.Fatalf("unexpected snap: %+v", snap)
	}
	if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
		HolderID: "skydive-2",
		Mode:     "drive",
	}); !errors.Is(err, ErrExternalLeaseConflict) {
		t.Fatalf("conflict err = %v, want ErrExternalLeaseConflict", err)
	}

	// TTL is capped at MaxExternalForegroundLeaseTTL (60s), including extreme
	// int64 values that would otherwise overflow time.Duration multiplication.
	for _, rawTTL := range []int64{300_000, math.MaxInt64} {
		snap, err = lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
			HolderID: "skydive-1",
			Mode:     "drive",
			TTLMS:    rawTTL,
		})
		if err != nil || !snap.Active || snap.RemainingMS != int64(MaxExternalForegroundLeaseTTL/time.Millisecond) {
			t.Fatalf("capped renew (ttl_ms=%d) = (%+v, %v)", rawTTL, snap, err)
		}
	}

	// Release with empty holder_id or mismatched holder_id is a strict no-op.
	if afterEmpty := lease.Release(""); !afterEmpty.Active || afterEmpty.HolderID != "skydive-1" {
		t.Fatalf("Release(\"\") must not clear active holder: %+v", afterEmpty)
	}
	if afterOther := lease.Release("skydive-2"); !afterOther.Active || afterOther.HolderID != "skydive-1" {
		t.Fatalf("Release(other) must not clear active holder: %+v", afterOther)
	}

	// Expiry auto-clears the lease so crashed holders never deadlock.
	clockMu.Lock()
	now = now.Add(61 * time.Second)
	clockMu.Unlock()
	if expired := lease.Snapshot(); expired.Active {
		t.Fatalf("expected lease to expire automatically: %+v", expired)
	}

	// Re-acquire and verify Release(matching) + ReleaseAll.
	if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{HolderID: "skydive-3", Mode: "drive"}); err != nil {
		t.Fatal(err)
	}
	if released := lease.Release("skydive-3"); released.Active {
		t.Fatalf("expected Release to clear matching holder: %+v", released)
	}
	if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{HolderID: "skydive-4", Mode: "drive"}); err != nil {
		t.Fatal(err)
	}
	lease.ReleaseAll()
	if afterAll := lease.Snapshot(); afterAll.Active {
		t.Fatalf("expected ReleaseAll to clear active holder: %+v", afterAll)
	}
}

func TestExternalLeaseWaitUntilUnifiedMemoryFreeWakesDeterministically(t *testing.T) {
	t.Run("wakes_on_release", func(t *testing.T) {
		lease := &externalForegroundLease{}
		if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
			HolderID:                "skydive-fg",
			Mode:                    "drive",
			TTLMS:                   15_000,
			DeferLocalUnifiedMemory: true,
		}); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			done <- lease.WaitUntilUnifiedMemoryFree(t.Context(), 5*time.Second)
		}()
		waitUntilLeaseWaiterBlocked(t, lease)
		lease.Release("skydive-fg")
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("WaitUntilUnifiedMemoryFree err = %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiter did not wake on release")
		}
	})

	t.Run("wakes_on_cancel", func(t *testing.T) {
		lease := &externalForegroundLease{}
		if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
			HolderID:                "skydive-fg",
			Mode:                    "drive",
			TTLMS:                   15_000,
			DeferLocalUnifiedMemory: true,
		}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- lease.WaitUntilUnifiedMemoryFree(ctx, 5*time.Second)
		}()
		waitUntilLeaseWaiterBlocked(t, lease)
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("WaitUntilUnifiedMemoryFree err = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiter did not wake on context cancel")
		}
	})
}

func TestExternalForegroundLeaseRejectsInFlightFocus(t *testing.T) {
	m := laneManager(t, t.TempDir())
	req := ExternalForegroundLeaseRequest{HolderID: "skydive", Mode: "drive"}
	for _, tc := range []struct {
		name string
		hold func(context.Context) (context.Context, func(), error)
	}{
		{"desktop input", m.holdFocusedInput},
		{"windowed browser", m.holdBrowserFocus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, release, err := tc.hold(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := m.AcquireExternalForegroundLease(req)
				done <- err
			}()
			select {
			case err := <-done:
				release()
				if !errors.Is(err, ErrExternalLeaseConflict) || m.ExternalForegroundLeaseStatus().Active {
					t.Fatalf("lease while input was in flight: %v, want conflict without a grant", err)
				}
			case <-time.After(500 * time.Millisecond):
				release()
				t.Fatal("an in-flight call blocked the foreground lease response")
			}
			if snap, err := m.AcquireExternalForegroundLease(req); err != nil || !snap.Active {
				t.Fatalf("lease after focus release = (%+v, %v)", snap, err)
			}
			m.ReleaseExternalForegroundLease(req.HolderID)
		})
	}
	leaveUnknown(t, laneJournal(t, m, browserLane("a")))
	if _, err := m.AcquireExternalForegroundLease(req); !errors.Is(err, ErrExternalLeaseConflict) {
		t.Fatalf("lease with unresolved browser action = %v, want conflict", err)
	}
}

func TestHoldFocusedInputYieldsUnderExternalLeaseAndClosesTOCTOU(t *testing.T) {
	m, err := New(Options{StateDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if _, err := m.AcquireExternalForegroundLease(ExternalForegroundLeaseRequest{
		HolderID:  "skydive-1",
		OwnerKind: "skydive",
		Mode:      "drive",
		TTLMS:     15_000,
	}); err != nil {
		t.Fatal(err)
	}

	// Both the owner's Chrome and the dedicated Agent Chrome have real windows.
	var leaseErr *ForegroundLeaseHeldError
	if _, _, err := m.holdBrowserFocus(t.Context()); !errors.As(err, &leaseErr) || !errors.Is(err, errNotSent) {
		t.Fatalf("holdBrowserFocus under foreground lease = %v", err)
	}

	// Focused desktop input fails closed with COMPUTER_FOREGROUND_LEASE_HELD + errNotSent.
	_, _, err = m.holdFocusedInput(t.Context())
	if !errors.As(err, &leaseErr) || !errors.Is(err, errNotSent) {
		t.Fatalf("holdFocusedInput err = %v, want *ForegroundLeaseHeldError wrapping errNotSent", err)
	}
	if leaseErr.ErrorCode() != "COMPUTER_FOREGROUND_LEASE_HELD" || leaseErr.RetryAfterMS != MaxForegroundLeaseRetryMS {
		t.Fatalf("unexpected ForegroundLeaseHeldError: %+v", leaseErr)
	}

	// A queued desktop input and a lease racing for freshly released focus
	// must have exactly one winner. Keep the winner active until both return.
	m.ReleaseExternalForegroundLease("skydive-1")
	_, releaseBrowser, err := m.holdBrowserFocus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	finish := make(chan struct{})
	defer close(finish)
	go func() {
		_, releaseFocused, focusErr := m.holdFocusedInput(t.Context())
		errCh <- focusErr
		if releaseFocused != nil {
			<-finish
			releaseFocused()
		}
	}()
	// Wait deterministically until holdFocusedInput registers as a waiting exclusive waiter on focusGate.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m.focus.mu.Lock()
		queued := m.focus.waiting > 0
		m.focus.mu.Unlock()
		if queued {
			break
		}
		runtime.Gosched()
	}
	releaseBrowser()
	_, acquireErr := m.AcquireExternalForegroundLease(ExternalForegroundLeaseRequest{
		HolderID:  "skydive-toctou",
		OwnerKind: "skydive",
		Mode:      "drive",
		TTLMS:     15_000,
	})
	select {
	case gotErr := <-errCh:
		leaseWon := acquireErr == nil && errors.As(gotErr, &leaseErr)
		inputWon := errors.Is(acquireErr, ErrExternalLeaseConflict) && gotErr == nil
		if !leaseWon && !inputWon {
			t.Fatalf("expected exactly one focus holder, desktop = %v, lease = %v", gotErr, acquireErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("holdFocusedInput did not return after browser focus released")
	}
}

func TestDeferFocusForMacBackgroundAXType(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS-only background AX type_text focus deferral")
	}
	origIdentity := electronAXAppIdentity
	t.Cleanup(func() { electronAXAppIdentity = origIdentity })
	pid := os.Getpid()
	electronAXAppIdentity = func(_ context.Context, p int) (string, string, bool) {
		switch p {
		case pid:
			return "com.apple.TextEdit", "TextEdit", true
		case pid + 1:
			return "com.apple.Safari", "Safari", true
		case pid + 2:
			return "org.mozilla.firefox", "Firefox", true
		default:
			return "", "", false
		}
	}

	m, err := New(Options{StateDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	c := &cuaSession{op: &operation{manager: m}}
	nonBrowserArgs := json.RawMessage(fmt.Sprintf(`{"pid":%d,"text":"hello"}`, pid))
	safariArgs := json.RawMessage(fmt.Sprintf(`{"pid":%d,"text":"hello"}`, pid+1))
	firefoxArgs := json.RawMessage(fmt.Sprintf(`{"pid":%d,"text":"hello"}`, pid+2))
	unresolvedArgs := json.RawMessage(fmt.Sprintf(`{"pid":%d,"text":"hello"}`, pid+3))
	fgArgs := json.RawMessage(fmt.Sprintf(`{"pid":%d,"text":"hello","delivery_mode":"foreground"}`, pid))
	tokenArgs := json.RawMessage(fmt.Sprintf(`{"pid":%d,"text":"hello","element_token":"s1:1"}`, pid))
	pressArgs := json.RawMessage(fmt.Sprintf(`{"pid":%d,"key":"enter"}`, pid))

	if !c.deferFocusForMacBackgroundAXType(t.Context(), "type_text", nonBrowserArgs) {
		t.Fatal("expected non-browser macOS type_text to defer holdFocusedInput for background AXValue attempt")
	}
	if c.deferFocusForMacBackgroundAXType(t.Context(), "type_text", safariArgs) {
		t.Fatal("Safari must not defer holdFocusedInput")
	}
	if c.deferFocusForMacBackgroundAXType(t.Context(), "type_text", firefoxArgs) {
		t.Fatal("Firefox must not defer holdFocusedInput")
	}
	if c.deferFocusForMacBackgroundAXType(t.Context(), "type_text", unresolvedArgs) {
		t.Fatal("unresolved app identity must not defer holdFocusedInput")
	}
	if c.deferFocusForMacBackgroundAXType(t.Context(), "type_text", fgArgs) {
		t.Fatal("delivery_mode=foreground must not defer holdFocusedInput")
	}
	if c.deferFocusForMacBackgroundAXType(t.Context(), "type_text", tokenArgs) {
		t.Fatal("located/token type_text (non-keyboardInput) must not defer holdFocusedInput")
	}
	if c.deferFocusForMacBackgroundAXType(t.Context(), "press_key", pressArgs) {
		t.Fatal("non-type_text tools must not defer holdFocusedInput")
	}
	// If focus is already held (e.g. inside a focused batch), do not defer.
	ctxWithFocus := context.WithValue(t.Context(), focusHeld{}, true)
	if c.deferFocusForMacBackgroundAXType(ctxWithFocus, "type_text", nonBrowserArgs) {
		t.Fatal("already-focused context must not defer holdFocusedInput")
	}
}

func TestMacTypeTextFallbackUpgradesJournalToForegroundAndRespectsExternalLease(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS-only background AXValue type_text fallback")
	}
	origCmd := processCommand
	origIdentity := electronAXAppIdentity
	origType := backgroundAXTypeFunc
	t.Cleanup(func() {
		processCommand = origCmd
		electronAXAppIdentity = origIdentity
		backgroundAXTypeFunc = origType
	})
	processCommand = func(context.Context, int) (string, error) {
		return "/System/Applications/TextEdit.app/Contents/MacOS/TextEdit", nil
	}
	electronAXAppIdentity = func(_ context.Context, pid int) (string, string, bool) {
		if pid == 42 {
			return "com.apple.TextEdit", "TextEdit", true
		}
		return "", "", false
	}

	t.Run("ax_verified_runs_concurrently_under_external_lease", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "submitted")
		c := cuaFixtureSession(t, "delay", marker)
		stubFront(t, 99999)
		c.op.manager.uiFeatures = computerconfig.DefaultUIFeatures()
		if _, err := c.op.manager.AcquireExternalForegroundLease(ExternalForegroundLeaseRequest{
			HolderID:  "skydive-fg",
			OwnerKind: "skydive",
			Mode:      "drive",
			TTLMS:     15_000,
		}); err != nil {
			t.Fatal(err)
		}
		backgroundAXTypeFunc = func(context.Context, int, int64, string, bool) (macBackgroundAXTypeResult, error) {
			return macBackgroundAXTypeResult{Status: "verified", Role: "AXTextField"}, nil
		}
		out, err := c.call(t.Context(), "type_text", json.RawMessage(`{"pid":42,"window_id":9,"text":"hello"}`))
		if err != nil {
			t.Fatalf("verified background AX type under lease failed: %v", err)
		}
		if !strings.Contains(string(out), "in background via AXValue (verified, 0 focus change)") {
			t.Fatalf("unexpected background AX type output: %s", out)
		}
		if c.op.manager.journal.blocked() {
			t.Fatal("journal should not remain blocked after verified background AX type")
		}
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Fatalf("driver should not have been called for background AXValue write: %v", statErr)
		}
	})

	t.Run("ax_ineligible_fallback_yields_to_external_lease_with_clean_journal", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "submitted")
		c := cuaFixtureSession(t, "delay", marker)
		stubFront(t, 99999)
		c.op.manager.uiFeatures = computerconfig.DefaultUIFeatures()
		if _, err := c.op.manager.AcquireExternalForegroundLease(ExternalForegroundLeaseRequest{
			HolderID:  "skydive-fg",
			OwnerKind: "skydive",
			Mode:      "drive",
			TTLMS:     15_000,
		}); err != nil {
			t.Fatal(err)
		}
		backgroundAXTypeFunc = func(context.Context, int, int64, string, bool) (macBackgroundAXTypeResult, error) {
			return macBackgroundAXTypeResult{Status: "ineligible", Reason: "secure_or_web_area"}, nil
		}
		_, err := c.call(t.Context(), "type_text", json.RawMessage(`{"pid":42,"window_id":9,"text":"secret"}`))
		var leaseErr *ForegroundLeaseHeldError
		if !errors.As(err, &leaseErr) || !errors.Is(err, errNotSent) {
			t.Fatalf("fallback under lease err = %v, want *ForegroundLeaseHeldError wrapping errNotSent", err)
		}
		if c.op.manager.journal.blocked() {
			t.Fatal("background receipt must be finished cleanly when fallback yields to external lease")
		}
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Fatalf("driver should not have been called after lease yield: %v", statErr)
		}
	})

	batch := json.RawMessage(`{"actions":[{"tool":"type_text","pid":42,"window_id":9,"text":"step1"},{"tool":"type_text","pid":42,"window_id":9,"text":"step2"}]}`)
	t.Run("run_actions_holds_focus_until_batch_finishes", func(t *testing.T) {
		c := cuaFixtureSession(t, "delay", filepath.Join(t.TempDir(), "submitted"))
		stubFront(t, 99999)
		c.op.manager.uiFeatures = computerconfig.DefaultUIFeatures()
		req := ExternalForegroundLeaseRequest{HolderID: "skydive-fg", Mode: "drive"}
		calls := 0
		backgroundAXTypeFunc = func(context.Context, int, int64, string, bool) (macBackgroundAXTypeResult, error) {
			calls++
			if _, err := c.op.manager.AcquireExternalForegroundLease(req); !errors.Is(err, ErrExternalLeaseConflict) {
				t.Fatalf("lease during step %d = %v, want conflict", calls, err)
			}
			return macBackgroundAXTypeResult{Status: "verified", Role: "AXTextField"}, nil
		}
		if raw, err := c.call(t.Context(), "run_actions", batch); err != nil || failed(raw) || calls != 2 {
			t.Fatalf("batch completed %d steps: %s, %v", calls, raw, err)
		}
		if _, err := c.op.manager.AcquireExternalForegroundLease(req); err != nil {
			t.Fatalf("lease after batch: %v", err)
		}
	})

	t.Run("run_actions_second_step_lease_yield_preserves_escalation_hint", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "submitted")
		c := cuaFixtureSession(t, "delay", marker)
		stubFront(t, 99999)
		c.op.manager.uiFeatures = computerconfig.DefaultUIFeatures()
		calls := 0
		backgroundAXTypeFunc = func(context.Context, int, int64, string, bool) (macBackgroundAXTypeResult, error) {
			calls++
			if calls == 1 {
				// Simulate Skydive taking the external foreground lease mid-batch.
				if _, err := c.op.manager.AcquireExternalForegroundLease(ExternalForegroundLeaseRequest{
					HolderID:  "skydive-fg",
					OwnerKind: "skydive",
					Mode:      "drive",
					TTLMS:     15_000,
				}); err != nil {
					return macBackgroundAXTypeResult{}, err
				}
				return macBackgroundAXTypeResult{Status: "verified", Role: "AXTextField"}, nil
			}
			return macBackgroundAXTypeResult{Status: "ineligible", Reason: "secure_or_web_area"}, nil
		}
		// Exercise partial completion directly. The outer call holds focus
		// throughout a batch and prevents this interleaving in production.
		raw, err := c.runActions(t.Context(), batch)
		if err != nil {
			t.Fatalf("run_actions stopped unexpectedly returned Go error: %v", err)
		}
		var reply struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		}
		if err := json.Unmarshal(raw, &reply); err != nil {
			t.Fatalf("unmarshal run_actions reply: %v\n%s", err, raw)
		}
		if !reply.IsError || reply.StructuredContent["code"] != "COMPUTER_FOREGROUND_LEASE_HELD" {
			t.Fatalf("unexpected run_actions stopped reply: %s", raw)
		}
		if reply.StructuredContent["completed_steps"] != float64(1) {
			t.Fatalf("completed_steps = %v, want 1", reply.StructuredContent["completed_steps"])
		}
		retryMS, _ := reply.StructuredContent["retry_after_ms"].(float64)
		hint, _ := reply.StructuredContent["escalation_hint"].(map[string]any)
		if retryMS <= 0 || hint["reason_code"] != "foreground_lease_held" || hint["holder_owner_kind"] != "skydive" {
			t.Fatalf("missing escalation_hint / retry_after_ms in run_actions stopped reply: %s", raw)
		}
	})

	t.Run("ax_ineligible_fallback_unknown_outcome_records_blocks_focus", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "submitted")
		c := cuaFixtureSession(t, "delay", marker)
		stubFront(t, 99999, 42)
		c.op.manager.uiFeatures = computerconfig.DefaultUIFeatures()
		backgroundAXTypeFunc = func(context.Context, int, int64, string, bool) (macBackgroundAXTypeResult, error) {
			return macBackgroundAXTypeResult{Status: "ineligible", Reason: "secure_or_web_area"}, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := c.call(ctx, "type_text", json.RawMessage(`{"pid":42,"window_id":9,"text":"hello"}`))
			done <- err
		}()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(marker); err == nil {
				break
			}
			if time.Now().After(deadline) {
				cancel()
				t.Fatalf("fallback type_text did not reach driver: %v", <-done)
			}
			runtime.Gosched()
		}
		cancel()
		if err := <-done; !errors.Is(err, errOutcomeUnknown) {
			t.Fatalf("fallback cancel err = %v, want errOutcomeUnknown", err)
		}
		journal := c.op.manager.journal
		if !journal.blocked() || !journal.blocksFocus() {
			t.Fatalf("foreground fallback type_text must block focus on unknown outcome: blocked=%v blocksFocus=%v", journal.blocked(), journal.blocksFocus())
		}
		if _, err := c.op.manager.AcquireExternalForegroundLease(ExternalForegroundLeaseRequest{HolderID: "skydive-fg"}); !errors.Is(err, ErrExternalLeaseConflict) {
			t.Fatalf("lease with unresolved desktop input = %v, want conflict", err)
		}
		if err := c.drain(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestToolServerAndUIExecPreserveEscalationHintAndRetryAfterMS(t *testing.T) {
	runCase := func(t *testing.T, handler func(context.Context, string, json.RawMessage) (json.RawMessage, error)) map[string]any {
		t.Helper()
		f := newUIRuntimeDriverFixtureForOS(t, runtime.GOOS, false, "computer", []string{"type_text"}, handler)
		clear, err := f.set.RegisterToolReviewer(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer clear()

		raw := f.execute(t, `return await ui.computer.type_text({pid: 101, text: "hi"});`)
		var envelope struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatalf("unmarshal ui_exec envelope: %v\n%s", err, raw)
		}
		if !envelope.IsError || len(envelope.Content) == 0 {
			t.Fatalf("expected failed ui_exec envelope, got %s", raw)
		}
		var summary map[string]any
		if err := json.Unmarshal([]byte(envelope.Content[0].Text), &summary); err != nil {
			t.Fatalf("unmarshal ui_exec summary JSON: %v\n%s", err, envelope.Content[0].Text)
		}
		return summary
	}

	t.Run("foreground_lease_held_across_toolServer", func(t *testing.T) {
		summary := runCase(t, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
			return nil, &ForegroundLeaseHeldError{
				HolderOwnerKind: "skydive",
				RetryAfterMS:    900,
				RemainingMS:     900,
			}
		})
		if summary["error_code"] != "COMPUTER_FOREGROUND_LEASE_HELD" {
			t.Fatalf("error_code = %v, want COMPUTER_FOREGROUND_LEASE_HELD (summary=%#v)", summary["error_code"], summary)
		}
		if summary["retry_after_ms"] != float64(900) {
			t.Fatalf("retry_after_ms = %v, want 900", summary["retry_after_ms"])
		}
		hint, _ := summary["escalation_hint"].(map[string]any)
		if hint["reason_code"] != "foreground_lease_held" ||
			hint["holder_owner_kind"] != "skydive" ||
			hint["retry_after_ms"] != float64(900) {
			t.Fatalf("escalation_hint = %#v", hint)
		}
	})

	t.Run("ax_fallback_hint_on_mcp_json_error_across_toolServer", func(t *testing.T) {
		summary := runCase(t, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
			mcpErr := json.RawMessage(`{"isError":true,"content":[{"type":"text","text":"driver fallback failed"}],"structuredContent":{"outcome":"failed","code":"COMPUTER_UNAVAILABLE"}}`)
			return attachEscalationHintToMCPResult(mcpErr, &UIEscalationHint{
				ReasonCode: "tree_truncated",
				BundleID:   "com.apple.TextEdit",
				PID:        101,
				WindowID:   4242,
			}), nil
		})
		hint, _ := summary["escalation_hint"].(map[string]any)
		if hint["reason_code"] != "tree_truncated" ||
			hint["bundle_id"] != "com.apple.TextEdit" ||
			hint["pid"] != float64(101) ||
			hint["window_id"] != float64(4242) {
			t.Fatalf("MCP error escalation_hint = %#v (summary=%#v)", hint, summary)
		}
	})

	t.Run("ax_fallback_hint_on_go_error_across_toolServer", func(t *testing.T) {
		summary := runCase(t, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
			return nil, withEscalationHint(codedError("COMPUTER_UNAVAILABLE", "focus failed"), &UIEscalationHint{
				ReasonCode: "ax_ineligible",
				BundleID:   "com.electron.lark",
				PID:        202,
				WindowID:   9001,
			})
		})
		hint, _ := summary["escalation_hint"].(map[string]any)
		if hint["reason_code"] != "ax_ineligible" ||
			hint["bundle_id"] != "com.electron.lark" ||
			hint["pid"] != float64(202) ||
			hint["window_id"] != float64(9001) {
			t.Fatalf("Go error escalation_hint = %#v (summary=%#v)", hint, summary)
		}
	})
}

func TestAttachEscalationHintPreservesNonErrorAndExistingHints(t *testing.T) {
	if got := trustedUILogErrorCode("COMPUTER_FOREGROUND_LEASE_HELD"); got != "COMPUTER_FOREGROUND_LEASE_HELD" {
		t.Fatalf("trustedUILogErrorCode(COMPUTER_FOREGROUND_LEASE_HELD) = %q", got)
	}
	// Non-error replies (isError omitted or false) must never be mutated.
	okOmitted := json.RawMessage(`{"content":[{"type":"text","text":"ok"}]}`)
	if got := attachEscalationHintToMCPResult(okOmitted, &UIEscalationHint{ReasonCode: "ax_ineligible"}); string(got) != string(okOmitted) {
		t.Fatalf("non-error (omitted isError) payload mutated: %s", got)
	}
	okFalse := json.RawMessage(`{"isError":false,"content":[{"type":"text","text":"ok"}]}`)
	if got := attachEscalationHintToMCPResult(okFalse, &UIEscalationHint{ReasonCode: "ax_ineligible"}); string(got) != string(okFalse) {
		t.Fatalf("non-error (isError:false) payload mutated: %s", got)
	}
	// Existing escalation_hint on an error reply must not be overwritten.
	base := json.RawMessage(`{"isError":true,"content":[{"type":"text","text":"err"}],"structuredContent":{"outcome":"failed","escalation_hint":{"reason_code":"foreground_lease_held","retry_after_ms":400}}}`)
	got := attachEscalationHintToMCPResult(base, &UIEscalationHint{ReasonCode: "ax_ineligible"})
	if !strings.Contains(string(got), `"foreground_lease_held"`) || strings.Contains(string(got), `"ax_ineligible"`) {
		t.Fatalf("existing escalation_hint was overwritten: %s", got)
	}
}

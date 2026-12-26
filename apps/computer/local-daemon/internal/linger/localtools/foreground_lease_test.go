package localtools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExternalForegroundLeaseLifecycleAndModeGuard(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	lease := &externalForegroundLease{
		now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	}

	// Non-drive modes must never acquire physical exclusivity.
	for _, badMode := range []string{"guide", "dry-run", "background"} {
		if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
			Action:   "acquire",
			HolderID: "live-skydive-1",
			Mode:     badMode,
		}); !errors.Is(err, ErrInvalidExternalLeaseMode) {
			t.Fatalf("mode %q: err = %v, want ErrInvalidExternalLeaseMode", badMode, err)
		}
	}

	// Drive mode acquires cleanly and clamps TTL to MaxExternalForegroundLeaseTTL.
	snap, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
		Action:                  "acquire",
		HolderID:                "live-skydive-1",
		OwnerKind:               "skydive",
		Mode:                    "drive",
		TTLMS:                   120_000,
		DeferLocalUnifiedMemory: true,
	})
	if err != nil {
		t.Fatalf("AcquireOrRenew failed: %v", err)
	}
	if !snap.Active || snap.HolderID != "live-skydive-1" || snap.OwnerKind != "skydive" || snap.Mode != "drive" || !snap.DeferLocalUnifiedMemory {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if gotTTL := snap.ExpiresAt.Sub(snap.AcquiredAt); gotTTL != MaxExternalForegroundLeaseTTL {
		t.Fatalf("TTL = %v, want clamped %v", gotTTL, MaxExternalForegroundLeaseTTL)
	}

	// Another holder cannot steal an active non-expired lease.
	if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
		Action:   "acquire",
		HolderID: "other-holder",
		Mode:     "drive",
	}); !errors.Is(err, ErrExternalLeaseConflict) {
		t.Fatalf("conflict err = %v, want ErrExternalLeaseConflict", err)
	}

	// Same holder can renew and clear DeferLocalUnifiedMemory.
	snap, err = lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
		Action:                  "renew",
		HolderID:                "live-skydive-1",
		Mode:                    "drive",
		TTLMS:                   5_000,
		DeferLocalUnifiedMemory: false,
	})
	if err != nil || !snap.Active || snap.DeferLocalUnifiedMemory {
		t.Fatalf("renew snapshot = %+v, err = %v", snap, err)
	}

	// Empty holderID on Release must NOT evict an active holder.
	if still := lease.Release(""); !still.Active || still.HolderID != "live-skydive-1" {
		t.Fatalf("Release(\"\") evicted active holder: %+v", still)
	}

	// Advancing past expiry automatically releases the lease.
	mu.Lock()
	now = now.Add(6 * time.Second)
	mu.Unlock()
	if expired := lease.Snapshot(); expired.Active {
		t.Fatalf("expired lease remained active: %+v", expired)
	}
}

func TestHoldFocusedInputYieldsToExternalLeaseWithoutBlockingBrowserOrJournal(t *testing.T) {
	m := laneManager(t, t.TempDir())
	if _, err := m.AcquireExternalForegroundLease(ExternalForegroundLeaseRequest{
		Action:    "acquire",
		HolderID:  "live-skydive-session-1",
		OwnerKind: "skydive",
		Mode:      "drive",
		TTLMS:     10_000,
	}); err != nil {
		t.Fatalf("AcquireExternalForegroundLease: %v", err)
	}

	// Focused desktop input yields cleanly with COMPUTER_FOREGROUND_LEASE_HELD
	// (wrapping errNotSent) and clamped retry_after_ms.
	_, _, err := m.holdFocusedInput(t.Context())
	if !errors.Is(err, errNotSent) {
		t.Fatalf("holdFocusedInput err = %v, want wrapped errNotSent", err)
	}
	var leaseErr *ForegroundLeaseHeldError
	if !errors.As(err, &leaseErr) {
		t.Fatalf("holdFocusedInput err = %T (%v), want *ForegroundLeaseHeldError", err, err)
	}
	if leaseErr.ErrorCode() != "COMPUTER_FOREGROUND_LEASE_HELD" || leaseErr.HolderOwnerKind != "skydive" {
		t.Fatalf("unexpected leaseErr: %+v", leaseErr)
	}
	if leaseErr.RetryAfterMS < MinForegroundLeaseRetryMS || leaseErr.RetryAfterMS > MaxForegroundLeaseRetryMS {
		t.Fatalf("RetryAfterMS = %d outside [%d, %d]", leaseErr.RetryAfterMS, MinForegroundLeaseRetryMS, MaxForegroundLeaseRetryMS)
	}
	// Action journal must remain completely unblocked.
	if m.journal.blocked() {
		t.Fatal("external foreground lease rejection poisoned action journal")
	}

	// Headless / browser calls must continue concurrently without waiting.
	_, releaseBrowser, err := m.holdBrowserFocus(t.Context())
	if err != nil {
		t.Fatalf("holdBrowserFocus blocked by external foreground lease: %v", err)
	}
	releaseBrowser()

	// Releasing the external lease immediately restores focused desktop input.
	m.ReleaseExternalForegroundLease("live-skydive-session-1")
	_, releaseFocus, err := m.holdFocusedInput(t.Context())
	if err != nil {
		t.Fatalf("holdFocusedInput failed after external lease release: %v", err)
	}
	releaseFocus()

	// TOCTOU check: a focused desktop call queued behind a shared browser hold
	// must fail closed if an external foreground lease is acquired before
	// holdFocus unblocks.
	_, releaseSharedBrowser, err := m.holdBrowserFocus(t.Context())
	if err != nil {
		t.Fatalf("holdBrowserFocus: %v", err)
	}
	queuedErrCh := make(chan error, 1)
	go func() {
		_, rel, callErr := m.holdFocusedInput(t.Context())
		if rel != nil {
			rel()
		}
		queuedErrCh <- callErr
	}()
	// Wait until the goroutine is queued on focusGate (waiting > 0).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m.focus.mu.Lock()
		waiting := m.focus.waiting
		m.focus.mu.Unlock()
		if waiting > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := m.AcquireExternalForegroundLease(ExternalForegroundLeaseRequest{
		Action:    "acquire",
		HolderID:  "live-skydive-toctou",
		OwnerKind: "skydive",
		Mode:      "drive",
		TTLMS:     10_000,
	}); err != nil {
		t.Fatalf("AcquireExternalForegroundLease (TOCTOU): %v", err)
	}
	releaseSharedBrowser()
	select {
	case queuedErr := <-queuedErrCh:
		var held *ForegroundLeaseHeldError
		if !errors.As(queuedErr, &held) {
			t.Fatalf("queued holdFocusedInput err = %v, want *ForegroundLeaseHeldError", queuedErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queued holdFocusedInput")
	}
	m.ReleaseAllExternalForegroundLeases()
}

func TestExternalLeaseWaitUntilUnifiedMemoryFreeWakesOnReleaseAndCancel(t *testing.T) {
	lease := &externalForegroundLease{}

	// Discrete GPU / remote BYOK mode (DeferLocalUnifiedMemory=false) returns immediately.
	if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
		Action:                  "acquire",
		HolderID:                "skydive-remote",
		Mode:                    "drive",
		TTLMS:                   15_000,
		DeferLocalUnifiedMemory: false,
	}); err != nil {
		t.Fatalf("acquire remote: %v", err)
	}
	start := time.Now()
	if err := lease.WaitUntilUnifiedMemoryFree(t.Context(), 8*time.Second); err != nil {
		t.Fatalf("WaitUntilUnifiedMemoryFree remote err: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("remote discrete GPU mode waited %v, want immediate return", elapsed)
	}

	// Local unified memory mode wakes immediately when lease releases.
	if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
		Action:                  "renew",
		HolderID:                "skydive-remote",
		Mode:                    "drive",
		TTLMS:                   15_000,
		DeferLocalUnifiedMemory: true,
	}); err != nil {
		t.Fatalf("renew local unified: %v", err)
	}
	go func() {
		time.Sleep(35 * time.Millisecond)
		lease.Release("skydive-remote")
	}()
	start = time.Now()
	if err := lease.WaitUntilUnifiedMemoryFree(t.Context(), 8*time.Second); err != nil {
		t.Fatalf("WaitUntilUnifiedMemoryFree release err: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("did not wake promptly on lease release: %v", elapsed)
	}

	// Cancellation wakes immediately so daemon shutdown never stalls.
	if _, err := lease.AcquireOrRenew(ExternalForegroundLeaseRequest{
		Action:                  "acquire",
		HolderID:                "skydive-local",
		Mode:                    "drive",
		TTLMS:                   15_000,
		DeferLocalUnifiedMemory: true,
	}); err != nil {
		t.Fatalf("acquire local: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(25 * time.Millisecond)
		cancel()
	}()
	start = time.Now()
	if err := lease.WaitUntilUnifiedMemoryFree(ctx, 8*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitUntilUnifiedMemoryFree cancel err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("did not wake promptly on ctx cancel: %v", elapsed)
	}
}

func TestValidateHandoffPacketAndUIEscalationHints(t *testing.T) {
	valid := HandoffPacketV1{
		SchemaVersion:  HandoffPacketSchemaVersion,
		HandoffID:      "handoff-1",
		Direction:      "skydive_to_cua",
		Surface:        "web",
		ReasonCode:     "background_requested",
		Goal:           "Compare pricing tiers across the three docs pages",
		CompletedSteps: []string{"Opened docs index"},
		Target: &HandoffTarget{
			BundleID: "com.google.Chrome",
			URL:      "https://example.com/pricing",
		},
		VisualAnchor: &HandoffVisualAnchor{
			Summary:  "Line 1\nLine 2",
			FrameRef: "frame-abc123",
		},
		Priority:              "background",
		RequiresPhysicalLease: false,
	}
	if err := ValidateHandoffPacket(valid); err != nil {
		t.Fatalf("valid packet rejected: %v", err)
	}

	badCases := []struct {
		name   string
		mutate func(*HandoffPacketV1)
	}{
		{"bad_schema", func(p *HandoffPacketV1) { p.SchemaVersion = 2 }},
		{"bad_direction", func(p *HandoffPacketV1) { p.Direction = "sideways" }},
		{"bad_reason", func(p *HandoffPacketV1) { p.ReasonCode = "freeform" }},
		{"too_many_steps", func(p *HandoffPacketV1) { p.CompletedSteps = []string{"1", "2", "3", "4", "5", "6"} }},
		{"credentialed_url", func(p *HandoffPacketV1) { p.Target.URL = "https://user:pass@example.com" }},
		{"path_in_frame_ref", func(p *HandoffPacketV1) { p.VisualAnchor.FrameRef = "../etc/passwd" }},
		{"dotdot_frame_ref", func(p *HandoffPacketV1) { p.VisualAnchor.FrameRef = ".." }},
		{"dot_frame_ref", func(p *HandoffPacketV1) { p.VisualAnchor.FrameRef = "." }},
		{"windows_drive_frame_ref", func(p *HandoffPacketV1) { p.VisualAnchor.FrameRef = "C:secret.png" }},
		{"nul_frame_ref", func(p *HandoffPacketV1) { p.VisualAnchor.FrameRef = "abc\x00def" }},
		{"bundle_id_path_sep", func(p *HandoffPacketV1) { p.Target.BundleID = "../com.evil" }},
		{"negative_pid", func(p *HandoffPacketV1) { p.Target.PID = -1 }},
		{"padded_handoff_id", func(p *HandoffPacketV1) { p.HandoffID = strings.Repeat(" ", 130) + "id" }},
		{"too_many_summary_lines", func(p *HandoffPacketV1) { p.VisualAnchor.Summary = "a\nb\nc\nd" }},
		{"oversized_payload", func(p *HandoffPacketV1) {
			p.Goal = strings.Repeat("a", 590)
			p.CompletedSteps = []string{
				strings.Repeat("b", 195),
				strings.Repeat("c", 195),
				strings.Repeat("d", 195),
				strings.Repeat("e", 195),
				strings.Repeat("f", 195),
			}
			p.VisualAnchor.Summary = strings.Repeat("g", 1000)
		}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			copyPkt := valid
			targetCopy := *valid.Target
			anchorCopy := *valid.VisualAnchor
			copyPkt.Target = &targetCopy
			copyPkt.VisualAnchor = &anchorCopy
			tc.mutate(&copyPkt)
			if err := ValidateHandoffPacket(copyPkt); err == nil {
				encoded, _ := json.Marshal(copyPkt)
				t.Fatalf("%s unexpectedly accepted (%d bytes)", tc.name, len(encoded))
			}
		})
	}

	// Verify UI escalation classification and trusted log allowlist.
	leaseErr := &ForegroundLeaseHeldError{HolderOwnerKind: "skydive", RetryAfterMS: 900, RemainingMS: 900}
	if got := classifyUIEscalation(leaseErr, leaseErr.ErrorCode()); got != "use_different_tool" {
		t.Fatalf("classifyUIEscalation(COMPUTER_FOREGROUND_LEASE_HELD) = %q, want use_different_tool", got)
	}
	if got := trustedUILogErrorCode(leaseErr.ErrorCode()); got != "COMPUTER_FOREGROUND_LEASE_HELD" {
		t.Fatalf("trustedUILogErrorCode = %q, want COMPUTER_FOREGROUND_LEASE_HELD", got)
	}

	// Verify AX fallback hint capture and single-consume semantics.
	c := &cuaSession{}
	c.recordAXFallbackHint("tree_truncated", "com.bambulab.bambu-studio", 4242, 9001)
	u := &uiExecution{op: &operation{cua: c}}
	hint := u.resolveDriverEscalationHint("computer", errors.New("COMPUTER_TARGET_NOT_FOUND: missing"))
	if hint == nil || hint.ReasonCode != "tree_truncated" || hint.BundleID != "com.bambulab.bambu-studio" || hint.PID != 4242 || hint.WindowID != 9001 {
		t.Fatalf("resolveDriverEscalationHint(AX fallback) = %+v", hint)
	}
	if second := u.resolveDriverEscalationHint("computer", errors.New("COMPUTER_TARGET_NOT_FOUND: missing")); second != nil {
		t.Fatalf("expected AX fallback hint to be consumed once, got %+v", second)
	}
	leaseHint := u.resolveDriverEscalationHint("computer", leaseErr)
	if leaseHint == nil || leaseHint.ReasonCode != "foreground_lease_held" || leaseHint.RetryAfterMS != 900 || leaseHint.HolderOwnerKind != "skydive" {
		t.Fatalf("resolveDriverEscalationHint(leaseErr) = %+v", leaseHint)
	}
}

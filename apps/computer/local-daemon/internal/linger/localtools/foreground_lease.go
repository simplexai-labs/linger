package localtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultExternalForegroundLeaseTTL is the fallback TTL applied when a
	// caller acquires or renews an external foreground lease without ttl_ms.
	DefaultExternalForegroundLeaseTTL = 15 * time.Second
	// MaxExternalForegroundLeaseTTL bounds the duration an external foreground
	// lease can remain held without heartbeat renewal, preventing deadlocks if
	// the holding process crashes.
	MaxExternalForegroundLeaseTTL = 60 * time.Second
	// MinForegroundLeaseRetryMS is the lower bound on retry_after_ms returned
	// when a focused desktop action yields to an external foreground lease.
	MinForegroundLeaseRetryMS = int64(250)
	// MaxForegroundLeaseRetryMS caps retry_after_ms so callers back off cleanly
	// without tight spin loops or multi-minute stalls.
	MaxForegroundLeaseRetryMS = int64(1500)
)

// ErrExternalLeaseConflict reports an existing lease or unfinished local input.
var ErrExternalLeaseConflict = errors.New("desktop focus is already in use")

// ErrInvalidExternalLeaseMode reports that a caller attempted to acquire an
// exclusive physical desktop lease for a non-driving mode such as guide or
// dry-run.
var ErrInvalidExternalLeaseMode = errors.New("external foreground lease requires drive mode")

// ExternalForegroundLeaseRequest configures one acquire, renew, release, or
// release_all lease transition.
type ExternalForegroundLeaseRequest struct {
	Action                  string `json:"action"`
	HolderID                string `json:"holder_id,omitempty"`
	OwnerKind               string `json:"owner_kind,omitempty"`
	Mode                    string `json:"mode,omitempty"`
	TTLMS                   int64  `json:"ttl_ms,omitempty"`
	DeferLocalUnifiedMemory bool   `json:"defer_local_unified_memory,omitempty"`
}

// ExternalForegroundLeaseSnapshot is the immutable public status of the
// external physical desktop lease at one instant.
type ExternalForegroundLeaseSnapshot struct {
	Active                  bool      `json:"active"`
	HolderID                string    `json:"holder_id,omitempty"`
	OwnerKind               string    `json:"owner_kind,omitempty"`
	Mode                    string    `json:"mode,omitempty"`
	DeferLocalUnifiedMemory bool      `json:"defer_local_unified_memory,omitempty"`
	AcquiredAt              time.Time `json:"acquired_at,omitempty"`
	ExpiresAt               time.Time `json:"expires_at,omitempty"`
	RemainingMS             int64     `json:"remaining_ms,omitempty"`
}

// UIEscalationHint carries a structured, non-prose reason when a desktop UI
// action yielded to an external foreground lease or failed after a macOS
// background AX fallback.
type UIEscalationHint struct {
	ReasonCode      string `json:"reason_code"`
	BundleID        string `json:"bundle_id,omitempty"`
	PID             int    `json:"pid,omitempty"`
	WindowID        int64  `json:"window_id,omitempty"`
	RetryAfterMS    int64  `json:"retry_after_ms,omitempty"`
	HolderOwnerKind string `json:"holder_owner_kind,omitempty"`
}

// ForegroundLeaseHeldError reports that a focused desktop input was not sent
// because an external foreground driver (such as Skydive in drive mode)
// currently owns the physical mouse/keyboard lease.
type ForegroundLeaseHeldError struct {
	HolderOwnerKind string
	RetryAfterMS    int64
	RemainingMS     int64
}

// Error formats the coded error string with structured retry guidance.
func (e *ForegroundLeaseHeldError) Error() string {
	owner := strings.TrimSpace(e.HolderOwnerKind)
	if owner == "" {
		owner = "foreground_driver"
	}
	return fmt.Sprintf(
		"COMPUTER_FOREGROUND_LEASE_HELD: physical desktop input deferred because %s holds the foreground lease; back off for at least %dms or use a non-focus background channel (headless browser, background AX, or shell)",
		owner,
		clampForegroundLeaseRetryMS(e.RetryAfterMS),
	)
}

// ErrorCode returns the stable structured UPPER_SNAKE error code.
func (e *ForegroundLeaseHeldError) ErrorCode() string {
	return "COMPUTER_FOREGROUND_LEASE_HELD"
}

// Unwrap marks the error as errNotSent so the action journal is never poisoned.
func (e *ForegroundLeaseHeldError) Unwrap() error {
	return errNotSent
}

type escalationHintError struct {
	err  error
	hint *UIEscalationHint
}

func (e *escalationHintError) Error() string { return e.err.Error() }
func (e *escalationHintError) Unwrap() error { return e.err }

func withEscalationHint(err error, hint *UIEscalationHint) error {
	if err == nil || hint == nil {
		return err
	}
	return &escalationHintError{err: err, hint: hint}
}

func escalationHintFromError(err error) *UIEscalationHint {
	if err == nil {
		return nil
	}
	var leaseErr *ForegroundLeaseHeldError
	if errors.As(err, &leaseErr) {
		return &UIEscalationHint{
			ReasonCode:      "foreground_lease_held",
			RetryAfterMS:    clampForegroundLeaseRetryMS(leaseErr.RetryAfterMS),
			HolderOwnerKind: strings.TrimSpace(leaseErr.HolderOwnerKind),
		}
	}
	var hintErr *escalationHintError
	if errors.As(err, &hintErr) {
		return parseValidatedEscalationHint(hintErr.hint)
	}
	return nil
}

func parseValidatedEscalationHint(hint *UIEscalationHint) *UIEscalationHint {
	if hint == nil {
		return nil
	}
	reason := strings.TrimSpace(hint.ReasonCode)
	switch reason {
	case "foreground_lease_held", "ax_ineligible", "tree_truncated":
	default:
		return nil
	}
	out := &UIEscalationHint{
		ReasonCode:      reason,
		BundleID:        strings.TrimSpace(hint.BundleID),
		PID:             hint.PID,
		WindowID:        hint.WindowID,
		HolderOwnerKind: strings.TrimSpace(hint.HolderOwnerKind),
	}
	if len(out.BundleID) > 128 {
		out.BundleID = out.BundleID[:128]
	}
	if len(out.HolderOwnerKind) > 64 {
		out.HolderOwnerKind = out.HolderOwnerKind[:64]
	}
	if out.PID < 0 {
		out.PID = 0
	}
	if out.WindowID < 0 {
		out.WindowID = 0
	}
	if reason == "foreground_lease_held" || hint.RetryAfterMS > 0 {
		out.RetryAfterMS = clampForegroundLeaseRetryMS(hint.RetryAfterMS)
	}
	return out
}

func attachEscalationHintToMCPResult(raw json.RawMessage, hint *UIEscalationHint) json.RawMessage {
	validated := parseValidatedEscalationHint(hint)
	if len(raw) == 0 || validated == nil {
		return raw
	}
	var envelope map[string]any
	if json.Unmarshal(raw, &envelope) != nil || envelope == nil {
		return raw
	}
	if isErr, _ := envelope["isError"].(bool); !isErr {
		return raw
	}
	structured, ok := envelope["structuredContent"].(map[string]any)
	if !ok || structured == nil {
		structured = map[string]any{}
	}
	if _, exists := structured["escalation_hint"]; exists {
		return raw
	}
	structured["escalation_hint"] = validated
	if validated.RetryAfterMS > 0 {
		structured["retry_after_ms"] = validated.RetryAfterMS
	}
	envelope["structuredContent"] = structured
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return raw
	}
	return encoded
}

func clampForegroundLeaseRetryMS(remainingMS int64) int64 {
	if remainingMS <= MinForegroundLeaseRetryMS {
		return MinForegroundLeaseRetryMS
	}
	if remainingMS > MaxForegroundLeaseRetryMS {
		return MaxForegroundLeaseRetryMS
	}
	return remainingMS
}

// externalForegroundLease tracks at most one TTL-bounded external foreground
// desktop holder (for example, Skydive drive mode). Its mutex is a strict leaf
// lock: it never invokes external callbacks and is always unlocked before
// blocking in Wait methods.
type externalForegroundLease struct {
	mu                      sync.Mutex
	holderID                string
	ownerKind               string
	mode                    string
	deferLocalUnifiedMemory bool
	acquiredAt              time.Time
	expiresAt               time.Time
	changed                 chan struct{}
	now                     func() time.Time
}

func (l *externalForegroundLease) nowTime() time.Time {
	if l != nil && l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *externalForegroundLease) wakeLocked() {
	if l.changed != nil {
		close(l.changed)
		l.changed = nil
	}
}

func (l *externalForegroundLease) clearExpiredLocked(now time.Time) {
	if l.holderID != "" && !now.Before(l.expiresAt) {
		l.holderID = ""
		l.ownerKind = ""
		l.mode = ""
		l.deferLocalUnifiedMemory = false
		l.acquiredAt = time.Time{}
		l.expiresAt = time.Time{}
		l.wakeLocked()
	}
}

func (l *externalForegroundLease) snapshotLocked(now time.Time) ExternalForegroundLeaseSnapshot {
	l.clearExpiredLocked(now)
	if l.holderID == "" {
		return ExternalForegroundLeaseSnapshot{}
	}
	rem := l.expiresAt.Sub(now).Milliseconds()
	if rem < 0 {
		rem = 0
	}
	return ExternalForegroundLeaseSnapshot{
		Active:                  true,
		HolderID:                l.holderID,
		OwnerKind:               l.ownerKind,
		Mode:                    l.mode,
		DeferLocalUnifiedMemory: l.deferLocalUnifiedMemory,
		AcquiredAt:              l.acquiredAt,
		ExpiresAt:               l.expiresAt,
		RemainingMS:             rem,
	}
}

// Snapshot returns the current external foreground lease status without
// blocking. Expired leases are cleared automatically.
func (l *externalForegroundLease) Snapshot() ExternalForegroundLeaseSnapshot {
	if l == nil {
		return ExternalForegroundLeaseSnapshot{}
	}
	now := l.nowTime()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.snapshotLocked(now)
}

// AcquireOrRenew takes or extends the external foreground desktop lease for
// req.HolderID. Only drive mode may hold an exclusive physical desktop lease;
// another non-expired holder receives ErrExternalLeaseConflict.
func (l *externalForegroundLease) AcquireOrRenew(req ExternalForegroundLeaseRequest) (ExternalForegroundLeaseSnapshot, error) {
	if l == nil {
		return ExternalForegroundLeaseSnapshot{}, errors.New("external foreground lease is unavailable")
	}
	holderID := strings.TrimSpace(req.HolderID)
	if holderID == "" || len(holderID) > 128 {
		return ExternalForegroundLeaseSnapshot{}, errors.New("holder_id must be 1 to 128 characters")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "drive"
	}
	if mode != "drive" {
		return ExternalForegroundLeaseSnapshot{}, ErrInvalidExternalLeaseMode
	}
	ownerKind := strings.TrimSpace(req.OwnerKind)
	if ownerKind == "" {
		ownerKind = "skydive"
	}
	if len(ownerKind) > 64 {
		return ExternalForegroundLeaseSnapshot{}, errors.New("owner_kind must be at most 64 characters")
	}
	maxTTLMS := int64(MaxExternalForegroundLeaseTTL / time.Millisecond)
	ttl := DefaultExternalForegroundLeaseTTL
	if req.TTLMS > 0 {
		ttlMS := req.TTLMS
		if ttlMS > maxTTLMS {
			ttlMS = maxTTLMS
		}
		ttl = time.Duration(ttlMS) * time.Millisecond
	}
	now := l.nowTime()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.clearExpiredLocked(now)
	if l.holderID != "" && l.holderID != holderID {
		return l.snapshotLocked(now), ErrExternalLeaseConflict
	}
	if l.holderID == "" {
		l.acquiredAt = now
	}
	l.holderID = holderID
	l.ownerKind = ownerKind
	l.mode = mode
	l.deferLocalUnifiedMemory = req.DeferLocalUnifiedMemory
	l.expiresAt = now.Add(ttl)
	l.wakeLocked()
	return l.snapshotLocked(now), nil
}

// Release frees the lease only when held by the non-empty holderID and wakes
// all waiters immediately. Call ReleaseAll to clear any active holder.
func (l *externalForegroundLease) Release(holderID string) ExternalForegroundLeaseSnapshot {
	if l == nil {
		return ExternalForegroundLeaseSnapshot{}
	}
	holderID = strings.TrimSpace(holderID)
	now := l.nowTime()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.clearExpiredLocked(now)
	if holderID != "" && l.holderID == holderID {
		l.holderID = ""
		l.ownerKind = ""
		l.mode = ""
		l.deferLocalUnifiedMemory = false
		l.acquiredAt = time.Time{}
		l.expiresAt = time.Time{}
		l.wakeLocked()
	}
	return l.snapshotLocked(now)
}

// ReleaseAll unconditionally clears any active external foreground lease.
func (l *externalForegroundLease) ReleaseAll() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holderID != "" {
		l.holderID = ""
		l.ownerKind = ""
		l.mode = ""
		l.deferLocalUnifiedMemory = false
		l.acquiredAt = time.Time{}
		l.expiresAt = time.Time{}
		l.wakeLocked()
	}
}

// WaitUntilUnifiedMemoryFree waits lock-free until either no active lease
// requests local unified-memory deferral, the lease expires, maxWait elapses,
// or ctx cancels. It returns ctx.Err() on cancellation and nil otherwise.
func (l *externalForegroundLease) WaitUntilUnifiedMemoryFree(ctx context.Context, maxWait time.Duration) error {
	if l == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if maxWait <= 0 {
		return nil
	}
	deadline := l.nowTime().Add(maxWait)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := l.nowTime()
		l.mu.Lock()
		snap := l.snapshotLocked(now)
		if !snap.Active || !snap.DeferLocalUnifiedMemory {
			l.mu.Unlock()
			return nil
		}
		if !now.Before(deadline) {
			l.mu.Unlock()
			return nil
		}
		if l.changed == nil {
			l.changed = make(chan struct{})
		}
		changed := l.changed
		waitDur := snap.ExpiresAt.Sub(now)
		if remBudget := deadline.Sub(now); remBudget < waitDur {
			waitDur = remBudget
		}
		l.mu.Unlock()

		if waitDur <= 0 {
			return nil
		}
		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// AcquireExternalForegroundLease acquires or renews the external foreground
// physical desktop lease on the Manager.
func (m *Manager) AcquireExternalForegroundLease(req ExternalForegroundLeaseRequest) (ExternalForegroundLeaseSnapshot, error) {
	if m == nil {
		return ExternalForegroundLeaseSnapshot{}, errors.New("external foreground lease is unavailable")
	}
	// Never queue behind a tool on the Desktop stdin reader. A delayed grant
	// could arrive after the caller timed out and block a subsequent stop.
	// Both shared browser paths can open a window or change the clipboard.
	m.focus.mu.Lock()
	defer m.focus.mu.Unlock()
	if m.focus.writer || m.focus.readers != 0 {
		return ExternalForegroundLeaseSnapshot{}, ErrExternalLeaseConflict
	}
	if (m.journal != nil && m.journal.blocksFocus()) || m.browserActionUnknown() != "" {
		return ExternalForegroundLeaseSnapshot{}, ErrExternalLeaseConflict
	}
	return m.externalLease.AcquireOrRenew(req)
}

// ReleaseExternalForegroundLease releases the external foreground lease held by
// the non-empty holderID. Use ReleaseAllExternalForegroundLeases to clear any
// active holder unconditionally.
func (m *Manager) ReleaseExternalForegroundLease(holderID string) ExternalForegroundLeaseSnapshot {
	if m == nil {
		return ExternalForegroundLeaseSnapshot{}
	}
	return m.externalLease.Release(holderID)
}

// ReleaseAllExternalForegroundLeases unconditionally clears any external
// foreground lease held on the Manager.
func (m *Manager) ReleaseAllExternalForegroundLeases() {
	if m == nil {
		return
	}
	m.externalLease.ReleaseAll()
}

// ExternalForegroundLeaseStatus returns the current external foreground lease
// status snapshot.
func (m *Manager) ExternalForegroundLeaseStatus() ExternalForegroundLeaseSnapshot {
	if m == nil {
		return ExternalForegroundLeaseSnapshot{}
	}
	return m.externalLease.Snapshot()
}

// WaitForLocalUnifiedMemoryWindow waits lock-free for up to maxWait while an
// external foreground lease marks local unified memory busy.
func (m *Manager) WaitForLocalUnifiedMemoryWindow(ctx context.Context, maxWait time.Duration) error {
	if m == nil {
		return nil
	}
	return m.externalLease.WaitUntilUnifiedMemoryFree(ctx, maxWait)
}

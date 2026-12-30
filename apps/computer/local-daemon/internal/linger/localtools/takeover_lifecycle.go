package localtools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"
)

func (b *takeoverBridge) appendEndedToSnapshotLocked(snap *takeoverLifecycleSnapshot, previousSeq uint64, hasPrev bool) {
	if len(b.ended) == 0 {
		return
	}
	latest := b.ended[len(b.ended)-1]
	snap.Ended = &latest
	includeAll := !hasPrev || previousSeq > b.lifecycleSeq
	for _, ev := range b.ended {
		if includeAll || ev.Sequence > previousSeq {
			snap.EndedEvents = append(snap.EndedEvents, ev)
		}
	}
}

func (b *takeoverBridge) lifecycleSnapshot(previousSeq uint64, hasPrev bool) takeoverLifecycleSnapshot {
	b.mu.Lock()
	h := b.current
	now := time.Now()
	if h != nil && h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
	} else if h != nil && h.isInactiveLocked(now) {
		b.mu.Unlock()
		if h.opMu.TryLock() {
			b.releaseInactiveWithOpLock(h)
			h.opMu.Unlock()
		}
		b.mu.Lock()
		now = time.Now()
	}
	defer b.mu.Unlock()
	snap := takeoverLifecycleSnapshot{Sequence: b.lifecycleSeq}
	h = b.current
	if h == nil {
		b.appendEndedToSnapshotLocked(&snap, previousSeq, hasPrev)
		return snap
	}
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		snap.Sequence = b.lifecycleSeq
		b.appendEndedToSnapshotLocked(&snap, previousSeq, hasPrev)
		return snap
	}
	b.appendEndedToSnapshotLocked(&snap, previousSeq, hasPrev)
	if h.status != "pending" && h.status != "controlled" {
		return snap
	}
	source := h.effectiveSource()
	sessionID := h.sessionID
	if sessionID == "" {
		sessionID = "vp_" + h.id
	}
	appName := h.appName
	if appName == "" {
		if source == liveViewportSourceDesktopWindow {
			appName = "Desktop"
		} else {
			appName = "Google Chrome"
		}
	}
	bundleID := h.bundleID
	if bundleID == "" && source != liveViewportSourceDesktopWindow {
		bundleID = "com.google.Chrome"
	}
	snap.Active = &takeoverLifecycleActive{
		ID:                    h.id,
		RunID:                 h.run.RunID,
		Origin:                h.origin,
		Kind:                  h.kind,
		Source:                source,
		AppName:               appName,
		BundleID:              bundleID,
		SessionID:             sessionID,
		ExpiresAt:             h.expires.UTC(),
		Status:                h.status,
		CanTakeover:           h.allowsInteractiveControl(),
		HasCover:              len(h.coverJPEG) > 0,
		OriginatedFromObserve: h.originatedFromObserve,
	}
	return snap
}

func (b *takeoverBridge) waitLifecycle(ctx context.Context, previousSeq uint64, hasPrev bool) {
	b.mu.Lock()
	if !hasPrev || b.lifecycleSeq != previousSeq {
		b.mu.Unlock()
		return
	}
	if b.lifecycleCh == nil {
		b.lifecycleCh = make(chan struct{})
	}
	ch := b.lifecycleCh
	b.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-ch:
	case <-time.After(time.Minute):
	}
}

func (b *takeoverBridge) serveTakeoverCover(w http.ResponseWriter, r *http.Request) {
	var req takeoverCoverRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil ||
		req.PhoneID == "" || req.SessionID == "" || req.RoomID == "" || req.ID == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	h := b.current
	if h == nil || h.id != req.ID {
		b.mu.Unlock()
		w.WriteHeader(http.StatusGone)
		return
	}
	now := time.Now()
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		b.mu.Unlock()
		w.WriteHeader(http.StatusGone)
		return
	}
	if h.status != "pending" && h.status != "controlled" {
		b.mu.Unlock()
		w.WriteHeader(http.StatusGone)
		return
	}
	authorized := false
	for _, run := range req.Runs {
		if normalizeRunKey(run) == h.run {
			authorized = true
			break
		}
	}
	if !authorized {
		b.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if len(h.coverJPEG) == 0 || h.coverWidth < 1 || h.coverHeight < 1 {
		b.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		return
	}
	cover := h.coverJPEG
	width := h.coverWidth
	height := h.coverHeight
	etag := h.coverETag
	b.mu.Unlock()

	if etag != "" && etagMatches(req.IfNoneMatch, etag) {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("X-Frame-Width", strconv.Itoa(width))
	w.Header().Set("X-Frame-Height", strconv.Itoa(height))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(cover)
}

func writeTakeoverDecisionGone(w http.ResponseWriter, status string, stoppedByUser bool) {
	if status == "" {
		status = "expired"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusGone)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":        status,
		"stoppedByUser": stoppedByUser,
	})
}

func (b *takeoverBridge) serveDecisionSettle(w http.ResponseWriter, r *http.Request) {
	var req takeoverDecisionSettleRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req) != nil ||
		req.ID == "" || req.RunID == "" || (req.Action != "return" && req.Action != "cancel") {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	if ev, ok := b.findEndedLocked(req.ID); ok && (req.RunID == "" || ev.RunID == req.RunID) {
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, ev.Status, ev.StoppedByUser)
		return
	}
	h := b.current
	if h == nil || h.id != req.ID || h.run.RunID != req.RunID || (h.allowsInteractiveControl() && h.page == nil) {
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, "expired", false)
		return
	}
	b.mu.Unlock()

	h.opMu.Lock()
	defer h.opMu.Unlock()

	b.releaseInactiveWithOpLock(h)

	b.mu.Lock()
	now := time.Now()
	if ev, ok := b.findEndedLocked(req.ID); ok && (req.RunID == "" || ev.RunID == req.RunID) {
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, ev.Status, ev.StoppedByUser)
		return
	}
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, "expired", false)
		return
	}
	if h.status == "controlled" {
		b.mu.Unlock()
		w.WriteHeader(http.StatusConflict)
		return
	}
	if h.status != "pending" {
		status := h.status
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, status, false)
		return
	}
	if req.Action != "return" {
		b.finishHandoffLocked(h, "cancelled", false)
		status := h.status
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
		return
	}
	page := h.page
	validateFn := h.validateFn
	interactive := h.allowsInteractiveControl()
	baseCtx := h.workBase()
	deadline := now.Add(8 * time.Second)
	if h.expires.Before(deadline) {
		deadline = h.expires
	}
	b.mu.Unlock()

	work, cancel := context.WithDeadline(baseCtx, deadline)
	var validateErr error
	if page != nil {
		validateErr = page.validate(work)
	} else if validateFn != nil {
		validateErr = validateFn(work)
	} else if interactive {
		validateErr = errTakeoverPageLost
	}
	cancel()

	b.mu.Lock()
	if ev, ok := b.findEndedLocked(req.ID); ok && (req.RunID == "" || ev.RunID == req.RunID) {
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, ev.Status, ev.StoppedByUser)
		return
	}
	if h.status == "controlled" {
		b.mu.Unlock()
		w.WriteHeader(http.StatusConflict)
		return
	}
	if h.status != "pending" {
		status := h.status
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, status, false)
		return
	}
	if h.ctx != nil && (h.ctx.Err() != nil || !time.Now().Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, "expired", false)
		return
	}
	if validateErr != nil {
		if berr, ok := asTakeoverBridgeErr(validateErr); ok && berr.HTTPStatus == http.StatusConflict {
			b.mu.Unlock()
			writeTakeoverBridgeResponse(w, http.StatusConflict, berr)
			return
		}
		if errors.Is(validateErr, errTakeoverStale) {
			b.mu.Unlock()
			writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting"))
			return
		}
		b.finishHandoffLocked(h, "lost", false)
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, "lost", false)
		return
	}
	b.finishHandoffLocked(h, "returned", false)
	status := h.status
	b.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
}

func (b *takeoverBridge) serveDecisionStatus(w http.ResponseWriter, r *http.Request) {
	var req takeoverDecisionStatusRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req) != nil || req.ID == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	// Check immutable ended history before inspecting b.current so a completed
	// or user-stopped takeover that remains in b.current never gets reported as
	// expired (or loses stoppedByUser) once its original deadline passes.
	if ev, ok := b.findEndedLocked(req.ID); ok && (req.RunID == "" || ev.RunID == req.RunID) {
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, ev.Status, ev.StoppedByUser)
		return
	}
	h := b.current
	if h == nil || h.id != req.ID || (req.RunID != "" && h.run.RunID != req.RunID) {
		b.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		return
	}
	now := time.Now()
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		b.mu.Unlock()
		writeTakeoverDecisionGone(w, "expired", false)
		return
	}
	needRelease := h.isInactiveLocked(now)
	needValidate := h.status == "pending" && !h.allowsInteractiveControl() && h.validateFn != nil
	if !needRelease && !needValidate {
		if h.status != "pending" && h.status != "controlled" {
			status := h.status
			b.mu.Unlock()
			writeTakeoverDecisionGone(w, status, false)
			return
		}
		status := h.status
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"active": true, "status": status})
		return
	}
	validateFn := h.validateFn
	baseCtx := h.workBase()
	expires := h.expires
	beforeLock := b.testBeforeOpLock
	b.mu.Unlock()
	if beforeLock != nil {
		beforeLock()
	}

	h.opMu.Lock()
	defer h.opMu.Unlock()
	if needRelease {
		b.releaseInactiveWithOpLock(h)
	}
	var validateErr error
	if needValidate && validateFn != nil {
		valCtx, valCancel := context.WithDeadline(baseCtx, expires)
		validateErr = validateFn(valCtx)
		valCancel()
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	now = time.Now()
	if ev, ok := b.findEndedLocked(req.ID); ok && (req.RunID == "" || ev.RunID == req.RunID) {
		writeTakeoverDecisionGone(w, ev.Status, ev.StoppedByUser)
		return
	}
	if h.status != "pending" && h.status != "controlled" {
		writeTakeoverDecisionGone(w, h.status, false)
		return
	}
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		writeTakeoverDecisionGone(w, "expired", false)
		return
	}
	if needValidate && h.status == "pending" && validateErr != nil {
		b.finishHandoffLocked(h, "lost", false)
		writeTakeoverDecisionGone(w, "lost", false)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"active": true, "status": h.status})
}

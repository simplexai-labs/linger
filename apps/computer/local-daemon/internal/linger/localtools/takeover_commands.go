package localtools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/http"
	"time"
)

// applyWithOpLock executes a mutating or frame-capture takeover command while
// holding h.opMu and NEVER holding b.mu across blocking CDP or browser I/O.
func (b *takeoverBridge) applyWithOpLock(ctx context.Context, h *handoff, r takeoverRequest) (any, int) {
	b.releaseInactiveWithOpLock(h)

	c := r.Command
	b.mu.Lock()
	now := time.Now()
	expiredCleanup := false
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		expiredCleanup = true
	}
	if r.ID != h.id || (h.allowsInteractiveControl() && h.page == nil) {
		b.mu.Unlock()
		if expiredCleanup {
			b.runHandoffCleanup(h)
		}
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
	}
	if ctx.Err() != nil {
		b.mu.Unlock()
		return nil, 409
	}
	// Once dispatched, finish against the original tab even if the phone
	// switches routes. A lost HTTP receipt must never cause a replay.
	deadline := now.Add(8 * time.Second)
	if h.expires.Before(deadline) {
		deadline = h.expires
	}
	baseCtx := h.workBase()
	work, cancel := context.WithDeadline(baseCtx, deadline)
	defer cancel()

	if c.Action == "claim" {
		return b.applyClaimLocked(work, h, r, now)
	}
	if (c.Action == "return" || c.Action == "cancel") && c.Lease == "" {
		return b.applyPendingSettleLocked(work, h, c.Action)
	}
	if h.status != "controlled" || r.PhoneID != h.phone || r.SessionID != h.session || c.Lease != h.lease {
		b.mu.Unlock()
		return nil, 403
	}
	h.last = now
	lease := h.lease
	page := h.page

	switch c.Action {
	case "release", "return", "cancel":
		return b.applySessionEndLocked(work, h, page, lease, c.Action)
	case "refocus":
		return b.applyRefocusLocked(work, h, page, lease, now, r.includeDesktopFields)
	case "frame":
		return b.applyFrameLocked(work, h, page, lease, r.includeDesktopFields)
	default:
		return b.applyInputLocked(work, h, page, lease, c, now)
	}
}

// handlePageErrLocked maps page errors into structured 409A / 409B / 410
// outcomes while respecting persistent-card vs observe-upgrade lifecycles.
// Caller holds b.mu; returns needsCleanup=true if b.runHandoffCleanup must be
// invoked after releasing b.mu.
func (b *takeoverBridge) handlePageErrLocked(h *handoff, err error) (any, int, bool, bool) {
	if berr, ok := asTakeoverBridgeErr(err); ok {
		if berr.HTTPStatus == http.StatusConflict {
			if berr.ReleaseToPending {
				if h.originatedFromObserve {
					b.finishHandoffLocked(h, "released", false)
					return berr, http.StatusConflict, true, true
				}
				h.clear()
				h.status = "pending"
				b.notifyPending()
				b.notifyLifecycleLocked()
				return berr, http.StatusConflict, false, true
			}
			return berr, http.StatusConflict, false, false
		}
		if berr.HTTPStatus == http.StatusGone {
			b.finishHandoffLocked(h, "lost", false)
			return berr, http.StatusGone, true, false
		}
	}
	if errors.Is(err, errTakeoverStale) {
		return newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting"), http.StatusConflict, false, false
	}
	b.finishHandoffLocked(h, "lost", false)
	return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), http.StatusGone, true, false
}

func restoreTakeoverPhoneViewport(page handoffPage) {
	if p, ok := page.(phoneViewport); ok {
		rCtx, rCancel := context.WithTimeout(context.Background(), time.Second)
		_ = p.restoreViewport(rCtx)
		rCancel()
	}
}

func (b *takeoverBridge) applyClaimLocked(work context.Context, h *handoff, r takeoverRequest, now time.Time) (any, int) {
	if !h.allowsInteractiveControl() {
		b.mu.Unlock()
		return nil, 409
	}
	if h.status == "controlled" && (r.PhoneID != h.phone || r.SessionID != h.session) {
		b.mu.Unlock()
		return newTakeoverConflictErr("TAKEOVER_BUSY", "Another takeover session is already active"), 409
	}
	acquiredDesktop := false
	if !h.hasDesktop && h.desktop != nil {
		select {
		case h.desktop <- struct{}{}:
			h.hasDesktop = true
			acquiredDesktop = true
		default:
			b.mu.Unlock()
			return newTakeoverConflictErr("TAKEOVER_BUSY", "Another takeover session is already active"), 409
		}
	}
	page := h.page
	wasControlled := h.status == "controlled"
	forceForeground := r.Command.ForceForeground
	b.mu.Unlock()

	var resized bool
	var err error
	if cp, ok := page.(claimablePage); ok {
		err = cp.claim(work, forceForeground)
	} else {
		err = page.validate(work)
		if err == nil {
			if p, ok := page.(phoneViewport); ok && !wasControlled {
				if err = p.setPhoneViewport(work); err == nil {
					resized = true
				}
			}
		}
	}

	b.mu.Lock()
	if h.status != "pending" && h.status != "controlled" {
		b.mu.Unlock()
		if resized {
			restoreTakeoverPhoneViewport(page)
		}
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
	}
	if err != nil {
		if berr, ok := asTakeoverBridgeErr(err); ok && berr.HTTPStatus == http.StatusConflict {
			if berr.ReleaseToPending {
				if h.originatedFromObserve {
					b.finishHandoffLocked(h, "released", false)
					b.mu.Unlock()
					b.runHandoffCleanup(h)
					return berr, 409
				}
				h.clear()
				h.status = "pending"
				b.notifyPending()
				b.notifyLifecycleLocked()
				b.mu.Unlock()
				return berr, 409
			}
			if acquiredDesktop && !wasControlled && h.hasDesktop {
				<-h.desktop
				h.hasDesktop = false
			}
			b.mu.Unlock()
			return berr, 409
		}
		if errors.Is(err, errTakeoverStale) {
			if acquiredDesktop && !wasControlled && h.hasDesktop {
				<-h.desktop
				h.hasDesktop = false
			}
			b.mu.Unlock()
			return newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting"), 409
		}
		b.finishHandoffLocked(h, "lost", false)
		b.mu.Unlock()
		b.runHandoffCleanup(h)
		if berr, ok := asTakeoverBridgeErr(err); ok && berr.HTTPStatus == http.StatusGone {
			return berr, 410
		}
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
	}
	h.lastInput = now
	h.phone, h.session, h.lease, h.last, h.status, h.ready, h.keyReady = r.PhoneID, r.SessionID, rand.Text(), now, "controlled", false, false
	lease := h.lease
	b.mu.Unlock()
	return map[string]string{"lease": lease}, 200
}

// applyPendingSettleLocked handles lease-less return or cancel from the inline
// chat card without claiming or resizing the desktop tab.
func (b *takeoverBridge) applyPendingSettleLocked(work context.Context, h *handoff, action string) (any, int) {
	if h.status == "controlled" {
		b.mu.Unlock()
		return nil, 409
	}
	if h.status != "pending" {
		b.mu.Unlock()
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
	}
	if action == "cancel" {
		b.finishHandoffLocked(h, "cancelled", false)
		b.mu.Unlock()
		b.runHandoffCleanup(h)
		return struct{}{}, 200
	}
	page := h.page
	validateFn := h.validateFn
	interactive := h.allowsInteractiveControl()
	b.mu.Unlock()

	var err error
	if page != nil {
		err = page.validate(work)
	} else if validateFn != nil {
		err = validateFn(work)
	} else if interactive {
		err = errTakeoverPageLost
	}

	b.mu.Lock()
	if h.status == "controlled" {
		b.mu.Unlock()
		return nil, 409
	}
	if h.status != "pending" {
		b.mu.Unlock()
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
	}
	if err != nil {
		if berr, ok := asTakeoverBridgeErr(err); ok && berr.HTTPStatus == http.StatusConflict {
			b.mu.Unlock()
			return berr, 409
		}
		if errors.Is(err, errTakeoverStale) {
			b.mu.Unlock()
			return newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting"), 409
		}
		b.finishHandoffLocked(h, "lost", false)
		b.mu.Unlock()
		b.runHandoffCleanup(h)
		if berr, ok := asTakeoverBridgeErr(err); ok && berr.HTTPStatus == http.StatusGone {
			return berr, 410
		}
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
	}
	b.finishHandoffLocked(h, "returned", false)
	b.mu.Unlock()
	b.runHandoffCleanup(h)
	return struct{}{}, 200
}

func (b *takeoverBridge) applySessionEndLocked(work context.Context, h *handoff, page handoffPage, lease, action string) (any, int) {
	b.mu.Unlock()
	var err error
	if p, ok := page.(phoneViewport); ok {
		err = p.restoreViewport(work)
	}
	if err == nil && action == "return" {
		err = page.validate(work)
	}

	b.mu.Lock()
	if h.status != "controlled" || h.lease != lease {
		b.mu.Unlock()
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
	}
	if err != nil {
		res, code, needsCleanup, _ := b.handlePageErrLocked(h, err)
		b.mu.Unlock()
		if needsCleanup {
			b.runHandoffCleanup(h)
		}
		return res, code
	}
	needsCleanup := false
	switch action {
	case "release":
		if h.originatedFromObserve {
			b.finishHandoffLocked(h, "released", false)
			needsCleanup = true
		} else {
			h.clear()
			h.status = "pending"
			b.notifyPending()
			b.notifyLifecycleLocked()
		}
	case "return":
		b.finishHandoffLocked(h, "returned", false)
		needsCleanup = true
	case "cancel":
		b.finishHandoffLocked(h, "cancelled", false)
		needsCleanup = true
	}
	b.mu.Unlock()
	if needsCleanup {
		b.runHandoffCleanup(h)
	}
	return struct{}{}, 200
}

func (b *takeoverBridge) applyRefocusLocked(work context.Context, h *handoff, page handoffPage, lease string, now time.Time, includeDesktopFields bool) (any, int) {
	h.lastInput = now
	h.ready = false
	h.keyReady = false
	b.mu.Unlock()

	var blocked string
	var err error
	if rp, ok := page.(refocusablePage); ok {
		blocked, err = rp.refocus(work)
	}

	b.mu.Lock()
	if h.status != "controlled" || h.lease != lease {
		b.mu.Unlock()
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
	}
	if err != nil {
		res, code, needsCleanup, _ := b.handlePageErrLocked(h, err)
		b.mu.Unlock()
		if needsCleanup {
			b.runHandoffCleanup(h)
		}
		return res, code
	}
	h.inputBlocked = blocked
	b.mu.Unlock()
	if !includeDesktopFields {
		blocked = ""
	}
	return takeoverInputResult{InputBlocked: blocked}, 200
}

func (b *takeoverBridge) applyFrameLocked(work context.Context, h *handoff, page handoffPage, lease string, includeDesktopFields bool) (any, int) {
	wasReady := h.ready
	b.mu.Unlock()

	frame, err := page.frame(work)

	b.mu.Lock()
	if h.status != "controlled" || h.lease != lease {
		b.mu.Unlock()
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
	}
	if err != nil {
		h.ready = false
		h.keyReady = false
		res, code, needsCleanup, needRestore := b.handlePageErrLocked(h, err)
		b.mu.Unlock()
		if needRestore {
			restoreTakeoverPhoneViewport(page)
		}
		if needsCleanup {
			b.runHandoffCleanup(h)
		}
		return res, code
	}
	sum := sha256.Sum256(frame.Image)
	if !wasReady || sum != h.digest || frame.Focus != h.focus || frame.InputBlocked != h.inputBlocked {
		h.version++
		h.digest, h.focus, h.inputBlocked = sum, frame.Focus, frame.InputBlocked
	}
	h.ready = true
	h.keyReady = false
	frame.Version = h.version
	b.mu.Unlock()
	if !includeDesktopFields {
		frame.InputBlocked = ""
	}
	return frame, 200
}

func (b *takeoverBridge) applyInputLocked(work context.Context, h *handoff, page handoffPage, lease string, c *takeoverCommand, now time.Time) (any, int) {
	var x, y, tx, ty float64
	keyInput := false
	switch c.Action {
	case "scroll", "drag", "tap":
		if !h.ready || c.Version != h.version {
			b.mu.Unlock()
			return newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting"), 409
		}
		if c.X == nil || c.Y == nil {
			b.mu.Unlock()
			return nil, 400
		}
		x, y = *c.X, *c.Y
		if c.Action != "tap" {
			if c.ToX == nil || c.ToY == nil {
				b.mu.Unlock()
				return nil, 400
			}
			tx, ty = *c.ToX, *c.ToY
		}
	case "enter", "backspace", "escape":
		if (!h.ready && !h.keyReady) || c.Version != h.version {
			b.mu.Unlock()
			return newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting"), 409
		}
		keyInput = true
	case "text":
		if (!h.ready && !h.keyReady) || c.Version != h.version {
			b.mu.Unlock()
			return newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting"), 409
		}
		if len(c.Text) == 0 || len(c.Text) > 1024 {
			b.mu.Unlock()
			return nil, 400
		}
		keyInput = true
	default:
		if !h.ready || c.Version != h.version {
			b.mu.Unlock()
			return newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting"), 409
		}
		b.mu.Unlock()
		return nil, 400
	}
	// Consume before dispatch, including when the reply is lost.
	h.ready = false
	h.keyReady = false
	h.lastInput = now
	expectedFocus := h.focus
	allowBlind := h.allowBlindKeyboard
	b.mu.Unlock()

	var newFocus string
	var keepReady bool
	var err error
	if keyInput {
		if kp, ok := page.(continuousKeyboardPage); ok {
			newFocus, keepReady, err = kp.keyInputKeepFocus(work, c.Action, c.Text)
		} else {
			err = page.input(work, c.Action, x, y, tx, ty, c.Text)
		}
	} else {
		err = page.input(work, c.Action, x, y, tx, ty, c.Text)
	}

	b.mu.Lock()
	if h.status != "controlled" || h.lease != lease {
		b.mu.Unlock()
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
	}
	if err != nil {
		res, code, needsCleanup, needRestore := b.handlePageErrLocked(h, err)
		b.mu.Unlock()
		if needRestore {
			restoreTakeoverPhoneViewport(page)
		}
		if needsCleanup {
			b.runHandoffCleanup(h)
		}
		return res, code
	}
	if keyInput && c.Action != "escape" && keepReady && newFocus == expectedFocus && (newFocus != "" || allowBlind) {
		h.version++
		h.keyReady = true
		res := takeoverInputResult{Version: h.version, Focus: newFocus}
		b.mu.Unlock()
		return res, 200
	}
	b.mu.Unlock()
	return struct{}{}, 200
}

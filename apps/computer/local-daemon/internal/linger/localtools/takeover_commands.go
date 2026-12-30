package localtools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"time"
)

// applyWithOpLock executes a mutating or frame-capture takeover command while
// holding h.opMu and NEVER holding b.mu across blocking CDP or browser I/O.
func (b *takeoverBridge) applyWithOpLock(ctx context.Context, h *handoff, r takeoverRequest) (any, int) {
	b.releaseInactiveWithOpLock(h)

	c := r.Command
	b.mu.Lock()
	now := time.Now()
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
	}
	if r.ID != h.id || (h.allowsInteractiveControl() && h.page == nil) {
		b.mu.Unlock()
		return nil, 410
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
	case "frame":
		return b.applyFrameLocked(work, h, page, lease)
	default:
		return b.applyInputLocked(work, h, page, lease, c, now)
	}
}

func (b *takeoverBridge) applyClaimLocked(work context.Context, h *handoff, r takeoverRequest, now time.Time) (any, int) {
	if !h.allowsInteractiveControl() {
		b.mu.Unlock()
		return nil, 409
	}
	if h.status == "controlled" && (r.PhoneID != h.phone || r.SessionID != h.session) {
		b.mu.Unlock()
		return nil, 409
	}
	if !h.hasDesktop && h.desktop != nil {
		select {
		case h.desktop <- struct{}{}:
			h.hasDesktop = true
		default:
			b.mu.Unlock()
			return nil, 409
		}
	}
	page := h.page
	wasControlled := h.status == "controlled"
	b.mu.Unlock()

	var resized bool
	err := page.validate(work)
	if err == nil {
		if p, ok := page.(phoneViewport); ok && !wasControlled {
			if err = p.setPhoneViewport(work); err == nil {
				resized = true
			}
		}
	}

	b.mu.Lock()
	if err != nil {
		b.finishHandoffLocked(h, "lost", false)
		b.mu.Unlock()
		return nil, 410
	}
	if h.status != "pending" && h.status != "controlled" {
		b.mu.Unlock()
		if resized {
			if p, ok := page.(phoneViewport); ok {
				rCtx, rCancel := context.WithTimeout(context.Background(), time.Second)
				_ = p.restoreViewport(rCtx)
				rCancel()
			}
		}
		return nil, 410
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
		return nil, 410
	}
	if action == "cancel" {
		b.finishHandoffLocked(h, "cancelled", false)
		b.mu.Unlock()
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
		return nil, 410
	}
	if err != nil {
		if errors.Is(err, errTakeoverStale) {
			b.mu.Unlock()
			return nil, 409
		}
		b.finishHandoffLocked(h, "lost", false)
		b.mu.Unlock()
		return nil, 410
	}
	b.finishHandoffLocked(h, "returned", false)
	b.mu.Unlock()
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
		return nil, 410
	}
	if err != nil {
		if errors.Is(err, errTakeoverStale) {
			b.mu.Unlock()
			return nil, 409
		}
		b.finishHandoffLocked(h, "lost", false)
		b.mu.Unlock()
		return nil, 410
	}
	switch action {
	case "release":
		h.clear()
		h.status = "pending"
		b.notifyPending()
		b.notifyLifecycleLocked()
	case "return":
		b.finishHandoffLocked(h, "returned", false)
	case "cancel":
		b.finishHandoffLocked(h, "cancelled", false)
	}
	b.mu.Unlock()
	return struct{}{}, 200
}

func (b *takeoverBridge) applyFrameLocked(work context.Context, h *handoff, page handoffPage, lease string) (any, int) {
	wasReady := h.ready
	b.mu.Unlock()

	frame, err := page.frame(work)

	b.mu.Lock()
	if h.status != "controlled" || h.lease != lease {
		b.mu.Unlock()
		return nil, 410
	}
	if errors.Is(err, errTakeoverStale) {
		h.ready = false
		h.keyReady = false
		b.mu.Unlock()
		return nil, 409
	}
	if err != nil {
		b.finishHandoffLocked(h, "lost", false)
		b.mu.Unlock()
		return nil, 410
	}
	sum := sha256.Sum256(frame.Image)
	if !wasReady || sum != h.digest || frame.Focus != h.focus {
		h.version++
		h.digest, h.focus = sum, frame.Focus
	}
	h.ready = true
	h.keyReady = false
	frame.Version = h.version
	b.mu.Unlock()
	return frame, 200
}

func (b *takeoverBridge) applyInputLocked(work context.Context, h *handoff, page handoffPage, lease string, c *takeoverCommand, now time.Time) (any, int) {
	var x, y, tx, ty float64
	keyInput := false
	switch c.Action {
	case "scroll", "drag", "tap":
		if !h.ready || c.Version != h.version {
			b.mu.Unlock()
			return nil, 409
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
	case "enter", "backspace":
		if (!h.ready && !h.keyReady) || c.Version != h.version {
			b.mu.Unlock()
			return nil, 409
		}
		keyInput = true
	case "text":
		if (!h.ready && !h.keyReady) || c.Version != h.version {
			b.mu.Unlock()
			return nil, 409
		}
		if len(c.Text) == 0 || len(c.Text) > 1024 {
			b.mu.Unlock()
			return nil, 400
		}
		keyInput = true
	default:
		if !h.ready || c.Version != h.version {
			b.mu.Unlock()
			return nil, 409
		}
		b.mu.Unlock()
		return nil, 400
	}
	// Consume before dispatch, including when the reply is lost.
	h.ready = false
	h.keyReady = false
	h.lastInput = now
	expectedFocus := h.focus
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
		return nil, 410
	}
	if errors.Is(err, errTakeoverStale) {
		b.mu.Unlock()
		return nil, 409
	}
	if err != nil {
		b.finishHandoffLocked(h, "lost", false)
		b.mu.Unlock()
		return nil, 410
	}
	if keyInput && keepReady && newFocus != "" && newFocus == expectedFocus {
		// Advance version so replaying the previous command still gets 409,
		// while letting the phone send the next keystroke immediately
		// without waiting for a full JPEG frame round-trip. Keep h.ready
		// false so pointer gestures (tap/drag/scroll) still require a fresh
		// frame after typing.
		h.version++
		h.keyReady = true
		res := takeoverInputResult{Version: h.version, Focus: newFocus}
		b.mu.Unlock()
		return res, 200
	}
	b.mu.Unlock()
	return struct{}{}, 200
}

package localtools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"
)

// UserChromeBlockerGuide describes the report_blocker and request_takeover
// handoff flow when the Agent drives the owner's connected everyday Chrome via
// extension-backed ui.page or native desktop windows with a paired phone.
const UserChromeBlockerGuide = "Paired phone mode (extension-connected ui.page in everyday Chrome): on sign-in walls, QR login dialogs, verification, or CAPTCHA inside a ui.page tab, return await v.reportBlocker(kind) with login_required, verification, or captcha so the owner receives an in-chat checkpoint card with a screenshot to save/scan or complete in Chrome; wait for the tool, and only on explicit takeover=returned read ui.page() without a URL, verify the gate cleared, and continue there (report a remaining gate again). For native desktop app windows (ui.window / ui.app), when the user asks to control the window or an in-app login/verification/authorization prompt appears, return await v.requestTakeover({kind}) to hand that desktop window to the paired phone and re-observe only on explicit takeover=returned. Native-window ui.humanPage sessions do not emit an interactive Chrome card—report the blocker, explain what the page asks for, and stop. Never solve checks, share codes, or bypass rate limits."

func (op *operation) isUserChromeBlockerEligible() bool {
	if op == nil || op.live || op.manager == nil || op.manager.takeover == nil {
		return false
	}
	if op.manager.pinTakeoverPageFn != nil {
		return false
	}
	snap := op.viewportSnapshot()
	return snap.source == liveViewportSourceUserChrome && snap.userChromeSession != nil
}

// offerUserChromeBlocker publishes a non-interactive static-cover checkpoint
// card (canTakeover=false) for an everyday-Chrome sign-in, QR, or verification
// blocker while keeping the owner's Chrome tab intact and never holding desktopLane.
func (op *operation) offerUserChromeBlocker(wait context.Context, kind, rawURL string, run takeoverRun, expires time.Time, reportBusy bool) (json.RawMessage, bool) {
	b := op.manager.takeover
	origin := takeoverOrigin(rawURL)
	if b == nil || origin == "" || op.live {
		return nil, false
	}
	b.mu.Lock()
	occupied := b.slotOccupiedLocked()
	if !occupied {
		b.reserving = true
		b.reservingSessionID = op.viewportSessionID
	}
	b.mu.Unlock()
	if occupied {
		if reportBusy {
			return op.takeoverBusyResult(), true
		}
		return nil, false
	}
	published := false
	defer func() {
		if !published {
			b.mu.Lock()
			b.reserving = false
			b.reservingSessionID = ""
			b.mu.Unlock()
		}
	}()
	op.viewportTakeoverBusy.Store(true)
	defer op.viewportTakeoverBusy.Store(false)
	if op.pauseGate != nil {
		op.pauseGate.SetPaused(false)
		op.syncWindowSharePaused(false)
	}

	pinCtx, cancelPin := context.WithTimeout(wait, 15*time.Second)
	releaseCalls, err := op.holdBrowserCalls(pinCtx)
	cancelPin()
	if err != nil {
		return nil, false
	}
	op.mu.Lock()
	ambiguous := op.chromeSites[siteOf(origin)] || op.chromeBlocked == "rate_limited"
	unknown := op.browserUnknown != nil || op.unknown || op.closing || op.takeoverStopped
	op.mu.Unlock()
	observed, _ := op.pages.current()
	session := op.userChromeSession
	client := op.browser
	if ambiguous || unknown || session == nil || session.disconnectedByOwner.Load() || op.userChromeRejected.Load() ||
		client == nil || client.closed() || client.isRelayClosed() ||
		takeoverOrigin(observed) != origin {
		releaseCalls()
		return nil, false
	}

	var coverJPEG []byte
	var coverWidth, coverHeight int
	var coverETag string
	coverCtx, coverCancel := context.WithTimeout(wait, takeoverCoverTimeout)
	if laneCtx, releaseLane, laneErr := op.manager.holdLane(coverCtx, browserLane(run.AgentID)); laneErr == nil {
		if focusCtx, releaseFocus, focusErr := op.manager.holdBrowserFocus(laneCtx); focusErr == nil {
			if releaseSlot, slotErr := op.acquireViewportCaptureSlot(focusCtx); slotErr == nil {
				spec := liveViewportCaptureSpec{
					Source:   liveViewportSourceUserChrome,
					MaxWidth: liveViewportDefaultMaxWidth,
					Quality:  liveViewportDefaultQuality,
				}
				var rawCover []byte
				var w, ch int
				var coverErr error
				if op.manager.captureLiveViewportFrameFn != nil {
					rawCover, w, ch, coverErr = op.manager.captureLiveViewportFrameFn(focusCtx, op, spec)
					if coverErr == nil && (w < 1 || ch < 1 || len(rawCover) > liveViewportMaxFrameBytes) {
						rawCover, w, ch, coverErr = normalizeLiveViewportImage(rawCover, spec.MaxWidth, spec.Quality)
					}
				} else {
					rawCover, w, ch, coverErr = captureUserChromeReadOnlyJPEG(focusCtx, op, client, spec)
				}
				if coverErr == nil && len(rawCover) > 0 && w > 0 && ch > 0 && len(rawCover) <= liveViewportMaxFrameBytes {
					sum := sha256.Sum256(rawCover)
					coverJPEG = rawCover
					coverWidth = w
					coverHeight = ch
					coverETag = fmt.Sprintf(`"cover-%x"`, sum[:8])
				}
				releaseSlot()
			}
			releaseFocus()
		}
		releaseLane()
	}
	coverCancel()
	releaseCalls()

	if wait.Err() != nil || (op.ctx != nil && op.ctx.Err() != nil) {
		return nil, false
	}

	snap := op.viewportSnapshot()
	appName := snap.appName
	if appName == "" {
		appName = "Google Chrome"
	}
	bundleID := snap.bundleID
	if bundleID == "" {
		bundleID = "com.google.Chrome"
	}
	handoffCtx, handoffCancel := context.WithCancel(wait)
	defer handoffCancel()
	h := &handoff{
		ctx:            wait,
		opCtx:          handoffCtx,
		opCancel:       handoffCancel,
		run:            run,
		id:             rand.Text(),
		origin:         origin,
		kind:           kind,
		status:         "pending",
		expires:        expires,
		done:           make(chan struct{}),
		sessionID:      snap.sessionID,
		appName:        appName,
		bundleID:       bundleID,
		source:         liveViewportSourceUserChrome,
		nonInteractive: true,
		validateFn: func(context.Context) error {
			if op.ended() || op.userChromeRejected.Load() || session.disconnectedByOwner.Load() ||
				client == nil || client.closed() || client.isRelayClosed() {
				return errTakeoverPageLost
			}
			return nil
		},
		coverJPEG:   coverJPEG,
		coverWidth:  coverWidth,
		coverHeight: coverHeight,
		coverETag:   coverETag,
	}
	b.mu.Lock()
	b.current = h
	b.reserving = false
	b.reservingSessionID = ""
	published = true
	b.notifyPending()
	b.notifyLifecycleLocked()
	b.mu.Unlock()

	opCtx := op.ctx
	if opCtx == nil {
		opCtx = context.Background()
	}
	var browserDone <-chan struct{}
	if client != nil {
		browserDone = client.done
	}
	stoppedByUser := b.await(opCtx, h, browserDone)
	b.mu.Lock()
	b.finishHandoffLocked(h, "expired", stoppedByUser)
	state := h.status
	b.mu.Unlock()
	h.opMu.Lock()
	h.opMu.Unlock()
	text := "Browser takeover ended without a confirmed return. Stop here. Do not inspect, reopen or act on this page."
	op.mu.Lock()
	if state == "returned" {
		if op.chromeBlocked == kind {
			op.chromeBlocked = ""
		}
		text = "takeover=returned. The user confirmed they finished the sign-in or verification in Chrome. Verification is not confirmed yet. Read the current page with ui.page() without a URL. If still blocked, report the check again. Otherwise continue this task on that tab."
	} else if kind != "user_requested" {
		op.takeoverStopped = true
		op.chromeBlocked = kind
	} else {
		text = "takeover=" + state + ". The user did not complete the requested handoff in Chrome. Report this clearly and ask how to proceed."
	}
	op.mu.Unlock()
	result, _ := json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "structuredContent": map[string]string{"takeover": state}})
	return result, true
}

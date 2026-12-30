package localtools

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

var liveViewportTakeoverDrainLimit = 3 * time.Second

func (op *operation) liveViewportFrameBlockedByReturnedTarget() bool {
	returnedID, _ := op.pages.returnedTarget()
	return returnedID != "" && (op.pauseGate == nil || !op.pauseGate.IsPaused())
}

type observeTakeoverUpgradeState struct {
	op            *operation
	snap          operationViewportSnapshot
	matchedRun    takeoverRun
	req           liveViewportControlRequest
	lane          chan struct{}
	desktopHeld   *bool
	published     *bool
	activeHeld    *bool
	rem           time.Duration
	now           time.Time
	expires       time.Time
	opCtx         context.Context
	runKey        takeoverRun
	rollbackPause func()
}

func (b *takeoverBridge) serveLiveViewportTakeoverUpgrade(w http.ResponseWriter, r *http.Request, req liveViewportControlRequest) {
	if b.isTakeoverSession(req.Runs, req.ViewportSessionID) {
		writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Another takeover session is already active"))
		return
	}
	op, snap, matchedRun, ok := b.matchAuthorizedSession(req.Runs, req.ViewportSessionID)
	if !ok {
		writeTakeoverBridgeResponse(w, http.StatusGone, newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"))
		return
	}
	if !op.enterActive() {
		writeTakeoverBridgeResponse(w, http.StatusGone, newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"))
		return
	}
	activeHeld := true
	defer func() {
		if activeHeld {
			op.active.Done()
		}
	}()

	if !b.canUpgradeViewportSource(r.Context(), snap) {
		writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Interactive takeover is unavailable for this viewport"))
		return
	}

	// Step 1: Atomically reserve takeover slot under b.mu.
	b.mu.Lock()
	occupied := b.slotOccupiedLocked()
	if !occupied {
		b.reserving = true
		b.reservingSessionID = req.ViewportSessionID
	}
	b.mu.Unlock()
	if occupied {
		writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Another takeover session is already active"))
		return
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

	// Step 2: Atomically pause the Agent and record whether it was already paused
	// so rollback on timeout/error never resumes an Agent the user explicitly paused.
	_, wasAlreadyPaused, rem, pauseErr := op.pauseGate.TrySetPausedDetailed(true)
	if pauseErr != nil {
		writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Pause is unavailable for this session"))
		return
	}
	op.syncWindowSharePaused(true)
	rollbackPause := func() {
		if !wasAlreadyPaused {
			_, _, _ = op.pauseGate.TrySetPaused(false)
			op.syncWindowSharePaused(false)
		}
	}

	// Step 3: Wait up to 3s for any in-flight Agent step to finish and release desktopLane.
	drainCtx, drainCancel := context.WithTimeout(r.Context(), liveViewportTakeoverDrainLimit)
	defer drainCancel()
	lane := op.manager.lane(desktopLane)
	select {
	case lane <- struct{}{}:
	case <-drainCtx.Done():
		rollbackPause()
		writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("AGENT_ACTION_IN_FLIGHT", "Current step is still finishing; try again shortly"))
		return
	}
	desktopHeld := true
	defer func() {
		if desktopHeld {
			<-lane
			desktopHeld = false
		}
	}()

	snap = op.viewportSnapshot()
	if snap.closing || snap.source == "" {
		rollbackPause()
		writeTakeoverBridgeResponse(w, http.StatusGone, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed"))
		return
	}

	now := time.Now()
	opCtx := op.ctx
	if opCtx == nil {
		opCtx = context.Background()
	}
	st := observeTakeoverUpgradeState{
		op:            op,
		snap:          snap,
		matchedRun:    matchedRun,
		req:           req,
		lane:          lane,
		desktopHeld:   &desktopHeld,
		published:     &published,
		activeHeld:    &activeHeld,
		rem:           rem,
		now:           now,
		expires:       now.Add(phoneWaitLimit),
		opCtx:         opCtx,
		runKey:        op.takeoverRunKey(),
		rollbackPause: rollbackPause,
	}

	switch snap.source {
	case liveViewportSourceDesktopWindow:
		b.upgradeDesktopWindowFromObserve(w, r, st)
	case liveViewportSourceAgentBrowser:
		b.upgradeAgentBrowserFromObserve(w, r, drainCtx, st)
	default:
		rollbackPause()
		writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Interactive takeover is unavailable for this viewport"))
	}
}

func (b *takeoverBridge) upgradeDesktopWindowFromObserve(w http.ResponseWriter, r *http.Request, st observeTakeoverUpgradeState) {
	op := st.op
	snap := st.snap
	if snap.pid <= 0 || snap.windowID == 0 || permission.IsProtectedMacApp(snap.bundleID) ||
		b.manager.isEverydayBrowserPIDForTakeover(r.Context(), snap.pid) {
		st.rollbackPause()
		writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Interactive takeover is unavailable for this window"))
		return
	}
	backend := b.manager.newDesktopWindowBackend()
	if backend == nil {
		st.rollbackPause()
		writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Desktop takeover is unavailable"))
		return
	}
	appName := snap.appName
	if appName == "" {
		appName = "Desktop"
	}
	page := newDesktopWindowTakeoverPage(snap.pid, snap.windowID, appName, snap.bundleID, backend)
	claimCtx, claimCancel := context.WithTimeout(r.Context(), 5*time.Second)
	claimErr := page.claim(claimCtx, st.req.ForceForeground)
	claimCancel()
	if claimErr != nil {
		if berr, ok := asTakeoverBridgeErr(claimErr); ok {
			if !berr.ReleaseToPending {
				st.rollbackPause()
			}
			writeTakeoverBridgeResponse(w, berr.HTTPStatus, berr)
			return
		}
		st.rollbackPause()
		writeTakeoverBridgeResponse(w, http.StatusGone, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed"))
		return
	}

	// Freeze 10m observe-pause budget while controlled; takeover idle/disconnect limits govern.
	op.pauseGate.SetTakeoverFrozen(true)
	op.viewportTakeoverBusy.Store(true)
	handoffCtx, handoffCancel := context.WithCancel(st.opCtx)
	lease := rand.Text()
	h := &handoff{
		desktop:               st.lane,
		hasDesktop:            true,
		ctx:                   st.opCtx,
		opCtx:                 handoffCtx,
		opCancel:              handoffCancel,
		run:                   st.runKey,
		id:                    rand.Text(),
		origin:                "",
		kind:                  "user_requested",
		status:                "controlled",
		expires:               st.expires,
		done:                  make(chan struct{}),
		page:                  page,
		phone:                 st.req.PhoneID,
		session:               st.req.SessionID,
		lease:                 lease,
		last:                  st.now,
		lastInput:             st.now,
		sessionID:             snap.sessionID,
		appName:               appName,
		bundleID:              snap.bundleID,
		source:                liveViewportSourceDesktopWindow,
		allowBlindKeyboard:    true,
		originatedFromObserve: true,
		cleanupFn: func(state string) {
			op.viewportTakeoverBusy.Store(false)
			if state == "returned" {
				// TrySetPaused(false) atomically clears both paused and
				// takeoverFrozen under pauseGate.mu, avoiding an unfrozen
				// paused window that could spuriously trigger budget expiry.
				_, _, _ = op.pauseGate.TrySetPaused(false)
				op.syncWindowSharePaused(false)
				op.invalidateCuaSnapshotsAfterPause()
			} else {
				op.pauseGate.SetTakeoverFrozen(false)
				op.pauseGate.BumpRevision()
				op.invalidateCuaSnapshotsAfterPause()
			}
		},
	}
	*st.desktopHeld = false
	b.mu.Lock()
	b.current = h
	b.reserving = false
	b.reservingSessionID = ""
	*st.published = true
	b.notifyLifecycleLocked()
	b.mu.Unlock()
	*st.activeHeld = false
	go b.monitorObserveTakeover(st.opCtx, h, nil, op.active.Done)

	writeTakeoverBridgeResponse(w, http.StatusOK, liveViewportControlResponse{
		Paused:                  true,
		PauseBudgetRemainingSec: durationToRemainingSec(st.rem),
		Lease:                   lease,
		Takeover: &liveViewportTakeover{
			ID:                    h.id,
			Kind:                  h.kind,
			Status:                h.status,
			ExpiresAt:             h.expires.UTC(),
			TaskID:                st.matchedRun.TaskID,
			Source:                h.source,
			AppName:               appName,
			BundleID:              snap.bundleID,
			AllowBlindKeyboard:    true,
			OriginatedFromObserve: true,
		},
	})
}

func (b *takeoverBridge) upgradeAgentBrowserFromObserve(w http.ResponseWriter, r *http.Request, drainCtx context.Context, st observeTakeoverUpgradeState) {
	op := st.op
	snap := st.snap
	op.viewportTakeoverBusy.Store(true)
	var p *takeoverPage
	var pinErr error
	if op.manager.pinTakeoverPageFn != nil {
		observedURL, _ := op.pages.current()
		returnedID, returnedOrigin := op.pages.returnedTarget()
		rawOrigin := observedURL
		if takeoverOrigin(rawOrigin) == "" && returnedID != "" {
			rawOrigin = returnedOrigin
		}
		if takeoverOrigin(rawOrigin) == "" {
			op.viewportTakeoverBusy.Store(false)
			st.rollbackPause()
			writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("AGENT_ACTION_IN_FLIGHT", "Browser page is not ready for takeover"))
			return
		}
		p, pinErr = op.manager.pinTakeoverPageFn(drainCtx, op, rawOrigin)
	} else {
		attachCtx, attachCancel := context.WithTimeout(r.Context(), 5*time.Second)
		p, pinErr = op.pinObserveTakeoverPage(drainCtx, attachCtx)
		attachCancel()
	}
	if pinErr != nil {
		op.viewportTakeoverBusy.Store(false)
		st.rollbackPause()
		if errors.Is(pinErr, errTakeoverDrainTimeout) || errors.Is(pinErr, context.DeadlineExceeded) {
			writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("AGENT_ACTION_IN_FLIGHT", "Current step is still finishing; try again shortly"))
			return
		}
		writeTakeoverBridgeResponse(w, http.StatusGone, newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"))
		return
	}
	claimCtx, claimCancel := context.WithTimeout(r.Context(), 5*time.Second)
	vpErr := p.setPhoneViewport(claimCtx)
	claimCancel()
	if vpErr != nil {
		p.close()
		op.viewportTakeoverBusy.Store(false)
		st.rollbackPause()
		writeTakeoverBridgeResponse(w, http.StatusGone, newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"))
		return
	}

	appName := snap.appName
	if appName == "" {
		appName = "Google Chrome"
	}
	bundleID := snap.bundleID
	if bundleID == "" {
		bundleID = "com.google.Chrome"
	}
	op.pauseGate.SetTakeoverFrozen(true)
	handoffCtx, handoffCancel := context.WithCancel(st.opCtx)
	lease := rand.Text()
	h := &handoff{
		desktop:               st.lane,
		hasDesktop:            true,
		ctx:                   st.opCtx,
		opCtx:                 handoffCtx,
		opCancel:              handoffCancel,
		run:                   st.runKey,
		id:                    rand.Text(),
		origin:                p.origin,
		kind:                  "user_requested",
		status:                "controlled",
		expires:               st.expires,
		done:                  make(chan struct{}),
		page:                  p,
		phone:                 st.req.PhoneID,
		session:               st.req.SessionID,
		lease:                 lease,
		last:                  st.now,
		lastInput:             st.now,
		sessionID:             snap.sessionID,
		appName:               appName,
		bundleID:              bundleID,
		source:                liveViewportSourceAgentBrowser,
		originatedFromObserve: true,
		cleanupFn: func(state string) {
			p.close()
			// Never clear returnedTarget here:
			// - On "returned", nativeBrowserCall must enforce BROWSER_OBSERVE_REQUIRED
			//   and validate the original tab/origin before allowing clicks or typing.
			// - On "released" (staying paused), returnedTarget lets observe frames
			//   keep targeting the tab and lets a second takeover upgrade re-attach
			//   via pinObserveTakeoverPage without an active Playwright child.
			// Never resume op.nativeProxy here: nativeCDPProxy stays paused outside
			// an active host action receipt and each nativeBrowserCall / screenshot
			// resumes and re-pauses it around its own call.
			op.viewportTakeoverBusy.Store(false)
			if state == "returned" {
				_, _, _ = op.pauseGate.TrySetPaused(false)
				op.syncWindowSharePaused(false)
			} else {
				op.pauseGate.SetTakeoverFrozen(false)
				op.pauseGate.BumpRevision()
			}
		},
	}
	*st.desktopHeld = false
	b.mu.Lock()
	b.current = h
	b.reserving = false
	b.reservingSessionID = ""
	*st.published = true
	b.notifyLifecycleLocked()
	b.mu.Unlock()
	var browserDone <-chan struct{}
	if op.nativeBrowser != nil {
		browserDone = op.nativeBrowser.done
	}
	*st.activeHeld = false
	go b.monitorObserveTakeover(st.opCtx, h, browserDone, op.active.Done)

	writeTakeoverBridgeResponse(w, http.StatusOK, liveViewportControlResponse{
		Paused:                  true,
		PauseBudgetRemainingSec: durationToRemainingSec(st.rem),
		Lease:                   lease,
		Takeover: &liveViewportTakeover{
			ID:                    h.id,
			Origin:                h.origin,
			Kind:                  h.kind,
			Status:                h.status,
			ExpiresAt:             h.expires.UTC(),
			TaskID:                st.matchedRun.TaskID,
			Source:                h.source,
			AppName:               appName,
			BundleID:              bundleID,
			OriginatedFromObserve: true,
		},
	})
}

func (b *takeoverBridge) monitorObserveTakeover(opCtx context.Context, h *handoff, browserDone <-chan struct{}, onDone func()) {
	defer func() {
		if onDone != nil {
			onDone()
		}
	}()
	_ = b.await(opCtx, h, browserDone)
	b.mu.Lock()
	if h.status == "pending" || h.status == "controlled" {
		b.finishHandoffLocked(h, "released", false)
	}
	b.mu.Unlock()
	h.opMu.Lock()
	h.opMu.Unlock()
	b.runHandoffCleanup(h)
}

package localtools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

type liveViewportRequest struct {
	PhoneID              string        `json:"phoneId"`
	SessionID            string        `json:"sessionId"`
	RoomID               string        `json:"roomId"`
	Runs                 []takeoverRun `json:"runs"`
	includeDesktopFields bool
}

type liveViewportFrameRequest struct {
	PhoneID           string        `json:"phoneId"`
	SessionID         string        `json:"sessionId"`
	RoomID            string        `json:"roomId"`
	ViewportSessionID string        `json:"viewportSessionId"`
	Runs              []takeoverRun `json:"runs"`
	MaxWidth          int           `json:"maxWidth,omitempty"`
	Quality           int           `json:"quality,omitempty"`
	IfNoneMatch       string        `json:"ifNoneMatch,omitempty"`
	SinceVersion      uint64        `json:"sinceVersion,omitempty"`
}

type liveViewportControlRequest struct {
	PhoneID           string        `json:"phoneId"`
	SessionID         string        `json:"sessionId"`
	RoomID            string        `json:"roomId"`
	ViewportSessionID string        `json:"viewportSessionId"`
	Runs              []takeoverRun `json:"runs"`
	Action            string        `json:"action"`
	ForceForeground   bool          `json:"forceForeground,omitempty"`
}

type liveViewportTakeover struct {
	ID                    string    `json:"id"`
	Origin                string    `json:"origin,omitempty"`
	Kind                  string    `json:"kind"`
	Status                string    `json:"status"`
	ExpiresAt             time.Time `json:"expiresAt"`
	TaskID                string    `json:"taskId,omitempty"`
	HasCover              bool      `json:"hasCover,omitempty"`
	Source                string    `json:"source,omitempty"`
	AppName               string    `json:"appName,omitempty"`
	BundleID              string    `json:"bundleId,omitempty"`
	AllowBlindKeyboard    bool      `json:"allowBlindKeyboard,omitempty"`
	DesktopBusy           bool      `json:"desktopBusy,omitempty"`
	OriginatedFromObserve bool      `json:"originatedFromObserve,omitempty"`
}

type liveViewportState struct {
	Mode                    string                `json:"mode"`
	SessionID               string                `json:"sessionId"`
	RunID                   string                `json:"runId"`
	TaskID                  string                `json:"taskId,omitempty"`
	AgentActorID            string                `json:"agentActorId"`
	Source                  string                `json:"source"`
	AppName                 string                `json:"appName"`
	BundleID                string                `json:"bundleId,omitempty"`
	Summary                 string                `json:"summary,omitempty"`
	Paused                  bool                  `json:"paused"`
	PauseBudgetRemainingSec int                   `json:"pauseBudgetRemainingSec"`
	CanPause                bool                  `json:"canPause"`
	CanObserveFrame         bool                  `json:"canObserveFrame"`
	CanTakeover             bool                  `json:"canTakeover"`
	AllowBlindKeyboard      bool                  `json:"allowBlindKeyboard,omitempty"`
	DesktopBusy             bool                  `json:"desktopBusy,omitempty"`
	Takeover                *liveViewportTakeover `json:"takeover,omitempty"`
}

type liveViewportResponse struct {
	Viewport  *liveViewportState  `json:"viewport"`
	Viewports []liveViewportState `json:"viewports"`
}

type liveViewportControlResponse struct {
	Paused                  bool                  `json:"paused"`
	PauseBudgetRemainingSec int                   `json:"pauseBudgetRemainingSec"`
	Takeover                *liveViewportTakeover `json:"takeover,omitempty"`
	Lease                   string                `json:"lease,omitempty"`
}

func (b *takeoverBridge) activeOperations() []*operation {
	if b == nil || b.manager == nil {
		return nil
	}
	b.manager.mu.Lock()
	ops := make([]*operation, 0, len(b.manager.operations))
	for op := range b.manager.operations {
		ops = append(ops, op)
	}
	b.manager.mu.Unlock()
	return ops
}

func (b *takeoverBridge) canObserveOperationFrame(snap operationViewportSnapshot) bool {
	if b == nil || b.manager == nil || snap.closing || snap.source == "" {
		return false
	}
	if b.manager.captureLiveViewportFrameFn != nil {
		return true
	}
	switch snap.source {
	case liveViewportSourceAgentBrowser:
		return nativeBrowserAlive(snap.nativeBrowser)
	case liveViewportSourceDesktopWindow:
		if snap.windowID == 0 {
			return false
		}
		return b.manager.windowShareHelperAvailable()
	case liveViewportSourceUserChrome:
		return userChromeObservable(snap)
	default:
		return false
	}
}

func (b *takeoverBridge) findOperationForRun(key takeoverRun) *operation {
	if !completeRunKey(key) {
		return nil
	}
	for _, op := range b.activeOperations() {
		if op.takeoverRunKey() == key {
			return op
		}
	}
	return nil
}

func (b *takeoverBridge) activeTakeoverForRuns(runs []takeoverRun) (*liveViewportState, *handoff) {
	b.mu.Lock()
	h := b.current
	if h == nil {
		b.mu.Unlock()
		return nil, nil
	}
	now := time.Now()
	if h.ctx.Err() != nil || !now.Before(h.expires) {
		b.finishHandoffLocked(h, "expired", false)
		b.mu.Unlock()
		return nil, nil
	}
	if h.isInactiveLocked(now) {
		b.mu.Unlock()
		if h.opMu.TryLock() {
			b.releaseInactiveWithOpLock(h)
			h.opMu.Unlock()
		}
		b.mu.Lock()
		h = b.current
		if h == nil {
			b.mu.Unlock()
			return nil, nil
		}
		now = time.Now()
		if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
			b.finishHandoffLocked(h, "expired", false)
			b.mu.Unlock()
			return nil, nil
		}
	}
	defer b.mu.Unlock()
	if h.status != "pending" && h.status != "controlled" {
		return nil, nil
	}
	for _, run := range runs {
		if normalizeRunKey(run) != h.run {
			continue
		}
		source := h.effectiveSource()
		sessionID := h.sessionID
		if sessionID == "" {
			sessionID = "vp_" + h.id
		}
		appName := h.appName
		bundleID := h.bundleID
		summary := ""
		remainingSec := 0
		if op := b.findOperationForRun(h.run); op != nil {
			snap := op.viewportSnapshot()
			sessionID = snap.sessionID
			if snap.source == source {
				if appName == "" && snap.appName != "" {
					appName = snap.appName
				}
				if bundleID == "" && snap.bundleID != "" {
					bundleID = snap.bundleID
				}
			}
			summary = snap.summary
			if op.pauseGate != nil {
				_, rem, closed := op.pauseGate.State()
				if !closed {
					remainingSec = durationToRemainingSec(rem)
				}
			}
		}
		if appName == "" {
			if source == liveViewportSourceDesktopWindow {
				appName = "Desktop"
			} else {
				appName = "Google Chrome"
			}
		}
		if bundleID == "" && source != liveViewportSourceDesktopWindow {
			bundleID = "com.google.Chrome"
		}
		takeover := &liveViewportTakeover{
			ID:                    h.id,
			Origin:                h.origin,
			Kind:                  h.kind,
			Status:                h.status,
			ExpiresAt:             h.expires.UTC(),
			TaskID:                run.TaskID,
			HasCover:              len(h.coverJPEG) > 0,
			Source:                source,
			AppName:               appName,
			BundleID:              bundleID,
			AllowBlindKeyboard:    h.allowBlindKeyboard,
			OriginatedFromObserve: h.originatedFromObserve,
		}
		return &liveViewportState{
			Mode:                    liveViewportModeTakeover,
			SessionID:               sessionID,
			RunID:                   run.RunID,
			TaskID:                  run.TaskID,
			AgentActorID:            run.AgentActorID,
			Source:                  source,
			AppName:                 appName,
			BundleID:                bundleID,
			Summary:                 summary,
			Paused:                  false,
			PauseBudgetRemainingSec: remainingSec,
			CanPause:                false,
			CanObserveFrame:         false,
			CanTakeover:             h.allowsInteractiveControl(),
			AllowBlindKeyboard:      h.allowBlindKeyboard,
			Takeover:                takeover,
		}, h
	}
	return nil, nil
}

func (b *takeoverBridge) hasActiveTakeover() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.slotOccupiedLocked()
}

func (b *takeoverBridge) canUpgradeViewportSource(ctx context.Context, snap operationViewportSnapshot) bool {
	if b == nil || b.manager == nil || snap.closing {
		return false
	}
	switch snap.source {
	case liveViewportSourceAgentBrowser:
		return b.canObserveOperationFrame(snap)
	case liveViewportSourceDesktopWindow:
		if snap.windowID == 0 || snap.pid <= 0 {
			return false
		}
		if permission.IsProtectedMacApp(snap.bundleID) {
			return false
		}
		if !desktopWindowTakeoverSupported() && b.manager.desktopTakeoverBackendFn == nil {
			return false
		}
		// Skip the /bin/ps everyday-browser scan on read-only macOS discovery
		// polls when the window has a known non-browser bundle ID and is not a
		// tracked shared browser PID; the full process check still runs on
		// actual upgrade and request_takeover paths.
		if runtime.GOOS != "darwin" || b.manager.isSharedEverydayBrowserPID(snap.pid) || snap.bundleID == "" || isMacBrowserBundle(snap.bundleID) {
			checkCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			isEveryday := b.manager.isEverydayBrowserPIDForTakeover(checkCtx, snap.pid)
			cancel()
			if isEveryday {
				return false
			}
		}
		return b.canObserveOperationFrame(snap)
	case liveViewportSourceUserChrome:
		return false
	default:
		return false
	}
}

func (b *takeoverBridge) resolveViewportState(req liveViewportRequest) liveViewportResponse {
	return b.resolveViewportStateCtx(context.Background(), req)
}

func (b *takeoverBridge) resolveViewportStateCtx(ctx context.Context, req liveViewportRequest) liveViewportResponse {
	viewports := make([]liveViewportState, 0)
	var takeoverRunKey *takeoverRun
	desktopBusyCached := false
	desktopBusyChecked := false
	checkDesktopBusy := func() bool {
		if desktopBusyChecked {
			return desktopBusyCached
		}
		desktopBusyChecked = true
		if b.manager != nil {
			busyCtx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
			desktopBusyCached = b.manager.isDesktopBusyForTakeover(busyCtx)
			cancel()
		}
		return desktopBusyCached
	}
	if state, h := b.activeTakeoverForRuns(req.Runs); state != nil {
		if req.includeDesktopFields {
			if state.Source == liveViewportSourceDesktopWindow {
				busy := checkDesktopBusy()
				state.DesktopBusy = busy
				if state.Takeover != nil {
					state.Takeover.DesktopBusy = busy
				}
			}
		} else {
			state.AllowBlindKeyboard = false
			state.DesktopBusy = false
			if state.Takeover != nil {
				state.Takeover.Source = ""
				state.Takeover.AppName = ""
				state.Takeover.BundleID = ""
				state.Takeover.AllowBlindKeyboard = false
				state.Takeover.DesktopBusy = false
				state.Takeover.OriginatedFromObserve = false
			}
		}
		viewports = append(viewports, *state)
		if h != nil {
			key := h.run
			takeoverRunKey = &key
		}
	}
	hasTakeover := b.hasActiveTakeover()

	type candidate struct {
		op       *operation
		snap     operationViewportSnapshot
		run      takeoverRun
		runOrder int
	}
	runIndex := make(map[takeoverRun]struct {
		run   takeoverRun
		order int
	}, len(req.Runs))
	for i, run := range req.Runs {
		key := normalizeRunKey(run)
		if !completeRunKey(key) {
			continue
		}
		if _, exists := runIndex[key]; !exists {
			runIndex[key] = struct {
				run   takeoverRun
				order int
			}{run: run, order: i}
		}
	}

	var candidates []candidate
	for _, op := range b.activeOperations() {
		key := op.takeoverRunKey()
		if takeoverRunKey != nil && key == *takeoverRunKey {
			continue
		}
		matched, ok := runIndex[key]
		if !ok {
			continue
		}
		snap := op.viewportSnapshot()
		if snap.closing || snap.source == "" {
			continue
		}
		if snap.source == liveViewportSourceAgentBrowser && b.manager.captureLiveViewportFrameFn == nil && !nativeBrowserAlive(snap.nativeBrowser) {
			continue
		}
		candidates = append(candidates, candidate{
			op:       op,
			snap:     snap,
			run:      matched.run,
			runOrder: matched.order,
		})
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		if !a.snap.updatedAt.Equal(b.snap.updatedAt) {
			if a.snap.updatedAt.After(b.snap.updatedAt) {
				return -1
			}
			return 1
		}
		if a.runOrder != b.runOrder {
			if a.runOrder < b.runOrder {
				return -1
			}
			return 1
		}
		return strings.Compare(a.snap.sessionID, b.snap.sessionID)
	})

	for _, c := range candidates {
		paused, remaining, closed := c.op.pauseGate.State()
		remainingSec := durationToRemainingSec(remaining)
		canPause := !closed && (paused || remainingSec > 0)
		appName := c.snap.appName
		if appName == "" {
			appName = "Desktop"
		}
		canTakeover := !hasTakeover && canPause && b.canUpgradeViewportSource(ctx, c.snap)
		allowBlindKeyboard := req.includeDesktopFields && c.snap.source == liveViewportSourceDesktopWindow && canTakeover
		desktopBusy := false
		if req.includeDesktopFields && c.snap.source == liveViewportSourceDesktopWindow && canTakeover {
			desktopBusy = checkDesktopBusy()
		}
		viewports = append(viewports, liveViewportState{
			Mode:                    liveViewportModeObserving,
			SessionID:               c.snap.sessionID,
			RunID:                   c.run.RunID,
			TaskID:                  c.run.TaskID,
			AgentActorID:            c.run.AgentActorID,
			Source:                  c.snap.source,
			AppName:                 appName,
			BundleID:                c.snap.bundleID,
			Summary:                 c.snap.summary,
			Paused:                  paused,
			PauseBudgetRemainingSec: remainingSec,
			CanPause:                canPause,
			CanObserveFrame:         b.canObserveOperationFrame(c.snap),
			CanTakeover:             canTakeover,
			AllowBlindKeyboard:      allowBlindKeyboard,
			DesktopBusy:             desktopBusy,
		})
	}

	var primary *liveViewportState
	if len(viewports) > 0 {
		first := viewports[0]
		primary = &first
	}
	return liveViewportResponse{
		Viewport:  primary,
		Viewports: viewports,
	}
}

func (b *takeoverBridge) matchAuthorizedSession(runs []takeoverRun, viewportSessionID string) (*operation, operationViewportSnapshot, takeoverRun, bool) {
	if viewportSessionID == "" {
		return nil, operationViewportSnapshot{}, takeoverRun{}, false
	}
	runSet := make(map[takeoverRun]takeoverRun, len(runs))
	for _, run := range runs {
		key := normalizeRunKey(run)
		if completeRunKey(key) {
			runSet[key] = run
		}
	}
	for _, op := range b.activeOperations() {
		matchedRun, ok := runSet[op.takeoverRunKey()]
		if !ok {
			continue
		}
		snap := op.viewportSnapshot()
		if snap.closing || snap.sessionID != viewportSessionID {
			continue
		}
		return op, snap, matchedRun, true
	}
	return nil, operationViewportSnapshot{}, takeoverRun{}, false
}

func (b *takeoverBridge) isTakeoverSessionLocked(viewportSessionID string) bool {
	if viewportSessionID == "" {
		return false
	}
	if b.reserving && b.reservingSessionID == viewportSessionID {
		return true
	}
	if b.cleaningHandoff != nil && b.cleaningHandoff.sessionID == viewportSessionID {
		return true
	}
	return false
}

func (b *takeoverBridge) isTakeoverSession(runs []takeoverRun, viewportSessionID string) bool {
	b.mu.Lock()
	busy := b.isTakeoverSessionLocked(viewportSessionID)
	b.mu.Unlock()
	if busy {
		return true
	}
	state, _ := b.activeTakeoverForRuns(runs)
	return state != nil && state.SessionID == viewportSessionID
}

func (b *takeoverBridge) serveLiveViewport(w http.ResponseWriter, r *http.Request) {
	var req liveViewportRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil || req.PhoneID == "" || req.SessionID == "" || req.RoomID == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	req.includeDesktopFields = r.Header.Get("X-Takeover-Desktop-Fields") == "1"
	resp := b.resolveViewportStateCtx(r.Context(), req)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

func clampLiveViewportMaxWidth(v int) int {
	if v <= 0 {
		return liveViewportDefaultMaxWidth
	}
	if v < liveViewportMinMaxWidth {
		return liveViewportMinMaxWidth
	}
	if v > liveViewportMaxMaxWidth {
		return liveViewportMaxMaxWidth
	}
	return v
}

func clampLiveViewportQuality(v int) int {
	if v <= 0 {
		return liveViewportDefaultQuality
	}
	if v < liveViewportMinQuality {
		return liveViewportMinQuality
	}
	if v > liveViewportMaxQuality {
		return liveViewportMaxQuality
	}
	return v
}

func (b *takeoverBridge) serveLiveViewportFrame(w http.ResponseWriter, r *http.Request) {
	var req liveViewportFrameRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil ||
		req.PhoneID == "" || req.SessionID == "" || req.RoomID == "" || req.ViewportSessionID == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if b.isTakeoverSession(req.Runs, req.ViewportSessionID) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	op, snap, matchedRun, ok := b.matchAuthorizedSession(req.Runs, req.ViewportSessionID)
	if !ok {
		w.WriteHeader(http.StatusGone)
		return
	}
	if !op.enterActive() {
		w.WriteHeader(http.StatusGone)
		return
	}
	defer op.active.Done()
	if op.liveViewportFrameBlockedByReturnedTarget() {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if snap.source == "" || !b.canObserveOperationFrame(snap) || op.viewportTakeoverBusy.Load() {
		w.WriteHeader(http.StatusConflict)
		return
	}
	maxWidth := clampLiveViewportMaxWidth(req.MaxWidth)
	quality := clampLiveViewportQuality(req.Quality)
	captureTimeout := b.captureTimeout
	if captureTimeout <= 0 {
		captureTimeout = liveViewportCaptureTimeout
	}
	captureCtx, cancel := context.WithTimeout(r.Context(), captureTimeout)
	defer cancel()

	// Preserve a strict global lock hierarchy to prevent AB-BA deadlocks with
	// browser calls and pinTakeoverPage:
	//   holdBrowserCalls -> browserLane -> browserFocus -> viewportCaptureSlot
	useUserChromeLockPath := snap.source == liveViewportSourceUserChrome &&
		(b.manager == nil || b.manager.captureLiveViewportFrameFn == nil)
	if useUserChromeLockPath {
		preWaitGen := op.viewportPageGen.Load()
		_, hasCached := op.freshCachedViewportFrame(snap.source, snap.userChromeClient, maxWidth, preWaitGen, time.Now())
		holdCtx := captureCtx
		var holdCancel context.CancelFunc
		if hasCached {
			busyWait := b.userChromeBusyWait
			if busyWait <= 0 {
				busyWait = userChromeFrameBusyWait
			}
			holdCtx, holdCancel = context.WithTimeout(captureCtx, busyWait)
		}
		if b.beforeUserChromeHoldWait != nil {
			b.beforeUserChromeHoldWait()
		}
		releaseCalls, err := op.holdBrowserCalls(holdCtx)
		if holdCancel != nil {
			holdCancel()
		}
		if err != nil {
			if hasCached && r.Context().Err() == nil && !op.viewportTakeoverBusy.Load() && !b.isTakeoverSession(req.Runs, req.ViewportSessionID) {
				latest := op.viewportSnapshot()
				postWaitGen := op.viewportPageGen.Load()
				if !op.liveViewportFrameBlockedByReturnedTarget() && !latest.closing && latest.source == liveViewportSourceUserChrome &&
					latest.userChromeClient == snap.userChromeClient && userChromeObservable(latest) &&
					postWaitGen == preWaitGen {
					if fresh, stillFresh := op.freshCachedViewportFrame(latest.source, latest.userChromeClient, maxWidth, postWaitGen, time.Now()); stillFresh {
						writeLiveViewportFrameResponse(w, req, fresh.jpeg, fresh.width, fresh.height, fresh.version, fresh.etag)
						return
					}
				}
			}
			w.WriteHeader(http.StatusConflict)
			return
		}
		defer releaseCalls()
		var releaseLane func()
		captureCtx, releaseLane, err = op.manager.holdLane(captureCtx, browserLane(matchedRun.AgentID))
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		defer releaseLane()
		var releaseFocus func()
		captureCtx, releaseFocus, err = op.manager.holdBrowserFocus(captureCtx)
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		defer releaseFocus()
	}

	releaseSlot, err := op.acquireViewportCaptureSlot(captureCtx)
	if err != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	defer releaseSlot()
	if op.viewportTakeoverBusy.Load() {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if op.liveViewportFrameBlockedByReturnedTarget() {
		w.WriteHeader(http.StatusConflict)
		return
	}
	// Re-snapshot inside the capture slot so source transitions are current.
	snap = op.viewportSnapshot()
	if snap.closing {
		w.WriteHeader(http.StatusGone)
		return
	}
	if !useUserChromeLockPath && snap.source == liveViewportSourceUserChrome &&
		(b.manager == nil || b.manager.captureLiveViewportFrameFn == nil) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if snap.source == "" || !b.canObserveOperationFrame(snap) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	captureGen := op.viewportPageGen.Load()
	spec := liveViewportCaptureSpec{
		Source:   snap.source,
		WindowID: snap.windowID,
		PID:      snap.pid,
		BundleID: snap.bundleID,
		MaxWidth: maxWidth,
		Quality:  quality,
	}
	jpegBytes, width, height, err := b.captureLiveViewportFrame(captureCtx, op, snap, spec)
	if err != nil {
		if errors.Is(err, errViewportNoOpenPages) {
			op.bumpViewportPageGen()
		}
		w.WriteHeader(http.StatusConflict)
		return
	}
	if len(jpegBytes) == 0 || width < 1 || height < 1 || len(jpegBytes) > liveViewportMaxFrameBytes || op.viewportPageGen.Load() != captureGen {
		w.WriteHeader(http.StatusConflict)
		return
	}
	sum := sha256.Sum256(jpegBytes)
	op.viewportFrameMu.Lock()
	if !op.viewportHasFrame || sum != op.viewportFrameHash || op.viewportFramePageGen != captureGen {
		op.viewportFrameVer++
		op.viewportFrameHash = sum
		op.viewportFrameETag = fmt.Sprintf(`"vp-%d-%x"`, op.viewportFrameVer, sum[:8])
		op.viewportFramePageGen = captureGen
		op.viewportHasFrame = true
	}
	version := op.viewportFrameVer
	etag := op.viewportFrameETag
	if op.viewportPageGen.Load() == captureGen {
		op.viewportLastJPEG = append([]byte(nil), jpegBytes...)
		op.viewportLastWidth = width
		op.viewportLastHeight = height
		op.viewportLastMaxWidth = maxWidth
		op.viewportLastAt = time.Now()
		op.viewportLastSource = snap.source
		op.viewportLastClient = snap.userChromeClient
		op.viewportLastPageGen = captureGen
	}
	op.viewportFrameMu.Unlock()

	writeLiveViewportFrameResponse(w, req, jpegBytes, width, height, version, etag)
}

func writeLiveViewportFrameResponse(w http.ResponseWriter, req liveViewportFrameRequest, jpegBytes []byte, width, height int, version uint64, etag string) {
	if etagMatches(req.IfNoneMatch, etag) || (req.SinceVersion > 0 && req.SinceVersion == version) {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Frame-Width", strconv.Itoa(width))
	w.Header().Set("X-Frame-Height", strconv.Itoa(height))
	w.Header().Set("X-Frame-Version", strconv.FormatUint(version, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(jpegBytes)
}

func (b *takeoverBridge) serveLiveViewportControl(w http.ResponseWriter, r *http.Request) {
	var req liveViewportControlRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil ||
		req.PhoneID == "" || req.SessionID == "" || req.RoomID == "" || req.ViewportSessionID == "" ||
		(req.Action != "pause" && req.Action != "resume" && req.Action != "takeover") {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if req.Action == "takeover" {
		b.serveLiveViewportTakeoverUpgrade(w, r, req)
		return
	}
	if b.isTakeoverSession(req.Runs, req.ViewportSessionID) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	op, _, _, ok := b.matchAuthorizedSession(req.Runs, req.ViewportSessionID)
	if !ok {
		w.WriteHeader(http.StatusGone)
		return
	}
	wantPaused := req.Action == "pause"
	// Check reserving/cleaning/active takeover state and mutate leaf pauseGate
	// atomically under b.mu so concurrent takeover setup or observe-to-takeover
	// upgrade cannot interleave with pause/resume.
	b.mu.Lock()
	if b.isTakeoverSessionLocked(req.ViewportSessionID) ||
		op.viewportTakeoverBusy.Load() ||
		(b.current != nil && (b.current.status == "pending" || b.current.status == "controlled") && b.current.run == op.takeoverRunKey()) {
		b.mu.Unlock()
		w.WriteHeader(http.StatusConflict)
		return
	}
	paused, remaining, err := op.pauseGate.TrySetPaused(wantPaused)
	b.mu.Unlock()
	if err != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	op.syncWindowSharePaused(paused)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(liveViewportControlResponse{
		Paused:                  paused,
		PauseBudgetRemainingSec: durationToRemainingSec(remaining),
	})
}

func etagMatches(headerValue, current string) bool {
	if strings.TrimSpace(headerValue) == "" || current == "" {
		return false
	}
	normCurrent := strings.TrimPrefix(strings.TrimSpace(current), "W/")
	for _, part := range strings.Split(headerValue, ",") {
		token := strings.TrimSpace(part)
		if token == "*" {
			return true
		}
		if strings.TrimPrefix(token, "W/") == normCurrent {
			return true
		}
	}
	return false
}

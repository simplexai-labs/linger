package localtools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type liveViewportRequest struct {
	PhoneID   string        `json:"phoneId"`
	SessionID string        `json:"sessionId"`
	RoomID    string        `json:"roomId"`
	Runs      []takeoverRun `json:"runs"`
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
			b.releaseInactiveWithOpLock(h, now)
			h.opMu.Unlock()
		}
		b.mu.Lock()
		h = b.current
		if h == nil {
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
		sessionID := h.sessionID
		if sessionID == "" {
			sessionID = "vp_" + h.id
		}
		appName := h.appName
		if appName == "" {
			appName = "Google Chrome"
		}
		bundleID := h.bundleID
		if bundleID == "" {
			bundleID = "com.google.Chrome"
		}
		summary := ""
		remainingSec := 0
		if op := b.findOperationForRun(h.run); op != nil {
			snap := op.viewportSnapshot()
			sessionID = snap.sessionID
			if snap.appName != "" {
				appName = snap.appName
			}
			if snap.bundleID != "" {
				bundleID = snap.bundleID
			}
			summary = snap.summary
			if op.pauseGate != nil {
				_, rem, closed := op.pauseGate.State()
				if !closed {
					remainingSec = durationToRemainingSec(rem)
				}
			}
		}
		source := h.effectiveSource()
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
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reserving {
		return true
	}
	return b.current != nil && (b.current.status == "pending" || b.current.status == "controlled")
}

func (b *takeoverBridge) canUpgradeViewportSource(snap operationViewportSnapshot) bool {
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
		if !desktopWindowTakeoverSupported() && b.manager.desktopTakeoverBackendFn == nil {
			return false
		}
		if b.manager.isSharedEverydayBrowserPID(snap.pid) {
			return false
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
		if state.Source == liveViewportSourceDesktopWindow {
			busy := checkDesktopBusy()
			state.DesktopBusy = busy
			if state.Takeover != nil {
				state.Takeover.DesktopBusy = busy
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
		canTakeover := !hasTakeover && b.canUpgradeViewportSource(c.snap)
		allowBlindKeyboard := c.snap.source == liveViewportSourceDesktopWindow && canTakeover
		desktopBusy := false
		if c.snap.source == liveViewportSourceDesktopWindow && canTakeover {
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

func (b *takeoverBridge) isTakeoverSession(runs []takeoverRun, viewportSessionID string) bool {
	state, _ := b.activeTakeoverForRuns(runs)
	return state != nil && state.SessionID == viewportSessionID
}

func (b *takeoverBridge) serveLiveViewport(w http.ResponseWriter, r *http.Request) {
	var req liveViewportRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil || req.PhoneID == "" || req.SessionID == "" || req.RoomID == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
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
	op, snap, _, ok := b.matchAuthorizedSession(req.Runs, req.ViewportSessionID)
	if !ok {
		w.WriteHeader(http.StatusGone)
		return
	}
	if !op.enterActive() {
		w.WriteHeader(http.StatusGone)
		return
	}
	defer op.active.Done()
	if returnedID, _ := op.pages.returnedTarget(); returnedID != "" {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if snap.source == "" || !b.canObserveOperationFrame(snap) || op.viewportTakeoverBusy.Load() {
		w.WriteHeader(http.StatusConflict)
		return
	}
	maxWidth := clampLiveViewportMaxWidth(req.MaxWidth)
	quality := clampLiveViewportQuality(req.Quality)
	captureCtx, cancel := context.WithTimeout(r.Context(), liveViewportCaptureTimeout)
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
			holdCtx, holdCancel = context.WithTimeout(captureCtx, userChromeFrameBusyWait)
		}
		releaseCalls, err := op.holdBrowserCalls(holdCtx)
		if holdCancel != nil {
			holdCancel()
		}
		if err != nil {
			if hasCached && r.Context().Err() == nil && !op.viewportTakeoverBusy.Load() && !b.isTakeoverSession(req.Runs, req.ViewportSessionID) {
				returnedID, _ := op.pages.returnedTarget()
				latest := op.viewportSnapshot()
				postWaitGen := op.viewportPageGen.Load()
				if returnedID == "" && !latest.closing && latest.source == liveViewportSourceUserChrome &&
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
		captureCtx, releaseLane, err = op.manager.holdLane(captureCtx, browserLane(op.spec.AgentID))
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
	if returnedID, _ := op.pages.returnedTarget(); returnedID != "" {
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
	if err != nil || len(jpegBytes) == 0 || width < 1 || height < 1 || len(jpegBytes) > liveViewportMaxFrameBytes {
		if errors.Is(err, errViewportNoOpenPages) {
			op.bumpViewportPageGen()
		}
		w.WriteHeader(http.StatusConflict)
		return
	}
	if op.viewportPageGen.Load() != captureGen {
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
	if snap.source == liveViewportSourceUserChrome && op.viewportPageGen.Load() == captureGen {
		op.viewportLastJPEG = jpegBytes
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
	paused, remaining, err := op.pauseGate.TrySetPaused(wantPaused)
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

const liveViewportTakeoverDrainLimit = 3 * time.Second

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
	defer op.active.Done()

	if !b.canUpgradeViewportSource(snap) {
		writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Interactive takeover is unavailable for this viewport"))
		return
	}

	// Step 1: Atomically reserve takeover slot under b.mu.
	b.mu.Lock()
	occupied := b.reserving || (b.current != nil && (b.current.status == "pending" || b.current.status == "controlled"))
	if !occupied {
		b.reserving = true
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
	releaseDesktopIfUnused := func() {
		if desktopHeld {
			<-lane
			desktopHeld = false
		}
	}
	defer releaseDesktopIfUnused()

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
	expires := now.Add(phoneWaitLimit)
	runKey := op.takeoverRunKey()

	switch snap.source {
	case liveViewportSourceDesktopWindow:
		if snap.pid <= 0 || snap.windowID == 0 || b.manager.isSharedEverydayBrowserPID(snap.pid) {
			rollbackPause()
			writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Interactive takeover is unavailable for this window"))
			return
		}
		backend := b.manager.newDesktopWindowBackend()
		if backend == nil {
			rollbackPause()
			writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Desktop takeover is unavailable"))
			return
		}
		appName := snap.appName
		if appName == "" {
			appName = "Desktop"
		}
		page := newDesktopWindowTakeoverPage(snap.pid, snap.windowID, appName, snap.bundleID, backend)
		claimCtx, claimCancel := context.WithTimeout(r.Context(), 5*time.Second)
		claimErr := page.claim(claimCtx, req.ForceForeground)
		claimCancel()
		if claimErr != nil {
			if berr, ok := asTakeoverBridgeErr(claimErr); ok {
				if !berr.ReleaseToPending {
					rollbackPause()
				}
				writeTakeoverBridgeResponse(w, berr.HTTPStatus, berr)
				return
			}
			rollbackPause()
			writeTakeoverBridgeResponse(w, http.StatusGone, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed"))
			return
		}

		// Freeze 10m observe-pause budget while controlled; takeover idle/disconnect limits govern.
		op.pauseGate.SetTakeoverFrozen(true)
		op.viewportTakeoverBusy.Store(true)
		handoffCtx, handoffCancel := context.WithCancel(opCtx)
		lease := rand.Text()
		h := &handoff{
			desktop:               lane,
			hasDesktop:            true,
			ctx:                   opCtx,
			opCtx:                 handoffCtx,
			opCancel:              handoffCancel,
			run:                   runKey,
			id:                    rand.Text(),
			origin:                "",
			kind:                  "user_requested",
			status:                "controlled",
			expires:               expires,
			done:                  make(chan struct{}),
			page:                  page,
			phone:                 req.PhoneID,
			session:               req.SessionID,
			lease:                 lease,
			last:                  now,
			lastInput:             now,
			sessionID:             snap.sessionID,
			appName:               appName,
			bundleID:              snap.bundleID,
			source:                liveViewportSourceDesktopWindow,
			allowBlindKeyboard:    true,
			originatedFromObserve: true,
			cleanupFn: func(state string) {
				op.viewportTakeoverBusy.Store(false)
				op.pauseGate.SetTakeoverFrozen(false)
				if state == "returned" {
					_, _, _ = op.pauseGate.TrySetPaused(false)
					op.syncWindowSharePaused(false)
					op.invalidateCuaSnapshotsAfterPause()
				} else {
					op.pauseGate.BumpRevision()
					op.invalidateCuaSnapshotsAfterPause()
				}
			},
		}
		desktopHeld = false
		b.mu.Lock()
		b.current = h
		b.reserving = false
		published = true
		b.notifyLifecycleLocked()
		b.mu.Unlock()
		go b.monitorObserveTakeover(opCtx, h, nil)

		writeTakeoverBridgeResponse(w, http.StatusOK, liveViewportControlResponse{
			Paused:                  true,
			PauseBudgetRemainingSec: durationToRemainingSec(rem),
			Lease:                   lease,
			Takeover: &liveViewportTakeover{
				ID:                    h.id,
				Kind:                  h.kind,
				Status:                h.status,
				ExpiresAt:             h.expires.UTC(),
				TaskID:                matchedRun.TaskID,
				Source:                h.source,
				AppName:               appName,
				BundleID:              snap.bundleID,
				AllowBlindKeyboard:    true,
				OriginatedFromObserve: true,
			},
		})
		return

	case liveViewportSourceAgentBrowser:
		observedURL, _ := op.pages.current()
		if takeoverOrigin(observedURL) == "" {
			rollbackPause()
			writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("AGENT_ACTION_IN_FLIGHT", "Browser page is not ready for takeover"))
			return
		}
		op.viewportTakeoverBusy.Store(true)
		var p *takeoverPage
		var pinErr error
		if op.manager.pinTakeoverPageFn != nil {
			p, pinErr = op.manager.pinTakeoverPageFn(drainCtx, op, observedURL)
		} else {
			p, pinErr = op.pinTakeoverPage(drainCtx, observedURL)
		}
		if pinErr != nil {
			op.viewportTakeoverBusy.Store(false)
			rollbackPause()
			if errors.Is(pinErr, context.DeadlineExceeded) || drainCtx.Err() != nil {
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
			op.pages.clearReturnedTarget()
			if op.nativeProxy != nil {
				op.nativeProxy.resume()
			}
			op.viewportTakeoverBusy.Store(false)
			rollbackPause()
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
		handoffCtx, handoffCancel := context.WithCancel(opCtx)
		lease := rand.Text()
		h := &handoff{
			desktop:               lane,
			hasDesktop:            true,
			ctx:                   opCtx,
			opCtx:                 handoffCtx,
			opCancel:              handoffCancel,
			run:                   runKey,
			id:                    rand.Text(),
			origin:                p.origin,
			kind:                  "user_requested",
			status:                "controlled",
			expires:               expires,
			done:                  make(chan struct{}),
			page:                  p,
			phone:                 req.PhoneID,
			session:               req.SessionID,
			lease:                 lease,
			last:                  now,
			lastInput:             now,
			sessionID:             snap.sessionID,
			appName:               appName,
			bundleID:              bundleID,
			source:                liveViewportSourceAgentBrowser,
			originatedFromObserve: true,
			cleanupFn: func(state string) {
				p.close()
				op.pages.clearReturnedTarget()
				if op.nativeProxy != nil {
					op.nativeProxy.resume()
				}
				op.viewportTakeoverBusy.Store(false)
				op.pauseGate.SetTakeoverFrozen(false)
				if state == "returned" {
					_, _, _ = op.pauseGate.TrySetPaused(false)
					op.syncWindowSharePaused(false)
				} else {
					op.pauseGate.BumpRevision()
				}
			},
		}
		desktopHeld = false
		b.mu.Lock()
		b.current = h
		b.reserving = false
		published = true
		b.notifyLifecycleLocked()
		b.mu.Unlock()
		var browserDone <-chan struct{}
		if op.nativeBrowser != nil {
			browserDone = op.nativeBrowser.done
		}
		go b.monitorObserveTakeover(opCtx, h, browserDone)

		writeTakeoverBridgeResponse(w, http.StatusOK, liveViewportControlResponse{
			Paused:                  true,
			PauseBudgetRemainingSec: durationToRemainingSec(rem),
			Lease:                   lease,
			Takeover: &liveViewportTakeover{
				ID:                    h.id,
				Origin:                h.origin,
				Kind:                  h.kind,
				Status:                h.status,
				ExpiresAt:             h.expires.UTC(),
				TaskID:                matchedRun.TaskID,
				Source:                h.source,
				AppName:               appName,
				BundleID:              bundleID,
				OriginatedFromObserve: true,
			},
		})
		return

	default:
		rollbackPause()
		writeTakeoverBridgeResponse(w, http.StatusConflict, newTakeoverConflictErr("TAKEOVER_BUSY", "Interactive takeover is unavailable for this viewport"))
	}
}

func (b *takeoverBridge) monitorObserveTakeover(opCtx context.Context, h *handoff, browserDone <-chan struct{}) {
	_ = b.await(opCtx, h, browserDone)
	b.mu.Lock()
	if h.status == "pending" || h.status == "controlled" {
		b.finishHandoffLocked(h, "released", false)
	}
	state := h.status
	b.mu.Unlock()
	h.opMu.Lock()
	h.opMu.Unlock()
	h.runCleanupOnce(state)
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

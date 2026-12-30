package localtools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// TakeoverGuide describes the additional result of report_blocker and
// request_takeover on a Computer whose owner enabled the private mobile channel.
const TakeoverGuide = "Paired phone mode: ui.humanPage(homeURL) can open a single isolated Agent Chrome tab for phone assistance. Use the returned web refs with v.type, v.click and v.press. On sign-in walls, login dialogs, verification or CAPTCHA, always return await v.reportBlocker(kind) with login_required, verification or captcha. When the user explicitly asks to control an active page or native desktop window themselves, or when a native desktop app shows a login, QR, verification, or authorization prompt, return await v.requestTakeover({kind}) (user_requested, login_required, verification, or captcha) to hand that window to the paired phone. Never solve checks, share codes or ask for a chat reply. Wait for the tool. Only on explicit takeover=returned, re-observe the page (ui.page() without a URL) or desktop window (v.observe()), verify the gate cleared, continue there and check actual results after submission. Report a remaining gate again. Respect rate limits and stop if no handoff is available."

// UserChromeBlockerGuide describes the report_blocker and request_takeover
// handoff flow when the Agent drives the owner's connected everyday Chrome via
// extension-backed ui.page or native desktop windows with a paired phone.
const UserChromeBlockerGuide = "Paired phone mode (extension-connected ui.page in everyday Chrome): on sign-in walls, QR login dialogs, verification, or CAPTCHA inside a ui.page tab, return await v.reportBlocker(kind) with login_required, verification, or captcha so the owner receives an in-chat checkpoint card with a screenshot to save/scan or complete in Chrome; wait for the tool, and only on explicit takeover=returned read ui.page() without a URL, verify the gate cleared, and continue there (report a remaining gate again). For native desktop app windows (ui.window / ui.app), when the user asks to control the window or an in-app login/verification/authorization prompt appears, return await v.requestTakeover({kind}) to hand that desktop window to the paired phone and re-observe only on explicit takeover=returned. Native-window ui.humanPage sessions do not emit an interactive Chrome card—report the blocker, explain what the page asks for, and stop. Never solve checks, share codes, or bypass rate limits."

var takeoverAwaitTickNanos atomic.Int64

const (
	phoneWaitLimit          = 12 * time.Hour
	phoneIdleLimit          = 5 * time.Minute
	phoneConnectionLimit    = 15 * time.Second
	takeoverCoverTimeout    = 2500 * time.Millisecond
	maxTakeoverEndedHistory = 64
)

func phoneChallenge(args json.RawMessage) bool {
	var check struct{ Kind, URL string }
	return json.Unmarshal(args, &check) == nil && takeoverOrigin(check.URL) != "" && (check.Kind == "login_required" || check.Kind == "captcha" || check.Kind == "verification")
}

// One request owns its Agent browser until return. The shared desktop is
// reserved only while the phone actually controls the tab.
type takeoverBridge struct {
	manager      *Manager
	server       *http.Server
	secret       string
	mu           sync.Mutex
	reserving    bool
	current      *handoff
	pending      chan struct{}
	lifecycleSeq uint64
	lifecycleCh  chan struct{}
	ended        []takeoverEndedEvent
}

type takeoverRun struct {
	RunID, ContextKey, TenantID, OwnerActorID, ComputerID, AgentID, AgentActorID, TaskID string
}

type takeoverRequest struct {
	PhoneID, SessionID, RoomID, ID string
	Runs                           []takeoverRun
	Command                        *takeoverCommand
}
type takeoverCommand struct {
	Action          string `json:"action"`
	Lease           string `json:"lease,omitempty"`
	Text            string `json:"text,omitempty"`
	Version         uint64 `json:"version,omitempty"`
	X, Y, ToX, ToY  *float64
	ForceForeground bool `json:"forceForeground,omitempty"`
}

type takeoverCoverRequest struct {
	PhoneID     string        `json:"phoneId"`
	SessionID   string        `json:"sessionId"`
	RoomID      string        `json:"roomId"`
	ID          string        `json:"id"`
	Runs        []takeoverRun `json:"runs"`
	IfNoneMatch string        `json:"ifNoneMatch,omitempty"`
}

type takeoverDecisionSettleRequest struct {
	ID     string `json:"id"`
	RunID  string `json:"runId"`
	Action string `json:"action"`
}

type takeoverDecisionStatusRequest struct {
	ID    string `json:"id"`
	RunID string `json:"runId,omitempty"`
}

type takeoverLifecycleActive struct {
	ID                    string    `json:"id"`
	RunID                 string    `json:"runId"`
	Origin                string    `json:"origin,omitempty"`
	Kind                  string    `json:"kind"`
	Source                string    `json:"source"`
	AppName               string    `json:"appName"`
	BundleID              string    `json:"bundleId,omitempty"`
	SessionID             string    `json:"sessionId,omitempty"`
	ExpiresAt             time.Time `json:"expiresAt"`
	Status                string    `json:"status"`
	CanTakeover           bool      `json:"canTakeover"`
	HasCover              bool      `json:"hasCover"`
	OriginatedFromObserve bool      `json:"originatedFromObserve,omitempty"`
}

type takeoverEndedEvent struct {
	Sequence      uint64 `json:"sequence,omitempty"`
	ID            string `json:"id"`
	RunID         string `json:"runId"`
	Status        string `json:"status"`
	StoppedByUser bool   `json:"stoppedByUser,omitempty"`
}

type takeoverLifecycleSnapshot struct {
	Sequence    uint64                   `json:"sequence"`
	Active      *takeoverLifecycleActive `json:"active,omitempty"`
	Ended       *takeoverEndedEvent      `json:"ended,omitempty"`
	EndedEvents []takeoverEndedEvent     `json:"endedEvents,omitempty"`
}

type handoffPage interface {
	frame(context.Context) (takeoverFrame, error)
	input(context.Context, string, float64, float64, float64, float64, string) error
	validate(context.Context) error
}

// continuousKeyboardPage is optionally implemented by pages that can verify
// after a keyboard action that the same editable control still holds focus
// inside an unchanged viewport, allowing consecutive keystrokes without a full
// screenshot round-trip.
type continuousKeyboardPage interface {
	keyInputKeepFocus(ctx context.Context, action, text string) (focus string, keepReady bool, err error)
}

type takeoverFrame struct {
	Image        []byte `json:"image"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Focus        string `json:"focus"`
	Version      uint64 `json:"version"`
	InputBlocked string `json:"inputBlocked,omitempty"`
}

type takeoverInputResult struct {
	Focus        string `json:"focus,omitempty"`
	Version      uint64 `json:"version,omitempty"`
	InputBlocked string `json:"inputBlocked,omitempty"`
}

// Lock ordering invariant: whenever both handoff.opMu and takeoverBridge.mu are
// needed, ALWAYS acquire handoff.opMu BEFORE takeoverBridge.mu. Never hold
// takeoverBridge.mu across blocking CDP or browser I/O.
type handoff struct {
	opMu                     sync.Mutex
	ctx                      context.Context
	opCtx                    context.Context
	opCancel                 context.CancelFunc
	run                      takeoverRun
	id, origin, kind, status string
	expires                  time.Time
	done                     chan struct{}
	page                     handoffPage
	phone, session, lease    string
	last                     time.Time
	lastInput                time.Time
	desktop                  chan struct{}
	hasDesktop               bool
	version                  uint64
	digest                   [32]byte
	focus                    string
	inputBlocked             string
	ready                    bool
	keyReady                 bool
	sessionID                string
	appName                  string
	bundleID                 string
	source                   string
	nonInteractive           bool
	allowBlindKeyboard       bool
	originatedFromObserve    bool
	cleanupOnce              sync.Once
	cleanupFn                func(state string)
	validateFn               func(context.Context) error
	coverJPEG                []byte
	coverWidth               int
	coverHeight              int
	coverETag                string
}

func (h *handoff) runCleanupOnce(state string) {
	if h == nil || h.cleanupFn == nil {
		return
	}
	h.cleanupOnce.Do(func() {
		h.cleanupFn(state)
	})
}

func (h *handoff) workBase() context.Context {
	if h != nil && h.opCtx != nil {
		return h.opCtx
	}
	if h != nil && h.ctx != nil {
		return h.ctx
	}
	return context.Background()
}

func (h *handoff) effectiveSource() string {
	if h != nil && h.source != "" {
		return h.source
	}
	return liveViewportSourceAgentBrowser
}

func (h *handoff) allowsInteractiveControl() bool {
	return h != nil && !h.nonInteractive
}

func startTakeover(path, secret string) (*takeoverBridge, error) {
	if path == "" && secret == "" {
		return nil, nil
	}
	if len(secret) < 32 {
		return nil, errors.New("invalid private browser takeover configuration")
	}
	listener, err := listenTakeoverBridge(path)
	if err != nil {
		return nil, err
	}
	b := &takeoverBridge{secret: secret}
	b.server = &http.Server{Handler: b, ReadTimeout: 3 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 20 * time.Second, MaxHeaderBytes: 4096}
	go func() { _ = b.server.Serve(listener) }()
	return b, nil
}

func (b *takeoverBridge) wakeLifecycleLocked() {
	if b.lifecycleCh != nil {
		close(b.lifecycleCh)
		b.lifecycleCh = nil
	}
}

func (b *takeoverBridge) notifyLifecycleLocked() {
	b.lifecycleSeq++
	b.wakeLifecycleLocked()
}

func (b *takeoverBridge) recordEndedLocked(h *handoff, stoppedByUser bool) {
	if h == nil {
		return
	}
	b.lifecycleSeq++
	if !h.originatedFromObserve {
		ev := takeoverEndedEvent{
			Sequence:      b.lifecycleSeq,
			ID:            h.id,
			RunID:         h.run.RunID,
			Status:        h.status,
			StoppedByUser: stoppedByUser,
		}
		b.ended = append(b.ended, ev)
		if len(b.ended) > maxTakeoverEndedHistory {
			b.ended = append([]takeoverEndedEvent(nil), b.ended[len(b.ended)-maxTakeoverEndedHistory:]...)
		}
	}
	b.wakeLifecycleLocked()
}

func (b *takeoverBridge) findEndedLocked(id string) (takeoverEndedEvent, bool) {
	for i := len(b.ended) - 1; i >= 0; i-- {
		if b.ended[i].ID == id {
			return b.ended[i], true
		}
	}
	return takeoverEndedEvent{}, false
}

func (b *takeoverBridge) finishHandoffLocked(h *handoff, state string, stoppedByUser bool) {
	if h == nil {
		return
	}
	wasActive := h.status == "pending" || h.status == "controlled"
	h.finish(state)
	if wasActive && h.status != "pending" && h.status != "controlled" {
		b.recordEndedLocked(h, stoppedByUser)
	}
}

func (b *takeoverBridge) revoke() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.current != nil {
		b.finishHandoffLocked(b.current, "cancelled", true)
	}
}

func (h *handoff) finish(state string) {
	if h.status != "pending" && h.status != "controlled" {
		return
	}
	h.status = state
	h.clear()
	h.page = nil
	h.validateFn = nil
	if h.opCancel != nil {
		h.opCancel()
	}
	close(h.done)
}
func (h *handoff) clear() {
	if h.hasDesktop {
		<-h.desktop
		h.hasDesktop = false
	}
	if lc, ok := h.page.(takeoverLeaseCleanup); ok {
		lc.onLeaseCleared()
	}
	h.lease, h.phone, h.session = "", "", ""
	h.focus = ""
	h.inputBlocked = ""
	h.ready = false
	h.keyReady = false
}

func (b *takeoverBridge) revalidatePending() {
	if b == nil {
		return
	}
	b.mu.Lock()
	h := b.current
	if h == nil || h.status != "pending" || h.allowsInteractiveControl() || h.validateFn == nil {
		b.mu.Unlock()
		return
	}
	validateFn := h.validateFn
	baseCtx := h.workBase()
	b.mu.Unlock()

	h.opMu.Lock()
	defer h.opMu.Unlock()
	if validateFn(baseCtx) != nil {
		b.mu.Lock()
		if h.status == "pending" {
			b.finishHandoffLocked(h, "lost", false)
		}
		b.mu.Unlock()
	}
}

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

func (op *operation) offerTakeover(ctx context.Context, args json.RawMessage) (json.RawMessage, bool) {
	var check struct{ Kind, URL string }
	if !phoneChallenge(args) || json.Unmarshal(args, &check) != nil {
		return nil, false
	}
	return op.offerBrowserTakeoverWithKind(ctx, check.Kind, check.URL, false)
}

func (op *operation) takeoverBusyResult() json.RawMessage {
	res, _ := json.Marshal(map[string]any{
		"isError": true,
		"content": []map[string]string{{"type": "text", "text": "TAKEOVER_BUSY: another phone takeover session is already active; wait until it finishes and retry."}},
		"structuredContent": map[string]string{
			"code":     "TAKEOVER_BUSY",
			"takeover": "busy",
		},
	})
	return res
}

func (op *operation) resolveDesktopWindowForTakeover(reqPID int, reqWID uint32) (pid int, wid uint32, appName, bundleID string) {
	snap := op.viewportSnapshot()
	if reqPID > 0 && reqWID > 0 {
		if snap.source == liveViewportSourceDesktopWindow && snap.pid == reqPID && snap.windowID == reqWID {
			return reqPID, reqWID, snap.appName, snap.bundleID
		}
		if op.manager != nil {
			op.manager.computerUseMu.Lock()
			if w, ok := op.manager.computerUseWindows[op][reqWID]; ok && w.pid == reqPID {
				appName, bundleID = w.appName, w.bundleID
			}
			op.manager.computerUseMu.Unlock()
		}
		return reqPID, reqWID, appName, bundleID
	}
	if snap.source == liveViewportSourceDesktopWindow && snap.pid > 0 && snap.windowID > 0 {
		return snap.pid, snap.windowID, snap.appName, snap.bundleID
	}
	if op.manager != nil {
		op.manager.computerUseMu.Lock()
		for _, w := range op.manager.computerUseWindows[op] {
			if w.pid > 0 && w.windowID > 0 {
				pid, wid, appName, bundleID = w.pid, w.windowID, w.appName, w.bundleID
				break
			}
		}
		op.manager.computerUseMu.Unlock()
	}
	return pid, wid, appName, bundleID
}

// offerRequestTakeover handles the unified request_takeover handoff primitive
// across native desktop windows (desktop_window), isolated Agent browsers
// (agent_browser), and everyday Chrome read-only checkpoint cards (user_chrome).
func (op *operation) offerRequestTakeover(ctx context.Context, args json.RawMessage) (json.RawMessage, bool) {
	b := op.manager.takeover
	if b == nil {
		return nil, false
	}
	params, ok := parseTakeoverRequestParams(args)
	if !ok {
		return nil, false
	}
	snap := op.viewportSnapshot()
	// Route explicitly specified desktop window, or current desktop_window viewport
	// when no browser URL is specified.
	if params.PID > 0 && params.WindowID > 0 {
		return op.offerDesktopWindowTakeover(ctx, params.Kind, params.PID, params.WindowID)
	}
	if params.URL != "" && takeoverOrigin(params.URL) != "" {
		return op.offerBrowserTakeoverWithKind(ctx, params.Kind, params.URL, true)
	}
	if snap.source == liveViewportSourceDesktopWindow && snap.pid > 0 && snap.windowID > 0 {
		return op.offerDesktopWindowTakeover(ctx, params.Kind, snap.pid, snap.windowID)
	}
	if snap.source == liveViewportSourceAgentBrowser || snap.source == liveViewportSourceUserChrome {
		if observed, _ := op.pages.current(); takeoverOrigin(observed) != "" {
			return op.offerBrowserTakeoverWithKind(ctx, params.Kind, observed, true)
		}
	}
	if pid, wid, _, _ := op.resolveDesktopWindowForTakeover(0, 0); pid > 0 && wid > 0 {
		return op.offerDesktopWindowTakeover(ctx, params.Kind, pid, wid)
	}
	return nil, false
}

// offerDesktopWindowTakeover publishes a persistent white card with a
// background static cover JPEG for a native desktop window (never holding
// desktopLane while waiting; desktopLane is only acquired while controlled).
func (op *operation) offerDesktopWindowTakeover(ctx context.Context, kind string, reqPID int, reqWID uint32) (json.RawMessage, bool) {
	b := op.manager.takeover
	if b == nil || op.live {
		return nil, false
	}
	if !desktopWindowTakeoverSupported() && op.manager.desktopTakeoverBackendFn == nil {
		return nil, false
	}
	pid, wid, appName, bundleID := op.resolveDesktopWindowForTakeover(reqPID, reqWID)
	if pid <= 0 || wid == 0 {
		return nil, false
	}
	if op.manager.isSharedEverydayBrowserPID(pid) {
		return nil, false
	}
	s := op.spec
	run := takeoverRun{RunID: s.ExecutionRunRef, ContextKey: s.ScopeID, TenantID: s.TenantID, OwnerActorID: s.OwnerActorID, ComputerID: s.ComputerID, AgentID: s.AgentID}
	if !completeRunKey(run) {
		return nil, false
	}
	wait, stop := schedulingContext(ctx)
	defer stop()
	expires := time.Now().Add(phoneWaitLimit)
	if d, ok := wait.Deadline(); ok && d.Add(-5*time.Second).Before(expires) {
		expires = d.Add(-5 * time.Second)
	}
	if time.Until(expires) < 10*time.Second {
		return nil, false
	}

	b.mu.Lock()
	occupied := b.reserving || (b.current != nil && (b.current.status == "pending" || b.current.status == "controlled"))
	if !occupied {
		b.reserving = true
	}
	b.mu.Unlock()
	if occupied {
		return op.takeoverBusyResult(), true
	}
	published := false
	defer func() {
		if !published {
			b.mu.Lock()
			b.reserving = false
			b.mu.Unlock()
		}
	}()

	backend := op.manager.newDesktopWindowBackend()
	if backend == nil {
		return nil, false
	}
	if appName == "" {
		if bundleID != "" {
			appName = bundleID
		} else {
			appName = "Desktop"
		}
	}
	page := newDesktopWindowTakeoverPage(pid, wid, appName, bundleID, backend)

	// Confirm the window exists before publishing a persistent chat card.
	checkCtx, checkCancel := context.WithTimeout(wait, 3*time.Second)
	validateErr := page.validate(checkCtx)
	checkCancel()
	if validateErr != nil {
		if berr, ok := asTakeoverBridgeErr(validateErr); !ok || berr.HTTPStatus == http.StatusGone {
			return nil, false
		}
	}

	// Capture one background static cover JPEG without stealing focus or
	// holding desktopLane.
	var coverJPEG []byte
	var coverWidth, coverHeight int
	var coverETag string
	coverCtx, coverCancel := context.WithTimeout(wait, takeoverCoverTimeout)
	var rawCover []byte
	var cw, ch int
	var coverErr error
	if op.manager.captureLiveViewportFrameFn != nil {
		rawCover, cw, ch, coverErr = op.manager.captureLiveViewportFrameFn(coverCtx, op, liveViewportCaptureSpec{
			Source:   liveViewportSourceDesktopWindow,
			WindowID: wid,
			PID:      pid,
			BundleID: bundleID,
			MaxWidth: liveViewportDefaultMaxWidth,
			Quality:  liveViewportDefaultQuality,
		})
	} else {
		rawCover, cw, ch, coverErr = backend.captureFrame(coverCtx, pid, wid)
	}
	if coverErr == nil && len(rawCover) > 0 && cw > 0 && ch > 0 && len(rawCover) <= liveViewportMaxFrameBytes {
		sum := sha256.Sum256(rawCover)
		coverJPEG = rawCover
		coverWidth = cw
		coverHeight = ch
		coverETag = fmt.Sprintf(`"cover-%x"`, sum[:8])
	}
	coverCancel()
	if wait.Err() != nil || (op.ctx != nil && op.ctx.Err() != nil) {
		return nil, false
	}

	snap := op.viewportSnapshot()
	handoffCtx, handoffCancel := context.WithCancel(wait)
	defer handoffCancel()
	h := &handoff{
		desktop:            op.manager.lane(desktopLane),
		ctx:                wait,
		opCtx:              handoffCtx,
		opCancel:           handoffCancel,
		run:                run,
		id:                 rand.Text(),
		origin:             "",
		kind:               kind,
		status:             "pending",
		expires:            expires,
		done:               make(chan struct{}),
		page:               page,
		sessionID:          snap.sessionID,
		appName:            appName,
		bundleID:           bundleID,
		source:             liveViewportSourceDesktopWindow,
		allowBlindKeyboard: true,
		coverJPEG:          coverJPEG,
		coverWidth:         coverWidth,
		coverHeight:        coverHeight,
		coverETag:          coverETag,
	}
	b.mu.Lock()
	b.current = h
	b.reserving = false
	published = true
	b.notifyPending()
	b.notifyLifecycleLocked()
	b.mu.Unlock()

	opCtx := op.ctx
	if opCtx == nil {
		opCtx = context.Background()
	}
	stoppedByUser := b.await(opCtx, h, nil)
	b.mu.Lock()
	b.finishHandoffLocked(h, "expired", stoppedByUser)
	state := h.status
	b.mu.Unlock()
	h.opMu.Lock()
	h.opMu.Unlock()

	// Always invalidate cached CUA snapshots after user desktop interaction.
	if op.pauseGate != nil {
		op.pauseGate.BumpRevision()
	}
	op.invalidateCuaSnapshotsAfterPause()

	text := "Desktop window takeover ended without a confirmed return. Stop here and report the current status to the user."
	if state == "returned" {
		text = "takeover=returned. The user returned control of the desktop window. Re-observe the window with ui.window(pid, window_id).observe() or app.observe() to verify the current state before continuing."
	}
	result, _ := json.Marshal(map[string]any{
		"content":           []map[string]string{{"type": "text", "text": text}},
		"structuredContent": map[string]string{"takeover": state},
	})
	return result, true
}

func (op *operation) offerBrowserTakeoverWithKind(ctx context.Context, kind, rawURL string, reportBusy bool) (json.RawMessage, bool) {
	b := op.manager.takeover
	if b == nil {
		return nil, false
	}
	if takeoverOrigin(rawURL) == "" {
		return nil, false
	}
	s := op.spec
	run := takeoverRun{RunID: s.ExecutionRunRef, ContextKey: s.ScopeID, TenantID: s.TenantID, OwnerActorID: s.OwnerActorID, ComputerID: s.ComputerID, AgentID: s.AgentID}
	if run.RunID == "" || run.ContextKey == "" || run.AgentID == "" || run.OwnerActorID == "" || run.TenantID == "" || run.ComputerID == "" {
		return nil, false
	}
	wait, stop := schedulingContext(ctx)
	defer stop()
	expires := time.Now().Add(phoneWaitLimit)
	if d, ok := wait.Deadline(); ok && d.Add(-5*time.Second).Before(expires) {
		expires = d.Add(-5 * time.Second)
	}
	if time.Until(expires) < 10*time.Second {
		return nil, false
	}
	if op.isUserChromeBlockerEligible() {
		return op.offerUserChromeBlocker(wait, kind, rawURL, run, expires)
	}
	pinCtx, cancel := context.WithTimeout(wait, 15*time.Second)
	desktop, release, err := op.manager.holdLane(pinCtx, desktopLane)
	if err != nil {
		cancel()
		return nil, false
	}
	b.mu.Lock()
	occupied := b.reserving || (b.current != nil && (b.current.status == "pending" || b.current.status == "controlled"))
	if !occupied {
		b.reserving = true
	}
	b.mu.Unlock()
	if occupied {
		release()
		cancel()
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
			b.mu.Unlock()
		}
	}()
	op.viewportTakeoverBusy.Store(true)
	defer op.viewportTakeoverBusy.Store(false)
	var p *takeoverPage
	if op.manager.pinTakeoverPageFn != nil {
		p, err = op.manager.pinTakeoverPageFn(desktop, op, rawURL)
	} else {
		p, err = op.pinTakeoverPage(desktop, rawURL)
	}
	cancel()
	// Release desktopLane immediately after pinning the tab so a slow cover
	// screenshot or JPEG encode never blocks other Agents, while b.reserving
	// still prevents a concurrent offerTakeover from taking or overwriting the slot.
	release()
	if err != nil {
		return nil, false
	}
	defer p.close()
	// Capture one static read-only cover JPEG on an isolated CDP connection
	// before setPhoneViewport is ever called so chat cards can render a preview
	// without claiming, resizing, or risking poisoning the control WebSocket.
	var coverJPEG []byte
	var coverWidth, coverHeight int
	var coverETag string
	coverCtx, coverCancel := context.WithTimeout(wait, takeoverCoverTimeout)
	var rawCover []byte
	var w, ch int
	var coverErr error
	if op.manager.captureTakeoverCoverFn != nil {
		rawCover, w, ch, coverErr = op.manager.captureTakeoverCoverFn(coverCtx, p)
	} else {
		rawCover, w, ch, coverErr = p.captureCover(coverCtx)
	}
	if coverErr == nil && len(rawCover) > 0 && w > 0 && ch > 0 {
		sum := sha256.Sum256(rawCover)
		coverJPEG = rawCover
		coverWidth = w
		coverHeight = ch
		coverETag = fmt.Sprintf(`"cover-%x"`, sum[:8])
	}
	coverCancel()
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
		desktop:     op.manager.lane(desktopLane),
		ctx:         wait,
		opCtx:       handoffCtx,
		opCancel:    handoffCancel,
		run:         run,
		id:          rand.Text(),
		origin:      p.origin,
		kind:        kind,
		status:      "pending",
		expires:     expires,
		done:        make(chan struct{}),
		page:        p,
		sessionID:   snap.sessionID,
		appName:     appName,
		bundleID:    bundleID,
		source:      liveViewportSourceAgentBrowser,
		coverJPEG:   coverJPEG,
		coverWidth:  coverWidth,
		coverHeight: coverHeight,
		coverETag:   coverETag,
	}
	b.mu.Lock()
	b.current = h
	b.reserving = false
	published = true
	b.notifyPending()
	b.notifyLifecycleLocked()
	b.mu.Unlock()
	var browserDone <-chan struct{}
	if op.nativeBrowser != nil {
		browserDone = op.nativeBrowser.done
	}
	stoppedByUser := b.await(op.ctx, h, browserDone)
	b.mu.Lock()
	b.finishHandoffLocked(h, "expired", stoppedByUser)
	state := h.status
	b.mu.Unlock()
	// Drain any in-flight page operation before returning the tab to the Agent
	// or closing the takeover CDP session.
	h.opMu.Lock()
	h.opMu.Unlock()
	text := "Browser takeover ended without a confirmed return. Stop here. Do not inspect, reopen or act on this page."
	op.mu.Lock()
	if state == "returned" {
		if op.chromeBlocked == kind {
			op.chromeBlocked = ""
		}
		text = "takeover=returned. The user returned the original tab. Verification is not confirmed. Read the current page with ui.page() without a URL. If still blocked, report the check again. Otherwise continue this task on that tab only. Verify search results after submission; read back uncertain actions before retrying."
	} else if kind != "user_requested" {
		op.takeoverStopped = true
		op.chromeBlocked = kind
	}
	op.mu.Unlock()
	result, _ := json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "structuredContent": map[string]string{"takeover": state}})
	return result, true
}

// offerUserChromeBlocker publishes a non-interactive static-cover checkpoint
// card (canTakeover=false) for an everyday-Chrome sign-in, QR, or verification
// blocker while keeping the owner's Chrome tab intact and never holding desktopLane.
func (op *operation) offerUserChromeBlocker(wait context.Context, kind, rawURL string, run takeoverRun, expires time.Time) (json.RawMessage, bool) {
	b := op.manager.takeover
	origin := takeoverOrigin(rawURL)
	if b == nil || origin == "" || op.live {
		return nil, false
	}
	b.mu.Lock()
	occupied := b.reserving || (b.current != nil && (b.current.status == "pending" || b.current.status == "controlled"))
	if !occupied {
		b.reserving = true
	}
	b.mu.Unlock()
	if occupied {
		return nil, false
	}
	published := false
	defer func() {
		if !published {
			b.mu.Lock()
			b.reserving = false
			b.mu.Unlock()
		}
	}()
	op.viewportTakeoverBusy.Store(true)
	defer op.viewportTakeoverBusy.Store(false)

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
	if laneCtx, releaseLane, laneErr := op.manager.holdLane(coverCtx, browserLane(op.spec.AgentID)); laneErr == nil {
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
	} else {
		op.takeoverStopped = true
		op.chromeBlocked = kind
	}
	op.mu.Unlock()
	result, _ := json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "structuredContent": map[string]string{"takeover": state}})
	return result, true
}

// A disconnected phone relinquishes control even if no other client polls.
// Reports true when the enclosing Operation context was cancelled.
func (b *takeoverBridge) await(operation context.Context, h *handoff, browserDone <-chan struct{}) bool {
	timer := time.NewTimer(time.Until(h.expires))
	defer timer.Stop()
	beat, _ := h.ctx.Value(responseHeartbeatKey{}).(func() error)
	lastBeat := time.Now()
	tickInterval := time.Duration(takeoverAwaitTickNanos.Load())
	if tickInterval <= 0 {
		tickInterval = 5 * time.Second
	}
	tick := time.NewTicker(tickInterval)
	defer tick.Stop()
	for {
		select {
		case <-h.done:
			return false
		case <-timer.C:
			return false
		case <-h.ctx.Done():
			return operation.Err() != nil
		case <-operation.Done():
			return true
		case <-browserDone:
			b.mu.Lock()
			b.finishHandoffLocked(h, "lost", false)
			b.mu.Unlock()
			return false
		case now := <-tick.C:
			if beat != nil && now.Sub(lastBeat) >= 15*time.Second {
				if beat() != nil {
					return false
				}
				lastBeat = now
			}
			b.mu.Lock()
			needRelease := h.status == "controlled" && h.isInactiveLocked(now)
			needValidate := h.status == "pending" && !h.allowsInteractiveControl() && h.validateFn != nil
			validateFn := h.validateFn
			baseCtx := h.workBase()
			b.mu.Unlock()
			if needRelease {
				if h.opMu.TryLock() {
					b.releaseInactiveWithOpLock(h, now)
					h.opMu.Unlock()
				}
			} else if needValidate {
				if h.opMu.TryLock() {
					err := validateFn(baseCtx)
					if err != nil {
						b.mu.Lock()
						if h.status == "pending" {
							b.finishHandoffLocked(h, "lost", false)
						}
						b.mu.Unlock()
						h.opMu.Unlock()
						return false
					}
					h.opMu.Unlock()
				}
			}
		}
	}
}

type phoneViewport interface {
	setPhoneViewport(context.Context) error
	restoreViewport(context.Context) error
}

func (h *handoff) isInactiveLocked(now time.Time) bool {
	return h.status == "controlled" && (now.Sub(h.last) >= phoneConnectionLimit || now.Sub(h.lastInput) >= phoneIdleLimit)
}

// releaseInactiveWithOpLock releases an idle/disconnected phone lease while
// holding h.opMu (and NOT b.mu) so viewport restoration never blocks b.mu.
func (b *takeoverBridge) releaseInactiveWithOpLock(h *handoff, now time.Time) {
	b.mu.Lock()
	if !h.isInactiveLocked(now) {
		b.mu.Unlock()
		return
	}
	page := h.page
	lease := h.lease
	baseCtx := h.workBase()
	b.mu.Unlock()

	var restoreErr error
	if p, ok := page.(phoneViewport); ok {
		ctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
		restoreErr = p.restoreViewport(ctx)
		cancel()
	}

	b.mu.Lock()
	var cleanupState string
	if h.status == "controlled" && h.lease == lease {
		if restoreErr != nil {
			b.finishHandoffLocked(h, "lost", false)
			cleanupState = "lost"
		} else if h.originatedFromObserve {
			// Observe-originated takeover has no chat decision card; destroy
			// the temporary handle and drop back to observing (paused: true).
			b.finishHandoffLocked(h, "released", false)
			cleanupState = "released"
		} else {
			h.clear()
			h.status = "pending"
			b.notifyPending()
			b.notifyLifecycleLocked()
		}
	}
	b.mu.Unlock()
	if cleanupState != "" {
		h.runCleanupOnce(cleanupState)
	}
}

// Called with mu held. A single broadcast wakes all current waiters,
// including a Gateway reconnecting during an earlier wait.
func (b *takeoverBridge) notifyPending() {
	if b.pending != nil {
		close(b.pending)
		b.pending = nil
	}
}

func (b *takeoverBridge) pendingID() string {
	h := b.current
	if h == nil || h.originatedFromObserve || h.status != "pending" || (h.ctx != nil && h.ctx.Err() != nil) || !time.Now().Before(h.expires) {
		return ""
	}
	return h.id
}

func (b *takeoverBridge) waitPending(ctx context.Context, previous string) {
	b.mu.Lock()
	if id := b.pendingID(); id != "" && id != previous {
		b.mu.Unlock()
		return
	}
	if b.pending == nil {
		b.pending = make(chan struct{})
	}
	pending := b.pending
	b.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-pending:
	case <-time.After(time.Minute):
	}
}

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
	if h != nil && h.isInactiveLocked(now) {
		b.mu.Unlock()
		if h.opMu.TryLock() {
			b.releaseInactiveWithOpLock(h, now)
			h.opMu.Unlock()
		}
		b.mu.Lock()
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
	snap.Active = &takeoverLifecycleActive{
		ID:                    h.id,
		RunID:                 h.run.RunID,
		Origin:                h.origin,
		Kind:                  h.kind,
		Source:                h.effectiveSource(),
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

	now := time.Now()
	b.releaseInactiveWithOpLock(h, now)

	b.mu.Lock()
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
	if validateErr != nil {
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
	needRelease := h.isInactiveLocked(now)
	needValidate := h.status == "pending" && !h.allowsInteractiveControl() && h.validateFn != nil
	if !needRelease && !needValidate {
		if h.status != "pending" && h.status != "controlled" {
			status := h.status
			b.mu.Unlock()
			writeTakeoverDecisionGone(w, status, false)
			return
		}
		if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
			b.finishHandoffLocked(h, "expired", false)
			b.mu.Unlock()
			writeTakeoverDecisionGone(w, "expired", false)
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
	b.mu.Unlock()

	h.opMu.Lock()
	defer h.opMu.Unlock()
	if needRelease {
		b.releaseInactiveWithOpLock(h, now)
	}
	var validateErr error
	if needValidate && validateFn != nil {
		validateErr = validateFn(baseCtx)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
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

// Only TeamHub knows which active runs this phone may operate. Never use
// coordinates, a URL or a browser identifier supplied by the client to route.
func (b *takeoverBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+b.secret)) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method == http.MethodGet && (r.URL.Path == "/browser-takeover/pending" || r.URL.Path == "/browser-takeover/wait") {
		if r.URL.Path == "/browser-takeover/wait" {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(70 * time.Second))
			b.waitPending(r.Context(), r.Header.Get("X-Previous-Takeover"))
			if r.Context().Err() != nil {
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		b.mu.Lock()
		notice := map[string]string{}
		if id := b.pendingID(); id != "" {
			notice["id"], notice["runId"] = id, b.current.run.RunID
			if b.current.origin != "" {
				notice["origin"] = b.current.origin
			}
			if b.current.appName != "" {
				notice["appName"] = b.current.appName
			}
		}
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(notice)
		return
	}
	if r.Method == http.MethodGet && (r.URL.Path == "/browser-takeover/lifecycle" || r.URL.Path == "/browser-takeover/lifecycle/wait") {
		rawPrev := strings.TrimSpace(r.Header.Get("X-Previous-Sequence"))
		prevSeq, parseErr := strconv.ParseUint(rawPrev, 10, 64)
		hasPrev := rawPrev != "" && parseErr == nil
		if r.URL.Path == "/browser-takeover/lifecycle/wait" {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(70 * time.Second))
			b.waitLifecycle(r.Context(), prevSeq, hasPrev)
			if r.Context().Err() != nil {
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		snap := b.lifecycleSnapshot(prevSeq, hasPrev)
		_ = json.NewEncoder(w).Encode(snap)
		return
	}
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case "/live-viewport":
			b.serveLiveViewport(w, r)
			return
		case "/live-viewport/frame":
			b.serveLiveViewportFrame(w, r)
			return
		case "/live-viewport/control":
			b.serveLiveViewportControl(w, r)
			return
		case "/browser-takeover/cover":
			b.serveTakeoverCover(w, r)
			return
		case "/browser-takeover/decision-settle":
			b.serveDecisionSettle(w, r)
			return
		case "/browser-takeover/decision-status":
			b.serveDecisionStatus(w, r)
			return
		}
	}
	if r.Method != http.MethodPost || r.URL.Path != "/browser-takeover" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var req takeoverRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil || req.PhoneID == "" || req.SessionID == "" || req.RoomID == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	result, status, fromObserve := b.handleWithMeta(r.Context(), req)
	if fromObserve && status == http.StatusOK {
		w.Header().Set("X-Takeover-Originated-From-Observe", "true")
	}
	writeTakeoverBridgeResponse(w, status, result)
}

func writeTakeoverBridgeResponse(w http.ResponseWriter, status int, result any) {
	if status == http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(result)
		return
	}
	if berr, ok := result.(*takeoverBridgeErr); ok && berr != nil && berr.Code != "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code":    berr.Code,
			"message": berr.Message,
		})
		return
	}
	w.WriteHeader(status)
}

func (b *takeoverBridge) handle(ctx context.Context, req takeoverRequest) (any, int) {
	res, status, _ := b.handleWithMeta(ctx, req)
	return res, status
}

func (b *takeoverBridge) handleWithMeta(ctx context.Context, req takeoverRequest) (any, int, bool) {
	b.mu.Lock()
	h := b.current
	var matched *handoff
	var task string
	if h != nil {
		for _, run := range req.Runs {
			candidateTask := run.TaskID
			run.TaskID = ""
			run.AgentActorID = ""
			if run == h.run {
				matched = h
				task = candidateTask
				break
			}
		}
	}
	if matched == nil {
		b.mu.Unlock()
		if req.Command == nil {
			return map[string]any{"takeover": nil}, 200, false
		}
		return nil, 403, false
	}
	fromObserve := matched.originatedFromObserve
	if req.Command == nil {
		now := time.Now()
		if matched.ctx != nil && (matched.ctx.Err() != nil || !now.Before(matched.expires)) {
			b.finishHandoffLocked(matched, "expired", false)
		}
		if matched.isInactiveLocked(now) {
			b.mu.Unlock()
			matched.opMu.Lock()
			b.releaseInactiveWithOpLock(matched, now)
			matched.opMu.Unlock()
			b.mu.Lock()
		}
		if !matched.allowsInteractiveControl() || (matched.status != "pending" && matched.status != "controlled") {
			b.mu.Unlock()
			return map[string]any{"takeover": nil}, 200, fromObserve
		}
		source := matched.effectiveSource()
		state := map[string]any{
			"id":        matched.id,
			"kind":      matched.kind,
			"status":    matched.status,
			"expiresAt": matched.expires.UTC(),
			"hasCover":  len(matched.coverJPEG) > 0,
			"source":    source,
		}
		if matched.origin != "" {
			state["origin"] = matched.origin
		}
		if matched.appName != "" {
			state["appName"] = matched.appName
		}
		if matched.bundleID != "" {
			state["bundleId"] = matched.bundleID
		}
		if matched.allowBlindKeyboard {
			state["allowBlindKeyboard"] = true
		}
		if matched.originatedFromObserve {
			state["originatedFromObserve"] = true
		}
		if task != "" {
			state["taskId"] = task
		}
		needDesktopBusy := source == liveViewportSourceDesktopWindow && b.manager != nil
		b.mu.Unlock()
		if needDesktopBusy {
			busyCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			busy := b.manager.isDesktopBusyForTakeover(busyCtx)
			cancel()
			if busy {
				state["desktopBusy"] = true
			}
		}
		return map[string]any{"takeover": state}, 200, fromObserve
	}
	b.mu.Unlock()

	matched.opMu.Lock()
	defer matched.opMu.Unlock()
	res, status := b.applyWithOpLock(ctx, matched, req)
	return res, status, fromObserve
}

// applyWithOpLock executes a mutating or frame-capture takeover command while
// holding h.opMu and NEVER holding b.mu across blocking CDP or browser I/O.
func (b *takeoverBridge) applyWithOpLock(ctx context.Context, h *handoff, r takeoverRequest) (any, int) {
	now := time.Now()
	b.releaseInactiveWithOpLock(h, now)

	c := r.Command
	b.mu.Lock()
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
	}
	if r.ID != h.id || (h.allowsInteractiveControl() && h.page == nil) {
		b.mu.Unlock()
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

	// handlePageErrLocked maps page errors into structured 409A / 409B / 410
	// outcomes while respecting persistent-card vs observe-upgrade lifecycles.
	// Caller holds b.mu; returns cleanupState if h.runCleanupOnce must be
	// invoked after releasing b.mu.
	handlePageErrLocked := func(err error, page handoffPage) (any, int, string, bool) {
		if berr, ok := asTakeoverBridgeErr(err); ok {
			if berr.HTTPStatus == http.StatusConflict {
				if berr.ReleaseToPending {
					if h.originatedFromObserve {
						b.finishHandoffLocked(h, "released", false)
						return berr, http.StatusConflict, "released", true
					}
					h.clear()
					h.status = "pending"
					b.notifyPending()
					b.notifyLifecycleLocked()
					return berr, http.StatusConflict, "", true
				}
				return berr, http.StatusConflict, "", false
			}
			if berr.HTTPStatus == http.StatusGone {
				b.finishHandoffLocked(h, "lost", false)
				return berr, http.StatusGone, "lost", false
			}
		}
		if errors.Is(err, errTakeoverStale) {
			return newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting"), http.StatusConflict, "", false
		}
		b.finishHandoffLocked(h, "lost", false)
		return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), http.StatusGone, "lost", false
	}

	if c.Action == "claim" {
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
		b.mu.Unlock()

		var resized bool
		var err error
		if cp, ok := page.(claimablePage); ok {
			err = cp.claim(work, c.ForceForeground)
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
		if err != nil {
			if berr, ok := asTakeoverBridgeErr(err); ok && berr.HTTPStatus == http.StatusConflict {
				if berr.ReleaseToPending {
					if h.originatedFromObserve {
						b.finishHandoffLocked(h, "released", false)
						b.mu.Unlock()
						h.runCleanupOnce("released")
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
			h.runCleanupOnce("lost")
			if berr, ok := asTakeoverBridgeErr(err); ok && berr.HTTPStatus == http.StatusGone {
				return berr, 410
			}
			return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
		}
		if h.status != "pending" && h.status != "controlled" {
			b.mu.Unlock()
			if lc, ok := page.(takeoverLeaseCleanup); ok {
				lc.onLeaseCleared()
			}
			if resized {
				if p, ok := page.(phoneViewport); ok {
					rCtx, rCancel := context.WithTimeout(context.Background(), time.Second)
					_ = p.restoreViewport(rCtx)
					rCancel()
				}
			}
			return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
		}
		h.lastInput = now
		h.phone, h.session, h.lease, h.last, h.status, h.ready, h.keyReady = r.PhoneID, r.SessionID, rand.Text(), now, "controlled", false, false
		lease := h.lease
		b.mu.Unlock()
		return map[string]string{"lease": lease}, 200
	}

	// Lease-less return or cancel settles a pending takeover directly from the
	// inline chat card without claiming or resizing the desktop tab.
	if (c.Action == "return" || c.Action == "cancel") && c.Lease == "" {
		if h.status == "controlled" {
			b.mu.Unlock()
			return nil, 409
		}
		if h.status != "pending" {
			b.mu.Unlock()
			return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
		}
		if c.Action == "cancel" {
			b.finishHandoffLocked(h, "cancelled", false)
			b.mu.Unlock()
			h.runCleanupOnce("cancelled")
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
			h.runCleanupOnce("lost")
			if berr, ok := asTakeoverBridgeErr(err); ok && berr.HTTPStatus == http.StatusGone {
				return berr, 410
			}
			return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
		}
		b.finishHandoffLocked(h, "returned", false)
		b.mu.Unlock()
		h.runCleanupOnce("returned")
		return struct{}{}, 200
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
		b.mu.Unlock()
		var err error
		if p, ok := page.(phoneViewport); ok {
			err = p.restoreViewport(work)
		}
		if err == nil && c.Action == "return" {
			err = page.validate(work)
		}

		b.mu.Lock()
		if h.status != "controlled" || h.lease != lease {
			b.mu.Unlock()
			return newTakeoverGoneErr("BROWSER_TAKEOVER_GONE", "This page is no longer available"), 410
		}
		if err != nil {
			res, code, cleanupState, _ := handlePageErrLocked(err, page)
			b.mu.Unlock()
			if cleanupState != "" {
				h.runCleanupOnce(cleanupState)
			}
			return res, code
		}
		var cleanupState string
		switch c.Action {
		case "release":
			if h.originatedFromObserve {
				b.finishHandoffLocked(h, "released", false)
				cleanupState = "released"
			} else {
				h.clear()
				h.status = "pending"
				b.notifyPending()
				b.notifyLifecycleLocked()
			}
		case "return":
			b.finishHandoffLocked(h, "returned", false)
			cleanupState = "returned"
		case "cancel":
			b.finishHandoffLocked(h, "cancelled", false)
			cleanupState = "cancelled"
		}
		b.mu.Unlock()
		if cleanupState != "" {
			h.runCleanupOnce(cleanupState)
		}
		return struct{}{}, 200

	case "refocus":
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
			res, code, cleanupState, _ := handlePageErrLocked(err, page)
			b.mu.Unlock()
			if cleanupState != "" {
				h.runCleanupOnce(cleanupState)
			}
			return res, code
		}
		h.inputBlocked = blocked
		b.mu.Unlock()
		return takeoverInputResult{InputBlocked: blocked}, 200

	case "frame":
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
			res, code, cleanupState, needRestore := handlePageErrLocked(err, page)
			b.mu.Unlock()
			if needRestore {
				if p, ok := page.(phoneViewport); ok {
					rCtx, rCancel := context.WithTimeout(context.Background(), time.Second)
					_ = p.restoreViewport(rCtx)
					rCancel()
				}
			}
			if cleanupState != "" {
				h.runCleanupOnce(cleanupState)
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
		return frame, 200

	default:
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
			res, code, cleanupState, needRestore := handlePageErrLocked(err, page)
			b.mu.Unlock()
			if needRestore {
				if p, ok := page.(phoneViewport); ok {
					rCtx, rCancel := context.WithTimeout(context.Background(), time.Second)
					_ = p.restoreViewport(rCtx)
					rCancel()
				}
			}
			if cleanupState != "" {
				h.runCleanupOnce(cleanupState)
			}
			return res, code
		}
		if keyInput && c.Action != "escape" && keepReady && newFocus == expectedFocus && (newFocus != "" || allowBlind) {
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
}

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

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

// TakeoverGuide describes the additional result of report_blocker and
// request_takeover on a Computer whose owner enabled the private mobile channel.
const TakeoverGuide = "Paired phone mode: ui.humanPage(homeURL) can open a single isolated Agent Chrome tab for phone assistance. Use the returned web refs with v.type, v.click and v.press. On sign-in walls, login dialogs, verification or CAPTCHA, always return await v.reportBlocker(kind) with login_required, verification or captcha. When the user explicitly asks to control an active page or native desktop window themselves, or when a native desktop app shows a login, QR, verification, or authorization prompt, return await v.requestTakeover({kind}) (user_requested, login_required, verification, or captcha) to hand that window to the paired phone. Never solve checks, share codes or ask for a chat reply. Wait for the tool. Only on explicit takeover=returned, re-observe the page (ui.page() without a URL) or desktop window (v.observe()), verify the gate cleared, continue there and check actual results after submission. Report a remaining gate again. Respect rate limits and stop if no handoff is available."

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
	manager                       *Manager
	server                        *http.Server
	secret                        string
	mu                            sync.Mutex
	reserving                     bool
	reservingSessionID            string
	cleaningHandoff               *handoff
	current                       *handoff
	pending                       chan struct{}
	lifecycleSeq                  uint64
	lifecycleCh                   chan struct{}
	ended                         []takeoverEndedEvent
	beforeUserChromeHoldWait      func()
	testBeforeOpLock              func()
	privilegedExecSudoPath        string
	privilegedExecComputerID      string
	privilegedExecForceBackground bool
}

type takeoverRun struct {
	RunID, ContextKey, TenantID, OwnerActorID, ComputerID, AgentID, AgentActorID, TaskID string
}

type takeoverRequest struct {
	PhoneID, SessionID, RoomID, ID string
	Runs                           []takeoverRun
	Command                        *takeoverCommand
	includeHasCover                bool
	includeDesktopFields           bool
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

func (b *takeoverBridge) slotOccupiedLocked() bool {
	return b.reserving || b.cleaningHandoff != nil || (b.current != nil && (b.current.status == "pending" || b.current.status == "controlled"))
}

func (b *takeoverBridge) runHandoffCleanup(h *handoff) {
	if h == nil || h.cleanupFn == nil {
		return
	}
	var state string
	if b != nil {
		b.mu.Lock()
		state = h.status
		b.mu.Unlock()
	} else {
		state = h.status
	}
	if state == "" || state == "pending" || state == "controlled" {
		return
	}
	h.cleanupOnce.Do(func() {
		defer func() {
			if b != nil {
				b.mu.Lock()
				if b.cleaningHandoff == h {
					b.cleaningHandoff = nil
				}
				b.mu.Unlock()
			}
		}()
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
		if h.cleanupFn != nil {
			b.cleaningHandoff = h
		}
		b.recordEndedLocked(h, stoppedByUser)
	}
}

func (b *takeoverBridge) revoke() {
	if b == nil {
		return
	}
	b.mu.Lock()
	var h *handoff
	needsCleanup := false
	if b.current != nil {
		h = b.current
		b.finishHandoffLocked(h, "cancelled", true)
		needsCleanup = h.cleanupFn != nil
	}
	b.mu.Unlock()
	if needsCleanup {
		h.opMu.Lock()
		h.opMu.Unlock()
		b.runHandoffCleanup(h)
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

type resolvedRequestTakeover struct {
	mode          string // "desktop", "browser", or ""
	pid           int
	windowID      uint32
	appName       string
	bundleID      string
	rawURL        string
	desktopTarget *permission.Desktop
	denyCode      string
	denyReason    string
}

// firstTrackedDesktopWindow deterministically selects the tracked non-protected
// desktop window with the lowest windowID so permission review and takeover
// execution always agree on the default target.
func (op *operation) firstTrackedDesktopWindow() (pid int, wid uint32, appName, bundleID string) {
	if op == nil || op.manager == nil {
		return 0, 0, "", ""
	}
	op.manager.computerUseMu.Lock()
	defer op.manager.computerUseMu.Unlock()
	for _, w := range op.manager.computerUseWindows[op] {
		if w.pid <= 0 || w.windowID == 0 || permission.IsProtectedMacApp(w.bundleID) {
			continue
		}
		if wid == 0 || w.windowID < wid {
			pid, wid, appName, bundleID = w.pid, w.windowID, w.appName, w.bundleID
		}
	}
	return pid, wid, appName, bundleID
}

// resolveRequestTakeover is the single deterministic target resolver shared by
// permission review (resolveRequestTakeoverTarget) and execution
// (offerRequestTakeover). It rejects partial explicit desktop arguments (pid
// XOR window_id), never falls through from a browser viewport or explicit URL
// to a desktop window, and selects tracked desktop windows by lowest windowID.
func (op *operation) resolveRequestTakeover(ctx context.Context, payload map[string]any) resolvedRequestTakeover {
	pids := positiveIntFields(payload, "pid")
	wids := positiveIntFields(payload, "window_id", "windowId")
	hasExplicitDesktop := len(pids) > 0 || len(wids) > 0 ||
		hasNonEmptyField(payload, "app", "bundle_id", "bundleId", "target", "scope")
	if hasExplicitDesktop {
		if len(pids) == 0 || len(wids) == 0 {
			return resolvedRequestTakeover{
				denyCode:   "COMPUTER_TARGET_REQUIRED",
				denyReason: "COMPUTER_TARGET_REQUIRED: explicit desktop request_takeover requires both pid and window_id.",
			}
		}
		pid := pids[0]
		wid := uint32(wids[0])
		if op.manager != nil && op.manager.isEverydayBrowserPIDForTakeover(ctx, pid) {
			return resolvedRequestTakeover{
				denyCode:   "COMPUTER_TARGET_EVERYDAY_BROWSER",
				denyReason: "COMPUTER_TARGET_EVERYDAY_BROWSER: desktop window takeover cannot target the user's running everyday browser; use browser takeover instead.",
			}
		}
		target := op.resolveStepAppTarget(ctx, payload)
		if target != nil {
			if target.DenyCode != "" {
				return resolvedRequestTakeover{denyCode: target.DenyCode, denyReason: target.DenyReason}
			}
			return resolvedRequestTakeover{
				mode:          "desktop",
				pid:           pid,
				windowID:      wid,
				appName:       target.App,
				bundleID:      target.BundleID,
				desktopTarget: target,
			}
		}
		// Fallback to tracked window identity (for non-darwin or test fixtures
		// where OS process inspection is unavailable).
		snap := op.viewportSnapshot()
		if snap.source == liveViewportSourceDesktopWindow && snap.pid == pid && snap.windowID == wid {
			if permission.IsProtectedMacApp(snap.bundleID) {
				return resolvedRequestTakeover{}
			}
			var dt *permission.Desktop
			if snap.bundleID != "" {
				dt = &permission.Desktop{BundleID: snap.bundleID, App: snap.appName}
			}
			return resolvedRequestTakeover{
				mode:          "desktop",
				pid:           pid,
				windowID:      wid,
				appName:       snap.appName,
				bundleID:      snap.bundleID,
				desktopTarget: dt,
			}
		}
		if op.manager != nil {
			op.manager.computerUseMu.Lock()
			w, tracked := op.manager.computerUseWindows[op][wid]
			op.manager.computerUseMu.Unlock()
			if tracked && w.pid == pid {
				if permission.IsProtectedMacApp(w.bundleID) {
					return resolvedRequestTakeover{}
				}
				var dt *permission.Desktop
				if w.bundleID != "" {
					dt = &permission.Desktop{BundleID: w.bundleID, App: w.appName}
				}
				return resolvedRequestTakeover{
					mode:          "desktop",
					pid:           pid,
					windowID:      wid,
					appName:       w.appName,
					bundleID:      w.bundleID,
					desktopTarget: dt,
				}
			}
		}
		if op.reads.hasWindow(int64(pid), int64(wid)) {
			bundleID, appName, _ := pidAppIdentity(ctx, pid)
			if permission.IsProtectedMacApp(bundleID) {
				return resolvedRequestTakeover{}
			}
			var dt *permission.Desktop
			if bundleID != "" {
				dt = &permission.Desktop{BundleID: bundleID, App: appName}
			}
			return resolvedRequestTakeover{
				mode:          "desktop",
				pid:           pid,
				windowID:      wid,
				appName:       appName,
				bundleID:      bundleID,
				desktopTarget: dt,
			}
		}
		if isProcessMissing(pid) {
			return resolvedRequestTakeover{
				denyCode:   "COMPUTER_WINDOW_NOT_FOUND",
				denyReason: fmt.Sprintf("COMPUTER_WINDOW_NOT_FOUND: pid %d is no longer running; call list_windows to rediscover the app.", pid),
			}
		}
		return resolvedRequestTakeover{}
	}

	if rawURL, _ := payload["url"].(string); strings.TrimSpace(rawURL) != "" {
		if takeoverOrigin(rawURL) != "" {
			return resolvedRequestTakeover{mode: "browser", rawURL: rawURL}
		}
		return resolvedRequestTakeover{}
	}

	snap := op.viewportSnapshot()
	if snap.source == liveViewportSourceDesktopWindow && snap.pid > 0 && snap.windowID > 0 {
		if op.manager != nil && op.manager.isEverydayBrowserPIDForTakeover(ctx, snap.pid) {
			return resolvedRequestTakeover{
				denyCode:   "COMPUTER_TARGET_EVERYDAY_BROWSER",
				denyReason: "COMPUTER_TARGET_EVERYDAY_BROWSER: desktop window takeover cannot target the user's running everyday browser; use browser takeover instead.",
			}
		}
		bundleID, appName := snap.bundleID, snap.appName
		if bundleID == "" {
			if resolvedBundle, resolvedName, ok := pidAppIdentity(ctx, snap.pid); ok {
				bundleID, appName = resolvedBundle, resolvedName
			}
		}
		if permission.IsProtectedMacApp(bundleID) {
			return resolvedRequestTakeover{}
		}
		var dt *permission.Desktop
		if bundleID != "" {
			dt = &permission.Desktop{BundleID: bundleID, App: appName}
		}
		return resolvedRequestTakeover{
			mode:          "desktop",
			pid:           snap.pid,
			windowID:      snap.windowID,
			appName:       appName,
			bundleID:      bundleID,
			desktopTarget: dt,
		}
	}
	if snap.source == liveViewportSourceAgentBrowser || snap.source == liveViewportSourceUserChrome {
		// Never fall through from an active browser viewport to a desktop window.
		if observed, _ := op.pages.current(); takeoverOrigin(observed) != "" {
			return resolvedRequestTakeover{mode: "browser", rawURL: observed}
		}
		return resolvedRequestTakeover{}
	}
	if observed, _ := op.pages.current(); takeoverOrigin(observed) != "" {
		return resolvedRequestTakeover{mode: "browser", rawURL: observed}
	}

	if pid, wid, appName, bundleID := op.firstTrackedDesktopWindow(); pid > 0 && wid > 0 {
		if op.manager != nil && op.manager.isEverydayBrowserPIDForTakeover(ctx, pid) {
			return resolvedRequestTakeover{
				denyCode:   "COMPUTER_TARGET_EVERYDAY_BROWSER",
				denyReason: "COMPUTER_TARGET_EVERYDAY_BROWSER: desktop window takeover cannot target the user's running everyday browser; use browser takeover instead.",
			}
		}
		if bundleID == "" {
			if resolvedBundle, resolvedName, ok := pidAppIdentity(ctx, pid); ok {
				bundleID, appName = resolvedBundle, resolvedName
			}
		}
		if permission.IsProtectedMacApp(bundleID) {
			return resolvedRequestTakeover{}
		}
		var dt *permission.Desktop
		if bundleID != "" {
			dt = &permission.Desktop{BundleID: bundleID, App: appName}
		}
		return resolvedRequestTakeover{
			mode:          "desktop",
			pid:           pid,
			windowID:      wid,
			appName:       appName,
			bundleID:      bundleID,
			desktopTarget: dt,
		}
	}
	return resolvedRequestTakeover{}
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
	var payload map[string]any
	if len(args) > 0 {
		_ = json.Unmarshal(args, &payload)
	}
	resolved := op.resolveRequestTakeover(ctx, payload)
	if resolved.denyCode != "" {
		return nil, false
	}
	switch resolved.mode {
	case "desktop":
		return op.offerDesktopWindowTakeover(ctx, params.Kind, resolved.pid, resolved.windowID, resolved.appName, resolved.bundleID)
	case "browser":
		return op.offerBrowserTakeoverWithKind(ctx, params.Kind, resolved.rawURL, true)
	default:
		return nil, false
	}
}

func (op *operation) offerBrowserTakeoverWithKind(ctx context.Context, kind, rawURL string, reportBusy bool) (json.RawMessage, bool) {
	b := op.manager.takeover
	if b == nil {
		return nil, false
	}
	if takeoverOrigin(rawURL) == "" {
		return nil, false
	}
	run := op.takeoverRunKey()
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
	if op.isUserChromeBlockerEligible() {
		return op.offerUserChromeBlocker(wait, kind, rawURL, run, expires, reportBusy)
	}
	pinCtx, cancel := context.WithTimeout(wait, 15*time.Second)
	desktop, release, err := op.manager.holdLane(pinCtx, desktopLane)
	if err != nil {
		cancel()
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
			b.reservingSessionID = ""
			b.mu.Unlock()
		}
	}()
	op.viewportTakeoverBusy.Store(true)
	defer op.viewportTakeoverBusy.Store(false)
	if op.pauseGate != nil {
		op.pauseGate.SetPaused(false)
	}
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
		op.pages.setReturnedTarget("", "")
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
	b.reservingSessionID = ""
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
					b.releaseInactiveWithOpLock(h)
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
// It samples time.Now() fresh before and after restoreViewport and caps the
// restore deadline to h.expires so crossing h.expires always settles "expired".
func (b *takeoverBridge) releaseInactiveWithOpLock(h *handoff) {
	b.mu.Lock()
	now := time.Now()
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		b.mu.Unlock()
		b.runHandoffCleanup(h)
		return
	}
	if !h.isInactiveLocked(now) {
		b.mu.Unlock()
		return
	}
	page := h.page
	lease := h.lease
	baseCtx := h.workBase()
	expires := h.expires
	b.mu.Unlock()

	var restoreErr error
	if p, ok := page.(phoneViewport); ok {
		restoreDeadline := now.Add(3 * time.Second)
		if expires.Before(restoreDeadline) {
			restoreDeadline = expires
		}
		ctx, cancel := context.WithDeadline(baseCtx, restoreDeadline)
		restoreErr = p.restoreViewport(ctx)
		cancel()
	}

	b.mu.Lock()
	now = time.Now()
	needsCleanup := false
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		needsCleanup = true
	} else if h.status == "controlled" && h.lease == lease {
		if restoreErr != nil {
			b.finishHandoffLocked(h, "lost", false)
			needsCleanup = true
		} else if h.originatedFromObserve {
			// Observe-originated takeover has no chat decision card; destroy
			// the temporary handle and drop back to observing (paused: true).
			b.finishHandoffLocked(h, "released", false)
			needsCleanup = true
		} else {
			h.clear()
			h.status = "pending"
			b.notifyPending()
			b.notifyLifecycleLocked()
		}
	}
	b.mu.Unlock()
	if needsCleanup {
		b.runHandoffCleanup(h)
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
			if r.Header.Get("X-Takeover-Notice-Origin") == "1" {
				if b.current.origin != "" {
					notice["origin"] = b.current.origin
				}
				if b.current.appName != "" {
					notice["appName"] = b.current.appName
				}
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
		case "/privileged-exec":
			b.servePrivilegedExec(w, r)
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
	req.includeHasCover = r.Header.Get("X-Takeover-Has-Cover") == "1"
	req.includeDesktopFields = r.Header.Get("X-Takeover-Desktop-Fields") == "1"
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
		expiredCleanup := false
		if matched.ctx != nil && (matched.ctx.Err() != nil || !now.Before(matched.expires)) {
			b.finishHandoffLocked(matched, "expired", false)
			expiredCleanup = matched.cleanupFn != nil
		}
		if matched.isInactiveLocked(now) {
			b.mu.Unlock()
			matched.opMu.Lock()
			b.releaseInactiveWithOpLock(matched)
			matched.opMu.Unlock()
			b.mu.Lock()
			now = time.Now()
			if matched.ctx != nil && (matched.ctx.Err() != nil || !now.Before(matched.expires)) {
				b.finishHandoffLocked(matched, "expired", false)
				expiredCleanup = matched.cleanupFn != nil
			}
		}
		if !matched.allowsInteractiveControl() || (matched.status != "pending" && matched.status != "controlled") {
			b.mu.Unlock()
			if expiredCleanup {
				matched.opMu.Lock()
				matched.opMu.Unlock()
				b.runHandoffCleanup(matched)
			}
			return map[string]any{"takeover": nil}, 200, fromObserve
		}
		source := matched.effectiveSource()
		state := map[string]any{
			"id":        matched.id,
			"kind":      matched.kind,
			"status":    matched.status,
			"expiresAt": matched.expires.UTC(),
		}
		if req.includeHasCover {
			state["hasCover"] = len(matched.coverJPEG) > 0
		}
		if matched.origin != "" {
			state["origin"] = matched.origin
		}
		if req.includeDesktopFields {
			state["source"] = source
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
		}
		if task != "" {
			state["taskId"] = task
		}
		needDesktopBusy := req.includeDesktopFields && source == liveViewportSourceDesktopWindow && b.manager != nil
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
	beforeLock := b.testBeforeOpLock
	b.mu.Unlock()
	if beforeLock != nil {
		beforeLock()
	}

	matched.opMu.Lock()
	defer matched.opMu.Unlock()
	res, status := b.applyWithOpLock(ctx, matched, req)
	return res, status, fromObserve
}

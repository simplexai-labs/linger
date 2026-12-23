package localtools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

// TakeoverGuide describes the additional result of report_blocker on a
// Computer whose owner enabled the private mobile browser channel.
const TakeoverGuide = "Paired phone mode: ui.humanPage(homeURL) can open a single isolated Agent Chrome tab for phone assistance. Use the returned web refs with v.type, v.click and v.press. On sign-in walls, login dialogs, verification or CAPTCHA, always return await v.reportBlocker(kind) with login_required, verification or captcha. Never solve checks, share codes or ask for a chat reply. Wait for the tool. Only on explicit takeover=returned, read ui.page() without a URL, verify the gate cleared, continue there and check actual results after submission. Report a remaining gate again. Respect rate limits and stop if no handoff is available."

// UserChromeBlockerGuide describes the report_blocker handoff flow when the
// Agent drives the owner's connected everyday Chrome via extension-backed ui.page
// with a paired phone. Native-window ui.humanPage sessions do not emit this card.
const UserChromeBlockerGuide = "Paired phone mode (extension-connected ui.page in everyday Chrome): on sign-in walls, QR login dialogs, verification, or CAPTCHA inside a ui.page tab, return await v.reportBlocker(kind) with login_required, verification, or captcha so the owner receives an in-chat checkpoint card with a screenshot to save/scan or complete in Chrome; wait for the tool, and only on explicit takeover=returned read ui.page() without a URL, verify the gate cleared, and continue there (report a remaining gate again). Native-window ui.humanPage sessions do not emit this checkpoint card—report the blocker, explain what the page asks for, and stop. Never solve checks, share codes, or bypass rate limits."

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
	Action, Lease, Text string
	Version             uint64
	X, Y, ToX, ToY      *float64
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
	ID          string    `json:"id"`
	RunID       string    `json:"runId"`
	Origin      string    `json:"origin,omitempty"`
	Kind        string    `json:"kind"`
	Source      string    `json:"source"`
	AppName     string    `json:"appName"`
	BundleID    string    `json:"bundleId,omitempty"`
	SessionID   string    `json:"sessionId,omitempty"`
	ExpiresAt   time.Time `json:"expiresAt"`
	Status      string    `json:"status"`
	CanTakeover bool      `json:"canTakeover"`
	HasCover    bool      `json:"hasCover"`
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

type takeoverFrame struct {
	Image   []byte `json:"image"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Focus   string `json:"focus"`
	Version uint64 `json:"version"`
}

type handoff struct {
	ctx                      context.Context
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
	ready                    bool
	sessionID                string
	appName                  string
	bundleID                 string
	source                   string
	nonInteractive           bool
	validateFn               func(context.Context) error
	coverJPEG                []byte
	coverWidth               int
	coverHeight              int
	coverETag                string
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

func (h *handoff) validate(ctx context.Context) error {
	if h == nil {
		return errTakeoverPageLost
	}
	if h.page != nil {
		return h.page.validate(ctx)
	}
	if h.validateFn != nil {
		return h.validateFn(ctx)
	}
	if h.allowsInteractiveControl() {
		return errTakeoverPageLost
	}
	return nil
}

func startTakeover(path, secret string) (*takeoverBridge, error) {
	if path == "" && secret == "" {
		return nil, nil
	}
	if runtime.GOOS != "darwin" || len(secret) < 32 || !filepath.IsAbs(path) || privatefs.CheckPath(filepath.Dir(path), "directory", true) != nil {
		return nil, errors.New("invalid private browser takeover configuration")
	}
	if entry, err := os.Lstat(path); err == nil && entry.Mode()&os.ModeSocket != 0 {
		conn, dialErr := net.DialTimeout("unix", path, time.Second)
		if dialErr == nil {
			_ = conn.Close()
			return nil, errors.New("browser takeover already running")
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, dialErr
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = listener.Close()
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
	close(h.done)
}
func (h *handoff) clear() {
	if h.hasDesktop {
		<-h.desktop
		h.hasDesktop = false
	}
	h.lease, h.phone, h.session = "", "", ""
	h.focus = ""
	h.ready = false
}

func (b *takeoverBridge) revalidatePending() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if h := b.current; h != nil && h.status == "pending" && !h.allowsInteractiveControl() && h.validate(h.ctx) != nil {
		b.finishHandoffLocked(h, "lost", false)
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
	b := op.manager.takeover
	if b == nil {
		return nil, false
	}
	var check struct{ Kind, URL string }
	if !phoneChallenge(args) || json.Unmarshal(args, &check) != nil {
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
		return op.offerUserChromeBlocker(wait, check.Kind, check.URL, run, expires)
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
		p, err = op.manager.pinTakeoverPageFn(desktop, op, check.URL)
	} else {
		p, err = op.pinTakeoverPage(desktop, check.URL)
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
	h := &handoff{
		desktop:     op.manager.lane(desktopLane),
		ctx:         wait,
		run:         run,
		id:          rand.Text(),
		origin:      p.origin,
		kind:        check.Kind,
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
	text := "Browser takeover ended without a confirmed return. Stop here. Do not inspect, reopen or act on this page."
	op.mu.Lock()
	if state == "returned" {
		if op.chromeBlocked == check.Kind {
			op.chromeBlocked = ""
		}
		text = "takeover=returned. The user returned the original tab. Verification is not confirmed. Read the current page with ui.page() without a URL. If still blocked, report the check again. Otherwise continue this task on that tab only. Verify search results after submission; read back uncertain actions before retrying."
	} else {
		op.takeoverStopped = true
		op.chromeBlocked = check.Kind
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
	h := &handoff{
		ctx:            wait,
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
			if h.status == "controlled" {
				h.releaseInactive(now)
				switch h.status {
				case "pending":
					b.notifyPending()
					b.notifyLifecycleLocked()
				case "lost":
					b.recordEndedLocked(h, false)
				}
			} else if h.status == "pending" && !h.allowsInteractiveControl() && h.validate(h.ctx) != nil {
				b.finishHandoffLocked(h, "lost", false)
				b.mu.Unlock()
				return false
			}
			b.mu.Unlock()
		}
	}
}

type phoneViewport interface {
	setPhoneViewport(context.Context) error
	restoreViewport(context.Context) error
}

func (h *handoff) releaseInactive(now time.Time) {
	if h.status == "controlled" && (now.Sub(h.last) >= phoneConnectionLimit || now.Sub(h.lastInput) >= phoneIdleLimit) {
		ctx, cancel := context.WithTimeout(h.ctx, 3*time.Second)
		defer cancel()
		if p, ok := h.page.(phoneViewport); ok && p.restoreViewport(ctx) != nil {
			h.finish("lost")
			return
		}
		h.clear()
		h.status = "pending"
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
	if h == nil || h.status != "pending" || h.ctx.Err() != nil || !time.Now().Before(h.expires) {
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

func (b *takeoverBridge) lifecycleSnapshotLocked(previousSeq uint64, hasPrev bool) takeoverLifecycleSnapshot {
	snap := takeoverLifecycleSnapshot{Sequence: b.lifecycleSeq}
	h := b.current
	if h == nil {
		b.appendEndedToSnapshotLocked(&snap, previousSeq, hasPrev)
		return snap
	}
	now := time.Now()
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		snap.Sequence = b.lifecycleSeq
		b.appendEndedToSnapshotLocked(&snap, previousSeq, hasPrev)
		return snap
	}
	wasControlled := h.status == "controlled"
	h.releaseInactive(now)
	if wasControlled && h.status == "pending" {
		b.notifyPending()
		b.notifyLifecycleLocked()
		snap.Sequence = b.lifecycleSeq
	} else if wasControlled && h.status == "lost" {
		b.recordEndedLocked(h, false)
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
		ID:          h.id,
		RunID:       h.run.RunID,
		Origin:      h.origin,
		Kind:        h.kind,
		Source:      h.effectiveSource(),
		AppName:     appName,
		BundleID:    bundleID,
		SessionID:   sessionID,
		ExpiresAt:   h.expires.UTC(),
		Status:      h.status,
		CanTakeover: h.allowsInteractiveControl(),
		HasCover:    len(h.coverJPEG) > 0,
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
	defer b.mu.Unlock()
	if ev, ok := b.findEndedLocked(req.ID); ok && (req.RunID == "" || ev.RunID == req.RunID) {
		writeTakeoverDecisionGone(w, ev.Status, ev.StoppedByUser)
		return
	}
	h := b.current
	if h == nil || h.id != req.ID || h.run.RunID != req.RunID || (h.allowsInteractiveControl() && h.page == nil) {
		writeTakeoverDecisionGone(w, "expired", false)
		return
	}
	now := time.Now()
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		b.finishHandoffLocked(h, "expired", false)
		writeTakeoverDecisionGone(w, "expired", false)
		return
	}
	wasControlled := h.status == "controlled"
	h.releaseInactive(now)
	if wasControlled && h.status == "pending" {
		b.notifyPending()
		b.notifyLifecycleLocked()
	} else if wasControlled && h.status == "lost" {
		b.recordEndedLocked(h, false)
		writeTakeoverDecisionGone(w, "lost", false)
		return
	}
	if h.status == "controlled" {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if h.status != "pending" {
		writeTakeoverDecisionGone(w, h.status, false)
		return
	}
	if req.Action == "return" {
		deadline := now.Add(8 * time.Second)
		if h.expires.Before(deadline) {
			deadline = h.expires
		}
		work, cancel := context.WithDeadline(h.ctx, deadline)
		err := h.validate(work)
		cancel()
		if err != nil {
			b.finishHandoffLocked(h, "lost", false)
			writeTakeoverDecisionGone(w, "lost", false)
			return
		}
		b.finishHandoffLocked(h, "returned", false)
	} else {
		b.finishHandoffLocked(h, "cancelled", false)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": h.status})
}

func (b *takeoverBridge) serveDecisionStatus(w http.ResponseWriter, r *http.Request) {
	var req takeoverDecisionStatusRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req) != nil || req.ID == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	// Check immutable ended history before inspecting b.current so a completed
	// or user-stopped takeover that remains in b.current never gets reported as
	// expired (or loses stoppedByUser) once its original deadline passes.
	if ev, ok := b.findEndedLocked(req.ID); ok && (req.RunID == "" || ev.RunID == req.RunID) {
		writeTakeoverDecisionGone(w, ev.Status, ev.StoppedByUser)
		return
	}
	h := b.current
	if h != nil && h.id == req.ID && (req.RunID == "" || h.run.RunID == req.RunID) {
		if h.status != "pending" && h.status != "controlled" {
			writeTakeoverDecisionGone(w, h.status, false)
			return
		}
		now := time.Now()
		if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
			b.finishHandoffLocked(h, "expired", false)
			writeTakeoverDecisionGone(w, "expired", false)
			return
		}
		wasControlled := h.status == "controlled"
		h.releaseInactive(now)
		if wasControlled && h.status == "pending" {
			b.notifyPending()
			b.notifyLifecycleLocked()
		} else if wasControlled && h.status == "lost" {
			b.recordEndedLocked(h, false)
			writeTakeoverDecisionGone(w, "lost", false)
			return
		}
		if h.status == "pending" && !h.allowsInteractiveControl() && h.validate(h.ctx) != nil {
			b.finishHandoffLocked(h, "lost", false)
			writeTakeoverDecisionGone(w, "lost", false)
			return
		}
		if h.status == "pending" || h.status == "controlled" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"active": true, "status": h.status})
			return
		}
		writeTakeoverDecisionGone(w, h.status, false)
		return
	}
	w.WriteHeader(http.StatusNotFound)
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
		b.mu.Lock()
		snap := b.lifecycleSnapshotLocked(prevSeq, hasPrev)
		b.mu.Unlock()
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
	result, status := b.handle(r.Context(), req)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if status == 200 {
		_ = json.NewEncoder(w).Encode(result)
	}
}

func (b *takeoverBridge) handle(ctx context.Context, req takeoverRequest) (any, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.current
	if h != nil {
		for _, run := range req.Runs {
			task := run.TaskID
			run.TaskID = ""
			run.AgentActorID = ""
			if run == h.run {
				wasActive := h.status == "pending" || h.status == "controlled"
				wasControlled := h.status == "controlled"
				result, code := h.apply(ctx, req, task)
				if wasControlled && h.status == "pending" {
					b.notifyPending()
					b.notifyLifecycleLocked()
				}
				if wasActive && h.status != "pending" && h.status != "controlled" {
					b.recordEndedLocked(h, false)
				}
				return result, code
			}
		}
	}
	if req.Command == nil {
		return map[string]any{"takeover": nil}, 200
	}
	return nil, 403
}

func (h *handoff) apply(ctx context.Context, r takeoverRequest, task string) (any, int) {
	now := time.Now()
	if h.ctx.Err() != nil || !now.Before(h.expires) {
		h.finish("expired")
	}
	h.releaseInactive(now)
	c := r.Command
	if c == nil {
		if !h.allowsInteractiveControl() {
			return map[string]any{"takeover": nil}, 200
		}
		state := map[string]any{
			"id":        h.id,
			"kind":      h.kind,
			"origin":    h.origin,
			"status":    h.status,
			"expiresAt": h.expires.UTC(),
			"hasCover":  len(h.coverJPEG) > 0,
		}
		if task != "" {
			state["taskId"] = task
		}
		return map[string]any{"takeover": state}, 200
	}
	if r.ID != h.id || (h.allowsInteractiveControl() && h.page == nil) {
		return nil, 410
	}
	if ctx.Err() != nil {
		return nil, 409
	}
	// Once dispatched, finish against the original tab even if the phone
	// switches routes. A lost HTTP receipt must never cause a replay.
	deadline := now.Add(8 * time.Second)
	if h.expires.Before(deadline) {
		deadline = h.expires
	}
	work, cancel := context.WithDeadline(h.ctx, deadline)
	defer cancel()
	if c.Action == "claim" {
		if !h.allowsInteractiveControl() {
			return nil, 409
		}
		if h.status == "controlled" && (r.PhoneID != h.phone || r.SessionID != h.session) {
			return nil, 409
		}
		if !h.hasDesktop && h.desktop != nil {
			select {
			case h.desktop <- struct{}{}:
				h.hasDesktop = true
			default:
				return nil, 409
			}
		}
		if h.page.validate(work) != nil {
			h.finish("lost")
			return nil, 410
		}
		if p, ok := h.page.(phoneViewport); ok && h.status != "controlled" && p.setPhoneViewport(work) != nil {
			h.finish("lost")
			return nil, 410
		}
		h.lastInput = now
		h.phone, h.session, h.lease, h.last, h.status, h.ready = r.PhoneID, r.SessionID, rand.Text(), now, "controlled", false
		return map[string]string{"lease": h.lease}, 200
	}
	// Lease-less return or cancel settles a pending takeover directly from the
	// inline chat card without claiming or resizing the desktop tab.
	if (c.Action == "return" || c.Action == "cancel") && c.Lease == "" {
		if h.status == "controlled" {
			return nil, 409
		}
		if h.status != "pending" {
			return nil, 410
		}
		if c.Action == "return" {
			if err := h.validate(work); err != nil {
				if errors.Is(err, errTakeoverStale) {
					return nil, 409
				}
				h.finish("lost")
				return nil, 410
			}
			h.finish("returned")
		} else {
			h.finish("cancelled")
		}
		return struct{}{}, 200
	}
	if h.status != "controlled" || r.PhoneID != h.phone || r.SessionID != h.session || c.Lease != h.lease {
		return nil, 403
	}
	h.last = now
	var err error
	if c.Action == "release" || c.Action == "return" || c.Action == "cancel" {
		if p, ok := h.page.(phoneViewport); ok && p.restoreViewport(work) != nil {
			h.finish("lost")
			return nil, 410
		}
	}
	switch c.Action {
	case "release":
		h.clear()
		h.status = "pending"
	case "return":
		if err = h.page.validate(work); err == nil {
			h.finish("returned")
		}
	case "cancel":
		h.finish("cancelled")
	case "frame":
		wasReady := h.ready
		h.ready = false
		var frame takeoverFrame
		frame, err = h.page.frame(work)
		if err == nil {
			sum := sha256.Sum256(frame.Image)
			if !wasReady || sum != h.digest || frame.Focus != h.focus {
				h.version++
				h.digest, h.focus = sum, frame.Focus
			}
			h.ready = true
			frame.Version = h.version
			return frame, 200
		}
	default:
		if !h.ready || c.Version != h.version {
			return nil, 409
		}
		var x, y, tx, ty float64
		switch c.Action {
		case "scroll", "drag", "tap":
			if c.X == nil || c.Y == nil {
				return nil, 400
			}
			x, y = *c.X, *c.Y
			if c.Action != "tap" {
				if c.ToX == nil || c.ToY == nil {
					return nil, 400
				}
				tx, ty = *c.ToX, *c.ToY
			}
		case "enter", "backspace":
		case "text":
			if len(c.Text) == 0 || len(c.Text) > 1024 {
				return nil, 400
			}
		default:
			return nil, 400
		}
		// Consume before dispatch, including when the reply is lost.
		h.ready = false
		h.lastInput = now
		err = h.page.input(work, c.Action, x, y, tx, ty, c.Text)
	}
	if errors.Is(err, errTakeoverStale) {
		return nil, 409
	}
	if err != nil {
		h.finish("lost")
		return nil, 410
	}
	return struct{}{}, 200
}

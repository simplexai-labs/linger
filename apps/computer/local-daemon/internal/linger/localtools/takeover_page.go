package localtools

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"math"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

var (
	errTakeoverPageLost = errors.New("the original browser page is unavailable")
	errTakeoverStale    = errors.New("refresh the browser page before sending input")
)

// Record Chrome's identities in the existing proxy without storing URLs, CDP
// payloads or opening another connection on the Agent's normal action path.
func (p *nativeCDPProxy) observeTarget(method string, data []byte) {
	var event struct {
		Params struct {
			SessionID  string
			TargetInfo struct{ Type, TargetID string }
		}
	}
	if json.Unmarshal(data, &event) != nil || event.Params.SessionID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if method == "Target.detachedFromTarget" {
		delete(p.pages, event.Params.SessionID)
	} else if t := event.Params.TargetInfo; t.Type == "page" && t.TargetID != "" {
		if p.pages == nil {
			p.pages = map[string]string{}
		}
		p.pages[event.Params.SessionID] = t.TargetID
	}
}

func (p *nativeCDPProxy) solePage() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed && !p.unknown && len(p.pages) == 1 {
		for _, id := range p.pages {
			return id
		}
	}
	return ""
}

func (p *nativeCDPProxy) anyPage() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.unknown || len(p.pages) == 0 {
		return ""
	}
	var picked string
	for _, id := range p.pages {
		if id != "" && (picked == "" || id < picked) {
			picked = id
		}
	}
	return picked
}

type takeoverPage struct {
	mu                          sync.Mutex
	origin, targetID, sessionID string
	wsEndpoint                  string
	ws                          *websocket.Conn
	seq                         uint64
	release                     func()
	seen                        takeoverView
	seenKeyOnly                 bool
	seenLayout                  float64
	viewportWidth               int
	desktopWidth, desktopHeight int
	measured                    takeoverView
	worldID                     int
	worldLoader                 string
	editor                      float64
	focus                       string
}

type takeoverView struct {
	loader, url                                    string
	contentWidth, contentHeight                    float64
	ClientWidth, ClientHeight, PageX, PageY, Scale float64
}

func takeoverOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !webAddress(u) || u.Hostname() == "" {
		return ""
	}
	return u.Scheme + "://" + strings.ToLower(u.Host)
}

var errTakeoverDrainTimeout = errors.New("browser action still in flight")

// The caller holds the desktop lane. Retain this Operation's browser call
// slot and the Agent's browser lane until the Human gives back control.
// A Chrome extension, an OS window or a URL alone cannot prove page identity.
func (op *operation) pinTakeoverPage(ctx context.Context, reportedURL string) (*takeoverPage, error) {
	origin := takeoverOrigin(reportedURL)
	if origin == "" {
		return nil, errTakeoverPageLost
	}
	return op.attachTakeoverPage(ctx, ctx, func() (string, string, bool) {
		return op.pages.currentTargetID(), origin, true
	})
}

// pinObserveTakeoverPage acquires this Operation's browser call slot and the
// Agent's browser lane BEFORE inspecting op.pages or op.browser so an in-flight
// nativeBrowserCall (which temporarily clears op.pages.targetID without holding
// desktopLane) drains cleanly instead of failing prematurely. Once both locks
// are held, it either drops the active Playwright session and pins the current
// tab or re-attaches directly to op.pages.returnedTarget() when Playwright was
// already dropped by a prior observe-takeover release.
func (op *operation) pinObserveTakeoverPage(drainCtx, attachCtx context.Context) (*takeoverPage, error) {
	return op.attachTakeoverPage(drainCtx, attachCtx, func() (string, string, bool) {
		observedURL, _ := op.pages.current()
		currentTargetID := op.pages.currentTargetID()
		if currentOrigin := takeoverOrigin(observedURL); currentOrigin != "" && currentTargetID != "" && op.browser != nil && !op.browser.closed() {
			return currentTargetID, currentOrigin, true
		}
		returnedID, returnedOrigin := op.pages.returnedTarget()
		if origin := takeoverOrigin(returnedOrigin); returnedID != "" && origin != "" {
			return returnedID, origin, false
		}
		return "", "", false
	})
}

func (op *operation) attachTakeoverPage(drainCtx, attachCtx context.Context, resolveTarget func() (targetID, rawOrigin string, dropExistingSession bool)) (*takeoverPage, error) {
	if op.live {
		return nil, errTakeoverPageLost
	}
	releaseCalls, err := op.holdBrowserCalls(drainCtx)
	if err != nil {
		if drainCtx.Err() != nil {
			return nil, errors.Join(errTakeoverPageLost, errTakeoverDrainTimeout)
		}
		return nil, errTakeoverPageLost
	}
	_, releaseLane, err := op.manager.holdLane(drainCtx, browserLane(op.spec.AgentID))
	if err != nil {
		releaseCalls()
		if drainCtx.Err() != nil {
			return nil, errors.Join(errTakeoverPageLost, errTakeoverDrainTimeout)
		}
		return nil, errTakeoverPageLost
	}
	p := &takeoverPage{release: func() {
		releaseLane()
		releaseCalls()
	}}
	success := false
	defer func() {
		if !success {
			p.close()
		}
	}()
	targetID, rawOrigin, dropExistingSession := resolveTarget()
	origin := takeoverOrigin(rawOrigin)
	if targetID == "" || origin == "" {
		return nil, errTakeoverPageLost
	}
	p.targetID = targetID
	p.origin = origin
	op.mu.Lock()
	// A task that also opened this site through the OS window tools
	// cannot identify which of the two pages raised the challenge.
	ambiguous := op.chromeSites[siteOf(origin)] || op.chromeBlocked == "rate_limited"
	unknown := op.browserUnknown != nil || op.unknown || op.closing || op.takeoverStopped
	op.mu.Unlock()
	if ambiguous || unknown || op.userChromeSession != nil || op.nativeBrowser == nil {
		return nil, errTakeoverPageLost
	}
	if dropExistingSession {
		observed, _ := op.pages.current()
		if op.nativeProxy == nil || p.targetID != op.nativeProxy.solePage() ||
			takeoverOrigin(observed) != origin || op.browser == nil || op.browser.closed() ||
			!op.nativeProxy.pause() {
			return nil, errTakeoverPageLost
		}
	} else if op.nativeProxy != nil {
		if !op.nativeProxy.pause() {
			return nil, errTakeoverPageLost
		}
	}
	journal, err := op.manager.namedJournal(browserLane(op.spec.AgentID))
	if err != nil || journal.blocked() || op.manager.journal.blocksFocus() {
		return nil, errTakeoverPageLost
	}
	select {
	case <-op.nativeBrowser.done:
		return nil, errTakeoverPageLost
	default:
	}
	if dropExistingSession {
		// Stop Playwright's passive network and console observers before any
		// Human input. The independently owned browser and its page stay alive.
		if op.dropBrowserSession() != nil {
			return nil, errTakeoverPageLost
		}
		op.pages.forgetBeforeReturn()
	}
	// Wait for any in-flight read-only live-viewport screenshot to detach from
	// Chrome before checking tab.Attached == false and attaching for takeover.
	releaseObserve, err := op.acquireViewportCaptureSlot(attachCtx)
	if err != nil {
		return nil, errTakeoverPageLost
	}
	defer releaseObserve()
	if err := p.connect(attachCtx, op.nativeBrowser); err != nil {
		return nil, err
	}
	p.wsEndpoint = op.nativeBrowser.webSocketEndpoint
	var attached struct{ SessionID string }
	if p.call(attachCtx, "Target.attachToTarget", map[string]any{"targetId": p.targetID, "flatten": true}, &attached) != nil || attached.SessionID == "" {
		return nil, errTakeoverPageLost
	}
	p.sessionID = attached.SessionID
	if p.call(attachCtx, "Page.enable", map[string]bool{"enableFileChooserOpenedEvent": true}, nil) != nil ||
		p.validate(attachCtx) != nil {
		return nil, errTakeoverPageLost
	}
	op.pages.setReturnedTarget(p.targetID, p.origin)
	success = true
	return p, nil
}

// captureCover takes one read-only static JPEG screenshot of the pinned page
// over an isolated ephemeral CDP WebSocket before setPhoneViewport resizes it,
// so a slow read timeout or oversized frame on cover capture can never poison
// the takeover control connection (p.ws).
func (p *takeoverPage) captureCover(ctx context.Context) ([]byte, int, int, error) {
	p.mu.Lock()
	wsEndpoint := p.wsEndpoint
	targetID := p.targetID
	connected := p.ws != nil && p.sessionID != ""
	p.mu.Unlock()
	if !connected || wsEndpoint == "" || targetID == "" {
		return nil, 0, 0, errTakeoverPageLost
	}
	raw, err := captureChromeTargetReadOnlyJPEG(ctx, wsEndpoint, targetID, liveViewportDefaultQuality)
	if err != nil {
		return nil, 0, 0, err
	}
	return normalizeLiveViewportJPEG(raw, liveViewportDefaultMaxWidth, liveViewportDefaultQuality)
}

func (p *takeoverPage) connect(ctx context.Context, browser *nativeBrowser) error {
	var err error
	p.ws, _, err = (&websocket.Dialer{HandshakeTimeout: 3 * time.Second}).DialContext(ctx, browser.webSocketEndpoint, nil) //nolint:bodyclose // WebSocket owns the upgraded connection
	if err != nil {
		return errTakeoverPageLost
	}
	p.ws.SetReadLimit(4 << 20)
	return p.checkTarget(ctx, false)
}

// Reconnecting Playwright must never start a replacement Chrome, pick a
// different tab or pass the Agent a snapshot from another site.
func (op *operation) originalBrowserAvailable(ctx context.Context) bool {
	if op.nativeBrowser == nil {
		return false
	}
	select {
	case <-op.nativeBrowser.done:
		return false
	default:
	}
	releaseObserve, err := op.acquireViewportCaptureSlot(ctx)
	if err != nil {
		return false
	}
	defer releaseObserve()
	returnedID, returnedOrigin := op.pages.returnedTarget()
	p := &takeoverPage{targetID: returnedID, origin: returnedOrigin}
	defer p.close()
	return p.connect(ctx, op.nativeBrowser) == nil
}

func (p *browserPages) returnedTarget() (string, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.returnedID, p.returnedOrigin
}

func (p *browserPages) setReturnedTarget(id, origin string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.returnedID, p.returnedOrigin = id, origin
}

func (p *browserPages) forgetBeforeReturn() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refs, p.links, p.targetID = nil, nil, ""
	p.title, p.url = "", ""
}

func (op *operation) stopTakeoverResume() error {
	op.pages.forgetBeforeReturn()
	op.mu.Lock()
	op.takeoverStopped = true
	op.mu.Unlock()
	return errTakeoverPageLost
}

func (p *takeoverPage) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ws != nil {
		if p.viewportWidth != 0 {
			// Cancellation may have expired the request. Clear the override on
			// this same session before detaching, without opening another target.
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = p.clearViewport(ctx)
			cancel()
		}
		_ = p.ws.Close()
		p.ws = nil
	}
	if p.release != nil {
		p.release()
		p.release = nil
	}
}

// No raw protocol error crosses this boundary. Responses can include secret
// values, so only a closed set of commands and result fields are accepted.
func (p *takeoverPage) call(ctx context.Context, method string, params any, result any) error {
	if p.ws == nil || ctx.Err() != nil {
		return errTakeoverPageLost
	}
	deadline := time.Now().Add(3 * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	_ = p.ws.SetWriteDeadline(deadline)
	_ = p.ws.SetReadDeadline(deadline)
	p.seq++
	request := map[string]any{"id": p.seq, "method": method}
	if params != nil {
		request["params"] = params
	}
	session := ""
	if !strings.HasPrefix(method, "Target.") {
		session = p.sessionID
		request["sessionId"] = session
	}
	if p.ws.WriteJSON(request) != nil {
		return errTakeoverPageLost
	}
	for {
		var response struct {
			ID                uint64
			Method, SessionID string
			Result            json.RawMessage
			Error             json.RawMessage
			Params            struct {
				Frame   struct{ ParentID, URL string }
				FrameID string
			}
		}
		if p.ws.ReadJSON(&response) != nil || ctx.Err() != nil {
			return errTakeoverPageLost
		}
		if response.ID == 0 {
			switch response.Method {
			case "Target.detachedFromTarget", "Inspector.detached", "Page.javascriptDialogOpening", "Page.fileChooserOpened", "Page.windowOpen":
				return errTakeoverPageLost
			case "Page.frameNavigated":
				if f := response.Params.Frame; f.ParentID == "" && takeoverOrigin(f.URL) != p.origin {
					return errTakeoverPageLost
				}
			case "Page.navigatedWithinDocument":
				if response.Params.FrameID == p.targetID {
					p.focus = ""
				}
			}
			continue
		}
		if response.ID != p.seq || response.Error != nil || len(response.Result) == 0 || response.SessionID != session {
			return errTakeoverPageLost
		}
		if result != nil && json.Unmarshal(response.Result, result) != nil {
			return errTakeoverPageLost
		}
		return nil
	}
}

func (p *takeoverPage) checkTarget(ctx context.Context, attached bool) error {
	var list struct {
		TargetInfos []struct {
			Type, TargetID, URL string
			Attached            bool
		}
	}
	if p.call(ctx, "Target.getTargets", nil, &list) != nil {
		return errTakeoverPageLost
	}
	count := 0
	for _, tab := range list.TargetInfos {
		if tab.Type == "page" {
			if tab.TargetID != p.targetID || tab.Attached != attached || takeoverOrigin(tab.URL) != p.origin {
				return errTakeoverPageLost
			}
			count++
		}
	}
	if count != 1 {
		return errTakeoverPageLost
	}
	return nil
}

func (p *takeoverPage) view(ctx context.Context) (takeoverView, error) {
	var tree struct {
		FrameTree struct {
			Frame struct{ ID, LoaderID, URL, SecurityOrigin string }
		}
	}
	var metrics struct {
		CSSVisualViewport takeoverView
		CSSContentSize    struct{ Width, Height float64 }
	}
	if p.checkTarget(ctx, true) != nil || p.call(ctx, "Page.getFrameTree", nil, &tree) != nil || p.call(ctx, "Page.getLayoutMetrics", nil, &metrics) != nil {
		return takeoverView{}, errTakeoverPageLost
	}
	f, v := tree.FrameTree.Frame, metrics.CSSVisualViewport
	if f.ID != p.targetID || f.LoaderID == "" || takeoverOrigin(f.URL) != p.origin || f.SecurityOrigin != p.origin ||
		v.ClientHeight <= 0 || v.ClientWidth <= 0 || v.Scale != 1 {
		return takeoverView{}, errTakeoverPageLost
	}
	v.loader, v.url = f.LoaderID, f.URL
	v.contentWidth, v.contentHeight = metrics.CSSContentSize.Width, metrics.CSSContentSize.Height
	return v, nil
}

const phoneViewportWidth = 430

// Resize only the claimed tab. Keep desktop layout rules, user agent, cookies
// and input model intact. The override belongs to this CDP session, so clearing
// it follows the actual window even if the owner resized it while connected.
func (p *takeoverPage) setPhoneViewport(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, err := p.view(ctx)
	if err != nil || p.viewportWidth != 0 {
		return err
	}
	p.desktopWidth, p.desktopHeight = int(v.ClientWidth), int(v.ClientHeight)
	v, err = p.resizeViewport(ctx, v, phoneViewportWidth, 680)
	// Background tabs otherwise suppress blur events. Emulate document
	// focus for this session without activating a window on the desktop.
	if err == nil {
		err = p.call(ctx, "Emulation.setFocusEmulationEnabled", map[string]bool{"enabled": true}, nil)
	}
	if err == nil {
		_, err = p.fitDesktop(ctx, v)
	}
	return err
}

func (p *takeoverPage) resizeViewport(ctx context.Context, before takeoverView, width, height int) (takeoverView, error) {
	p.seen, p.seenKeyOnly, p.seenLayout = takeoverView{}, false, 0
	// A lost reply may mean the resize took effect. close must undo it too.
	p.viewportWidth = width
	// A phone-width desktop viewport at 1x blurs small type on Retina screens.
	scale := 1
	if width == phoneViewportWidth {
		scale = 2
	}
	if err := p.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": width, "height": height, "mobile": false, "deviceScaleFactor": scale,
	}, nil); err != nil {
		return takeoverView{}, err
	}
	after, err := p.view(ctx)
	if err != nil || after.loader != before.loader || after.url != before.url {
		return takeoverView{}, errTakeoverPageLost
	}
	return after, nil
}

// Desktop pages may impose a minimum width only after the login dialog
// appears. Grow at most once per claim so responsive breakpoints do not loop.
func (p *takeoverPage) fitDesktop(ctx context.Context, v takeoverView) (takeoverView, error) {
	if p.viewportWidth != phoneViewportWidth || v == p.measured {
		return v, nil
	}
	required := v.contentWidth
	if required <= v.ClientWidth+2 {
		var err error
		required, err = p.dialogWidth(ctx, v.loader)
		if err != nil {
			return takeoverView{}, err
		}
		if required <= v.ClientWidth+2 {
			p.measured = v
			return v, nil
		}
	}
	width := int(math.Ceil(min(1600, max(1024, required+20))))
	// Avoid a gray strip beside wide dialogs in the desktop window.
	if p.desktopWidth >= width && p.desktopWidth <= 1920 && p.desktopHeight > 0 && p.desktopHeight <= 1600 {
		return p.resizeViewport(ctx, v, p.desktopWidth, p.desktopHeight)
	}
	return p.resizeViewport(ctx, v, width, 1024)
}

// Fixed dialogs can be wider than the page without increasing its scroll
// width. Measure in a separate world with unmodified DOM APIs. Only a number
// comes back; no form values, page text or client-provided code cross CDP.
func (p *takeoverPage) dialogWidth(ctx context.Context, loader string) (float64, error) {
	const measure = `(() => {
		const controls = document.querySelectorAll('dialog[open],[role="dialog"],[role="alertdialog"],[aria-modal="true"],form,input,canvas');
		let width = 0;
		for (let i=0; i<Math.min(controls.length,64); i++) {
			let node=controls[i];
			for (let level=0; node && node!==document.body && level<6; level++,node=node.parentElement) {
				const r=node.getBoundingClientRect();
				if (!r.width || !r.height || r.right<=0 || r.left>=innerWidth || r.bottom<=0 || r.top>=innerHeight) continue;
				if (r.left < -2 || r.right > innerWidth+2) width=Math.max(width,r.width,r.right,innerWidth-r.left);
			}
		}
		return width;
	})()`
	return p.measure(ctx, loader, measure, 1024)
}

// The isolated world keeps DOM identity local to the document. An editor
// that blurs and regains focus between frames starts a fresh generation.
// No selector, value, DOM ID or generation number goes to the phone.
func (p *takeoverPage) currentFocus(ctx context.Context, loader string) (string, error) {
	const focusedEditor = `(() => {
		const state = globalThis[Symbol.for("linger-editor")] ??= {generation: 0};
		let node = document.hasFocus() ? document.activeElement : null;
		for (let depth = 0; node && depth < 12; depth++) {
			const child = node.shadowRoot?.activeElement ??
				(node.localName === "iframe" ? node.contentDocument?.activeElement : null);
			if (!child) break;
			node = child;
		}
		const editable = node && (node.localName === "input" || node.localName === "textarea"
			? !node.readOnly && !node.matches(":disabled") &&
				["text","search","tel","url","email","password","number","textarea"].includes(node.type)
			: node.isContentEditable);
		if (!editable) {
			state.node = null;
			return 0;
		}
		if (state.node !== node) {
			state.node = node;
			state.generation++;
			node.addEventListener("blur", () => { state.node = null; }, {once: true});
		}
		return state.generation;
	})()`
	editor, err := p.measure(ctx, loader, focusedEditor, 0)
	if err != nil {
		return "", err
	}
	if editor == 0 {
		p.focus = ""
	} else if p.focus == "" || p.editor != editor {
		p.focus = rand.Text()
	}
	p.editor = editor
	return p.focus, nil
}

func (p *takeoverPage) measure(ctx context.Context, loader, expression string, fallback float64) (float64, error) {
	if p.worldLoader != loader || p.worldID == 0 {
		var world struct{ ExecutionContextID int }
		if p.call(ctx, "Page.createIsolatedWorld", map[string]any{
			"frameId": p.targetID, "worldName": "linger-viewport",
		}, &world) != nil || world.ExecutionContextID <= 0 {
			return 0, errTakeoverPageLost
		}
		p.worldID, p.worldLoader, p.focus = world.ExecutionContextID, loader, ""
	}
	var response struct {
		Result struct {
			Type  string
			Value float64
		}
	}
	if p.call(ctx, "Runtime.evaluate", map[string]any{
		"expression": expression, "contextId": p.worldID, "returnByValue": true,
		"silent": true, "timeout": 500, "allowUnsafeEvalBlockedByCSP": false,
	}, &response) != nil {
		return 0, errTakeoverPageLost
	}
	if response.Result.Type != "number" {
		return fallback, nil
	}
	return response.Result.Value, nil
}

func (p *takeoverPage) clearViewport(ctx context.Context) error {
	p.seen, p.seenKeyOnly, p.seenLayout, p.measured = takeoverView{}, false, 0, takeoverView{}
	p.focus = ""
	if p.viewportWidth == 0 {
		return nil
	}
	if err := p.call(ctx, "Emulation.clearDeviceMetricsOverride", nil, nil); err != nil {
		return err
	}
	if err := p.call(ctx, "Emulation.setFocusEmulationEnabled", map[string]bool{"enabled": false}, nil); err != nil {
		return err
	}
	p.viewportWidth = 0
	return nil
}

func (p *takeoverPage) restoreViewport(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.clearViewport(ctx); err != nil {
		return err
	}
	_, err := p.view(ctx)
	return err
}

func (p *takeoverPage) validate(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.view(ctx)
	return err
}

// takeoverLayoutHelperJS defines the shared isolated-world hit-test,
// visibility, and modal-dialog helpers used across layout snapshot and
// verification scripts so all three checks apply identical geometry rules.
const takeoverLayoutHelperJS = `
		const normalizeSvg = (el) => {
			if (!el) return el;
			// Normalize to the outermost <svg> ancestor in this tree so nested
			// <svg> icons match snapshotLayout's skip-svg-descendants rule.
			let topSvg = null;
			for (let cur = el; cur; cur = cur.parentElement) {
				if ((cur.localName || "").toLowerCase() === "svg") topSvg = cur;
			}
			return topSvg || el;
		};
		const deepHit = (x, y) => {
			let el = document.elementFromPoint(x, y);
			for (let d = 0; el && d < 12; d++) {
				const sr = el.shadowRoot;
				if (!sr || typeof sr.elementFromPoint !== "function") break;
				const inner = sr.elementFromPoint(x, y);
				if (!inner || inner === el) break;
				el = inner;
			}
			return normalizeSvg(el);
		};
		const hitTestable = (cs) =>
			cs.display !== "none" &&
			cs.visibility !== "hidden" &&
			cs.visibility !== "collapse" &&
			cs.pointerEvents !== "none";
		const hitVisible = (cs) =>
			hitTestable(cs) &&
			parseFloat(cs.opacity) > 0;
		const collectDialogs = (vw, vh, onDialog) => {
			const out = [];
			const dialogNodes = document.querySelectorAll('dialog[open],[role="dialog"],[role="alertdialog"],[aria-modal="true"]');
			for (let i = 0; i < Math.min(dialogNodes.length, 32); i++) {
				const d = dialogNodes[i];
				const r = d.getBoundingClientRect();
				if (r.width <= 0 || r.height <= 0 || r.right <= 0 || r.left >= vw || r.bottom <= 0 || r.top >= vh) continue;
				const cs = getComputedStyle(d);
				if (!hitVisible(cs)) continue;
				if (onDialog) onDialog(d);
				out.push({el: d, l: r.left, t: r.top, r: r.right, b: r.bottom});
			}
			return out;
		};`

// snapshotLayout records visible viewport element geometry, a 5x5 hit-test
// grid, and visible modal dialogs inside the isolated world before a frame
// capture. Only a monotonic generation number crosses CDP; no text, selectors,
// or form values leave the page.
func (p *takeoverPage) snapshotLayout(ctx context.Context, loader string) (float64, error) {
	const snapshot = `(() => {
		const state = globalThis[Symbol.for("linger-layout")] ??= {generation: 0};
		const vw = innerWidth, vh = innerHeight;
		if (vw <= 0 || vh <= 0) return 0;
		const deadline = performance.now() + 120;` + takeoverLayoutHelperJS + `
		const rects = new WeakMap();
		const boxes = [];
		let domOrder = 0;
		const record = (el) => {
			if (!el) return false;
			if (rects.has(el)) return true;
			const r = el.getBoundingClientRect();
			if (r.width <= 0 || r.height <= 0 || r.right <= 0 || r.left >= vw || r.bottom <= 0 || r.top >= vh) return false;
			const cs = getComputedStyle(el);
			if (!hitTestable(cs)) return false;
			const rec = {el, l: r.left, t: r.top, r: r.right, b: r.bottom, zi: cs.zIndex, pos: cs.position, ord: 0};
			rects.set(el, rec);
			boxes.push(rec);
			return true;
		};
		const skip = {head: 1, script: 1, style: 1, noscript: 1, template: 1, meta: 1, link: 1};
		const seenSeed = new WeakSet();
		let seedVisited = 0;
		const walkSeedRoot = (root, perRootLimit, totalLimit, boxLimit) => {
			if (!root || seenSeed.has(root) || boxes.length >= boxLimit || seedVisited >= totalLimit) return;
			const localStack = [root];
			let localVisited = 0;
			while (localStack.length > 0 && boxes.length < boxLimit && seedVisited < totalLimit && localVisited < perRootLimit) {
				if ((seedVisited & 31) === 31 && performance.now() >= deadline) break;
				const el = localStack.pop();
				if (!el || seenSeed.has(el)) continue;
				seenSeed.add(el);
				seedVisited++;
				localVisited++;
				const tag = el.localName;
				if (skip[tag]) continue;
				const r = el.getBoundingClientRect();
				const onScreen = r.width > 0 && r.height > 0 && r.right > 0 && r.left < vw && r.bottom > 0 && r.top < vh;
				if (onScreen) {
					const cs = getComputedStyle(el);
					if (cs.display === "none") continue;
					if (hitTestable(cs) && !rects.has(el)) {
						const rec = {el, l: r.left, t: r.top, r: r.right, b: r.bottom, zi: cs.zIndex, pos: cs.position, ord: 0};
						rects.set(el, rec);
						boxes.push(rec);
					}
				} else if (r.width === 0 && r.height === 0) {
					if (getComputedStyle(el).display === "none") continue;
				}
				if (tag === "svg") continue;
				if (el.shadowRoot) {
					const sc = el.shadowRoot.children;
					for (let i = sc.length - 1; i >= 0; i--) localStack.push(sc[i]);
				}
				const ch = el.children;
				for (let i = ch.length - 1; i >= 0; i--) localStack.push(ch[i]);
			}
		};
		const dialogRootSet = new WeakSet();
		const dialogRoots = [];
		const addDialogRoot = (el) => {
			if (!el || el === document.documentElement || el === document.body || dialogRootSet.has(el)) return;
			dialogRootSet.add(el);
			dialogRoots.push(el);
		};
		// Walk visible dialog subtrees FIRST (before interactive and grid passes)
		// so a dense background page or SPA #root can never squeeze or starve modals.
		const dialogs = collectDialogs(vw, vh, (d) => {
			record(d);
			addDialogRoot(d);
		});
		for (let i = 0; i < dialogRoots.length; i++) {
			walkSeedRoot(dialogRoots[i], 300, 900, 900);
		}
		const nearSeedSet = new WeakSet();
		const nearSeedRoots = [];
		const addNearSeedRoot = (el) => {
			if (!el || el === document.documentElement || el === document.body || dialogRootSet.has(el) || nearSeedSet.has(el)) return;
			nearSeedSet.add(el);
			nearSeedRoots.push(el);
		};
		const outerSeedSet = new WeakSet();
		const outerSeedRoots = [];
		const addOuterSeedRoot = (el) => {
			if (!el || el === document.documentElement || el === document.body || dialogRootSet.has(el) || nearSeedSet.has(el) || outerSeedSet.has(el)) return;
			outerSeedSet.add(el);
			outerSeedRoots.push(el);
		};
		const grid = [];
		// Sample center-outward so centered non-ARIA modals/portals seed ahead of
		// corner background wrappers like an SPA #root painting (0.1, 0.1).
		const frac = [0.5, 0.3, 0.7, 0.1, 0.9];
		for (let i = 0; i < frac.length; i++) {
			for (let j = 0; j < frac.length; j++) {
				const gx = Math.min(vw - 1, Math.max(0, frac[i] * (vw - 1)));
				const gy = Math.min(vh - 1, Math.max(0, frac[j] * (vh - 1)));
				const el = deepHit(gx, gy);
				let l = 0, t = 0;
				if (el) {
					record(el);
					const r = el.getBoundingClientRect();
					l = r.left;
					t = r.top;
					if (el.children.length > 0 || el.shadowRoot) addNearSeedRoot(el);
					let anc = el;
					for (let up = 0; anc && up < 5; up++) {
						if (anc === document.body || anc === document.documentElement) break;
						let parent = anc.parentElement;
						if (!parent) {
							const root = anc.getRootNode && anc.getRootNode();
							if (root && root.host) parent = root.host;
						}
						// Seed closer containers (up <= 2) ahead of outer wrappers so
						// an in-#root modal/portal is walked before #root itself.
						if (up >= 1 && up <= 2) addNearSeedRoot(anc);
						if (!parent || parent === document.body || parent === document.documentElement || parent.children.length > 64) {
							addOuterSeedRoot(anc);
							break;
						}
						anc = parent;
					}
					if (anc && anc !== document.body && anc !== document.documentElement) addOuterSeedRoot(anc);
				}
				if (typeof document.elementsFromPoint === "function") {
					const hits = document.elementsFromPoint(gx, gy);
					for (let h = 0; h < Math.min(hits.length, 6); h++) {
						const hit = normalizeSvg(hits[h]);
						if (!hit || hit === document.body || hit === document.documentElement) continue;
						record(hit);
						if (h <= 2 && (hit.children.length > 0 || hit.shadowRoot)) addNearSeedRoot(hit);
						const parent = hit.parentElement;
						if (parent === document.body || (parent && parent.children.length > 64)) addOuterSeedRoot(hit);
					}
				}
				grid.push({x: gx, y: gy, el, l, t});
			}
		}
		// Walk closer hit containers ahead of background interactive nodes and outer wrappers.
		for (let i = 0; i < nearSeedRoots.length; i++) {
			walkSeedRoot(nearSeedRoots[i], 80, 1600, 1600);
		}
		const interactive = document.querySelectorAll('a,button,input,textarea,select,label,[role],[tabindex]');
		let interactiveRecorded = 0;
		for (let i = 0; i < interactive.length && interactiveRecorded < 512 && boxes.length < 2100; i++) {
			if ((i & 63) === 63 && performance.now() >= deadline) break;
			const el = normalizeSvg(interactive[i]);
			if (!record(el)) continue;
			interactiveRecorded++;
			if ((el.localName || "").toLowerCase() === "svg") continue;
			const inner = el.children;
			for (let k = 0; k < inner.length && k < 16 && boxes.length < 2100; k++) {
				const child = normalizeSvg(inner[k]);
				record(child);
				if ((child.localName || "").toLowerCase() === "svg") continue;
				const grand = child.children;
				for (let m = 0; m < grand.length && m < 8 && boxes.length < 2100; m++) {
					record(normalizeSvg(grand[m]));
				}
			}
		}
		for (let i = 0; i < outerSeedRoots.length; i++) {
			walkSeedRoot(outerSeedRoots[i], 80, 2000, 2250);
		}
		const seenDFS = new WeakSet();
		const stack = [];
		if (document.documentElement) stack.push(document.documentElement);
		let visited = 0;
		const maxVisited = 8000;
		while (stack.length > 0 && boxes.length < 2500 && visited < maxVisited) {
			if ((visited & 63) === 63 && performance.now() >= deadline) break;
			const el = stack.pop();
			if (!el || seenDFS.has(el)) continue;
			seenDFS.add(el);
			visited++;
			const tag = el.localName;
			if (skip[tag]) continue;
			const r = el.getBoundingClientRect();
			const onScreen = r.width > 0 && r.height > 0 && r.right > 0 && r.left < vw && r.bottom > 0 && r.top < vh;
			if (onScreen) {
				const cs = getComputedStyle(el);
				if (cs.display === "none") continue;
				if (hitTestable(cs)) {
					const existing = rects.get(el);
					if (existing) {
						existing.ord = ++domOrder;
					} else {
						const rec = {el, l: r.left, t: r.top, r: r.right, b: r.bottom, zi: cs.zIndex, pos: cs.position, ord: ++domOrder};
						rects.set(el, rec);
						boxes.push(rec);
					}
				}
			} else if (r.width === 0 && r.height === 0) {
				// Prune display:none subtrees without calling getComputedStyle on
				// every offscreen non-zero-rect node.
				if (getComputedStyle(el).display === "none") continue;
			}
			if (tag === "svg") continue;
			if (el.shadowRoot) {
				const sc = el.shadowRoot.children;
				for (let i = sc.length - 1; i >= 0; i--) stack.push(sc[i]);
			}
			const ch = el.children;
			for (let i = ch.length - 1; i >= 0; i--) stack.push(ch[i]);
		}
		state.generation++;
		state.rects = rects;
		state.boxes = boxes;
		state.grid = grid;
		state.dialogs = dialogs;
		return state.generation;
	})()`
	return p.measure(ctx, loader, snapshot, 0)
}

// verifyFrameLayout confirms after screenshot capture that the 5x5 hit-test
// grid and visible dialogs did not shift or gain a covering overlay mid-capture,
// while tolerating benign in-place repaints such as countdown ticks.
func (p *takeoverPage) verifyFrameLayout(ctx context.Context, loader string, gen float64) (bool, error) {
	expr := fmt.Sprintf(`((expected) => {
		const state = globalThis[Symbol.for("linger-layout")];
		if (!state || state.generation !== expected) return 0;
		const vw = innerWidth, vh = innerHeight;`+takeoverLayoutHelperJS+`
		for (let i = 0; i < state.grid.length; i++) {
			const g = state.grid[i];
			const cur = deepHit(g.x, g.y);
			if (cur !== g.el) return 0;
			if (cur) {
				const r = cur.getBoundingClientRect();
				if (Math.abs(r.left - g.l) > 2 || Math.abs(r.top - g.t) > 2) return 0;
			}
		}
		const curDialogs = collectDialogs(vw, vh, null);
		if (curDialogs.length !== state.dialogs.length) return 0;
		for (let i = 0; i < curDialogs.length; i++) {
			const a = state.dialogs[i], b = curDialogs[i];
			if (a.el !== b.el || Math.abs(a.l - b.l) > 2 || Math.abs(a.t - b.t) > 2 || Math.abs(a.r - b.r) > 2 || Math.abs(a.b - b.b) > 2) return 0;
		}
		return 1;
	})(%.0f)`, gen)
	ok, err := p.measure(ctx, loader, expr, 0)
	if err != nil {
		return false, err
	}
	return ok == 1, nil
}

// verifyPointerLayout verifies that every target coordinate of a pointer
// gesture (tap, scroll, drag start/end) still hits the same visible element
// with unchanged geometry/stacking and that no element covering that point
// shifted away or was covered by a fixed overlay, even when viewport and
// document dimensions did not change.
func (p *takeoverPage) verifyPointerLayout(ctx context.Context, loader string, gen float64, points [][2]float64) (bool, error) {
	var pts strings.Builder
	pts.WriteByte('[')
	for i, pt := range points {
		if i > 0 {
			pts.WriteByte(',')
		}
		fmt.Fprintf(&pts, "[%.2f,%.2f]", pt[0], pt[1])
	}
	pts.WriteByte(']')
	expr := fmt.Sprintf(`((expected, points) => {
		const state = globalThis[Symbol.for("linger-layout")];
		if (!state || state.generation !== expected) return 0;
		const vw = innerWidth, vh = innerHeight;`+takeoverLayoutHelperJS+`
		const sameBox = (r, rec) =>
			Math.abs(r.left - rec.l) <= 2 &&
			Math.abs(r.top - rec.t) <= 2 &&
			Math.abs(r.right - rec.r) <= 2 &&
			Math.abs(r.bottom - rec.b) <= 2;
		const curDialogs = collectDialogs(vw, vh, null);
		if (curDialogs.length !== state.dialogs.length) return 0;
		for (let i = 0; i < curDialogs.length; i++) {
			const a = state.dialogs[i], b = curDialogs[i];
			if (a.el !== b.el || Math.abs(a.l - b.l) > 2 || Math.abs(a.t - b.t) > 2 || Math.abs(a.r - b.r) > 2 || Math.abs(a.b - b.b) > 2) return 0;
		}
		for (let i = 0; i < points.length; i++) {
			const px = points[i][0], py = points[i][1];
			const cur = deepHit(px, py);
			if (!cur) return 0;
			const rec = state.rects.get(cur);
			if (!rec) return 0;
			const cr = cur.getBoundingClientRect();
			const ccs = getComputedStyle(cur);
			if (!hitTestable(ccs) || ccs.zIndex !== rec.zi || ccs.position !== rec.pos || !sameBox(cr, rec)) return 0;
			for (let j = 0; j < state.boxes.length; j++) {
				const box = state.boxes[j];
				if (px < box.l || px > box.r || py < box.t || py > box.b) continue;
				if (!box.el.isConnected) return 0;
				const br = box.el.getBoundingClientRect();
				const bcs = getComputedStyle(box.el);
				if (!hitTestable(bcs) || bcs.zIndex !== box.zi || bcs.position !== box.pos || !sameBox(br, box)) return 0;
				if (box.el !== cur && box.ord > 0 && rec.ord > 0) {
					const rel = cur.compareDocumentPosition(box.el);
					// Only compare DOM order when both nodes share a root (skip
					// cross-shadow-root disconnected bit 1, which is order-arbitrary).
					if ((rel & 1) === 0) {
						if ((rel & 4) && box.ord < rec.ord) return 0;
						if ((rel & 2) && box.ord > rec.ord) return 0;
					}
				}
			}
		}
		return 1;
	})(%.0f, %s)`, gen, pts.String())
	ok, err := p.measure(ctx, loader, expr, 0)
	if err != nil {
		return false, err
	}
	return ok == 1, nil
}

func (p *takeoverPage) frame(ctx context.Context) (takeoverFrame, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen, p.seenKeyOnly, p.seenLayout = takeoverView{}, false, 0
	v, err := p.view(ctx)
	if err != nil {
		return takeoverFrame{}, err
	}
	v, err = p.fitDesktop(ctx, v)
	if err != nil {
		return takeoverFrame{}, err
	}
	focus, err := p.currentFocus(ctx, v.loader)
	if err != nil {
		return takeoverFrame{}, err
	}
	layoutGen, err := p.snapshotLayout(ctx, v.loader)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return takeoverFrame{}, errTakeoverStale
		}
		return takeoverFrame{}, err
	}
	if layoutGen <= 0 {
		return takeoverFrame{}, errTakeoverStale
	}
	var shot struct{ Data []byte }
	params := map[string]any{"format": "jpeg", "quality": 84, "fromSurface": true, "captureBeyondViewport": false}
	if p.call(ctx, "Page.captureScreenshot", params, &shot) != nil || len(shot.Data) > 2<<20 {
		return takeoverFrame{}, errTakeoverPageLost
	}
	dim, err := jpeg.DecodeConfig(bytes.NewReader(shot.Data))
	if err != nil || dim.Width < 1 || dim.Height < 1 || dim.Width > 8192 || dim.Height > 8192 {
		return takeoverFrame{}, errTakeoverPageLost
	}
	after, err := p.view(ctx)
	if err != nil {
		return takeoverFrame{}, err
	}
	// Reject frames whose document, viewport, or content geometry shifted
	// during capture so coordinate gestures never land on a moved target.
	// Benign DOM repaints/countdown ticks that preserve geometry stay valid.
	if v != after && (focus == "" || !v.sameKeyViewport(after)) {
		return takeoverFrame{}, errTakeoverStale
	}
	current, err := p.currentFocus(ctx, v.loader)
	if err != nil {
		return takeoverFrame{}, err
	}
	if current != focus {
		return takeoverFrame{}, errTakeoverStale
	}
	sameLayout, err := p.verifyFrameLayout(ctx, v.loader, layoutGen)
	if err != nil {
		return takeoverFrame{}, err
	}
	if !sameLayout {
		return takeoverFrame{}, errTakeoverStale
	}
	p.seen, p.seenKeyOnly, p.seenLayout = v, false, layoutGen
	return takeoverFrame{Image: shot.Data, Width: dim.Width, Height: dim.Height, Focus: focus}, nil
}

// Vertical content growth (for example an expanding multiline text area) cannot
// retarget a keystroke. The document, viewport, horizontal layout and exact
// editor generation must still match at dispatch.
func (v takeoverView) sameKeyViewport(other takeoverView) bool {
	v.contentHeight = other.contentHeight
	return v == other
}

func (p *takeoverPage) input(ctx context.Context, action string, x, y, toX, toY float64, text string) error {
	_, _, err := p.dispatchInput(ctx, action, x, y, toX, toY, text)
	return err
}

func (p *takeoverPage) keyInputKeepFocus(ctx context.Context, action, text string) (string, bool, error) {
	return p.dispatchInput(ctx, action, 0, 0, 0, 0, text)
}

func (p *takeoverPage) dispatchInput(ctx context.Context, action string, x, y, toX, toY float64, text string) (string, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen, seenKeyOnly, seenLayout, focus := p.seen, p.seenKeyOnly, p.seenLayout, p.focus
	p.seen, p.seenKeyOnly, p.seenLayout = takeoverView{}, false, 0
	v, err := p.view(ctx)
	if err != nil {
		return "", false, err
	}
	keyInput := action == "text" || action == "backspace" || action == "enter" || action == "escape"
	if keyInput {
		if !v.sameKeyViewport(seen) {
			return "", false, errTakeoverStale
		}
	} else if seenKeyOnly || v != seen {
		return "", false, errTakeoverStale
	}
	if keyInput && action != "escape" {
		current, err := p.currentFocus(ctx, v.loader)
		if err != nil {
			return "", false, err
		}
		if focus == "" || current != focus {
			return "", false, errTakeoverStale
		}
	}
	for _, n := range []float64{x, y, toX, toY} {
		if n < 0 || n > 1 || math.IsNaN(n) {
			return "", false, errTakeoverStale
		}
	}
	x, y = x*(v.ClientWidth-1), y*(v.ClientHeight-1)
	toX, toY = toX*(v.ClientWidth-1), toY*(v.ClientHeight-1)
	if !keyInput && (action == "tap" || action == "drag" || action == "scroll") {
		if seenLayout <= 0 {
			return "", false, errTakeoverStale
		}
		points := [][2]float64{{x, y}}
		if action == "drag" {
			points = append(points, [2]float64{toX, toY})
		}
		sameLayout, err := p.verifyPointerLayout(ctx, v.loader, seenLayout, points)
		if err != nil {
			return "", false, err
		}
		if !sameLayout {
			return "", false, errTakeoverStale
		}
	}
	switch action {
	case "text":
		if text == "" || len(text) > 1024 || !utf8.ValidString(text) || strings.ContainsAny(text, "\x00\r\n") {
			return "", false, errTakeoverStale
		}
		if err := p.call(ctx, "Input.insertText", map[string]any{"text": text}, nil); err != nil {
			return "", false, err
		}
	case "enter", "backspace", "escape":
		key, code := "Enter", 13
		if action == "backspace" {
			key, code = "Backspace", 8
		} else if action == "escape" {
			key, code = "Escape", 27
		}
		params := map[string]any{"type": "keyDown", "key": key, "code": key, "windowsVirtualKeyCode": code}
		if action == "enter" {
			params["text"] = "\r"
		}
		if p.call(ctx, "Input.dispatchKeyEvent", params, nil) != nil {
			return "", false, errTakeoverPageLost
		}
		delete(params, "text")
		params["type"] = "keyUp"
		if err := p.call(ctx, "Input.dispatchKeyEvent", params, nil); err != nil {
			return "", false, err
		}
		if action == "escape" {
			return "", false, nil
		}
	case "scroll":
		return "", false, p.call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": x - toX, "deltaY": y - toY}, nil)
	case "tap", "drag":
		mouse := func(kind string, px, py float64, buttons int) error {
			return p.call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": kind, "x": px, "y": py, "button": "left", "buttons": buttons, "clickCount": 1}, nil)
		}
		if mouse("mousePressed", x, y, 1) != nil {
			return "", false, errTakeoverPageLost
		}
		if action == "drag" {
			for i := 1; i <= 12; i++ {
				if mouse("mouseMoved", x+(toX-x)*float64(i)/12, y+(toY-y)*float64(i)/12, 1) != nil {
					return "", false, errTakeoverPageLost
				}
			}
			x, y = toX, toY
		}
		return "", false, mouse("mouseReleased", x, y, 0)
	default:
		return "", false, errTakeoverStale
	}
	// After a successful keyboard command, re-verify the viewport and active
	// editor generation. When focus stays on the exact same editable control,
	// re-arm seen so subsequent keystrokes can proceed without a full JPEG
	// screenshot round-trip. Any navigation, scroll, blur, or focus jump leaves
	// seen cleared so the client must fetch a fresh frame first.
	if keyInput {
		after, afterErr := p.view(ctx)
		if afterErr == nil && after.sameKeyViewport(seen) {
			afterFocus, focusErr := p.currentFocus(ctx, after.loader)
			if focusErr == nil && afterFocus != "" && afterFocus == focus {
				p.seen = after
				p.seenKeyOnly = true
				return afterFocus, true, nil
			}
		}
	}
	return "", false, nil
}

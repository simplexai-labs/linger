package localtools

import (
	"context"
	"crypto/rand"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"
)

const (
	liveViewportSourceAgentBrowser  = "agent_browser"
	liveViewportSourceDesktopWindow = "desktop_window"
	liveViewportSourceUserChrome    = "user_chrome"

	liveViewportModeObserving = "observing"
	liveViewportModeTakeover  = "takeover"

	liveViewportDefaultMaxWidth = 960
	liveViewportMinMaxWidth     = 240
	liveViewportMaxMaxWidth     = 1280
	liveViewportDefaultQuality  = 70
	liveViewportMinQuality      = 30
	liveViewportMaxQuality      = 90
	liveViewportMaxFrameBytes   = 2 << 20
	liveViewportCaptureTimeout  = 4 * time.Second
	userChromeFrameBusyWait     = 1200 * time.Millisecond
	userChromeFrameCacheTTL     = 10 * time.Second
)

type liveViewportCaptureSpec struct {
	Source   string
	WindowID uint32
	PID      int
	BundleID string
	MaxWidth int
	Quality  int
}

type operationViewportSnapshot struct {
	sessionID         string
	closing           bool
	browserUnknown    bool
	source            string
	appName           string
	bundleID          string
	windowID          uint32
	pid               int
	summary           string
	updatedAt         time.Time
	nativeBrowser     *nativeBrowser
	nativeProxy       *nativeCDPProxy
	userChromeClient  *mcpClient
	userChromeSession *userChromeSession
}

func (op *operation) acquireViewportCaptureSlot(ctx context.Context) (func(), error) {
	op.mu.Lock()
	if op.viewportCaptureSlot == nil {
		op.viewportCaptureSlot = make(chan struct{}, 1)
	}
	slot := op.viewportCaptureSlot
	op.mu.Unlock()
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (op *operation) takeoverRunKey() takeoverRun {
	op.mu.Lock()
	s := op.spec
	op.mu.Unlock()
	return takeoverRun{
		RunID:        s.ExecutionRunRef,
		ContextKey:   s.ScopeID,
		TenantID:     s.TenantID,
		OwnerActorID: s.OwnerActorID,
		ComputerID:   s.ComputerID,
		AgentID:      s.AgentID,
	}
}

func normalizeRunKey(run takeoverRun) takeoverRun {
	run.TaskID = ""
	run.AgentActorID = ""
	return run
}

func completeRunKey(run takeoverRun) bool {
	return run.RunID != "" &&
		run.ContextKey != "" &&
		run.TenantID != "" &&
		run.OwnerActorID != "" &&
		run.ComputerID != "" &&
		run.AgentID != ""
}

func browserIdentityForExecutable(executable string) (appName, bundleID string) {
	lower := strings.ToLower(strings.TrimSpace(executable))
	switch {
	case strings.Contains(lower, "chrome canary"):
		return "Google Chrome Canary", "com.google.Chrome.canary"
	case strings.Contains(lower, "chrome beta"):
		return "Google Chrome Beta", "com.google.Chrome.beta"
	case strings.Contains(lower, "brave"):
		return "Brave Browser", "com.brave.Browser"
	case strings.Contains(lower, "microsoft edge"), strings.Contains(lower, "msedge"):
		return "Microsoft Edge", "com.microsoft.edgemac"
	case strings.Contains(lower, "arc.app"), filepath.Base(lower) == "arc":
		return "Arc", "company.thebrowser.Browser"
	case strings.Contains(lower, "chromium"):
		return "Chromium", "org.chromium.Chromium"
	default:
		return "Google Chrome", "com.google.Chrome"
	}
}

func (op *operation) recordViewportAgentBrowser(nb *nativeBrowser, proxy *nativeCDPProxy) {
	if op == nil {
		return
	}
	appName, bundleID := "Google Chrome", "com.google.Chrome"
	if op.manager != nil {
		if exe := managedBrowserExecutable(op.manager.env); exe != "" {
			appName, bundleID = browserIdentityForExecutable(exe)
		}
	}
	op.mu.Lock()
	if op.viewportSessionID == "" {
		op.viewportSessionID = "vp_" + rand.Text()
	}
	sourceChanged := op.viewportSource != liveViewportSourceAgentBrowser
	op.viewportSource = liveViewportSourceAgentBrowser
	op.viewportAppName = appName
	op.viewportBundleID = bundleID
	op.viewportWindowID = 0
	op.viewportPID = 0
	op.viewportNativeBrowser = nb
	op.viewportNativeProxy = proxy
	op.viewportUserChromeClient = nil
	op.viewportUserChromeSession = nil
	op.viewportUpdatedAt = time.Now()
	op.mu.Unlock()
	if sourceChanged {
		op.bumpViewportPageGen()
	}
}

func (op *operation) recordViewportUserChrome(chrome *browserConnection) {
	op.recordViewportUserChromeSession(chrome, nil)
}

func (op *operation) recordViewportUserChromeSession(chrome *browserConnection, session *userChromeSession) {
	if op == nil {
		return
	}
	exe := ""
	if chrome != nil {
		exe = chrome.BrowserExecutable
	}
	appName, bundleID := browserIdentityForExecutable(exe)
	var client *mcpClient
	if session != nil {
		client = session.client
	}
	op.mu.Lock()
	if op.viewportSessionID == "" {
		op.viewportSessionID = "vp_" + rand.Text()
	}
	changed := op.viewportSource != liveViewportSourceUserChrome ||
		(session != nil && (op.viewportUserChromeSession != session || op.viewportUserChromeClient != client))
	op.viewportSource = liveViewportSourceUserChrome
	op.viewportAppName = appName
	op.viewportBundleID = bundleID
	op.viewportWindowID = 0
	op.viewportPID = 0
	if session != nil {
		op.viewportUserChromeSession = session
		op.viewportUserChromeClient = client
	}
	op.viewportUpdatedAt = time.Now()
	op.mu.Unlock()
	if changed {
		op.bumpViewportPageGen()
	}
}

func (op *operation) clearViewportUserChrome() {
	if op == nil {
		return
	}
	op.mu.Lock()
	if op.viewportSource == liveViewportSourceUserChrome {
		op.viewportSource = ""
		op.viewportAppName = ""
		op.viewportBundleID = ""
	}
	op.viewportUserChromeClient = nil
	op.viewportUserChromeSession = nil
	op.mu.Unlock()
	op.bumpViewportPageGen()
}

func (op *operation) recordViewportDesktopWindow(pid int, bundleID, appName string, windowID uint32) {
	if op == nil || windowID == 0 {
		return
	}
	bundleID = strings.TrimSpace(bundleID)
	appName = strings.TrimSpace(appName)
	if appName == "" {
		if bundleID != "" {
			appName = bundleID
		} else if pid > 0 {
			appName = fmt.Sprintf("PID %d", pid)
		} else {
			appName = "Desktop"
		}
	}
	op.mu.Lock()
	if op.viewportSessionID == "" {
		op.viewportSessionID = "vp_" + rand.Text()
	}
	sourceChanged := op.viewportSource != liveViewportSourceDesktopWindow
	op.viewportSource = liveViewportSourceDesktopWindow
	op.viewportAppName = appName
	op.viewportBundleID = bundleID
	op.viewportWindowID = windowID
	op.viewportPID = pid
	op.viewportUserChromeClient = nil
	op.viewportUserChromeSession = nil
	op.viewportUpdatedAt = time.Now()
	op.mu.Unlock()
	if sourceChanged {
		op.bumpViewportPageGen()
	}
}

func (op *operation) removeViewportDesktopWindow(windowID uint32, fallback *activeComputerUseWindow) {
	if op == nil || windowID == 0 {
		return
	}
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.viewportSource != liveViewportSourceDesktopWindow || op.viewportWindowID != windowID {
		return
	}
	if fallback != nil && fallback.windowID != 0 {
		op.viewportWindowID = fallback.windowID
		op.viewportPID = fallback.pid
		op.viewportBundleID = strings.TrimSpace(fallback.bundleID)
		op.viewportAppName = strings.TrimSpace(fallback.appName)
		if op.viewportAppName == "" {
			op.viewportAppName = op.viewportBundleID
		}
		if op.viewportAppName == "" {
			op.viewportAppName = "Desktop"
		}
		op.viewportUpdatedAt = time.Now()
		return
	}
	op.viewportSource = ""
	op.viewportWindowID = 0
	op.viewportPID = 0
	op.viewportAppName = ""
	op.viewportBundleID = ""
}

func (op *operation) clearViewportDesktopWindow() {
	if op == nil {
		return
	}
	op.mu.Lock()
	if op.viewportSource == liveViewportSourceDesktopWindow {
		op.viewportSource = ""
		op.viewportWindowID = 0
		op.viewportPID = 0
		op.viewportAppName = ""
		op.viewportBundleID = ""
	}
	op.mu.Unlock()
}

func (op *operation) setViewportSummary(summary string) {
	if op == nil {
		return
	}
	op.mu.Lock()
	op.viewportSummary = summary
	op.mu.Unlock()
}

func (op *operation) bumpViewportPageGen() {
	if op == nil {
		return
	}
	op.viewportPageGen.Add(1)
	op.clearCachedViewportFrame()
}

func (op *operation) clearCachedViewportFrame() {
	if op == nil {
		return
	}
	op.viewportFrameMu.Lock()
	op.viewportLastJPEG = nil
	op.viewportLastWidth = 0
	op.viewportLastHeight = 0
	op.viewportLastMaxWidth = 0
	op.viewportLastAt = time.Time{}
	op.viewportLastSource = ""
	op.viewportLastClient = nil
	op.viewportLastPageGen = 0
	op.viewportFrameMu.Unlock()
}

type cachedViewportFrame struct {
	jpeg    []byte
	width   int
	height  int
	version uint64
	etag    string
	pageGen uint64
}

func (op *operation) freshCachedViewportFrame(source string, client *mcpClient, maxWidth int, expectedPageGen uint64, now time.Time) (cachedViewportFrame, bool) {
	if op == nil || source == "" {
		return cachedViewportFrame{}, false
	}
	if op.viewportPageGen.Load() != expectedPageGen {
		return cachedViewportFrame{}, false
	}
	op.viewportFrameMu.Lock()
	defer op.viewportFrameMu.Unlock()
	if len(op.viewportLastJPEG) == 0 || op.viewportLastWidth < 1 || op.viewportLastHeight < 1 {
		return cachedViewportFrame{}, false
	}
	if op.viewportLastSource != source || op.viewportLastClient != client || op.viewportLastMaxWidth != maxWidth || op.viewportLastPageGen != expectedPageGen {
		return cachedViewportFrame{}, false
	}
	if op.viewportLastAt.IsZero() || now.Sub(op.viewportLastAt) > userChromeFrameCacheTTL {
		return cachedViewportFrame{}, false
	}
	return cachedViewportFrame{
		jpeg:    op.viewportLastJPEG,
		width:   op.viewportLastWidth,
		height:  op.viewportLastHeight,
		version: op.viewportFrameVer,
		etag:    op.viewportFrameETag,
		pageGen: op.viewportLastPageGen,
	}, true
}

func (op *operation) viewportSnapshot() operationViewportSnapshot {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.viewportSessionID == "" {
		op.viewportSessionID = "vp_" + rand.Text()
	}
	return operationViewportSnapshot{
		sessionID:         op.viewportSessionID,
		closing:           op.closing,
		browserUnknown:    op.browserUnknown != nil,
		source:            op.viewportSource,
		appName:           op.viewportAppName,
		bundleID:          op.viewportBundleID,
		windowID:          op.viewportWindowID,
		pid:               op.viewportPID,
		summary:           op.viewportSummary,
		updatedAt:         op.viewportUpdatedAt,
		nativeBrowser:     op.viewportNativeBrowser,
		nativeProxy:       op.viewportNativeProxy,
		userChromeClient:  op.viewportUserChromeClient,
		userChromeSession: op.viewportUserChromeSession,
	}
}

func userChromeObservable(snap operationViewportSnapshot) bool {
	if snap.closing || snap.browserUnknown || snap.userChromeClient == nil {
		return false
	}
	if snap.userChromeClient.closed() || snap.userChromeClient.isRelayClosed() {
		return false
	}
	if snap.userChromeSession != nil && snap.userChromeSession.disconnectedByOwner.Load() {
		return false
	}
	return true
}

func nativeBrowserAlive(nb *nativeBrowser) bool {
	if nb == nil || strings.TrimSpace(nb.webSocketEndpoint) == "" {
		return false
	}
	if nb.done == nil {
		return true
	}
	select {
	case <-nb.done:
		return false
	default:
		return true
	}
}

func durationToRemainingSec(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int(math.Ceil(d.Seconds()))
}

func (m *Manager) windowShareHelperAvailable() bool {
	if m == nil {
		return false
	}
	if m.goos != "" && m.goos != "darwin" && m.goos != "windows" {
		return false
	}
	m.windowShareMu.Lock()
	defer m.windowShareMu.Unlock()
	if m.windowShare != nil {
		return m.windowShare.canCaptureFrame()
	}
	if m.windowShareHelperChecked {
		return m.windowShareHelperAvail
	}
	watcher := newWindowShareWatcher(m.options.WindowShareHelperPath, nil)
	avail := watcher != nil && watcher.canCaptureFrame()
	m.windowShareHelperChecked = true
	m.windowShareHelperAvail = avail
	return avail
}

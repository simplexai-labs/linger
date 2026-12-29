package localtools

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
)

const (
	lingerCursorThemeID   = "com.heylinger.cursor.purple"
	lingerCursorThemeFile = lingerCursorThemeID + ".cua-theme"
	// defaultCuaOverlayIdleTimeout releases the floating LingerWindowShare
	// overlay and tray Computer Use badge after an Operation performs no CUA
	// desktop tool calls for this duration while not paused.
	defaultCuaOverlayIdleTimeout = 90 * time.Second
)

// ComputerUseApp describes one desktop application currently controlled by an
// active Computer Use Operation.
type ComputerUseApp struct {
	BundleID  string   `json:"bundle_id"`
	AppName   string   `json:"app_name"`
	PID       int      `json:"pid"`
	WindowIDs []uint32 `json:"window_ids"`
}

type activeComputerUseWindow struct {
	bundleID string
	appName  string
	pid      int
	windowID uint32
}

// cuaCursorThemeDir returns the directory holding the bundled Linger purple
// cursor theme beside cuaPath, or "" when the theme artifact is absent.
func cuaCursorThemeDir(cuaPath string) string {
	if !filepath.IsAbs(cuaPath) {
		return ""
	}
	themeDir := filepath.Join(filepath.Dir(cuaPath), "cursor-themes")
	info, err := os.Stat(filepath.Join(themeDir, lingerCursorThemeFile))
	if err != nil || info.IsDir() {
		return ""
	}
	return themeDir
}

func (m *Manager) recordComputerUseWindow(op *operation, pid int, bundleID, appName string, windowID uint32) {
	if m == nil || op == nil || windowID == 0 {
		return
	}
	bundleID = strings.TrimSpace(bundleID)
	appName = strings.TrimSpace(appName)
	m.computerUseMu.Lock()
	if m.computerUseWindows == nil {
		m.computerUseWindows = map[*operation]map[uint32]activeComputerUseWindow{}
	}
	windows := m.computerUseWindows[op]
	if windows == nil {
		windows = map[uint32]activeComputerUseWindow{}
		m.computerUseWindows[op] = windows
	}
	existing := windows[windowID]
	if pid > 0 {
		existing.pid = pid
	}
	if bundleID != "" {
		existing.bundleID = bundleID
	}
	if appName != "" {
		existing.appName = appName
	}
	existing.windowID = windowID
	windows[windowID] = existing
	m.computerUseMu.Unlock()
	op.recordViewportDesktopWindow(existing.pid, existing.bundleID, existing.appName, existing.windowID)
}

func (m *Manager) removeComputerUseWindow(op *operation, windowID uint32) {
	if m == nil || op == nil || windowID == 0 {
		return
	}
	var fallback *activeComputerUseWindow
	m.computerUseMu.Lock()
	windows := m.computerUseWindows[op]
	if windows != nil {
		delete(windows, windowID)
		if len(windows) == 0 {
			delete(m.computerUseWindows, op)
		} else {
			for _, candidate := range windows {
				if fallback == nil || candidate.windowID < fallback.windowID {
					entry := candidate
					fallback = &entry
				}
			}
		}
	}
	m.computerUseMu.Unlock()
	op.removeViewportDesktopWindow(windowID, fallback)
}

func (m *Manager) clearComputerUseOperation(op *operation) bool {
	if m == nil || op == nil {
		return false
	}
	m.computerUseMu.Lock()
	had := len(m.computerUseWindows[op]) > 0
	delete(m.computerUseWindows, op)
	m.computerUseMu.Unlock()
	op.clearViewportDesktopWindow()
	return had
}

func (m *Manager) hasComputerUseWindows(op *operation) bool {
	if m == nil || op == nil {
		return false
	}
	m.computerUseMu.Lock()
	has := len(m.computerUseWindows[op]) > 0
	m.computerUseMu.Unlock()
	return has
}

func (m *Manager) overlayIdleTimeout() time.Duration {
	if m != nil && m.cuaOverlayIdleTimeout > 0 {
		return m.cuaOverlayIdleTimeout
	}
	return defaultCuaOverlayIdleTimeout
}

// ReleaseOperationComputerUse hides any active desktop window-share overlay and
// tray entry held by the matching Operation without cancelling the Operation or
// closing its CUA driver, so subsequent CUA calls can re-attach cleanly.
func (m *Manager) ReleaseOperationComputerUse(identity mcpproxy.OperationIdentity) {
	op := m.operationForIdentity(identity)
	if op == nil {
		return
	}
	op.releaseComputerUseOverlay("background_waiting", nil)
}

func (op *operation) beginCuaOverlayCall() {
	if op == nil {
		return
	}
	op.cuaOverlayMu.Lock()
	op.cuaActiveCalls++
	op.stopCuaOverlayIdleTimerLocked()
	op.cuaOverlayMu.Unlock()
}

func (op *operation) endCuaOverlayCall() {
	if op == nil {
		return
	}
	op.cuaOverlayMu.Lock()
	if op.cuaActiveCalls > 0 {
		op.cuaActiveCalls--
	}
	if op.cuaActiveCalls == 0 {
		op.scheduleCuaOverlayIdleTimerLocked()
	}
	op.cuaOverlayMu.Unlock()
}

func (op *operation) closeCuaOverlay() {
	if op == nil {
		return
	}
	op.cuaOverlayMu.Lock()
	op.cuaOverlayClosed = true
	op.stopCuaOverlayIdleTimerLocked()
	op.cuaOverlayMu.Unlock()
}

func (op *operation) stopCuaOverlayIdleTimer() {
	if op == nil {
		return
	}
	op.cuaOverlayMu.Lock()
	op.stopCuaOverlayIdleTimerLocked()
	op.cuaOverlayMu.Unlock()
}

func (op *operation) stopCuaOverlayIdleTimerLocked() {
	op.cuaIdleGen++
	if op.cuaIdleTimer != nil {
		op.cuaIdleTimer.Stop()
		op.cuaIdleTimer = nil
	}
}

func (op *operation) scheduleCuaOverlayIdleTimer() {
	if op == nil {
		return
	}
	op.cuaOverlayMu.Lock()
	op.scheduleCuaOverlayIdleTimerLocked()
	op.cuaOverlayMu.Unlock()
}

func (op *operation) scheduleCuaOverlayIdleTimerLocked() {
	if op.manager == nil || op.cuaOverlayClosed || op.ended() {
		op.stopCuaOverlayIdleTimerLocked()
		return
	}
	if op.cuaActiveCalls > 0 {
		op.stopCuaOverlayIdleTimerLocked()
		return
	}
	if !op.manager.hasComputerUseWindows(op) {
		op.stopCuaOverlayIdleTimerLocked()
		return
	}
	if op.pauseGate != nil && op.pauseGate.IsPaused() {
		op.stopCuaOverlayIdleTimerLocked()
		return
	}
	timeout := op.manager.overlayIdleTimeout()
	if op.cuaIdleTimer != nil {
		op.cuaIdleTimer.Stop()
	}
	op.cuaIdleGen++
	gen := op.cuaIdleGen
	op.cuaIdleTimer = time.AfterFunc(timeout, func() {
		op.onCuaOverlayIdle(gen)
	})
}

func (op *operation) trackCuaOverlayWindow(watcher *windowShareWatcher, taskID string, pid int, bundleID, appName string, windowID uint32) {
	if op == nil || windowID == 0 {
		return
	}
	op.cuaOverlayMu.Lock()
	defer op.cuaOverlayMu.Unlock()
	if op.cuaOverlayClosed || op.ended() {
		return
	}
	if op.manager != nil {
		op.manager.recordComputerUseWindow(op, pid, bundleID, appName, windowID)
	}
	if watcher != nil {
		watcher.watchWindowForTask(taskID, windowID, pid, appName, bundleID)
	}
	op.scheduleCuaOverlayIdleTimerLocked()
}

func (op *operation) onCuaOverlayIdle(gen uint64) {
	if op == nil {
		return
	}
	op.releaseComputerUseOverlay("idle_timeout", &gen)
}

// releaseComputerUseOverlay releases this Operation's tray Computer Use badge
// and ScreenCaptureKit floating preview card without cancelling op.ctx or
// tearing down op.cua, allowing future CUA calls to re-watch the window.
func (op *operation) releaseComputerUseOverlay(reason string, expectedGen *uint64) {
	if op == nil || op.manager == nil {
		return
	}
	op.cuaOverlayMu.Lock()
	if op.cuaOverlayClosed || op.ended() || op.cuaActiveCalls > 0 {
		op.cuaOverlayMu.Unlock()
		return
	}
	if expectedGen != nil && op.cuaIdleGen != *expectedGen {
		op.cuaOverlayMu.Unlock()
		return
	}
	paused := op.pauseGate != nil && op.pauseGate.IsPaused()
	if reason == "idle_timeout" && paused {
		op.cuaIdleTimer = nil
		op.cuaOverlayMu.Unlock()
		return
	}
	op.stopCuaOverlayIdleTimerLocked()
	hadWindows := op.manager.clearComputerUseOperation(op)
	var (
		watcher *windowShareWatcher
		taskID  string
	)
	op.cuaMu.Lock()
	if op.cua != nil {
		watcher = op.cua.windowShare
		taskID = op.cua.windowShareTaskID()
	}
	op.cuaMu.Unlock()
	if watcher != nil {
		watcher.stopTask(taskID)
	}
	if reason != "idle_timeout" && hadWindows && paused {
		op.pauseGate.SetPaused(false)
	}
	op.cuaOverlayMu.Unlock()
	if hadWindows {
		slog.Info("computer.window_share.overlay_released", "reason", reason, "task_id", taskID, "operation_id", op.identity.OperationID)
	}
}
// ActiveComputerUseApps returns the deduplicated list of desktop applications
// currently operated by active Computer Use Operations.
func (m *Manager) ActiveComputerUseApps() []ComputerUseApp {
	if m == nil {
		return nil
	}
	m.computerUseMu.Lock()
	defer m.computerUseMu.Unlock()
	if len(m.computerUseWindows) == 0 {
		return nil
	}
	type aggregated struct {
		app     ComputerUseApp
		windows map[uint32]bool
	}
	byKey := map[string]*aggregated{}
	for _, windows := range m.computerUseWindows {
		for _, entry := range windows {
			key := computerUseAppKey(entry.bundleID, entry.pid, entry.windowID)
			agg := byKey[key]
			if agg == nil {
				agg = &aggregated{
					app: ComputerUseApp{
						BundleID: entry.bundleID,
						AppName:  entry.appName,
						PID:      entry.pid,
					},
					windows: map[uint32]bool{},
				}
				byKey[key] = agg
			} else {
				if agg.app.BundleID == "" && entry.bundleID != "" {
					agg.app.BundleID = entry.bundleID
				}
				if agg.app.AppName == "" && entry.appName != "" {
					agg.app.AppName = entry.appName
				}
				if agg.app.PID == 0 && entry.pid > 0 {
					agg.app.PID = entry.pid
				}
			}
			agg.windows[entry.windowID] = true
		}
	}
	result := make([]ComputerUseApp, 0, len(byKey))
	for _, agg := range byKey {
		if agg.app.AppName == "" {
			if agg.app.BundleID != "" {
				agg.app.AppName = agg.app.BundleID
			} else if agg.app.PID > 0 {
				agg.app.AppName = fmt.Sprintf("PID %d", agg.app.PID)
			}
		}
		ids := make([]uint32, 0, len(agg.windows))
		for id := range agg.windows {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		agg.app.WindowIDs = ids
		result = append(result, agg.app)
	}
	slices.SortFunc(result, func(a, b ComputerUseApp) int {
		if cmp := strings.Compare(strings.ToLower(a.AppName), strings.ToLower(b.AppName)); cmp != 0 {
			return cmp
		}
		if cmp := strings.Compare(strings.ToLower(a.BundleID), strings.ToLower(b.BundleID)); cmp != 0 {
			return cmp
		}
		return a.PID - b.PID
	})
	return result
}

func computerUseAppKey(bundleID string, pid int, windowID uint32) string {
	if normalized := strings.ToLower(strings.TrimSpace(bundleID)); normalized != "" {
		return "bundle:" + normalized
	}
	if pid > 0 {
		return fmt.Sprintf("pid:%d", pid)
	}
	return fmt.Sprintf("window:%d", windowID)
}

// StopComputerUseApp stops the ScreenCaptureKit stream and visual overlay for
// the matching application and cancels active Operations targeting it.
func (m *Manager) StopComputerUseApp(bundleID string, pid int) {
	if m == nil {
		return
	}
	normalizedBundle := strings.ToLower(strings.TrimSpace(bundleID))
	if normalizedBundle == "" && pid <= 0 {
		return
	}
	var matchedOps []*operation
	m.computerUseMu.Lock()
	for op, windows := range m.computerUseWindows {
		matched := false
		for id, entry := range windows {
			if (pid > 0 && entry.pid == pid) || (normalizedBundle != "" && strings.EqualFold(entry.bundleID, normalizedBundle)) {
				delete(windows, id)
				matched = true
			}
		}
		if len(windows) == 0 {
			delete(m.computerUseWindows, op)
		}
		if matched {
			matchedOps = append(matchedOps, op)
		}
	}
	m.computerUseMu.Unlock()
	if shared := m.sharedWindowShareIfStarted(); shared != nil {
		shared.stopApp(bundleID, pid)
	}
	for _, op := range matchedOps {
		op.stopCuaOverlayIdleTimer()
		var watcher *windowShareWatcher
		var shared bool
		op.cuaMu.Lock()
		if op.cua != nil {
			watcher = op.cua.windowShare
			shared = op.cua.windowShareShared
		}
		op.cuaMu.Unlock()
		if watcher != nil && !shared {
			watcher.stopApp(bundleID, pid)
		}
		if op.cancel != nil {
			op.cancel()
		}
	}
}

// StopAllComputerUse stops all active ScreenCaptureKit overlays and cancels all
// active Computer Use Operations.
func (m *Manager) StopAllComputerUse() {
	if m == nil {
		return
	}
	m.takeover.revoke()
	m.computerUseMu.Lock()
	matchedOps := make([]*operation, 0, len(m.computerUseWindows))
	for op := range m.computerUseWindows {
		matchedOps = append(matchedOps, op)
	}
	clear(m.computerUseWindows)
	m.computerUseMu.Unlock()
	if shared := m.sharedWindowShareIfStarted(); shared != nil {
		shared.stopAll()
	}
	for _, op := range matchedOps {
		op.stopCuaOverlayIdleTimer()
		var watcher *windowShareWatcher
		var shared bool
		op.cuaMu.Lock()
		if op.cua != nil {
			watcher = op.cua.windowShare
			shared = op.cua.windowShareShared
		}
		op.cuaMu.Unlock()
		if watcher != nil && !shared {
			watcher.stopAll()
		}
		if op.cancel != nil {
			op.cancel()
		}
	}
}

func (m *Manager) sharedWindowShare() *windowShareWatcher {
	if m == nil {
		return nil
	}
	m.windowShareMu.Lock()
	defer m.windowShareMu.Unlock()
	if m.windowShare != nil {
		return m.windowShare
	}
	watcher := newWindowShareWatcher(m.options.WindowShareHelperPath, m.handleWindowShareStopped)
	if watcher == nil {
		return nil
	}
	if m.features().PiP {
		watcher.setPiPEnabled(true)
		watcher.setOnPauseToggled(m.handleWindowSharePauseToggled)
	}
	m.windowShare = watcher
	return watcher
}

func (m *Manager) sharedWindowShareIfStarted() *windowShareWatcher {
	if m == nil {
		return nil
	}
	m.windowShareMu.Lock()
	defer m.windowShareMu.Unlock()
	return m.windowShare
}

func (m *Manager) closeSharedWindowShare() {
	if m == nil {
		return
	}
	m.windowShareMu.Lock()
	watcher := m.windowShare
	m.windowShare = nil
	m.windowShareMu.Unlock()
	if watcher != nil {
		watcher.close()
	}
}

func (m *Manager) handleWindowShareStopped(event windowShareStoppedEvent) {
	if m == nil || event.WindowID == 0 {
		return
	}
	type removedWindow struct {
		op       *operation
		fallback *activeComputerUseWindow
	}
	var removed []removedWindow
	var (
		canceledOps []*operation
		clearedOps  []*operation
	)
	m.computerUseMu.Lock()
	for op, windows := range m.computerUseWindows {
		if event.TaskID != "" && op.label != "" && op.label != event.TaskID {
			continue
		}
		if _, ok := windows[event.WindowID]; !ok {
			continue
		}
		delete(windows, event.WindowID)
		var fallback *activeComputerUseWindow
		if len(windows) == 0 {
			delete(m.computerUseWindows, op)
			clearedOps = append(clearedOps, op)
		} else {
			for _, candidate := range windows {
				if fallback == nil || candidate.windowID < fallback.windowID {
					entry := candidate
					fallback = &entry
				}
			}
		}
		removed = append(removed, removedWindow{op: op, fallback: fallback})
		if event.StoppedByUser {
			canceledOps = append(canceledOps, op)
		}
	}
	m.computerUseMu.Unlock()
	for _, entry := range removed {
		entry.op.removeViewportDesktopWindow(event.WindowID, entry.fallback)
	}
	for _, op := range clearedOps {
		op.stopCuaOverlayIdleTimer()
	}
	for _, op := range canceledOps {
		op.stopCuaOverlayIdleTimer()
		if op.cancel != nil {
			op.cancel()
		}
	}
}

func (m *Manager) handleWindowSharePauseToggled(paused bool) {
	if m == nil {
		return
	}
	var ops []*operation
	m.computerUseMu.Lock()
	for op := range m.computerUseWindows {
		ops = append(ops, op)
	}
	m.computerUseMu.Unlock()
	for _, op := range ops {
		op.cuaOverlayMu.Lock()
		if op.pauseGate != nil {
			op.pauseGate.SetPaused(paused)
		}
		if paused {
			op.stopCuaOverlayIdleTimerLocked()
		} else {
			op.scheduleCuaOverlayIdleTimerLocked()
		}
		op.cuaOverlayMu.Unlock()
	}
}

func (op *operation) syncWindowSharePaused(paused bool) {
	if op == nil || op.manager == nil {
		return
	}
	if shared := op.manager.sharedWindowShareIfStarted(); shared != nil {
		shared.setPaused(paused)
	}
	var watcher *windowShareWatcher
	var isShared bool
	op.cuaMu.Lock()
	if op.cua != nil {
		watcher = op.cua.windowShare
		isShared = op.cua.windowShareShared
	}
	op.cuaMu.Unlock()
	if watcher != nil && !isShared {
		watcher.setPaused(paused)
	}
}

package localtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/color"
	"image/jpeg"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
)

func TestValidWindowsTakeoverPipeName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  bool
	}{
		{"valid 32-hex", `\\.\pipe\linger-bt-0123456789abcdef0123456789abcdef`, true},
		{"valid 16-hex", `\\.\pipe\linger-bt-0123456789abcdef`, true},
		{"reject unix", `/tmp/lgr-bt-1234567890ab/s`, false},
		{"reject unrelated pipe", `\\.\pipe\unrelated-pipe`, false},
		{"reject uppercase", `\\.\pipe\linger-bt-0123456789ABCDEF`, false},
		{"reject remote", `\\evilhost\pipe\linger-bt-0123456789abcdef`, false},
		{"reject empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := validWindowsTakeoverPipeName(tc.input); got != tc.want {
				t.Errorf("validWindowsTakeoverPipeName(%q) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}
}

func TestBGRABufferToRGBAAndSharedEncodeLiveViewportImage(t *testing.T) {
	// 2x1 BGRA pixels: first pixel R=0x11, G=0x22, B=0x33; second R=0xaa, G=0xbb, B=0xcc.
	bgra := []byte{
		0x33, 0x22, 0x11, 0x00,
		0xcc, 0xbb, 0xaa, 0x42,
	}
	img, err := bgraBufferToRGBA(bgra, 2, 1)
	if err != nil {
		t.Fatalf("bgraBufferToRGBA failed: %v", err)
	}
	if got := img.RGBAAt(0, 0); got != (color.RGBA{R: 0x11, G: 0x22, B: 0x33, A: 0xff}) {
		t.Fatalf("pixel (0,0) = %+v, want {11 22 33 ff}", got)
	}
	if got := img.RGBAAt(1, 0); got != (color.RGBA{R: 0xaa, G: 0xbb, B: 0xcc, A: 0xff}) {
		t.Fatalf("pixel (1,0) = %+v, want {aa bb cc ff}", got)
	}

	if _, err := bgraBufferToRGBA(bgra[:4], 2, 1); err == nil {
		t.Fatal("expected error for truncated BGRA buffer")
	}
	if _, err := bgraBufferToRGBA(bgra, 0, 1); err == nil {
		t.Fatal("expected error for zero width")
	}
	if _, err := bgraBufferToRGBA(bgra, maxWindowCaptureDim+1, 1); err == nil {
		t.Fatal("expected error for oversized width")
	}

	// Verify shared encoder downscales 1200x600 -> 600x300 JPEG.
	largeBuf := make([]byte, 1200*600*4)
	for i := 0; i < len(largeBuf); i += 4 {
		largeBuf[i] = 0x90   // B
		largeBuf[i+1] = 0x50 // G
		largeBuf[i+2] = 0x20 // R
	}
	largeImg, err := bgraBufferToRGBA(largeBuf, 1200, 600)
	if err != nil {
		t.Fatal(err)
	}
	encoded, w, h, err := encodeLiveViewportImage(largeImg, 600, 75)
	if err != nil {
		t.Fatalf("encodeLiveViewportImage failed: %v", err)
	}
	if w != 600 || h != 300 {
		t.Fatalf("encoded dimensions = %dx%d, want 600x300", w, h)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(encoded))
	if err != nil || cfg.Width != 600 || cfg.Height != 300 {
		t.Fatalf("decoded JPEG = (%+v, %v), want 600x300", cfg, err)
	}
}

func TestWindowsTrackActiveWindowResolvesUWPAndWin32Identity(t *testing.T) {
	prevInspect := windowsInspectWindow
	prevExe := windowsProcessExeBase
	t.Cleanup(func() {
		windowsInspectWindow = prevInspect
		windowsProcessExeBase = prevExe
	})

	_, m, op, _ := testLiveViewportFixture(t)
	m.goos = "windows"
	c := &cuaSession{op: op, goos: "windows"}

	// UWP app hosted under ApplicationFrameHost resolves HostedExeBase.
	windowsInspectWindow = func(pid, windowID int64) windowsWindowIdentity {
		return windowsWindowIdentity{
			Exists:        true,
			PID:           pid,
			ClassName:     "ApplicationFrameWindow",
			ExeBase:       "ApplicationFrameHost.exe",
			HostedExeBase: "CalculatorApp.exe",
		}
	}
	windowsProcessExeBase = func(pid int64) string { return "ApplicationFrameHost.exe" }

	c.trackActiveWindow(t.Context(), map[string]any{"pid": float64(4200), "window_id": float64(0x102030)})
	snap := op.viewportSnapshot()
	if snap.source != liveViewportSourceDesktopWindow || snap.windowID != 0x102030 || snap.pid != 4200 {
		t.Fatalf("unexpected desktop window snapshot: %+v", snap)
	}
	if snap.bundleID != "CalculatorApp.exe" || snap.appName != "CalculatorApp" {
		t.Fatalf("UWP identity = (%q, %q), want (CalculatorApp.exe, CalculatorApp)", snap.bundleID, snap.appName)
	}

	// Standard Win32 app falls back cleanly to ExeBase.
	windowsInspectWindow = func(pid, windowID int64) windowsWindowIdentity {
		return windowsWindowIdentity{
			Exists:  true,
			PID:     pid,
			ExeBase: `C:\Windows\System32\notepad.exe`,
		}
	}
	c.trackActiveWindow(t.Context(), map[string]any{"pid": float64(5100), "window_id": float64(0x203040)})
	snap = op.viewportSnapshot()
	if snap.windowID != 0x203040 || snap.pid != 5100 || snap.bundleID != "notepad.exe" || snap.appName != "notepad" {
		t.Fatalf("Win32 identity = (wid=%x, pid=%d, %q, %q), want (203040, 5100, notepad.exe, notepad)", snap.windowID, snap.pid, snap.bundleID, snap.appName)
	}
}

func TestLinuxReportBlockerPhoneTakeoverPendingAndPauseGate(t *testing.T) {
	_, _, op, _ := testLiveViewportFixture(t)
	op.phoneReports = true

	// 1. Pause gate must suspend linuxComputerCall before returning pending.
	op.pauseGate.SetPaused(true)
	pausedCtx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := op.linuxComputerCall(pausedCtx, "report_blocker", json.RawMessage(`{"kind":"login_required","url":"https://github.com/login"}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected paused linux report_blocker to wait on pauseGate, got %v", err)
	}
	op.pauseGate.SetPaused(false)

	// 2. Unpaused phone challenge returns takeover=pending so ui_runtime calls offerTakeover.
	raw, err := op.linuxComputerCall(t.Context(), "report_blocker", json.RawMessage(`{"kind":"login_required","url":"https://github.com/login"}`))
	if err != nil {
		t.Fatalf("linuxComputerCall report_blocker failed: %v", err)
	}
	if !strings.Contains(string(raw), `"takeover":"pending"`) {
		t.Fatalf("expected takeover=pending response, got %s", raw)
	}
}

func TestWaylandUnavailableDesktopStillAdvertisesAndDispatchesReportBlocker(t *testing.T) {
	tools := unavailableComputerTools()
	if !slices.ContainsFunc(tools, func(item tool) bool { return item.Name == "report_blocker" }) {
		t.Fatalf("unavailableComputerTools() omitted report_blocker: %+v", tools)
	}
	if !slices.ContainsFunc(tools, func(item tool) bool { return item.Name == checkPermissionsTool }) {
		t.Fatalf("unavailableComputerTools() omitted %s: %+v", checkPermissionsTool, tools)
	}

	_, _, op, _ := testLiveViewportFixture(t)
	op.computerErr = errors.New("desktop automation requires X11; Wayland session is unsupported")
	op.phoneReports = true

	// Desktop-dependent tools still report COMPUTER_UNAVAILABLE.
	if _, err := op.computerCall(t.Context(), checkPermissionsTool, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "COMPUTER_UNAVAILABLE") {
		t.Fatalf("check_permissions with computerErr = %v, want COMPUTER_UNAVAILABLE", err)
	}

	// Driver-independent report_blocker honors pauseGate and dispatches cleanly.
	op.pauseGate.SetPaused(true)
	pausedCtx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	if _, err := op.computerCall(pausedCtx, "report_blocker", json.RawMessage(`{"kind":"login_required","url":"https://github.com/login"}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("paused Wayland report_blocker = %v, want context.DeadlineExceeded", err)
	}
	op.pauseGate.SetPaused(false)

	raw, err := op.computerCall(t.Context(), "report_blocker", json.RawMessage(`{"kind":"login_required","url":"https://github.com/login"}`))
	if err != nil {
		t.Fatalf("Wayland computerCall report_blocker failed: %v", err)
	}
	if !strings.Contains(string(raw), `"takeover":"pending"`) {
		t.Fatalf("Wayland report_blocker result = %s, want takeover=pending", raw)
	}

	// Without phone takeover, report_blocker still falls back to standard blocker recording.
	op.phoneReports = false
	fallback, err := op.computerCall(t.Context(), "report_blocker", json.RawMessage(`{"kind":"captcha","url":"https://example.com/challenge"}`))
	if err != nil {
		t.Fatalf("Wayland report_blocker standard fallback failed: %v", err)
	}
	if len(fallback) == 0 {
		t.Fatal("expected non-empty standard report_blocker output")
	}
}

func TestLinuxRunActionsStopsOnMobilePauseAndRevisionChange(t *testing.T) {
	t.Run("pause during step 1 stops before step 2 and releases desktop lease", func(t *testing.T) {
		op, driver, m := newFakeLinuxHarness(t, "1001", "Terminal")
		op.pauseGate = newPauseGate(defaultMaxPauseBudget)
		t.Cleanup(op.pauseGate.Close)

		// Establish observed window so checkWindow succeeds.
		if _, err := op.linuxComputerCall(t.Context(), "screenshot", json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
		driver.resetCalls()

		driver.onAction = func(command string, _ []string) ([]byte, string) {
			if command == "type" {
				op.pauseGate.SetPaused(true)
			}
			return nil, ""
		}
		raw, err := op.linuxComputerCall(t.Context(), "run_actions", json.RawMessage(`{
			"actions": [
				{"tool": "type_text", "text": "step-1"},
				{"tool": "press_key", "key": "Return"}
			]
		}`))
		if err != nil {
			t.Fatalf("run_actions failed unexpectedly: %v", err)
		}
		inputs := driver.inputCalls()
		if len(inputs) != 1 || inputs[0].Command != "type" {
			t.Fatalf("expected only step 1 dispatched before pause, got inputs=%+v", inputs)
		}
		var reply struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		var report struct {
			CompletedSteps int    `json:"completed_steps"`
			Stopped        string `json:"stopped"`
		}
		if err := json.Unmarshal(raw, &reply); err != nil || len(reply.Content) == 0 || json.Unmarshal([]byte(reply.Content[0].Text), &report) != nil {
			t.Fatalf("failed to decode batch report: %s", raw)
		}
		if report.CompletedSteps != 1 || !strings.Contains(report.Stopped, "paused by user") {
			t.Fatalf("expected completed_steps=1 and pause stop message, got %+v", report)
		}

		// Desktop lease must have been released without deadlocking on pauseGate.
		laneCtx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		_, release, laneErr := m.holdLane(laneCtx, desktopLane)
		if laneErr != nil {
			t.Fatalf("desktopLane remained held after paused batch stop: %v", laneErr)
		}
		release()
	})

	t.Run("pause and resume during step 1 bumps revision and stops step 2", func(t *testing.T) {
		op, driver, _ := newFakeLinuxHarness(t, "1001", "Terminal")
		op.pauseGate = newPauseGate(defaultMaxPauseBudget)
		t.Cleanup(op.pauseGate.Close)

		if _, err := op.linuxComputerCall(t.Context(), "screenshot", json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
		driver.resetCalls()

		driver.onAction = func(command string, _ []string) ([]byte, string) {
			if command == "type" {
				op.pauseGate.SetPaused(true)
				op.pauseGate.SetPaused(false)
			}
			return nil, ""
		}
		raw, err := op.linuxComputerCall(t.Context(), "run_actions", json.RawMessage(`{
			"actions": [
				{"tool": "type_text", "text": "step-1"},
				{"tool": "press_key", "key": "Return"}
			]
		}`))
		if err != nil {
			t.Fatalf("run_actions failed unexpectedly: %v", err)
		}
		inputs := driver.inputCalls()
		if len(inputs) != 1 || inputs[0].Command != "type" {
			t.Fatalf("expected step 2 skipped after pause/resume revision bump, got inputs=%+v", inputs)
		}
		var reply struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		var report struct {
			CompletedSteps int    `json:"completed_steps"`
			Stopped        string `json:"stopped"`
		}
		if err := json.Unmarshal(raw, &reply); err != nil || len(reply.Content) == 0 || json.Unmarshal([]byte(reply.Content[0].Text), &report) != nil {
			t.Fatalf("failed to decode batch report: %s", raw)
		}
		if report.CompletedSteps != 1 || !strings.Contains(report.Stopped, "paused by user") {
			t.Fatalf("expected completed_steps=1 and pause stop message, got %+v", report)
		}
	})
}

func TestUnpairedWindowsOwnerPreservesChromeConnectionChoice(t *testing.T) {
	dir := t.TempDir()
	journal, err := openJournal(filepath.Join(dir, "action.json"))
	if err != nil {
		t.Fatal(err)
	}
	chromeEnv := fakeEverydayChrome(t)

	// Manager with an active local takeover/viewport bridge on Windows AND Chrome
	// installed, where the owner has neither connected nor skipped Chrome.
	m := &Manager{
		options:          Options{StateDirectory: dir},
		goos:             "windows",
		env:              []string{chromeEnv},
		journal:          journal,
		takeover:         &takeoverBridge{secret: "0123456789abcdef0123456789abcdef"},
		operations:       map[*operation]bool{},
		chromeProfiles:   map[string]chan struct{}{},
		noEverydayChrome: false,
	}
	spec := provider.OperationSpec{TenantID: "tenant_win", OwnerActorID: "owner_win"}
	op := &operation{
		manager: m,
		spec:    spec,
	}
	op.chromeRequired = m.requiresEverydayChrome(op)
	if !op.chromeRequired {
		t.Fatal("expected chromeRequired == true for unconnected Windows owner even when takeover bridge is active")
	}
	if _, err := op.resolveUserChrome(t.Context()); !errors.Is(err, errUserChromeRequired) {
		t.Fatalf("unconnected owner with bridge active: resolveUserChrome = %v, want errUserChromeRequired", err)
	}

	// Once the owner explicitly chooses "Skip and remember", isolated CDP is allowed.
	status, err := m.BrowserConnection(t.Context(), spec.TenantID, spec.OwnerActorID, "skip", "", "")
	if err != nil || status.State != browserIsolated {
		t.Fatalf("skipBrowserConnection = (%+v, %v), want isolated", status, err)
	}
	if m.requiresEverydayChrome(op) {
		t.Fatal("expected requiresEverydayChrome == false after explicit skip")
	}
	if conn, err := op.resolveUserChrome(t.Context()); err != nil || conn != nil || op.chromeRequired {
		t.Fatalf("after skip: resolveUserChrome = (%+v, %v), chromeRequired=%v, want (nil, nil, false)", conn, err, op.chromeRequired)
	}
}

func TestLiveViewportFrameRejectsMidCaptureNavigation(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	op.recordViewportAgentBrowser(&nativeBrowser{done: make(chan struct{})}, nil)

	frameBytes := makeTestJPEG(t, 400, 300, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	m.captureLiveViewportFrameFn = func(_ context.Context, targetOp *operation, _ liveViewportCaptureSpec) ([]byte, int, int, error) {
		// Simulate page navigation occurring while capture is in flight.
		targetOp.bumpViewportPageGen()
		return frameBytes, 400, 300, nil
	}

	w := postBridge(b, "/live-viewport/frame", liveViewportFrameRequest{
		PhoneID:           "phone_1",
		SessionID:         "sess_1",
		RoomID:            "room_1",
		ViewportSessionID: op.viewportSessionID,
		Runs:              []takeoverRun{run},
		MaxWidth:          640,
		Quality:           70,
	}, true)
	if w.Code != http.StatusConflict {
		t.Fatalf("mid-capture navigation status = %d, want 409 Conflict", w.Code)
	}
	op.viewportFrameMu.Lock()
	hasFrame := op.viewportHasFrame
	op.viewportFrameMu.Unlock()
	if hasFrame {
		t.Fatal("stale frame from before mid-capture navigation must not populate viewportHasFrame")
	}
}

func TestVerifyWindowsWindowOwnerFailClosedAndUWPHostedPID(t *testing.T) {
	inspectUWP := func(pid, windowID int64) windowsWindowIdentity {
		return windowsWindowIdentity{
			Exists:    true,
			PID:       1000,
			HostedPID: 2000,
		}
	}

	// 1. Fail-closed when owner process creation time cannot be read.
	if _, err := verifyWindowsWindowOwner(0x1234, 1000, true, 1000, nil, func(uint32) (uint64, bool) {
		return 0, false
	}); err == nil {
		t.Fatal("expected fail-closed error when Win32 owner creation time is unavailable")
	}

	// 2. Fail-closed in UWP branch when hosted PID creation time cannot be read.
	if _, err := verifyWindowsWindowOwner(0x1234, 2000, true, 1000, inspectUWP, func(pid uint32) (uint64, bool) {
		if pid == 1000 {
			return 111, true
		}
		return 0, false
	}); err == nil {
		t.Fatal("expected fail-closed error when UWP hosted process creation time is unavailable")
	}

	// 3. Valid UWP capture binds BOTH frame-host and hosted PID + creation times.
	beforeTok, err := verifyWindowsWindowOwner(0x1234, 2000, true, 1000, inspectUWP, func(pid uint32) (uint64, bool) {
		if pid == 1000 {
			return 111, true
		}
		if pid == 2000 {
			return 222, true
		}
		return 0, false
	})
	if err != nil {
		t.Fatalf("valid UWP owner verification failed: %v", err)
	}
	if beforeTok.ownerPID != 1000 || beforeTok.ownerCreateTime != 111 || beforeTok.hostedPID != 2000 || beforeTok.hostedCreateTime != 222 {
		t.Fatalf("unexpected UWP owner token: %+v", beforeTok)
	}

	// 4. UWP hosted PID recycled with a new creation time while frame-host HWND
	// stays alive produces a distinct token so post-capture comparison rejects it.
	afterTok, err := verifyWindowsWindowOwner(0x1234, 2000, true, 1000, inspectUWP, func(pid uint32) (uint64, bool) {
		if pid == 1000 {
			return 111, true
		}
		if pid == 2000 {
			return 999, true
		}
		return 0, false
	})
	if err != nil {
		t.Fatalf("unexpected error constructing post-capture UWP token: %v", err)
	}
	if afterTok == beforeTok {
		t.Fatalf("recycled UWP hosted PID produced identical token: before=%+v after=%+v", beforeTok, afterTok)
	}

	// 5. UWP hosted PID swapped to another app fails verification immediately.
	if _, err := verifyWindowsWindowOwner(0x1234, 2000, true, 1000, func(int64, int64) windowsWindowIdentity {
		return windowsWindowIdentity{Exists: true, PID: 1000, HostedPID: 3000}
	}, func(uint32) (uint64, bool) { return 111, true }); err == nil {
		t.Fatal("expected error when UWP hosted PID changed to another process")
	}
}

func TestLinuxQueuedSingleActionAbortsWhenPausedWaitingForDesktopLane(t *testing.T) {
	op, driver, m := newFakeLinuxHarness(t, "1001", "Terminal")
	op.pauseGate = newPauseGate(defaultMaxPauseBudget)
	t.Cleanup(op.pauseGate.Close)

	if _, err := op.linuxComputerCall(t.Context(), "screenshot", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	driver.resetCalls()

	// Pre-occupy desktopLane so type_text enters linuxComputerCall unpaused,
	// passes entry Wait, and queues behind desktopLane.
	_, releaseLane, err := m.holdLane(t.Context(), desktopLane)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	op.testBeforeLinuxDesktopAcquire = func() {
		close(entered)
	}
	errCh := make(chan error, 1)
	go func() {
		_, callErr := op.linuxComputerCall(t.Context(), "type_text", json.RawMessage(`{"text":"must-not-run"}`))
		errCh <- callErr
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for type_text to pass pauseGate.Wait")
	}

	// Phone pauses while type_text is queued on desktopLane, then the lane frees.
	op.pauseGate.SetPaused(true)
	releaseLane()

	select {
	case callErr := <-errCh:
		if callErr == nil || !strings.Contains(callErr.Error(), "COMPUTER_STALE_SNAPSHOT") {
			t.Fatalf("queued linux type_text after pause = %v, want COMPUTER_STALE_SNAPSHOT", callErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queued linux type_text to abort on pause")
	}
	if inputs := driver.inputCalls(); len(inputs) != 0 {
		t.Fatalf("expected zero inputs sent after pause while queued, got %+v", inputs)
	}

	// Desktop lease must have been released cleanly.
	checkCtx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	_, rel, laneErr := m.holdLane(checkCtx, desktopLane)
	if laneErr != nil {
		t.Fatalf("desktopLane remained held after queued pause abort: %v", laneErr)
	}
	rel()
}

package localtools

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestWindowsDesktopBusyWraparoundAndCoordScrollMath(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// 1. Wraparound across 49.7-day uint32 boundary: synthetic input at 0xFFFFFF80,
	//    lastInputTick at 0x00000010 (144ms later <= 300ms slack), nowTick at 0x00000200 -> NOT busy.
	if windowsDesktopBusyFromTicks(now, 0x00000200, 0x00000010, now.Add(-1*time.Second), 0xFFFFFF80) {
		t.Fatal("synthetic input across uint32 wraparound must not trigger desktopBusy")
	}
	// 2. Genuine physical user input 1000ms after synthetic input across wraparound -> BUSY.
	if !windowsDesktopBusyFromTicks(now, 0x00000600, 0x00000380, now.Add(-2*time.Second), 0xFFFFFF80) {
		t.Fatal("physical input >300ms after synthetic across uint32 wraparound must trigger desktopBusy")
	}
	// 2b. Physical user input BEFORE a synthetic timestamp (negative delta, e.g.
	//     background CUA finishing after physical input) must NEVER be masked -> BUSY.
	if !windowsDesktopBusyFromTicks(now, 9_600, 9_000, now.Add(-100*time.Millisecond), 9_500) {
		t.Fatal("physical input before synthetic timestamp (negative delta) must trigger desktopBusy")
	}
	if !windowsDesktopBusyFromTicks(now, 0x00000100, 0xFFFFFF80, now.Add(-100*time.Millisecond), 0x00000010) {
		t.Fatal("physical input before synthetic timestamp across uint32 wraparound must trigger desktopBusy")
	}
	// 3. Stale synthetic record (>30s old) is ignored even if tick values happen to match -> BUSY.
	if !windowsDesktopBusyFromTicks(now, 10_000, 9_500, now.Add(-31*time.Second), 9_450) {
		t.Fatal("synthetic record older than 30s must be ignored")
	}
	// 4. Idle >= 5000ms -> NOT busy.
	if windowsDesktopBusyFromTicks(now, 20_000, 15_000, time.Time{}, 0) {
		t.Fatal("idle >= 5000ms must not be busy")
	}

	// 5. Virtual desktop coordinate normalization with negative secondary monitor left edge
	//    and degenerate <= 1px dimensions (must never divide by zero).
	ax, ay := windowsNormalizeVirtualDesktopCoord(-1920, 0, -1920, 0, 3840, 1080)
	if ax != 0 || ay != 0 {
		t.Fatalf("left-top virtual coord = (%d, %d), want (0, 0)", ax, ay)
	}
	ax, ay = windowsNormalizeVirtualDesktopCoord(1919, 1079, -1920, 0, 3840, 1080)
	if ax != 65535 || ay != 65535 {
		t.Fatalf("right-bottom virtual coord = (%d, %d), want (65535, 65535)", ax, ay)
	}
	ax, ay = windowsNormalizeVirtualDesktopCoord(100, 200, 0, 0, 1, 1)
	if ax != 0 || ay != 0 {
		t.Fatalf("1x1 virtual coord = (%d, %d), want (0, 0)", ax, ay)
	}
	ax, ay = windowsNormalizeVirtualDesktopCoord(100, 200, 0, 0, 0, 0)
	if ax != 0 || ay != 0 {
		t.Fatalf("0x0 virtual coord = (%d, %d), want (0, 0)", ax, ay)
	}

	// 6. Scroll direction parity: finger swipe up (ny - toNY > 0) scrolls down => negative WHEEL_DELTA.
	if d := windowsScrollWheelDelta(0.25, 800); d >= 0 || d%120 != 0 {
		t.Fatalf("finger-up scroll delta = %d, want negative multiple of 120", d)
	}
	if d := windowsScrollWheelDelta(-0.25, 800); d <= 0 || d%120 != 0 {
		t.Fatalf("finger-down scroll delta = %d, want positive multiple of 120", d)
	}

	// 7. SendInput failure re-probe mapping covers lock / closed / UIPI / fallback.
	for _, tc := range []struct {
		name       string
		probe      desktopWindowProbe
		probeErr   error
		wantStatus int
		wantCode   string
		wantRel    bool
	}{
		{"locked", desktopWindowProbe{DesktopLocked: true}, nil, http.StatusConflict, "DESKTOP_LOCKED", true},
		{"closed", desktopWindowProbe{Exists: false}, nil, http.StatusGone, "WINDOW_CLOSED", false},
		{"elevated", desktopWindowProbe{Exists: true, Elevated: true}, nil, http.StatusConflict, "ELEVATED_WINDOW_BLOCKED", false},
		{"not front", desktopWindowProbe{Exists: true, OnScreen: true}, nil, http.StatusConflict, "WINDOW_NOT_FRONT", false},
		{"probe error", desktopWindowProbe{}, errors.New("probe failed"), http.StatusConflict, "WINDOW_NOT_FRONT", false},
	} {
		err := mapWindowsSendInputFailure(tc.probe, tc.probeErr, "Failed to dispatch input")
		berr, ok := asTakeoverBridgeErr(err)
		if !ok || berr.HTTPStatus != tc.wantStatus || berr.Code != tc.wantCode || berr.ReleaseToPending != tc.wantRel {
			t.Fatalf("mapWindowsSendInputFailure(%s) = (%+v, ok=%v), want (%d, %s, release=%v)",
				tc.name, berr, ok, tc.wantStatus, tc.wantCode, tc.wantRel)
		}
	}
}

func TestWindowsEverydayBrowserPIDForTakeover(t *testing.T) {
	origExe := windowsProcessExeBase
	origInspect := windowsEverydayBrowserPID
	t.Cleanup(func() {
		windowsProcessExeBase = origExe
		windowsEverydayBrowserPID = origInspect
	})

	m := &Manager{}

	// 1. Non-browser process fast-paths false without querying process snapshot.
	inspectCalls := 0
	windowsProcessExeBase = func(int64) string { return "notepad.exe" }
	windowsEverydayBrowserPID = func(context.Context, windowsAgentBrowser, []string) (int, string, error) {
		inspectCalls++
		return 0, "", errors.New("should not be called for non-browser exe")
	}
	if m.isWindowsEverydayBrowserPIDForTakeover(t.Context(), 1001) {
		t.Fatal("notepad.exe must not be treated as everyday browser")
	}
	if inspectCalls != 0 {
		t.Fatalf("non-browser fast-path made %d everyday-browser lookups, want 0", inspectCalls)
	}

	// 2. Everyday Chrome PID is blocked; isolated/managed Chrome PID is allowed.
	windowsProcessExeBase = func(int64) string { return "chrome.exe" }
	windowsEverydayBrowserPID = func(_ context.Context, b windowsAgentBrowser, _ []string) (int, string, error) {
		if b.Key != "windows.chrome" {
			t.Fatalf("unexpected browser lookup %q for chrome.exe", b.Key)
		}
		return 2002, `"C:\Program Files\Google\Chrome\Application\chrome.exe"`, nil
	}
	if !m.isWindowsEverydayBrowserPIDForTakeover(t.Context(), 2002) {
		t.Fatal("everyday chrome.exe PID must be blocked from desktop takeover")
	}
	if m.isWindowsEverydayBrowserPIDForTakeover(t.Context(), 2003) {
		t.Fatal("isolated non-everyday chrome.exe PID should not be blocked")
	}

	// 3. Lookup error for msedge.exe fails closed (returns true).
	windowsProcessExeBase = func(int64) string { return "msedge.exe" }
	windowsEverydayBrowserPID = func(context.Context, windowsAgentBrowser, []string) (int, string, error) {
		return 0, "", errors.New("process snapshot denied")
	}
	if !m.isWindowsEverydayBrowserPIDForTakeover(t.Context(), 3003) {
		t.Fatal("msedge.exe lookup error must fail closed")
	}

	// 4. firefox.exe is always treated as everyday browser.
	windowsProcessExeBase = func(int64) string { return "firefox.exe" }
	if !m.isWindowsEverydayBrowserPIDForTakeover(t.Context(), 4004) {
		t.Fatal("firefox.exe must be treated as everyday browser")
	}

	// 5. Empty exe (failed process-image lookup) queries everyday browsers and fails closed on match or error.
	windowsProcessExeBase = func(int64) string { return "" }
	windowsEverydayBrowserPID = func(_ context.Context, b windowsAgentBrowser, _ []string) (int, string, error) {
		if b.Key == "windows.edge" {
			return 5005, `"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe"`, nil
		}
		return 0, "", nil
	}
	if !m.isWindowsEverydayBrowserPIDForTakeover(t.Context(), 5005) {
		t.Fatal("empty exe matching everyday Edge PID must be blocked")
	}
	if m.isWindowsEverydayBrowserPIDForTakeover(t.Context(), 5006) {
		t.Fatal("empty exe not matching any everyday browser should return false")
	}
	windowsEverydayBrowserPID = func(context.Context, windowsAgentBrowser, []string) (int, string, error) {
		return 0, "", errors.New("snapshot failed")
	}
	if !m.isWindowsEverydayBrowserPIDForTakeover(t.Context(), 5006) {
		t.Fatal("empty exe with lookup error must fail closed")
	}
}

func TestWindowsBringToFrontEscalationAndCleanup(t *testing.T) {
	t.Parallel()
	bounds := desktopWindowBounds{X: 100, Y: 50, Width: 838, Height: 762}
	noSleep := func(context.Context, time.Duration) error { return nil }

	t.Run("already front and elevated skip activation", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			probe desktopWindowProbe
		}{
			{"already front", desktopWindowProbe{Exists: true, OnScreen: true, Bounds: bounds, FrontAllowed: true}},
			{"elevated UIPI", desktopWindowProbe{Exists: true, OnScreen: true, Bounds: bounds, Elevated: true}},
		} {
			called := false
			got, err := runWindowsBringToFront(t.Context(), windowsBringToFrontOps{
				targetHwnd: 0x100,
				probe:      func() (desktopWindowProbe, error) { return tc.probe, nil },
				ensureQueue: func() {
					called = true
				},
				setForegroundWindow: func(uintptr) {
					called = true
				},
				sendMenuUnlockPress: func() int {
					called = true
					return 3
				},
				sleep: noSleep,
			})
			if err != nil || got != tc.probe || called {
				t.Fatalf("%s: got=(%+v, %v) called=%v, want untouched probe with zero activation calls", tc.name, got, err, called)
			}
		}
	})

	t.Run("tier 1 attach-thread-input succeeds without synthetic input or topmost", func(t *testing.T) {
		var trace []string
		front := false
		iconic := true
		var fgHwnd uintptr = 0x200
		got, err := runWindowsBringToFront(t.Context(), windowsBringToFrontOps{
			targetHwnd: 0x100,
			hostedHwnd: 0x101,
			targetPID:  1000,
			hostedPID:  2000,
			probe: func() (desktopWindowProbe, error) {
				return desktopWindowProbe{Exists: true, OnScreen: !iconic, Bounds: bounds, FrontAllowed: front}, nil
			},
			isIconic: func() bool { return iconic },
			restoreMinimized: func() {
				trace = append(trace, "restore")
				iconic = false
			},
			ensureQueue: func() {
				trace = append(trace, "peek")
			},
			currentThreadID:  func() uint32 { return 10 },
			foregroundWindow: func() uintptr { return fgHwnd },
			windowThreadID: func(h uintptr) uint32 {
				switch h {
				case 0x200:
					return 20
				case 0x100:
					return 30
				default:
					return 0
				}
			},
			attachThreadInput: func(attach, attachTo uint32, enable bool) bool {
				if enable {
					trace = append(trace, "attach")
				} else {
					trace = append(trace, "detach")
				}
				return true
			},
			allowSetForeground: func(pid uint32) {
				if pid == 1000 {
					trace = append(trace, "allow-owner")
				} else if pid == 2000 {
					trace = append(trace, "allow-hosted")
				}
			},
			bringWindowToTop: func(uintptr) { trace = append(trace, "bring-top") },
			setForegroundWindow: func(h uintptr) {
				if h == 0x100 {
					trace = append(trace, "set-fg")
					fgHwnd = 0x100
					front = true
				}
			},
			setActiveWindow: func(uintptr) { trace = append(trace, "set-active") },
			setTopmost: func(uintptr, bool) {
				t.Fatal("tier 2 SetWindowPos must not run when tier 1 succeeds")
			},
			sendMenuUnlockPress: func() int {
				t.Fatal("tier 2 VK_MENU unlock must not run when tier 1 succeeds")
				return 0
			},
			sleep: noSleep,
		})
		if err != nil || !got.FrontAllowed {
			t.Fatalf("tier 1 result = (%+v, %v), want FrontAllowed=true", got, err)
		}
		wantTrace := []string{
			"restore", "peek",
			"attach", "attach",
			"allow-owner", "allow-hosted",
			"bring-top", "set-fg", "set-active",
			"detach", "detach",
		}
		if len(trace) != len(wantTrace) {
			t.Fatalf("tier 1 trace = %v, want %v", trace, wantTrace)
		}
		for i := range wantTrace {
			if trace[i] != wantTrace[i] {
				t.Fatalf("tier 1 trace[%d] = %q, want %q (full=%v)", i, trace[i], wantTrace[i], trace)
			}
		}
	})

	t.Run("tier 2 escalates on win11 foreground lock, unlocks cleanly, and records synthetic after key-up", func(t *testing.T) {
		var trace []string
		unlocked := false
		front := false
		fgHwnd := uintptr(0x200)
		got, err := runWindowsBringToFront(t.Context(), windowsBringToFrontOps{
			targetHwnd: 0x100,
			hostedHwnd: 0x101,
			targetPID:  1000,
			hostedPID:  2000,
			probe: func() (desktopWindowProbe, error) {
				return desktopWindowProbe{Exists: true, OnScreen: true, Bounds: bounds, FrontAllowed: front}, nil
			},
			currentThreadID:  func() uint32 { return 10 },
			foregroundWindow: func() uintptr { return fgHwnd },
			windowThreadID:   func(uintptr) uint32 { return 20 },
			attachThreadInput: func(uint32, uint32, bool) bool {
				// Simulate UWP/Immersive or foreground-lock refusal on Tier 1.
				return false
			},
			allowSetForeground: func(uint32) {},
			bringWindowToTop:   func(uintptr) {},
			setForegroundWindow: func(h uintptr) {
				if unlocked && h == 0x101 {
					trace = append(trace, "set-fg-hosted")
					fgHwnd = 0x101
					front = true
				}
			},
			isTopmost: func(uintptr) bool { return false },
			setTopmost: func(_ uintptr, topmost bool) {
				if topmost {
					trace = append(trace, "topmost-on")
				} else {
					trace = append(trace, "topmost-off")
				}
			},
			sendMenuUnlockPress: func() int {
				trace = append(trace, "alt-mask-down")
				unlocked = true
				return 3
			},
			sendMenuUnlockUp: func() {
				trace = append(trace, "alt-up")
			},
			recordSyntheticInput: func() {
				trace = append(trace, "record-synthetic")
			},
			sleep: noSleep,
		})
		if err != nil || !got.FrontAllowed {
			t.Fatalf("tier 2 result = (%+v, %v), want FrontAllowed=true", got, err)
		}
		wantTrace := []string{"topmost-on", "alt-mask-down", "set-fg-hosted", "alt-up", "record-synthetic", "topmost-off"}
		if len(trace) != len(wantTrace) {
			t.Fatalf("tier 2 trace = %v, want %v", trace, wantTrace)
		}
		for i := range wantTrace {
			if trace[i] != wantTrace[i] {
				t.Fatalf("tier 2 trace[%d] = %q, want %q (full=%v)", i, trace[i], wantTrace[i], trace)
			}
		}
	})

	t.Run("tier 2 preserves pre-existing topmost and skips key-up when SendInput is UIPI-blocked", func(t *testing.T) {
		var topmostCalls int
		var keyUpCalls int
		var recordCalls int
		got, err := runWindowsBringToFront(t.Context(), windowsBringToFrontOps{
			targetHwnd: 0x100,
			probe: func() (desktopWindowProbe, error) {
				return desktopWindowProbe{Exists: true, OnScreen: true, Bounds: bounds, FrontAllowed: false}, nil
			},
			isTopmost:           func(uintptr) bool { return true },
			setTopmost:          func(uintptr, bool) { topmostCalls++ },
			sendMenuUnlockPress: func() int { return 0 },
			sendMenuUnlockUp:    func() { keyUpCalls++ },
			recordSyntheticInput: func() {
				recordCalls++
			},
			sleep: noSleep,
		})
		if err != nil || got.FrontAllowed {
			t.Fatalf("blocked tier 2 result = (%+v, %v), want honest FrontAllowed=false", got, err)
		}
		if topmostCalls != 0 || keyUpCalls != 0 || recordCalls != 0 {
			t.Fatalf("unexpected cleanup/input calls: topmost=%d keyUp=%d record=%d", topmostCalls, keyUpCalls, recordCalls)
		}
	})

	t.Run("canceled context returns last probe instead of WINDOW_CLOSED error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		got, err := runWindowsBringToFront(ctx, windowsBringToFrontOps{
			targetHwnd: 0x100,
			probe: func() (desktopWindowProbe, error) {
				return desktopWindowProbe{Exists: true, OnScreen: true, Bounds: bounds, FrontAllowed: false}, nil
			},
			sleep: func(context.Context, time.Duration) error {
				cancel()
				return context.Canceled
			},
		})
		if err != nil || !got.Exists || got.FrontAllowed {
			t.Fatalf("canceled bringToFront = (%+v, %v), want last probe with nil err", got, err)
		}
	})
}

func TestWindowsTextPlanningAndPacedDispatch(t *testing.T) {
	t.Parallel()

	// 1. Multi-character CJK, repeated characters, surrogate pairs, and CRLF normalization.
	sample := "A\u4f60\u597d\u4e16\u754c\u6d4b\u8bd5\u8bd5\r\n\U0001f600\n\r"
	steps := planWindowsTextSteps(sample)
	want := []windowsTextStep{
		{unitLen: 1, units: [2]uint16{'A'}},
		{unitLen: 1, units: [2]uint16{0x4F60}},
		{unitLen: 1, units: [2]uint16{0x597D}},
		{unitLen: 1, units: [2]uint16{0x4E16}},
		{unitLen: 1, units: [2]uint16{0x754C}},
		{unitLen: 1, units: [2]uint16{0x6D4B}},
		{unitLen: 1, units: [2]uint16{0x8BD5}},
		{unitLen: 1, units: [2]uint16{0x8BD5}},
		{isReturn: true},                               // \r\n collapsed to one Return
		{unitLen: 2, units: [2]uint16{0xD83D, 0xDE00}}, // U+1F600 surrogate pair
		{isReturn: true},                               // \n
		{isReturn: true},                               // \r
	}
	if len(steps) != len(want) {
		t.Fatalf("planWindowsTextSteps len = %d, want %d (%+v)", len(steps), len(want), steps)
	}
	for i := range want {
		if steps[i] != want[i] {
			t.Fatalf("step[%d] = %+v, want %+v", i, steps[i], want[i])
		}
	}

	// 2. Pacing budget keeps normal CJK bursts at 12ms/char while capping 1024-byte pastes <= 3s.
	if d := windowsTextStepDelay(6); d != windowsTextDefaultStepDelay {
		t.Fatalf("windowsTextStepDelay(6) = %v, want %v", d, windowsTextDefaultStepDelay)
	}
	if d := windowsTextStepDelay(1024); d < windowsTextMinStepDelay || time.Duration(1024)*d > windowsTextMaxPacingBudget {
		t.Fatalf("windowsTextStepDelay(1024) = %v, total=%v out of bounds", d, time.Duration(1024)*d)
	}

	// 3. Paced dispatch sends each character separately with pacing after EVERY step
	//    (including a trailing settle delay so a following Enter never races ahead).
	var sent []windowsTextStep
	var delays []time.Duration
	ok, err := dispatchWindowsTextSteps(
		t.Context(),
		"\u4f60\u597d\u4e16\u754c\u6d4b\u8bd5",
		func() bool { return true },
		func(step windowsTextStep) bool {
			sent = append(sent, step)
			return true
		},
		func(_ context.Context, d time.Duration) error {
			delays = append(delays, d)
			return nil
		},
	)
	if err != nil || !ok {
		t.Fatalf("dispatchWindowsTextSteps = (%v, %v), want (true, nil)", ok, err)
	}
	if len(sent) != 6 || len(delays) != 6 {
		t.Fatalf("sent=%d delays=%d, want 6 discrete sends and 6 sleeps (including post-settle)", len(sent), len(delays))
	}
	if sent[0].units[0] != 0x4F60 || sent[5].units[0] != 0x8BD5 {
		t.Fatalf("unexpected CJK step sequence: first=%#x last=%#x", sent[0].units[0], sent[5].units[0])
	}

	// 4. Losing foreground mid-string halts immediately without leaking remaining characters.
	sent = nil
	checks := 0
	ok, err = dispatchWindowsTextSteps(
		t.Context(),
		"\u4f60\u597d\u4e16\u754c\u6d4b\u8bd5",
		func() bool {
			checks++
			return checks < 2 // fail before the 3rd character (index 2)
		},
		func(step windowsTextStep) bool {
			sent = append(sent, step)
			return true
		},
		func(context.Context, time.Duration) error { return nil },
	)
	if err != nil || ok {
		t.Fatalf("focus-loss dispatch = (%v, %v), want (false, nil)", ok, err)
	}
	if len(sent) != 2 {
		t.Fatalf("focus-loss sent %d chars, want 2 (stopped before 3rd char)", len(sent))
	}
}

package localtools

import (
	"context"
	"math"
	"time"
	"unicode/utf16"
)

const (
	windowsSyntheticIgnoreAfter = 30 * time.Second
	windowsSyntheticSlackMS     = 300

	windowsTextDefaultStepDelay = 12 * time.Millisecond
	windowsTextMinStepDelay     = 2 * time.Millisecond
	windowsTextMaxPacingBudget  = 3 * time.Second
	windowsKeyPostSettleDelay   = 12 * time.Millisecond
)

// windowsDesktopBusyFromTicks decides whether physical user input occurred on
// Windows within the last 5 seconds while filtering out recent synthetic inputs
// from the daemon's SendInput or external cua-driver tools. Signed/unsigned
// 32-bit modular arithmetic keeps the comparison safe across 49.7-day tick
// counter wraparound.
func windowsDesktopBusyFromTicks(nowWall time.Time, nowTick, lastInputTick uint32, lastSyntheticWall time.Time, lastSyntheticTick uint32) bool {
	idleMS := nowTick - lastInputTick
	if idleMS >= uint32(desktopBusyIdleWindow.Milliseconds()) {
		return false
	}
	if !lastSyntheticWall.IsZero() && nowWall.Sub(lastSyntheticWall) <= windowsSyntheticIgnoreAfter {
		delta := int32(lastInputTick - lastSyntheticTick)
		if delta >= 0 && delta <= windowsSyntheticSlackMS {
			return false
		}
	}
	return true
}

// windowsNormalizeVirtualDesktopCoord converts a physical pixel coordinate to
// Win32 SendInput MOUSEEVENTF_ABSOLUTE|MOUSEEVENTF_VIRTUALDESK [0..65535].
func windowsNormalizeVirtualDesktopCoord(physX, physY, vx, vy, vw, vh int) (int32, int32) {
	var ax, ay int32
	if vw > 1 {
		ax = int32(math.Round(float64(physX-vx) * 65535.0 / float64(vw-1)))
	}
	if vh > 1 {
		ay = int32(math.Round(float64(physY-vy) * 65535.0 / float64(vh-1)))
	}
	if ax < 0 {
		ax = 0
	} else if ax > 65535 {
		ax = 65535
	}
	if ay < 0 {
		ay = 0
	} else if ay > 65535 {
		ay = 65535
	}
	return ax, ay
}

// windowsScrollWheelDelta converts normalized finger movement (y - toY) across
// windowHeight pixels into Win32 MOUSEEVENTF_WHEEL units (multiples of 120),
// matching agent_browser scroll direction (finger up => negative wheel delta =>
// scroll down).
func windowsScrollWheelDelta(deltaNorm, dimPx float64) int32 {
	rawPx := deltaNorm * dimPx
	if math.Abs(rawPx) < 4 {
		return 0
	}
	notches := math.Round(rawPx / 40.0)
	if notches == 0 {
		if rawPx > 0 {
			notches = 1
		} else {
			notches = -1
		}
	}
	return int32(-notches * 120)
}

func mapWindowsSendInputFailure(post desktopWindowProbe, probeErr error, fallbackMsg string) error {
	if probeErr == nil {
		if post.DesktopLocked {
			return newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
		}
		if !post.Exists {
			return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
		}
		if post.Elevated {
			return newTakeoverConflictErr("ELEVATED_WINDOW_BLOCKED", "Target window requires administrator privileges on your computer")
		}
	}
	return newTakeoverConflictErr("WINDOW_NOT_FRONT", fallbackMsg)
}

// windowsBringToFrontOps abstracts the Win32 window-activation primitives so
// the multi-tier Windows foreground escalation (AttachThreadInput first, then
// masked VK_MENU + temporary HWND_TOPMOST fallback) can be verified cleanly on
// every platform.
type windowsBringToFrontOps struct {
	targetHwnd           uintptr
	hostedHwnd           uintptr
	targetPID            uint32
	hostedPID            uint32
	probe                func() (desktopWindowProbe, error)
	isIconic             func() bool
	restoreMinimized     func()
	ensureQueue          func()
	currentThreadID      func() uint32
	foregroundWindow     func() uintptr
	windowThreadID       func(hwnd uintptr) uint32
	attachThreadInput    func(attach, attachTo uint32, enable bool) bool
	allowSetForeground   func(pid uint32)
	bringWindowToTop     func(hwnd uintptr)
	setForegroundWindow  func(hwnd uintptr)
	setActiveWindow      func(hwnd uintptr)
	isTopmost            func(hwnd uintptr) bool
	setTopmost           func(hwnd uintptr, topmost bool)
	sendMenuUnlockPress  func() int
	sendMenuUnlockUp     func()
	recordSyntheticInput func()
	sleep                func(context.Context, time.Duration) error
}

func runWindowsBringToFront(ctx context.Context, ops windowsBringToFrontOps) (desktopWindowProbe, error) {
	sleep := ops.sleep
	if sleep == nil {
		sleep = sleepContext
	}
	p, err := ops.probe()
	if err != nil || p.DesktopLocked || !p.Exists || p.Elevated || p.FrontAllowed {
		return p, err
	}

	if ops.isIconic != nil && ops.isIconic() {
		if ops.restoreMinimized != nil {
			ops.restoreMinimized()
		}
		for range 8 {
			if !ops.isIconic() {
				break
			}
			if sleep(ctx, 25*time.Millisecond) != nil {
				return p, nil
			}
		}
	}

	if ops.ensureQueue != nil {
		ops.ensureQueue()
	}

	attemptAttachFocus := func() {
		var curTID, fgTID, targetTID uint32
		if ops.currentThreadID != nil {
			curTID = ops.currentThreadID()
		}
		if ops.foregroundWindow != nil && ops.windowThreadID != nil {
			if fgHwnd := ops.foregroundWindow(); fgHwnd != 0 {
				fgTID = ops.windowThreadID(fgHwnd)
			}
		}
		if ops.windowThreadID != nil && ops.targetHwnd != 0 {
			targetTID = ops.windowThreadID(ops.targetHwnd)
		}

		if ops.attachThreadInput != nil && curTID != 0 && fgTID != 0 && fgTID != curTID {
			if ops.attachThreadInput(curTID, fgTID, true) {
				defer ops.attachThreadInput(curTID, fgTID, false)
			}
		}
		attachedTarget := false
		if ops.attachThreadInput != nil && curTID != 0 && targetTID != 0 && targetTID != curTID && targetTID != fgTID {
			if ops.attachThreadInput(curTID, targetTID, true) {
				attachedTarget = true
				defer ops.attachThreadInput(curTID, targetTID, false)
			}
		}

		if ops.allowSetForeground != nil {
			if ops.targetPID != 0 {
				ops.allowSetForeground(ops.targetPID)
			}
			if ops.hostedPID != 0 && ops.hostedPID != ops.targetPID {
				ops.allowSetForeground(ops.hostedPID)
			}
		}
		if ops.bringWindowToTop != nil {
			ops.bringWindowToTop(ops.targetHwnd)
		}
		if ops.setForegroundWindow != nil {
			ops.setForegroundWindow(ops.targetHwnd)
			if ops.hostedHwnd != 0 && ops.hostedHwnd != ops.targetHwnd {
				fgNow := uintptr(0)
				if ops.foregroundWindow != nil {
					fgNow = ops.foregroundWindow()
				}
				if fgNow != ops.targetHwnd && fgNow != ops.hostedHwnd {
					ops.setForegroundWindow(ops.hostedHwnd)
				}
			}
		}
		if attachedTarget && ops.setActiveWindow != nil {
			ops.setActiveWindow(ops.targetHwnd)
		}
	}

	pollFront := func(attempts int) (desktopWindowProbe, bool, error) {
		last := p
		for i := range attempts {
			cur, probeErr := ops.probe()
			if probeErr != nil || cur.DesktopLocked || !cur.Exists || cur.Elevated || cur.FrontAllowed {
				return cur, true, probeErr
			}
			last = cur
			if i+1 < attempts {
				if sleep(ctx, 25*time.Millisecond) != nil {
					return last, true, nil
				}
			}
		}
		return last, false, nil
	}

	// Tier 1: AttachThreadInput + AllowSetForegroundWindow + SetForegroundWindow
	// (zero synthetic keyboard input and zero Z-order changes).
	attemptAttachFocus()
	var done bool
	p, done, err = pollFront(4)
	if done {
		return p, err
	}
	if ctx.Err() != nil {
		return p, nil
	}

	// Tier 2: When Windows 11 foreground lock or an unattachable foreground
	// thread blocks Tier 1, pulse a masked Alt unlock (VK_MENU + unassigned 0xE8)
	// and briefly promote non-topmost targets to HWND_TOPMOST during activation,
	// always restoring HWND_NOTOPMOST, releasing VK_MENU, and recording the
	// synthetic input timestamp after key-up.
	func() {
		wasTopmost := ops.isTopmost != nil && ops.isTopmost(ops.targetHwnd)
		if !wasTopmost && ops.setTopmost != nil {
			ops.setTopmost(ops.targetHwnd, true)
			defer ops.setTopmost(ops.targetHwnd, false)
		}
		if ops.sendMenuUnlockPress != nil && ops.sendMenuUnlockPress() > 0 {
			if ops.recordSyntheticInput != nil {
				defer ops.recordSyntheticInput()
			}
			if ops.sendMenuUnlockUp != nil {
				defer ops.sendMenuUnlockUp()
			}
		}
		attemptAttachFocus()
	}()

	p, _, err = pollFront(6)
	return p, err
}

// windowsTextStep represents one discrete character or newline unit dispatched
// to Win32 SendInput. Grouping UTF-16 surrogate pairs together and separating
// consecutive Unicode packets prevents Windows 11 RichEditD2DPT / TSF from
// overwriting earlier VK_PACKET payloads with the final code unit in a burst.
type windowsTextStep struct {
	isReturn bool
	units    [2]uint16
	unitLen  int
}

func planWindowsTextSteps(text string) []windowsTextStep {
	runes := []rune(text)
	steps := make([]windowsTextStep, 0, len(runes))
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\r' {
			if i+1 < len(runes) && runes[i+1] == '\n' {
				i++
			}
			steps = append(steps, windowsTextStep{isReturn: true})
			continue
		}
		if r == '\n' {
			steps = append(steps, windowsTextStep{isReturn: true})
			continue
		}
		units := utf16.Encode([]rune{r})
		if len(units) == 0 {
			continue
		}
		step := windowsTextStep{unitLen: len(units)}
		step.units[0] = units[0]
		if len(units) > 1 {
			step.units[1] = units[1]
		}
		steps = append(steps, step)
	}
	return steps
}

func windowsTextStepDelay(stepCount int) time.Duration {
	if stepCount <= 0 {
		return 0
	}
	delay := windowsTextDefaultStepDelay
	if time.Duration(stepCount)*delay > windowsTextMaxPacingBudget {
		delay = windowsTextMaxPacingBudget / time.Duration(stepCount)
		if delay < windowsTextMinStepDelay {
			delay = windowsTextMinStepDelay
		}
	}
	return delay
}

func dispatchWindowsTextSteps(
	ctx context.Context,
	text string,
	checkStillFront func() bool,
	sendStep func(windowsTextStep) bool,
	sleep func(context.Context, time.Duration) error,
) (bool, error) {
	steps := planWindowsTextSteps(text)
	if len(steps) == 0 {
		return true, nil
	}
	if sleep == nil {
		sleep = sleepContext
	}
	delay := windowsTextStepDelay(len(steps))
	for i, step := range steps {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if i > 0 && checkStillFront != nil && !checkStillFront() {
			return false, nil
		}
		if !sendStep(step) {
			return false, nil
		}
		if err := sleep(ctx, delay); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (m *Manager) recordSyntheticWindowsInput(wall time.Time, tick uint32) {
	if m == nil {
		return
	}
	m.syntheticInputMu.Lock()
	m.lastSyntheticWall = wall
	m.lastSyntheticTick = tick
	m.syntheticInputMu.Unlock()
}

func (m *Manager) lastSyntheticWindowsInput() (time.Time, uint32) {
	if m == nil {
		return time.Time{}, 0
	}
	m.syntheticInputMu.Lock()
	defer m.syntheticInputMu.Unlock()
	return m.lastSyntheticWall, m.lastSyntheticTick
}

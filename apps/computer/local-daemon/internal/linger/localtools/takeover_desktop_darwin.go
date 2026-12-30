//go:build darwin

package localtools

import (
	"context"
	"errors"
	"log/slog"
)

func desktopWindowTakeoverSupported() bool { return true }

func (m *Manager) recordWindowsCuaSyntheticInput() {}

func (m *Manager) isDesktopBusyForTakeover(ctx context.Context) bool {
	if m != nil && m.desktopBusyFn != nil {
		return m.desktopBusyFn(ctx)
	}
	secs, err := queryMacHIDIdleSeconds(ctx)
	if err != nil {
		return false
	}
	return secs < desktopBusyIdleWindow.Seconds()
}

func (m *Manager) newDesktopWindowBackend() desktopWindowBackend {
	if m != nil && m.desktopTakeoverBackendFn != nil {
		return m.desktopTakeoverBackendFn()
	}
	return &macDesktopWindowBackend{manager: m}
}

type macDesktopWindowBackend struct {
	manager *Manager
}

func (b *macDesktopWindowBackend) checkDesktopBusy(ctx context.Context) bool {
	return b.manager.isDesktopBusyForTakeover(ctx)
}

func macProbeToDesktopProbe(p macWindowInputProbe) desktopWindowProbe {
	return desktopWindowProbe{
		PermissionDenied:   !p.AXTrusted || !p.PostEventAccess,
		Exists:             p.Found,
		OnScreen:           p.OnScreen,
		Bounds:             desktopWindowBounds{X: p.X, Y: p.Y, Width: p.Width, Height: p.Height},
		FrontAllowed:       p.FrontAllowed,
		SystemPromptActive: p.SystemPromptActive,
		SecureInput:        p.SecureInput,
		FocusEditable:      p.FocusEditable,
		FocusFingerprint:   p.FocusID,
	}
}

func mapMacTakeoverErrorCode(code string) error {
	switch code {
	case "ACCESSIBILITY_PERMISSION_REQUIRED":
		return newTakeoverReleaseErr("ACCESSIBILITY_PERMISSION_REQUIRED", "Grant accessibility permission in Linger on your computer")
	case "DESKTOP_LOCKED":
		return newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	case "WINDOW_CLOSED":
		return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	case "SYSTEM_PROMPT_BLOCKED":
		return newTakeoverConflictErr("SYSTEM_PROMPT_BLOCKED", "Complete the system confirmation prompt on your computer")
	case "SECURE_INPUT_BLOCKED":
		return newTakeoverConflictErr("SECURE_INPUT_BLOCKED", "Protected password input cannot be typed remotely")
	case "WINDOW_NOT_FRONT":
		return newTakeoverConflictErr("WINDOW_NOT_FRONT", "Target window is not in front")
	case "FRAME_STALE":
		return newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
	default:
		return newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
	}
}

func (b *macDesktopWindowBackend) probe(ctx context.Context, pid int, windowID uint32) (desktopWindowProbe, error) {
	if err := desktopReady(); err != nil {
		if errors.Is(err, errDesktopLocked) {
			return desktopWindowProbe{DesktopLocked: true}, nil
		}
		return desktopWindowProbe{}, err
	}
	raw, err := queryMacWindowInputProbe(ctx, pid, windowID)
	if err != nil {
		return desktopWindowProbe{}, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
	}
	return macProbeToDesktopProbe(raw), nil
}

func (b *macDesktopWindowBackend) setPiPOverlayHidden(hidden bool) {
	if b == nil || b.manager == nil {
		return
	}
	if shared := b.manager.sharedWindowShareIfStarted(); shared != nil {
		shared.setPiPVisible(!hidden)
	}
}

func (b *macDesktopWindowBackend) bringToFront(ctx context.Context, pid int, windowID uint32) (desktopWindowProbe, error) {
	if err := desktopReady(); err != nil {
		if errors.Is(err, errDesktopLocked) {
			return desktopWindowProbe{DesktopLocked: true}, nil
		}
		return desktopWindowProbe{}, err
	}
	res, err := queryMacWindowBringToFront(ctx, pid, windowID)
	if err != nil {
		return desktopWindowProbe{}, newTakeoverConflictErr("WINDOW_NOT_FRONT", "Target window is not in front")
	}
	if !res.OK {
		if res.Code == "SYSTEM_PROMPT_BLOCKED" {
			probe := macProbeToDesktopProbe(res.macWindowInputProbe)
			probe.SystemPromptActive = true
			return probe, nil
		}
		return desktopWindowProbe{}, mapMacTakeoverErrorCode(res.Code)
	}
	probe := macProbeToDesktopProbe(res.macWindowInputProbe)
	if probe.Exists && !probe.FrontAllowed && !probe.SystemPromptActive {
		slog.Warn(
			"computer.takeover.bring_to_front_not_front",
			"pid", pid,
			"window_id", windowID,
			"frontmost_pid", res.FrontmostPID,
			"topmost_layer0_wid", res.TopmostLayer0WID,
			"topmost_layer0_pid", res.TopmostLayer0PID,
			"topmost_layer0_owner", res.TopmostLayer0Owner,
			"on_screen", res.OnScreen,
			"layer", res.Layer,
		)
	}
	return probe, nil
}

func (b *macDesktopWindowBackend) captureFrame(ctx context.Context, pid int, windowID uint32) ([]byte, int, int, error) {
	if err := desktopReady(); err != nil {
		return nil, 0, 0, newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	}
	if b.manager == nil {
		return nil, 0, 0, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	watcher := b.manager.sharedWindowShare()
	if watcher == nil {
		return nil, 0, 0, newTakeoverConflictErr("FRAME_STALE", "Window capture helper is unavailable")
	}
	raw, _, _, err := watcher.captureFrame(ctx, windowID, pid, "", liveViewportDefaultMaxWidth, liveViewportDefaultQuality)
	if err != nil {
		return nil, 0, 0, err
	}
	return normalizeLiveViewportJPEG(raw, liveViewportDefaultMaxWidth, liveViewportDefaultQuality)
}

func (b *macDesktopWindowBackend) injectInput(ctx context.Context, req desktopWindowInjectReq) (desktopWindowInjectOutcome, error) {
	if err := desktopReady(); err != nil {
		return desktopWindowInjectOutcome{}, newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	}
	res, err := queryMacWindowInjectInput(ctx, macWindowInjectInputRequest{
		PID:               req.PID,
		WindowID:          req.WindowID,
		Action:            req.Action,
		HasExpectedBounds: req.HasExpectedBounds,
		ExpectedX:         req.ExpectedBounds.X,
		ExpectedY:         req.ExpectedBounds.Y,
		ExpectedW:         req.ExpectedBounds.Width,
		ExpectedH:         req.ExpectedBounds.Height,
		NX:                req.NX,
		NY:                req.NY,
		ToNX:              req.ToNX,
		ToNY:              req.ToNY,
		Text:              req.Text,
	})
	if err != nil {
		return desktopWindowInjectOutcome{}, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
	}
	if !res.OK {
		return desktopWindowInjectOutcome{}, mapMacTakeoverErrorCode(res.Code)
	}
	return desktopWindowInjectOutcome{
		FrontAllowed:       res.FrontAllowed,
		SecureInput:        res.SecureInput,
		SystemPromptActive: res.SystemPromptActive,
		FocusEditable:      res.FocusEditable,
		FocusFingerprint:   res.FocusID,
	}, nil
}

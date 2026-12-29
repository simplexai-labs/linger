//go:build !darwin && !windows

package localtools

import "context"

func desktopWindowTakeoverSupported() bool { return false }

func (m *Manager) recordWindowsCuaSyntheticInput() {}

func (m *Manager) isDesktopBusyForTakeover(ctx context.Context) bool {
	if m != nil && m.desktopBusyFn != nil {
		return m.desktopBusyFn(ctx)
	}
	return false
}

func (m *Manager) newDesktopWindowBackend() desktopWindowBackend {
	if m != nil && m.desktopTakeoverBackendFn != nil {
		return m.desktopTakeoverBackendFn()
	}
	return nil
}

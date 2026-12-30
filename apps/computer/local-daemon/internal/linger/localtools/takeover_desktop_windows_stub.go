//go:build !windows

package localtools

func (m *Manager) snapshotWindowsLastInputTick() (uint32, bool) { return 0, false }

func (m *Manager) recordWindowsCuaSyntheticInputIfAdvanced(uint32, bool) {}

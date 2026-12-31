package localmodels

import (
	"context"
	"log/slog"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// RefreshAutomaticByokWindow reports whether Pi's profile changed after
// refreshing the automatic context window. Manual and legacy pins are kept.
func (m *ModelSource) RefreshAutomaticByokWindow(ctx context.Context) bool {
	if m == nil || m.stateDir == "" || m.oneShot || ctx.Err() != nil {
		return false
	}
	m.mu.Lock()
	gen, closed := m.byokGeneration, m.closed
	m.mu.Unlock()
	overlay := ReadOverlay(m.stateDir)
	if closed || overlay == nil || overlay.Mode != "byok" {
		return false
	}
	creds, err := overlay.EndpointCredentials(m.stateDir)
	if err != nil || creds == nil {
		return false
	}
	endpoint, err := creds.probeEndpoint()
	if err != nil || endpoint.ExplicitContextWindow {
		return false
	}

	listCtx, cancel := context.WithTimeout(ctx, byokModelListTimeout)
	defer cancel()
	rows, _ := fetchByokListedModels(listCtx, m.httpClient, endpoint)
	window, _, _ := byokListedModelMetadata(rows, endpoint.ModelID)
	m.mu.Lock()
	defer m.mu.Unlock()
	if window == 0 || m.closed || m.byokGeneration != gen || ctx.Err() != nil {
		return false
	}
	// Merge into the latest saved credentials so a newly pinned window
	// survives the network round trip.
	updated, err := overlay.EndpointCredentials(m.stateDir)
	if err != nil || !endpoint.matches(updated) || updated.ExplicitContextWindow || updated.ContextWindow == window {
		return false
	}
	if now := ReadOverlay(m.stateDir); now == nil || now.Mode != "byok" || now.HostedEndpoint != overlay.HostedEndpoint {
		return false
	}
	updated.ContextWindow = window
	_, err = m.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
		if err := ctx.Err(); err != nil {
			return wire.ModelSourceStatus{}, err
		}
		if err := SaveByokCredentials(m.stateDir, *updated); err != nil {
			return wire.ModelSourceStatus{}, err
		}
		return m.materializeByokLocked(*updated, m.readExecutableRuntimePaths())
	})
	if err != nil {
		slog.Warn("model_source.byok_metadata_refresh_failed", "error", err)
		return false
	}
	return true
}

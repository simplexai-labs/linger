package localmodels

import (
	"context"
	"log/slog"
	"slices"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// RefreshAutomaticByokWindow lets the next idle discovery recover the missing
// or stale automatic windows of the active endpoint's models without changing a
// manual or legacy pin.
func (m *ModelSource) RefreshAutomaticByokWindow(ctx context.Context) {
	if m == nil || m.stateDir == "" || m.oneShot || ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	gen, closed := m.byokGeneration, m.closed
	m.mu.Unlock()
	overlay := ReadOverlay(m.stateDir)
	if closed || overlay == nil || overlay.Mode != "byok" {
		return
	}
	slot := slotOfModel(overlay.RuntimeModel)
	creds, err := loadEndpointCredentials(m.stateDir, slot)
	if err != nil || creds == nil {
		return
	}
	endpoint, err := creds.probeEndpoint()
	if err != nil || !slices.ContainsFunc(creds.models(), func(model ByokModel) bool { return !model.ExplicitContextWindow }) {
		return
	}

	listCtx, cancel := context.WithTimeout(ctx, byokModelListTimeout)
	defer cancel()
	rows, _ := fetchByokListedModels(listCtx, m.httpClient, endpoint)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.byokGeneration != gen || ctx.Err() != nil {
		return
	}
	// Merge into the latest saved credentials so a newly pinned window
	// survives the network round trip.
	updated, err := loadEndpointCredentials(m.stateDir, slot)
	if err != nil || !endpoint.matches(updated) || !ReadOverlay(m.stateDir).usesEndpoint(slot) {
		return
	}
	models, changed := updated.models(), false
	for i, model := range models {
		window, _, _ := byokListedModelMetadata(rows, model.ModelID)
		if window != 0 && window != model.ContextWindow && !model.ExplicitContextWindow {
			models[i].ContextWindow, changed = window, true
		}
	}
	if !changed {
		return
	}
	refreshed := updated.withModels(models)
	_, err = m.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
		if err := ctx.Err(); err != nil {
			return wire.ModelSourceStatus{}, err
		}
		if err := SaveByokCredentials(m.stateDir, refreshed); err != nil {
			return wire.ModelSourceStatus{}, err
		}
		return m.materializeByokLocked(refreshed, m.readExecutableRuntimePaths())
	})
	if err != nil {
		slog.Warn("model_source.byok_metadata_refresh_failed", "error", err)
	}
}

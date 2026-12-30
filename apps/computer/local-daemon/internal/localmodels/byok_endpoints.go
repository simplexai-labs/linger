package localmodels

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// endpointSlot names one saved endpoint: where its credentials live and which
// Pi provider serves it. Every BYOK endpoint except the default one uses its
// eight-hex ID as its slot.
type endpointSlot string

const (
	// defaultByokSlot is the zero value because it is the endpoint a command
	// without an ID means, and the only one older releases know.
	defaultByokSlot endpointSlot = ""
	selfHostedSlot  endpointSlot = "self-hosted"

	defaultByokEndpointID = "default"
	// maxByokEndpoints is the most endpoints ModelSourceStatus can carry.
	maxByokEndpoints = 32
	// maxByokModels bounds the models enabled across every saved endpoint. Pi
	// reports at most provider.MaxRuntimeModels, and one past that limit would
	// silently disappear from the Agents that use it.
	maxByokModels = 64
)

var (
	byokEndpointIDPattern       = regexp.MustCompile(`^[0-9a-f]{8}$`)
	byokEndpointFilePattern     = regexp.MustCompile(`^byok-([0-9a-f]{8})\.json$`)
	byokEndpointProviderPattern = regexp.MustCompile("^" + byokPiProviderID + "-ep-([0-9a-f]{8})$")
)

func parseByokEndpointID(id string) (endpointSlot, error) {
	if id == "" || id == defaultByokEndpointID {
		return defaultByokSlot, nil
	}
	if !byokEndpointIDPattern.MatchString(id) {
		return "", &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "BYOK endpoint ID is invalid."}
	}
	return endpointSlot(id), nil
}

func (s endpointSlot) byokEndpointID() string {
	if s == defaultByokSlot {
		return defaultByokEndpointID
	}
	return string(s)
}

func (s endpointSlot) credentialsPath(stateDir string) string {
	switch s {
	case defaultByokSlot:
		return filepath.Join(stateDir, byokCredentialsFileName)
	case selfHostedSlot:
		return filepath.Join(stateDir, selfHostedStateFileName)
	default:
		return filepath.Join(stateDir, "byok-"+string(s)+".json")
	}
}

// diskMode is the mode model-source.json records while this endpoint is the
// source. Older Computers ignore a mode they do not know. Recording "byok" for
// any endpoint but the default one would let their startup reconciliation
// replace it with byok.json.
func (s endpointSlot) diskMode() string {
	switch s {
	case defaultByokSlot:
		return "byok"
	case selfHostedSlot:
		return "self_hosted"
	default:
		return "byok_endpoint"
	}
}

// slotOfModel names the saved endpoint a BYOK selector runs on.
func slotOfModel(selector string) endpointSlot {
	if isHostedPiModel(selector) {
		return selfHostedSlot
	}
	if match := byokEndpointProviderPattern.FindStringSubmatch(piProviderOf(selector)); match != nil {
		return endpointSlot(match[1])
	}
	return defaultByokSlot
}

func piProviderOf(selector string) string {
	id, _, _ := strings.Cut(selector, "/")
	return id
}

// isByokPiProvider reports whether a Pi provider serves a saved endpoint,
// self-hosted ones included.
func isByokPiProvider(id string) bool {
	return id == byokPiProviderID || strings.HasPrefix(id, byokPiProviderID+"-")
}

// usesEndpoint reports whether slot is the Computer's model source.
func (s *OverlayState) usesEndpoint(slot endpointSlot) bool {
	return s != nil && s.Mode == "byok" && slotOfModel(s.RuntimeModel) == slot
}

// byokSlots lists the saved BYOK endpoints, the default one first.
func byokSlots(stateDir string) []endpointSlot {
	entries, err := os.ReadDir(stateDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("model_source.byok_endpoints_unreadable", "error", err)
	}
	var slots []endpointSlot
	for _, entry := range entries {
		if entry.Name() == byokCredentialsFileName {
			slots = slices.Insert(slots, 0, defaultByokSlot)
		} else if match := byokEndpointFilePattern.FindStringSubmatch(entry.Name()); match != nil {
			slots = append(slots, endpointSlot(match[1]))
		}
	}
	return slots[:min(len(slots), maxByokEndpoints)]
}

// byokEndpointStatuses describes every saved BYOK endpoint. One whose file
// cannot be read stays listed, so its owner can replace or remove it.
func byokEndpointStatuses(stateDir string, source *OverlayState) []wire.ByokEndpointStatus {
	var statuses []wire.ByokEndpointStatus
	for _, slot := range byokSlots(stateDir) {
		creds, err := loadEndpointCredentials(stateDir, slot)
		if err != nil {
			slog.Warn("model_source.byok_credentials_invalid", "endpoint_id", slot.byokEndpointID(), "error", err)
		}
		status := wire.ByokEndpointStatus{
			ID: slot.byokEndpointID(), Active: source.usesEndpoint(slot), Endpoint: ByokSummaryFrom(creds),
		}
		if creds != nil {
			status.RuntimeModel = creds.selector()
			for _, model := range creds.OtherModels {
				status.OtherModelIDs = append(status.OtherModelIDs, model.ModelID)
			}
		}
		statuses = append(statuses, status)
	}
	return statuses
}

// SaveByokEndpoint checks one BYOK endpoint and saves it for Agents to select.
// It never changes which source the Computer uses: the active endpoint stays
// active, and any other stays inactive. The returned status carries the
// reasoning effort the saved endpoint's default model needs.
func (m *ModelSource) SaveByokEndpoint(ctx context.Context, id string, input wire.ByokConfigInput) (wire.ModelSourceStatus, error) {
	if err := m.requireStateDir(); err != nil {
		return wire.ModelSourceStatus{}, err
	}
	slot, err := parseByokEndpointID(id)
	if err != nil {
		return wire.ModelSourceStatus{}, err
	}
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	if saved := byokSlots(m.stateDir); len(saved) >= maxByokEndpoints && !slices.Contains(saved, slot) {
		return wire.ModelSourceStatus{}, &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: fmt.Sprintf("This Computer already keeps %d BYOK endpoints. Remove one first.", maxByokEndpoints)}
	}
	workDeadline, deadline := m.applyDeadlines(ctx)
	runCtx, cancel := context.WithDeadline(ctx, workDeadline)
	defer cancel()
	endpoint, err := ResolveByokEndpoint(m.stateDir, slot, &input, true, true)
	if err != nil {
		return wire.ModelSourceStatus{}, err
	}
	if err := checkByokModelLimits(m.stateDir, slot, endpoint); err != nil {
		return wire.ModelSourceStatus{}, err
	}
	// Remote checks must not hold the lock used by EnsureGatewayForModel.
	creds, err := ProbeByokUpstream(runCtx, m.httpClient, endpoint)
	if err != nil {
		return wire.ModelSourceStatus{}, err
	}
	creds.slot = slot

	m.mu.Lock()
	defer m.mu.Unlock()
	if ReadOverlay(m.stateDir).usesEndpoint(slot) {
		_, err = m.applyByokLocked(creds, m.readExecutableRuntimePaths())
	} else {
		err = m.saveInactiveByokLocked(creds)
	}
	if err != nil {
		return wire.ModelSourceStatus{}, err
	}
	catalog := m.refreshCatalogs(ctx, deadline)["pi"]
	var effort string
	for i, model := range creds.models() {
		selector := creds.providerID() + "/" + model.ModelID
		offered, needed := agentRuntimeModel("byok", "pi", selector, catalog, false)
		if offered != selector {
			return wire.ModelSourceStatus{}, &ModelSourceError{Code: "MODEL_SOURCE_FAILED", Message: fmt.Sprintf("The endpoint was saved, but %s is not available to Agents yet.", model.ModelID), Retryable: true}
		}
		if i == 0 {
			effort = needed
		}
	}
	status, err := m.Status(ctx)
	for i := range status.ByokEndpoints {
		if status.ByokEndpoints[i].ID == slot.byokEndpointID() {
			status.ByokEndpoints[i].ReasoningEffort = effort
		}
	}
	return status, err
}

// checkByokModelLimits refuses models that Agents could not select.
func checkByokModelLimits(stateDir string, slot endpointSlot, endpoint ByokEndpoint) error {
	prefix := ByokCredentials{slot: slot}.providerID() + "/"
	enabled := append([]string{endpoint.ModelID}, endpoint.OtherModelIDs...)
	for _, id := range enabled {
		if len(prefix+id) > provider.MaxRuntimeModelTextRunes {
			return &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: "Model ID is too long for Agents to select."}
		}
	}
	total := len(enabled)
	for _, saved := range byokSlots(stateDir) {
		if saved == slot {
			continue
		}
		if creds, _ := loadEndpointCredentials(stateDir, saved); creds != nil {
			total += len(creds.models())
		}
	}
	if total > maxByokModels {
		return &ModelSourceError{Code: "BYOK_INVALID_CONFIG", Message: fmt.Sprintf("A Computer can enable at most %d BYOK models.", maxByokModels)}
	}
	return nil
}

func (m *ModelSource) saveInactiveByokLocked(creds ByokCredentials) error {
	_, err := m.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
		m.resetByokProbeStateLocked()
		if err := SaveByokCredentials(m.stateDir, creds); err != nil {
			return wire.ModelSourceStatus{}, err
		}
		piBaseURL, piAPI, _, err := m.ensureByokTargetLocked(creds)
		if err != nil {
			return wire.ModelSourceStatus{}, err
		}
		_, _, err = SyncByokProviderOnly(m.stateDir, creds, piBaseURL, piAPI)
		return wire.ModelSourceStatus{}, err
	})
	return err
}

// RemoveByokEndpoint deletes one saved BYOK endpoint and its key. Removing the
// active one leaves the Computer without a configured source. Agents keep
// their selectors and must select another model before they can run again.
// Removing an endpoint that is not saved succeeds.
func (m *ModelSource) RemoveByokEndpoint(ctx context.Context, id string) (wire.ModelSourceStatus, error) {
	if err := m.requireStateDir(); err != nil {
		return wire.ModelSourceStatus{}, err
	}
	slot, err := parseByokEndpointID(id)
	if err != nil {
		return wire.ModelSourceStatus{}, err
	}
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	_, deadline := m.applyDeadlines(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	status, err := m.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
		m.resetByokProbeStateLocked()
		if err := removePiProviders(m.stateDir, func(id string, _ piProviderEntry) bool {
			return id == ByokCredentials{slot: slot}.providerID()
		}); err != nil {
			return wire.ModelSourceStatus{}, &ModelSourceError{Code: CodeToolFailed, Message: "Could not remove the endpoint from Pi.", Retryable: true}
		}
		if err := removeEndpointCredentials(m.stateDir, slot); err != nil {
			return wire.ModelSourceStatus{}, err
		}
		m.stopByokProxyLocked(slot)
		if source := ReadOverlay(m.stateDir); source.usesEndpoint(slot) {
			if err := persistModelSource(m.stateDir, unconfiguredSource(source)); err != nil {
				return wire.ModelSourceStatus{}, err
			}
		}
		return m.Status(ctx)
	})
	if err == nil {
		m.refreshCatalogs(ctx, deadline)
	}
	return status, err
}

func removeEndpointCredentials(stateDir string, slot endpointSlot) error {
	path := slot.credentialsPath(stateDir)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return &ModelSourceError{Code: CodeToolFailed, Message: "Could not remove the saved connection."}
	}
	byokCredentialsCache.invalidate(path)
	return nil
}

// unconfiguredSource is the Computer default before any source is chosen. It
// retains CLI discovery and the remembered Kit.
func unconfiguredSource(previous *OverlayState) storedModelSourceFile {
	return storedModelSourceFile{
		Schema: modelSourceSchema, Mode: "subscription", Runtime: "claude",
		RuntimePaths: previous.RuntimePaths, LastKit: previous.LastKit,
	}
}

// applyDeadlines bounds one source change. work ends early enough to leave
// Runtime discovery its reserve before total.
func (m *ModelSource) applyDeadlines(ctx context.Context) (work, total time.Time) {
	total = time.Now().Add(m.applyTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(total) {
		total = ctxDeadline
	}
	work = total
	if m.onApplied != nil && time.Until(total) > 2*defaultOnAppliedReserve {
		work = total.Add(-defaultOnAppliedReserve)
	}
	return work, total
}

// refreshCatalogs runs Runtime discovery after a saved change, within the time
// left before deadline. The change is already on disk, so a canceled command
// must not leave the previous catalogs in place.
func (m *ModelSource) refreshCatalogs(ctx context.Context, deadline time.Time) map[string][]RuntimeModelOption {
	remaining := time.Until(deadline)
	if m.onApplied == nil || remaining <= 0 {
		return nil
	}
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), min(m.statusTimeout, defaultOnAppliedMax, remaining))
	defer cancel()
	return m.onApplied(refreshCtx)
}

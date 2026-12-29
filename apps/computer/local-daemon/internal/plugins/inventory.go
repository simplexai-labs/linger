package plugins

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// The Runner Gateway bounds PluginInventory.plugins.
const maxInstalledPlugins = 32

// publish activates grants and stores their inventory. The caller holds writeMu.
func (m *Manager) publish(next map[string]resolvedPlugin, allowUnverified bool) {
	m.storeSnapshot(m.activate(next, allowUnverified))
}

// activate is the only writer of active grants. The caller holds writeMu and
// stores the returned inventory once, because readers do not wait for writeMu.
// Probe results are immutable once published. Never hold cacheMu across I/O.
func (m *Manager) activate(next map[string]resolvedPlugin, allowUnverified bool) Snapshot {
	m.mutationSeq++
	previous := m.active
	for id, item := range next {
		if item.localAllowed() && !item.spec.mayRunLocally(allowUnverified) {
			item.blockLocalExecution()
		}
		if old := previous[id]; old.sameGrant(item) {
			item.grant = old.grant
		} else {
			item.grant = m.mutationSeq
		}
		item.localGrant = 0
		if item.localAllowed() {
			item.localGrant = m.mutationSeq
			if old := previous[id]; old.grant == item.grant && old.localGrant != 0 && old.spec.sourcePath == item.spec.sourcePath && old.executablePath == item.executablePath {
				item.localGrant = old.localGrant
			}
		}
		next[id] = item
	}
	m.reconcileAuthorizations(next, allowUnverified)
	m.cacheMu.Lock()
	m.active = next
	m.checkConnectorStartup()
	m.cacheMu.Unlock()
	m.pruneChannels(next)
	for id, old := range previous {
		if current, ok := next[id]; !ok || current.localGrant != old.localGrant || current.executablePath != old.executablePath {
			_ = native.StopParkedExternalACPResidents(id, "plugin_revoked")
		}
	}
	mounted := m.syncActiveSkills(next, allowUnverified)
	m.inventorySeq = m.mutationSeq
	return m.projectInventory(next, mounted, allowUnverified)
}

// CurrentSnapshot reads the immutable publication without waiting for disk,
// vault access or provider discovery.
func (m *Manager) CurrentSnapshot() Snapshot {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	return m.inventory
}

// The writer holds writeMu. Never hold cacheMu during projection or I/O.
func (m *Manager) storeSnapshot(snapshot Snapshot) {
	m.cacheMu.Lock()
	m.inventory = snapshot
	m.cacheMu.Unlock()
}

// Settings and authorization responses must see exactly the same mounted
// Skills and permitted origins as a subsequent inventory reload.
func (m *Manager) ownerDiagnostic(p resolvedPlugin) wire.PluginDiagnostic {
	diag := p.publicDiagnostic()
	if m.inventory.PluginInventory == nil {
		return diag
	}
	for _, published := range m.inventory.Plugins {
		if published.ID == p.spec.ID {
			diag.Skills = published.Skills
			diag.AuthorizationOrigins = published.AuthorizationOrigins
			break
		}
	}
	return diag
}

// publicDiagnostic marks only a plugin that runs whatever the switch says. All
// others follow the switch, which the inventory reports once.
func (p resolvedPlugin) publicDiagnostic() wire.PluginDiagnostic {
	diag := p.diagnostic
	diag.AllowUnverified = nil
	if p.spec.official {
		diag.AllowUnverified = new(true)
	}
	return diag
}

func (m *Manager) revokePlugin(id string, allowUnverified bool) {
	next := maps.Clone(m.active)
	delete(next, id)
	m.probes.forget(id)
	m.publish(next, allowUnverified)
	m.lastScan = time.Time{}
}

func (p resolvedPlugin) sameGrant(other resolvedPlugin) bool {
	return p.spec.ID == other.spec.ID && p.diagnostic.Enabled == other.diagnostic.Enabled &&
		p.spec.fingerprint == other.spec.fingerprint && maps.Equal(p.env, other.env)
}

// Snapshot keeps the Computer inventory independent of ACP availability.
type Snapshot struct {
	provider.RuntimeDiagnostic
	*wire.PluginInventory
	HasRuntime bool
}

// Before the first scan there is no ACP runtime and the inventory is unknown.
func unscannedSnapshot() Snapshot {
	return Snapshot{RuntimeDiagnostic: provider.RuntimeDiagnostic{Type: "acp", Protocol: "acp", Status: "not_installed", CheckedAt: time.Now().UTC(), Models: []provider.RuntimeModel{}, Error: &provider.DiagnosticError{Code: "RUNTIME_NOT_INSTALLED", Message: "No ACP 1.0 CLI plugin is installed"}}}
}

type discoveryMode uint8

const (
	startupDiscovery discoveryMode = iota
	monitorDiscovery
	fullDiscovery
)

// StartupSnapshot restores Skill mounts without starting any plugin process.
// The monitor publishes the first complete inventory after startup.
func (m *Manager) StartupSnapshot(ctx context.Context) Snapshot {
	snapshot := m.discover(ctx, nil, startupDiscovery)
	if m != nil && snapshot.PluginInventory == nil && m.onChanged != nil {
		m.onChanged(ctx)
	}
	return snapshot
}

// MonitorSnapshot reuses the most recent publication between integrity
// and probe sweeps. Owner actions always validate the package directly.
func (m *Manager) MonitorSnapshot(ctx context.Context) Snapshot {
	m.writeMu.Lock()
	if m.inventorySeq == m.mutationSeq && time.Since(m.lastScan) < time.Minute {
		snapshot := m.inventory
		m.writeMu.Unlock()
		return snapshot
	}
	m.writeMu.Unlock()
	return m.discover(ctx, nil, monitorDiscovery)
}

// Discover reconciles installed packages with their reviewed grants.
func (m *Manager) Discover(ctx context.Context, baseEnv map[string]string) Snapshot {
	return m.discover(ctx, baseEnv, fullDiscovery)
}

func (m *Manager) discover(ctx context.Context, baseEnv map[string]string, mode discoveryMode) Snapshot {
	if m == nil {
		return unscannedSnapshot()
	}
	if baseEnv == nil {
		baseEnv = m.baseEnvironment()
	}
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	// A later publication wins. Retry a superseded scan once without blocking
	// owner changes, then return the latest publication under contention.
	for attempt := range 2 {
		if ctx.Err() != nil {
			break
		}
		start := m.mutationSeq
		var previous map[string]resolvedPlugin
		if mode == monitorDiscovery {
			previous = m.active
		}
		checks := m.readChecks()
		m.writeMu.Unlock()
		specs, scanErr := scanLocalManifests(ctx, m.pluginsDir, "", previous, checks)
		m.writeMu.Lock()
		m.recordChecks(checks, specs...)
		if start != m.mutationSeq {
			continue
		}
		if scanErr != nil {
			// Every new process still checks its own package, so an unreadable
			// folder must not revoke grants. lastScan stays put to retry soon.
			slog.Warn("local_plugin.scan_failed", "error", scanErr)
			break
		}
		state, err := m.loadGrants()
		// A successful refresh changes mutationSeq. The retry must not spend
		// another rotating refresh token, even for a very short-lived grant.
		if err == nil && attempt == 0 && mode != startupDiscovery {
			for _, spec := range specs {
				if spec.supportsHost() && state.Plugins[spec.ID].enabled() && m.refreshExpired(ctx, state, spec) {
					state, err = m.loadGrants()
					if err != nil {
						break
					}
				}
			}
		}
		if err != nil {
			snapshot := m.inventory
			snapshot.PluginInventory = nil
			// Every grant is suspended. Show the reason beside ready Runtimes too.
			snapshot.HasRuntime = true
			snapshot.Status = "error"
			snapshot.Error = &provider.DiagnosticError{Code: "RUNTIME_DIAGNOSTIC_FAILED", Message: err.Error()}
			m.storeSnapshot(snapshot)
			return snapshot
		}
		if start != m.mutationSeq {
			continue
		}
		probes := m.probeSnapshot(start)
		if mode != startupDiscovery && m.firstConnectors != nil {
			probes.onConnector = func(fp string, c resolvedConnector) {
				m.stageConnector(ctx, start, fp, c)
			}
		}
		m.writeMu.Unlock()
		if len(specs) > maxInstalledPlugins {
			// Keep matching grants first when manual installs exceed the Desktop limit.
			enabled := func(spec Spec) bool { return state.Plugins[spec.ID].forSpec(spec).enabled() }
			sort.SliceStable(specs, func(i, j int) bool { return enabled(specs[i]) && !enabled(specs[j]) })
			specs = specs[:maxInstalledPlugins]
		}
		probes.deferProbes = mode == startupDiscovery && slices.ContainsFunc(specs, func(spec Spec) bool {
			return (spec.Command != "" || len(spec.Connectors) > 0) && state.Plugins[spec.ID].forSpec(spec).enabled()
		})
		results := make([]resolvedPlugin, len(specs))
		var workers sync.WaitGroup
		for i, spec := range specs {
			workers.Go(func() {
				results[i] = m.evaluatePlugin(ctx, spec, state.Plugins[spec.ID], state.AllowUnverified, baseEnv, probes)
			})
		}
		workers.Wait()
		next := make(map[string]resolvedPlugin, len(specs))
		for i, spec := range specs {
			next[spec.ID] = results[i]
		}
		m.writeMu.Lock()
		if ctx.Err() != nil {
			break
		}
		if start == m.mutationSeq {
			probes.current = nil
			probes.onConnector = nil
			m.probes = probes
			snapshot := m.activate(next, state.AllowUnverified)
			m.lastScan = time.Now()
			if probes.deferProbes {
				// A non-nil inventory (even an empty one) acknowledges support.
				snapshot.PluginInventory = nil
				m.lastScan = time.Time{}
			}
			m.storeSnapshot(snapshot)
			break
		}
	}
	return m.inventory
}

func (m *Manager) projectInventory(next map[string]resolvedPlugin, mounted map[string][]SkillSpec, allow bool) Snapshot {
	snapshot := Snapshot{
		RuntimeDiagnostic: provider.RuntimeDiagnostic{Type: "acp", Protocol: "acp", CheckedAt: time.Now().UTC(), Models: []provider.RuntimeModel{}},
		PluginInventory:   &wire.PluginInventory{AllowUnverified: allow, Plugins: make([]wire.PluginDiagnostic, 0, len(next))},
	}
	ids := slices.Sorted(maps.Keys(next))
	for _, id := range ids {
		diag := next[id].publicDiagnostic()
		diag.Skills = wirePluginSkills(mounted[id])
		if auth := next[id].spec.Authorization; auth != nil && len(diag.Skills) > 0 {
			diag.AuthorizationOrigins = auth.Origins
		}
		snapshot.Plugins = append(snapshot.Plugins, diag)
	}
	snapshot.aggregateACP(ids, next, m.disableACP)
	return snapshot
}

func (snapshot *Snapshot) aggregateACP(ids []string, active map[string]resolvedPlugin, disabled bool) {
	diag := &snapshot.RuntimeDiagnostic
	anyReady := false
	anyAuthRequired := false
	anyError := false
	var firstError *provider.DiagnosticError
	var catalogs [][]wire.RuntimeModel

	for _, id := range ids {
		resolved := active[id]
		spec := resolved.spec
		if disabled || spec.Command == "" || !resolved.diagnostic.Enabled {
			continue
		}
		snapshot.HasRuntime = true
		if !resolved.diagnostic.Installed {
			continue
		}
		if diag.ExecutablePath == "" && resolved.executablePath != "" {
			diag.ExecutablePath = resolved.executablePath
			diag.EntryPath = resolved.entryPath
			diag.Version = resolved.diagnostic.Version
		}
		switch resolved.diagnostic.Status {
		case "ready":
			anyReady = true
			if resolved.executablePath != "" {
				diag.ExecutablePath = resolved.executablePath
				diag.EntryPath = resolved.entryPath
				diag.Version = resolved.diagnostic.Version
			}
			catalogs = append(catalogs, resolved.diagnostic.Models)
		case "authentication_required":
			anyAuthRequired = true
			if firstError == nil && resolved.diagnostic.Error != nil {
				firstError = &provider.DiagnosticError{Code: resolved.diagnostic.Error.Code, Message: resolved.diagnostic.Error.Message}
			}
		case "error", "incompatible":
			anyError = true
			if firstError == nil && resolved.diagnostic.Error != nil {
				firstError = &provider.DiagnosticError{Code: resolved.diagnostic.Error.Code, Message: resolved.diagnostic.Error.Message}
			}
		}
	}
	diag.Models = aggregateModels(catalogs)

	switch {
	case anyReady:
		diag.Status = "ready"
	case anyAuthRequired:
		diag.Status = "authentication_required"
		if firstError != nil {
			diag.Error = firstError
		} else {
			diag.Error = &provider.DiagnosticError{
				Code:    "RUNTIME_AUTHENTICATION_REQUIRED",
				Message: "Configure an API key for the installed local plugin in Settings > Plugins",
			}
		}
	case anyError:
		diag.Status = "error"
		if firstError != nil {
			diag.Error = firstError
		} else {
			diag.Error = &provider.DiagnosticError{
				Code:    "RUNTIME_DIAGNOSTIC_FAILED",
				Message: "local plugin probe failed",
			}
		}
	default:
		diag.Status = "not_installed"
		diag.Error = &provider.DiagnosticError{
			Code:    "RUNTIME_NOT_INSTALLED",
			Message: "No enabled ACP 1.0 CLI plugin is installed on this Computer",
		}
	}
}

// Each normalized catalog puts its default first. Allocate in rounds so a
// large plugin cannot hide a later one, then keep each plugin's models together.
func aggregateModels(catalogs [][]wire.RuntimeModel) []provider.RuntimeModel {
	limits := make([]int, len(catalogs))
	total := 0
	for total < provider.MaxRuntimeModels {
		before := total
		for i, catalog := range catalogs {
			if limits[i] < len(catalog) {
				limits[i]++
				total++
				if total == provider.MaxRuntimeModels {
					break
				}
			}
		}
		if total == before {
			break
		}
	}
	models := make([]provider.RuntimeModel, 0, total)
	defaultAssigned := false
	for i, catalog := range catalogs {
		for _, wm := range catalog[:limits[i]] {
			rm := provider.RuntimeModel{
				ID:                     wm.ID,
				Label:                  wm.Label,
				AllowedReasoningEffort: slices.Clone(wm.AllowedReasoningEffort),
				DefaultReasoningEffort: wm.DefaultReasoningEffort,
				Link:                   "api",
			}
			if wm.ContextWindow != nil && *wm.ContextWindow > 0 {
				rm.ContextWindow = int(*wm.ContextWindow)
			}
			if !defaultAssigned && wm.IsDefault != nil && *wm.IsDefault {
				rm.IsDefault = true
				defaultAssigned = true
			}
			models = append(models, rm)
		}
	}
	if !defaultAssigned && len(models) > 0 {
		models[0].IsDefault = true
	}
	return models
}

// The startup snapshot contains reviewed grants but no listings. As each
// listing completes, make it usable by new operations without publishing a
// partial owner inventory or changing the grant. The full sweep replaces it.
func (m *Manager) stageConnector(ctx context.Context, start uint64, fingerprint string, c resolvedConnector) {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	if ctx.Err() != nil || start != m.mutationSeq {
		return
	}
	item := m.active[c.pluginID]
	if !item.diagnostic.Enabled || item.spec.fingerprint != fingerprint ||
		slices.ContainsFunc(item.connectors, func(old resolvedConnector) bool { return old.spec.ID == c.spec.ID }) {
		return
	}
	item.connectors = append(slices.Clone(item.connectors), c)
	item.diagnostic.Connectors = append(slices.Clone(item.diagnostic.Connectors), c.diagnostic)
	next := maps.Clone(m.active)
	next[c.pluginID] = item
	m.cacheMu.Lock()
	m.active = next
	m.checkConnectorStartup()
	m.cacheMu.Unlock()
}

// Only a deferred startup evaluation has fewer results than declarations.
// Both writeMu and cacheMu are held when opening or closing the startup gate.
func (m *Manager) checkConnectorStartup() {
	for _, item := range m.active {
		if item.diagnostic.Enabled && len(item.connectors) < len(item.spec.Connectors) {
			if m.firstConnectors == nil {
				m.firstConnectors = make(chan struct{})
			}
			return
		}
	}
	if m.firstConnectors != nil {
		close(m.firstConnectors)
		m.firstConnectors = nil
	}
}

func (m *Manager) probeSnapshot(start uint64) *probeCache {
	probes := m.probes.snapshot()
	probes.current = func() bool {
		m.writeMu.Lock()
		defer m.writeMu.Unlock()
		return m.mutationSeq == start
	}
	return probes
}

package plugins

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const localExecutionDisabled = `Local execution is disabled on this Computer. Turn on "Allow unverified local plugins" in Settings > Plugins.`
const unverifiablePackageMessage = "Cannot verify plugin files. Check the manifest and file permissions, or uninstall and import again."
const changedPackageMessage = "Plugin contents changed. Refresh and review the installed version."

// A sweep is one minute. Reuse successes across sweeps and tolerate a
// transient probe failure for a bounded interval, never across a grant change.
const (
	probeFreshness = 2 * time.Minute
	probeRetention = 4 * time.Minute
)

// Each evaluation writes to its own snapshot. A discarded discovery must not
// repopulate the next one's cache after a newer grant or login wins.
type probeCache struct {
	mu          sync.Mutex
	slots       chan struct{}
	onConnector func(string, resolvedConnector)
	deferProbes bool
	current     func() bool
	runtimes    map[probeCacheKey]cachedProbe
	connectors  map[connectorProbeKey]cachedConnectorProbe
}

// All packages in a sweep share one limit, including composite packages.
// A foreground owner action has a separate snapshot and never queues behind it.
func newProbeCache() *probeCache {
	return &probeCache{
		slots:      make(chan struct{}, 4),
		runtimes:   make(map[probeCacheKey]cachedProbe),
		connectors: make(map[connectorProbeKey]cachedConnectorProbe),
	}
}

func (c *probeCache) acquire(ctx context.Context) bool {
	select {
	case c.slots <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// Discovery can use a cached package digest and runs outside writeMu.
// Neither a cached digest nor a superseded scan may authorize a new process.
func (c *probeCache) canLaunch(spec Spec) bool {
	return spec.matchesFingerprint() && (c.current == nil || c.current())
}

func (c *probeCache) snapshot() *probeCache {
	cutoff := time.Now().Add(-probeRetention)
	next := newProbeCache()
	for key, probe := range c.runtimes {
		if probe.checkedAt.After(cutoff) {
			next.runtimes[key] = probe
		}
	}
	for key, probe := range c.connectors {
		if probe.checkedAt.After(cutoff) {
			next.connectors[key] = probe
		}
	}
	return next
}

func (c *probeCache) forget(id string) {
	maps.DeleteFunc(c.runtimes, func(k probeCacheKey, _ cachedProbe) bool { return k.pluginID == id })
	maps.DeleteFunc(c.connectors, func(k connectorProbeKey, _ cachedConnectorProbe) bool { return k.pluginID == id })
}

func specCapabilities(spec Spec) []string {
	caps := make([]string, 0, 4)
	if len(spec.Channels) > 0 {
		caps = append(caps, "channel")
	}
	if spec.Command != "" {
		caps = append(caps, "runtime")
	}
	if len(spec.Connectors) > 0 {
		caps = append(caps, "connector")
	}
	if len(spec.Skills) > 0 {
		caps = append(caps, "skill")
	}
	return caps
}

func wirePluginSkills(skills []SkillSpec) []wire.PluginSkill {
	if len(skills) == 0 {
		return nil
	}
	out := make([]wire.PluginSkill, 0, len(skills))
	for _, s := range skills {
		var hasScripts *bool
		if s.HasScripts {
			v := true
			hasScripts = &v
		}
		out = append(out, wire.PluginSkill{
			Name:        s.Name,
			Description: s.Description,
			HasScripts:  hasScripts,
		})
	}
	return out
}

func (m *Manager) evaluatePlugin(
	ctx context.Context,
	spec Spec,
	stored storedPluginEntry,
	allowUnverified bool,
	baseEnv map[string]string,
	probes *probeCache,
) resolvedPlugin {
	if spec.unverified || !spec.supportsHost() {
		reason := &wire.PluginDiagnosticError{Code: "PLUGIN_PACKAGE_UNVERIFIED", Message: unverifiablePackageMessage}
		if !spec.unverified {
			reason = &wire.PluginDiagnosticError{Code: "RUNTIME_DIAGNOSTIC_FAILED", Message: unsupportedPlatform}
		}
		return resolvedPlugin{spec: spec, diagnostic: wire.PluginDiagnostic{
			ID: spec.ID, Name: spec.Name, Fingerprint: spec.fingerprint, Source: "local", Installed: true, Status: "error",
			Error:      reason,
			AllowedEnv: []wire.PluginEnvKeySpec{}, ConfiguredEnvKeys: []string{}, Models: []wire.RuntimeModel{},
		}}
	}
	allowUnverified = spec.mayRunLocally(allowUnverified)
	stored = stored.forSpec(spec)
	enabled := stored.enabled()
	allowedSet := make(map[string]bool, len(spec.AllowedEnv))
	allowedWire := make([]wire.PluginEnvKeySpec, 0, len(spec.AllowedEnv))
	for _, item := range spec.AllowedEnv {
		allowedSet[item.Key] = true
		var reqPtr *bool
		if item.Required {
			req := true
			reqPtr = &req
		}
		allowedWire = append(allowedWire, wire.PluginEnvKeySpec{
			Key:         item.Key,
			Label:       item.Label,
			Secret:      item.Secret,
			Required:    reqPtr,
			Placeholder: item.Placeholder,
		})
	}

	filteredEnv := map[string]string{}
	configuredKeys := make([]string, 0, len(stored.Env))
	for k, v := range stored.Env {
		if allowedSet[k] && !IsForbiddenEnvKey(k) && strings.TrimSpace(v) != "" {
			filteredEnv[k] = v
			configuredKeys = append(configuredKeys, k)
		}
	}
	sort.Strings(configuredKeys)

	mergedEnv := m.runtimeEnvironment(baseEnv)
	for k, v := range filteredEnv {
		mergedEnv[k] = v
	}
	envDigest := spec.fingerprint + digestEnvForPlugin(spec, filteredEnv)
	resolvedConns := m.evaluateConnectors(ctx, spec, enabled, allowUnverified, filteredEnv, mergedEnv, stored, envDigest, probes)
	var wireConns []wire.PluginConnector
	if len(resolvedConns) > 0 {
		wireConns = make([]wire.PluginConnector, 0, len(resolvedConns))
		for _, rc := range resolvedConns {
			wireConns = append(wireConns, rc.diagnostic)
		}
	}

	hasRuntime := spec.Command != ""
	var entryPath, execPath string
	var modUnixNs int64
	installed := true
	if hasRuntime {
		entryPath, execPath, modUnixNs = spec.findCommandExecutable(spec.Command, mergedEnv)
		installed = execPath != ""
	} else if len(spec.Connectors) > 0 {
		for _, conn := range spec.Connectors {
			if conn.Transport == "stdio" {
				if _, p, _ := spec.findCommandExecutable(conn.Command, mergedEnv); p == "" {
					installed = false
					break
				}
			}
		}
	}
	allowCopy := allowUnverified

	out := resolvedPlugin{
		spec:           spec,
		executablePath: execPath,
		entryPath:      entryPath,
		executableMod:  modUnixNs,
		env:            filteredEnv,
		signedIn:       stored.SignedIn,
		toInstall:      spec.programsToInstall(mergedEnv),
		connectors:     resolvedConns,
		diagnostic: wire.PluginDiagnostic{
			ID:                spec.ID,
			Fingerprint:       spec.fingerprint,
			Name:              spec.Name,
			PluginVersion:     spec.PluginVersion,
			IconSvg:           spec.IconSVG,
			Description:       spec.Description,
			Source:            "local",
			Enabled:           enabled,
			Installed:         installed,
			AllowUnverified:   &allowCopy,
			AllowedEnv:        allowedWire,
			ConfiguredEnvKeys: configuredKeys,
			Models:            []wire.RuntimeModel{},
			Capabilities:      specCapabilities(spec),
			Connectors:        wireConns,
			InstallHint:       spec.InstallHint,
			SubscriptionURL:   spec.SubscriptionURL,
			DocsURL:           spec.DocsURL,
		},
	}

	for _, ch := range spec.Channels {
		status := out.channelStatus(ch)
		if stored.locked != nil && stored.Enabled != nil && *stored.Enabled {
			status = "error"
		}
		out.diagnostic.Channels = append(out.diagnostic.Channels, wire.PluginChannel{ID: ch.ID, Status: status, Name: ch.Name, Capabilities: ch.Capabilities, MaxTextChars: ch.MaxTextChars})
	}
	if stored.locked != nil && stored.Enabled != nil && *stored.Enabled {
		out.diagnostic.Status = "error"
		out.diagnostic.Error = &wire.PluginDiagnosticError{Code: "PLUGIN_CREDENTIALS_LOCKED", Message: lockedCredentialsError().Message}
		return out
	}
	if !enabled {
		out.diagnostic.Status = "disabled"
		return out
	}
	if !hasRuntime && len(spec.Channels) > 0 && len(spec.Connectors) == 0 && len(spec.Skills) == 0 {
		for _, ch := range out.diagnostic.Channels {
			switch ch.Status {
			case "blocked":
				out.diagnostic.Status = "error"
				out.diagnostic.Error = &wire.PluginDiagnosticError{Code: "RUNTIME_DIAGNOSTIC_FAILED", Message: localExecutionDisabled}
			case "not_installed":
				out.diagnostic.Installed = false
				out.diagnostic.Status = ch.Status
				out.diagnostic.Error = &wire.PluginDiagnosticError{Code: "RUNTIME_NOT_INSTALLED", Message: "The bundled channel command is missing or not executable."}
			case "authentication_required":
				out.diagnostic.Status = ch.Status
			default:
				continue
			}
			return out
		}
	}
	if !hasRuntime {
		return out.evaluateToolsAndSkills(allowUnverified)
	}

	if m.disableACP || !allowUnverified {
		out.executablePath = ""
		out.entryPath = ""
		out.diagnostic.Status = "error"
		out.diagnostic.Error = &wire.PluginDiagnosticError{
			Code:    "RUNTIME_DIAGNOSTIC_FAILED",
			Message: localExecutionDisabled,
		}
		return out
	}
	if !installed {
		out.diagnostic.Status = "not_installed"
		out.diagnostic.Error = &wire.PluginDiagnosticError{
			Code:    "RUNTIME_NOT_INSTALLED",
			Message: fmt.Sprintf("%s is not installed on this Computer", spec.Name),
		}
		return out
	}

	if !specHasConfiguredCredential(spec, filteredEnv, stored.SignedIn) {
		out.diagnostic.Status = "authentication_required"
		out.diagnostic.Error = &wire.PluginDiagnosticError{
			Code:    "RUNTIME_AUTHENTICATION_REQUIRED",
			Message: fmt.Sprintf("Complete the required settings for %s in Settings > Plugins", spec.Name),
		}
		return out
	}

	if probes.deferProbes {
		out.diagnostic.Status = "discovered"
		return out
	}
	key := probeCacheKey{
		pluginID:   spec.ID,
		executable: execPath,
		modUnixNs:  modUnixNs,
		envDigest:  envDigest,
	}
	probes.mu.Lock()
	probed, ok := probes.runtimes[key]
	probes.mu.Unlock()
	if !ok || time.Since(probed.checkedAt) >= probeFreshness {
		if !probes.acquire(ctx) {
			return out
		}
		fresh := m.runProbe(ctx, spec, execPath, mergedEnv, probes)
		<-probes.slots
		if !ok || !fresh.transient || time.Since(probed.checkedAt) >= probeRetention {
			probed = fresh
			probes.mu.Lock()
			delete(probes.runtimes, key)
			if probed.status == "ready" {
				probed.checkedAt = time.Now()
				probes.runtimes[key] = probed
			}
			probes.mu.Unlock()
		}
	}
	applyProbeToDiagnostic(&out.diagnostic, probed)
	return out
}

func (spec Spec) hasLocalProcess() bool {
	return spec.Command != "" || len(spec.Channels) != 0 || slices.ContainsFunc(spec.Connectors, func(c ConnectorSpec) bool { return c.Transport == "stdio" })
}

// A runtime, channel or stdio connector has its own execution gate. Otherwise
// bundled helpers belong to the Skills, even if their Markdown is static.
func (spec Spec) skillNeedsExecution(skill SkillSpec) bool {
	return skill.HasScripts || spec.hasBin && !spec.hasLocalProcess()
}

func (spec Spec) skillsRequireExecution() bool {
	return slices.ContainsFunc(spec.Skills, spec.skillNeedsExecution)
}

func (p resolvedPlugin) evaluateToolsAndSkills(allowUnverified bool) resolvedPlugin {
	p.diagnostic.Error = nil
	if p.spec.skillsRequireExecution() && !p.spec.mayRunLocally(allowUnverified) {
		p.diagnostic.Status = "error"
		p.diagnostic.Error = &wire.PluginDiagnosticError{
			Code:    "RUNTIME_DIAGNOSTIC_FAILED",
			Message: "This Skill contains scripts, executables or unrecognized file types. Review it before allowing local execution in Settings > Plugins.",
		}
		return p
	}
	if len(p.connectors) > 0 {
		connReady := false
		discovered := false
		connAuth := false
		connErr := false
		var connMsg string
		for _, rc := range p.connectors {
			switch rc.diagnostic.Status {
			case "ready":
				connReady = true
			case "discovered":
				discovered = true
			case "authentication_required":
				connAuth = true
				if connMsg == "" {
					connMsg = rc.diagnostic.Message
				}
			case "error":
				connErr = true
				if connMsg == "" {
					connMsg = rc.diagnostic.Message
				}
			}
		}
		switch {
		case connAuth:
			p.diagnostic.Status = "authentication_required"
			p.diagnostic.Error = &wire.PluginDiagnosticError{
				Code:    "RUNTIME_AUTHENTICATION_REQUIRED",
				Message: cmp.Or(clipString(connMsg, 240), "Connector authentication is required."),
			}
		case connErr:
			p.diagnostic.Status = "error"
			p.diagnostic.Error = &wire.PluginDiagnosticError{
				Code:    "RUNTIME_DIAGNOSTIC_FAILED",
				Message: cmp.Or(clipString(connMsg, 240), "Connector check failed."),
			}
		case discovered:
			p.diagnostic.Status = "discovered"
		case connReady:
			p.diagnostic.Status = "ready"
		default:
			p.diagnostic.Status = "not_installed"
			p.diagnostic.Error = &wire.PluginDiagnosticError{
				Code:    "RUNTIME_NOT_INSTALLED",
				Message: fmt.Sprintf("%s is not installed on this Computer", p.spec.Name),
			}
		}
		return p
	}
	p.diagnostic.Status = "ready"
	return p
}

func (p resolvedPlugin) localAllowed() bool {
	return p.diagnostic.Enabled && p.diagnostic.AllowUnverified != nil && *p.diagnostic.AllowUnverified
}

// Revoke local programs in the same publication as the policy change.
// Keep remote tools and static Skills available without running any probes.
func (p *resolvedPlugin) blockLocalExecution() {
	d := &p.diagnostic
	d.AllowUnverified = new(false)
	d.Channels = slices.Clone(d.Channels)
	for i := range d.Channels {
		d.Channels[i].Status = "blocked"
	}
	p.connectors = slices.Clone(p.connectors)
	d.Connectors = slices.Clone(d.Connectors)
	for i, c := range p.connectors {
		if c.spec.Transport != "stdio" {
			continue
		}
		c.tools, c.executablePath = nil, ""
		c.diagnostic.Status, c.diagnostic.ToolCount, c.diagnostic.Authorization, c.diagnostic.AuthorizationAttempt = "error", 0, "", ""
		c.diagnostic.Message = localExecutionDisabled
		p.connectors[i], d.Connectors[i] = c, c.diagnostic
	}
	if p.spec.Command != "" || len(d.Capabilities) == 1 && len(d.Channels) > 0 {
		p.executablePath, p.entryPath = "", ""
		d.Models = []wire.RuntimeModel{}
		d.Status = "error"
		d.Error = &wire.PluginDiagnosticError{Code: "RUNTIME_DIAGNOSTIC_FAILED", Message: localExecutionDisabled}
	} else {
		*p = p.evaluateToolsAndSkills(false)
	}
}

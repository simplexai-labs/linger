// Package plugins manages local runtimes, channels, MCP connectors and Skills
// (owner-only manifests in
// `~/.linger/plugins/`) and persists owner-configured business credentials
// in `<state_directory>/local-plugins.json` via `privatefs`. Executable
// commands and arguments never arrive over the network.
package plugins

import (
	"context"
	"crypto/cipher"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/browser"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/netguard"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	storeFileName         = "local-plugins.json"
	maxManifestBytes      = 64 * 1024
	maxIconSVGBytes       = 16 * 1024
	maxStoreBytes         = 256 * 1024
	maxEnvValueBytes      = 4096
	defaultProbeTimeout   = 15 * time.Second
	defaultVersionTimeout = 3 * time.Second

	// LocalPolicyPluginID is the synthetic target used to toggle AllowUnverified
	// without addressing a single installed plugin.
	LocalPolicyPluginID = "local-policy"
)

// Structured refusal codes returned by Manager.Configure.
const (
	CodeNotFound      = "LOCAL_PLUGIN_NOT_FOUND"
	CodeInvalidConfig = "LOCAL_PLUGIN_INVALID_CONFIG"
	CodeAuthFailed    = "LOCAL_PLUGIN_AUTH_FAILED"
	CodeProbeFailed   = "LOCAL_PLUGIN_PROBE_FAILED"
)

// PluginError is a structured refusal from a local plugin configuration call.
type PluginError struct {
	Code      string
	Message   string
	Retryable bool
}

func (e *PluginError) Error() string { return e.Message }

// ConfigureInput carries an owner's data-only update for one plugin.
type ConfigureInput struct {
	AuthorizeConnector  string
	DisconnectConnector string
	Fingerprint         string
	PluginID            string
	Enabled             *bool
	AllowUnverified     *bool
	Uninstall           bool
	// SignIn runs the plugin's own browser sign-in first and applies the
	// rest of this request only once that succeeds. False cancels it.
	SignIn *bool
	// Install downloads the plugin's npm packages. False cancels that.
	Install      *bool
	EnvEntries   []wire.PluginEnvEntry
	ClearEnvKeys []string

	signedIn bool
}

type storedState struct {
	keyFile         bool
	hadCredentials  bool
	AllowUnverified bool                         `json:"allow_unverified,omitempty"`
	Plugins         map[string]storedPluginEntry `json:"plugins"`
}

type storedPluginEntry struct {
	locked       []byte
	OAuth        map[string]oauthGrant  `json:"oauth,omitempty"`
	AccessIssues map[string]accessIssue `json:"access_issues,omitempty"`
	Fingerprint  string                 `json:"fingerprint,omitempty"`
	Enabled      *bool                  `json:"enabled,omitempty"`
	// SignedIn records a completed browser sign-in. The CLI keeps the account.
	SignedIn bool              `json:"signed_in,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
}

func (entry storedPluginEntry) enabled() bool {
	return entry.locked == nil && entry.Enabled != nil && *entry.Enabled
}

// A different package version cannot inherit credentials or consent.
func (entry storedPluginEntry) forSpec(spec Spec) storedPluginEntry {
	if entry.Fingerprint != spec.fingerprint {
		return storedPluginEntry{Fingerprint: spec.fingerprint}
	}
	return entry
}

func (input ConfigureInput) candidate(spec Spec, stored storedPluginEntry) (storedPluginEntry, error) {
	next := stored.forSpec(spec)
	next.AccessIssues = maps.Clone(next.AccessIssues)
	if input.Enabled != nil {
		next.Enabled = input.Enabled
	}
	next.SignedIn = next.SignedIn || input.signedIn
	allowed := make(map[string]EnvKeySpec, len(spec.AllowedEnv))
	for _, field := range spec.AllowedEnv {
		allowed[field.Key] = field
	}
	// An explicit value wins over a clear for the same key.
	changes := make([]wire.PluginEnvEntry, 0, len(input.ClearEnvKeys)+len(input.EnvEntries))
	for _, key := range input.ClearEnvKeys {
		changes = append(changes, wire.PluginEnvEntry{Key: key})
	}
	env := make(map[string]string, len(next.Env))
	maps.Copy(env, next.Env)
	for _, change := range append(changes, input.EnvEntries...) {
		key := strings.TrimSpace(change.Key)
		if IsForbiddenEnvKey(key) {
			return storedPluginEntry{}, &PluginError{Code: CodeInvalidConfig, Message: fmt.Sprintf("Environment variable %q is forbidden.", key)}
		}
		field, ok := allowed[key]
		if !ok {
			return storedPluginEntry{}, &PluginError{Code: CodeInvalidConfig, Message: fmt.Sprintf("Environment variable %q is not allowlisted for %s.", key, spec.Name)}
		}
		value, err := validateEnvValue(field, change.Value)
		if err != nil {
			return storedPluginEntry{}, err
		}
		if value == "" {
			delete(env, key)
		} else {
			env[key] = value
		}
	}
	for _, conn := range spec.Connectors {
		if conn.AuthEnv != "" && env[conn.AuthEnv] != stored.Env[conn.AuthEnv] {
			delete(next.AccessIssues, conn.ID)
		}
	}
	next.Env = env
	return next, nil
}

// Options configures a local plugin Manager.
type Options struct {
	NodePath         string
	ComputerID       string
	DisableACP       bool
	StateDirectory   string
	PluginsDirectory string
	TempBase         string
	Environment      func() map[string]string
	ProbeTimeout     time.Duration
	OnChanged        func(context.Context)
}

// Manager discovers locally trusted ACP 1.0 plugins, persists owner-supplied
// business keys via `privatefs`, and resolves per-model execution profiles.
type Manager struct {
	channelMu    sync.Mutex
	channels     map[channelKey]*channelProcess
	computerID   string
	oauthClient  *http.Client
	openBrowser  func(string) error
	disableACP   bool
	stateDir     string
	pluginsDir   string
	tempBase     string
	nodePath     string
	baseEnvFn    func() map[string]string
	probeTimeout time.Duration
	onChanged    func(context.Context)

	wrappingKey        cipher.AEAD
	fileKey            bool
	vaultUnavailable   bool
	writeMu            sync.Mutex
	pendingAccess      map[connectorKey]pendingAccess
	refreshing         map[connectorKey]*tokenRefresh
	authorizations     map[connectorKey]*browserAuthorization
	installs           map[string]*installJob
	mutationSeq        uint64
	policySeq          uint64
	lastScan           time.Time
	inventory          Snapshot
	inventorySeq       uint64
	skillIndex         atomic.Pointer[provider.PluginSkills]
	activeSkillDigests map[string]skillDigests
	cacheMu            sync.Mutex
	firstConnectors    chan struct{}

	probes *probeCache
	active map[string]resolvedPlugin
}

type resolvedPlugin struct {
	localGrant     uint64
	grant          uint64
	spec           Spec
	executablePath string
	entryPath      string
	executableMod  int64
	env            map[string]string
	signedIn       bool
	toInstall      []npmProgram
	connectors     []resolvedConnector
	diagnostic     wire.PluginDiagnostic
}

// NewManager constructs a local plugin Manager rooted at opts.StateDirectory.
func NewManager(opts Options) *Manager {
	timeout := opts.ProbeTimeout
	if timeout <= 0 {
		timeout = defaultProbeTimeout
	}
	pluginsDir := strings.TrimSpace(opts.PluginsDirectory)
	if pluginsDir == "" && opts.Environment != nil {
		env := opts.Environment()
		home := strings.TrimSpace(env["HOME"])
		if home == "" {
			home = strings.TrimSpace(env["USERPROFILE"])
		}
		if filepath.IsAbs(home) {
			pluginsDir = filepath.Join(home, ".linger", "plugins")
		}
	}
	m := &Manager{
		computerID:     opts.ComputerID,
		oauthClient:    netguard.NewPublicHTTPClient(defaultConnectorTimeout),
		disableACP:     opts.DisableACP,
		stateDir:       strings.TrimSpace(opts.StateDirectory),
		pluginsDir:     pluginsDir,
		tempBase:       strings.TrimSpace(opts.TempBase),
		nodePath:       opts.NodePath,
		baseEnvFn:      opts.Environment,
		probeTimeout:   timeout,
		onChanged:      opts.OnChanged,
		active:         map[string]resolvedPlugin{},
		probes:         newProbeCache(),
		refreshing:     make(map[connectorKey]*tokenRefresh),
		authorizations: make(map[connectorKey]*browserAuthorization),
		installs:       make(map[string]*installJob),
		inventory:      unscannedSnapshot(),
	}
	m.openBrowser = func(target string) error { return browser.Open(target, runtime.GOOS, m.baseEnvironment()) }
	return m
}

func (m *Manager) storePath() string {
	if m.stateDir == "" {
		return ""
	}
	return filepath.Join(m.stateDir, storeFileName)
}

// Only an explicit credential action may retry a cancelled vault prompt.
// A successful unlock can restore other plugins in the same store.
func (m *Manager) retryVault() (storedState, error) {
	m.vaultUnavailable = false
	state, err := m.loadGrants()
	if err == nil && m.wrappingKey != nil {
		m.mutationSeq++
		m.lastScan = time.Time{}
	}
	return state, err
}

// The caller holds writeMu. Unreadable state cannot authorize existing bindings.
func (m *Manager) loadGrants() (storedState, error) {
	state, err := m.readStore()
	if err != nil {
		m.publish(map[string]resolvedPlugin{}, false)
		m.lastScan = time.Time{}
	}
	for id, entry := range state.Plugins {
		if entry.locked != nil && m.active[id].diagnostic.Enabled {
			m.revokePlugin(id, state.AllowUnverified)
		}
	}
	m.restorePendingAccess(state)
	return state, err
}

func (m *Manager) readStore() (storedState, error) {
	data, err := privatefs.ReadFile(m.storePath(), 2*maxStoreBytes)
	if errors.Is(err, os.ErrNotExist) || m.storePath() == "" {
		return storedState{Plugins: map[string]storedPluginEntry{}}, nil
	}
	if err == nil {
		if state, decodeErr := m.decodeStore(data); decodeErr == nil {
			return state, nil
		}
	}
	return storedState{}, &PluginError{Code: CodeProbeFailed, Message: "Cannot read local plugin settings. Check " + storeFileName + " in the Computer state folder."}
}

func (m *Manager) lookupSpecForConfigure(pluginID string) (*Spec, error) {
	checks := m.readChecks()
	specs, err := scanLocalManifests(context.Background(), m.pluginsDir, pluginID, nil, checks)
	if err != nil {
		return nil, &PluginError{Code: CodeProbeFailed, Message: "Cannot read the plugins folder on this Computer. Check its permissions and retry.", Retryable: true}
	}
	m.recordChecks(checks, specs...)
	if len(specs) == 0 {
		return nil, nil
	}
	return &specs[0], nil
}

func (m *Manager) baseEnvironment() map[string]string {
	if m.baseEnvFn != nil {
		if env := m.baseEnvFn(); env != nil {
			return maps.Clone(env)
		}
	}
	out := map[string]string{}
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}

func (m *Manager) unlockAndNotify(ctx context.Context, start uint64) {
	changed := start != m.mutationSeq
	m.writeMu.Unlock()
	if changed && m.onChanged != nil {
		m.onChanged(ctx)
	}
}

// Configure applies one owner action to the reviewed plugin and returns its
// redacted diagnostic. Browser authorization completes asynchronously.
func (m *Manager) Configure(ctx context.Context, input ConfigureInput) (wire.PluginDiagnostic, error) {
	m.writeMu.Lock()
	defer m.unlockAndNotify(ctx, m.mutationSeq)
	return m.configureLocked(ctx, input, true)
}

func (m *Manager) configureLocked(ctx context.Context, input ConfigureInput, refresh bool) (wire.PluginDiagnostic, error) {
	if err := ctx.Err(); err != nil {
		return wire.PluginDiagnostic{}, err
	}

	pluginID := strings.TrimSpace(input.PluginID)
	if !pluginIDPattern.MatchString(pluginID) {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "Plugin ID is invalid."}
	}

	retryVault := refresh && m.vaultUnavailable && input.Fingerprint != "" && !input.Uninstall && (input.Enabled == nil || *input.Enabled)
	state, err := m.loadGrants()
	if err != nil {
		return wire.PluginDiagnostic{}, err
	}

	authAction := input.AuthorizeConnector != "" || input.DisconnectConnector != ""
	grantChange := input.Enabled != nil || len(input.EnvEntries)+len(input.ClearEnvKeys) != 0
	settingsChange := grantChange || input.AllowUnverified != nil || input.Uninstall
	signIn := input.SignIn != nil && *input.SignIn
	if signIn && (authAction || input.Uninstall || pluginID == LocalPolicyPluginID) {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "Sign in without changing other plugin settings."}
	}
	setupAction := input.Install != nil || input.SignIn != nil && !signIn
	if setupAction && (authAction || settingsChange || pluginID == LocalPolicyPluginID || input.Install != nil && input.SignIn != nil) {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "Install or cancel without changing other plugin settings."}
	}
	if authAction && (settingsChange || pluginID == LocalPolicyPluginID || input.AuthorizeConnector != "" && input.DisconnectConnector != "") {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "Connect or disconnect one connector without changing settings."}
	}
	if pluginID == LocalPolicyPluginID {
		if input.AllowUnverified == nil || grantChange || input.Uninstall || input.Fingerprint != "" {
			return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "Local plugin policy only accepts allow_unverified."}
		}
		if err := ctx.Err(); err != nil {
			return wire.PluginDiagnostic{}, err
		}
		wasAllowed := state.AllowUnverified
		state.AllowUnverified = *input.AllowUnverified
		if err := m.writeStore(state); err != nil {
			return wire.PluginDiagnostic{}, &PluginError{Code: CodeProbeFailed, Message: "Could not save local plugin policy on this Computer."}
		}
		if wasAllowed != state.AllowUnverified {
			m.policySeq++
			m.probes = newProbeCache()
			next := maps.Clone(m.active)
			m.publish(next, state.AllowUnverified)
			m.lastScan = time.Time{}
		}
		allowVal := state.AllowUnverified
		return wire.PluginDiagnostic{
			ID:                LocalPolicyPluginID,
			Name:              "Local plugin execution",
			Source:            "local",
			Enabled:           allowVal,
			Installed:         true,
			Status:            "ready",
			AllowUnverified:   &allowVal,
			AllowedEnv:        []wire.PluginEnvKeySpec{},
			ConfiguredEnvKeys: []string{},
			Models:            []wire.RuntimeModel{},
		}, nil
	}

	target, err := m.lookupSpecForConfigure(pluginID)
	if err != nil {
		return wire.PluginDiagnostic{}, err
	}
	active, present := m.active[pluginID]
	if present && (target == nil || active.spec.fingerprint != target.fingerprint) {
		m.revokePlugin(pluginID, state.AllowUnverified)
	}
	if err := ctx.Err(); err != nil {
		return wire.PluginDiagnostic{}, err
	}
	if target == nil {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeNotFound, Message: fmt.Sprintf("local plugin %q is not registered on this Computer.", pluginID)}
	}

	if target.unverified && !input.Uninstall {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: unverifiablePackageMessage}
	}
	if !target.supportsHost() && !input.Uninstall {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: unsupportedPlatform}
	}
	if !present && !input.Uninstall && len(m.active) >= maxInstalledPlugins {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "Local plugin inventory is full. Uninstall a plugin first."}
	}
	refreshOnly := !settingsChange && !authAction && !setupAction
	if (!refreshOnly || input.Fingerprint != "") && input.Fingerprint != target.fingerprint {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: changedPackageMessage}
	}
	if input.AllowUnverified != nil {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "Change computer policy separately."}
	}
	if setupAction {
		if m.active[pluginID].spec.fingerprint != target.fingerprint {
			return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: changedPackageMessage}
		}
		if input.Install == nil {
			m.cancelSignIn(pluginID)
		} else if err := m.install(*target, *input.Install, state.AllowUnverified); err != nil {
			return wire.PluginDiagnostic{}, err
		}
		m.mutationSeq++
		m.publishAttempt(pluginID)
		return m.ownerDiagnostic(m.active[pluginID]), nil
	}
	// Retry only for a reviewed, current package. An empty discovery request
	// must not reopen a dismissed credential prompt.
	if retryVault && (state.Plugins[pluginID].locked != nil || len(input.EnvEntries) > 0) {
		state, err = m.retryVault()
		if err != nil {
			return wire.PluginDiagnostic{}, err
		}
	}
	if authAction {
		entry := state.Plugins[pluginID]
		if !present || active.spec.fingerprint != target.fingerprint || entry.Fingerprint != target.fingerprint || !entry.enabled() {
			return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "Enable the current plugin version before signing in."}
		}
		if input.DisconnectConnector == "" {
			return m.authorizeConnector(active, input.AuthorizeConnector, state.AllowUnverified)
		}
		id := input.DisconnectConnector
		key := connectorKey{pluginID, id}
		if _, exists := entry.OAuth[id]; !exists && (m.authorizations[key] == nil || !m.authorizations[key].http) {
			return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "No local OAuth grant for this connector."}
		}
		delete(entry.OAuth, id)
		delete(entry.AccessIssues, id)
		if err := m.writeStore(state); err != nil {
			return wire.PluginDiagnostic{}, err
		}
		if job := m.authorizations[key]; job != nil {
			job.cancel()
			delete(m.authorizations, key)
		}
		m.invalidateConnectorProbes(pluginID)
		m.updateConnector(key, nil, state.AllowUnverified, func(c *resolvedConnector) {
			c.oauth = oauthGrant{}
			c.challenge = oauthChallenge{}
			c.diagnostic.Message = ""
			c.denied = nil
			c.requireLogin()
			c.diagnostic.HasSavedGrant = new(false)
			c.diagnostic.Authorization = "required"
			c.diagnostic.AuthorizationAttempt = ""
		})
		return m.ownerDiagnostic(m.active[pluginID]), nil
	}
	if input.Uninstall {
		if grantChange {
			return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "Uninstall cannot be combined with credential or enable updates."}
		}
		return m.uninstallLocked(ctx, *target, state)
	}

	stored := state.Plugins[pluginID]
	if stored.locked != nil && !refreshOnly {
		disableOnly := stored.Fingerprint == target.fingerprint && input.Enabled != nil && !*input.Enabled && len(input.EnvEntries)+len(input.ClearEnvKeys) == 0
		if !disableOnly {
			return wire.PluginDiagnostic{}, lockedCredentialsError()
		}
	}
	candidate, err := input.candidate(*target, stored)
	if err != nil {
		return wire.PluginDiagnostic{}, err
	}
	enabled := candidate.enabled()
	if signIn {
		if !enabled || input.Enabled == nil || len(input.ClearEnvKeys) != 0 {
			return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: "Sign in to a plugin while enabling it, without removing settings."}
		}
		return m.signIn(*target, candidate, input, state.AllowUnverified)
	}
	if refresh && enabled && !authAction && m.refreshExpired(ctx, state, *target) {
		return m.configureLocked(ctx, input, false)
	}
	baseEnv := m.baseEnvironment()
	// Health publications and changes to other plugins must not cancel a
	// save. Check this grant before each launch, then merge into the latest store.
	start := m.mutationSeq
	policySeq := m.policySeq
	before := m.active[pluginID]
	unchanged := func() bool {
		now := m.active[pluginID]
		if policySeq != m.policySeq {
			return false
		}
		// A scan can discover this package during its first enable, without granting it.
		if before.grant == 0 && now.grant != 0 {
			return stored.Fingerprint == "" && !now.diagnostic.Enabled && now.spec.fingerprint == target.fingerprint
		}
		return before.grant == now.grant && before.localGrant == now.localGrant
	}
	probes := newProbeCache()
	probes.current = func() bool {
		m.writeMu.Lock()
		defer m.writeMu.Unlock()
		return unchanged()
	}
	m.writeMu.Unlock()
	resolved := m.evaluatePlugin(ctx, *target, candidate, state.AllowUnverified, baseEnv, probes)
	m.writeMu.Lock()
	if start != m.mutationSeq {
		latest, err := m.loadGrants()
		if err != nil {
			return wire.PluginDiagnostic{}, err
		}
		if !unchanged() || latest.AllowUnverified != state.AllowUnverified || !reflect.DeepEqual(latest.Plugins[pluginID], stored) || !target.matchesFingerprint() {
			return wire.PluginDiagnostic{}, &PluginError{Code: CodeProbeFailed, Message: "Plugin settings changed during verification. Refresh and retry.", Retryable: true}
		}
		state = latest
	}
	// A runtime-only grant is useful only after a successful probe. A
	// composite package can still supply tools or Skills independently.
	if !refreshOnly && enabled && target.Command != "" && len(target.Connectors) == 0 && len(target.Skills) == 0 && len(target.Channels) == 0 {
		if resolved.diagnostic.Status == "authentication_required" {
			return wire.PluginDiagnostic{}, &PluginError{
				Code:    CodeAuthFailed,
				Message: fmt.Sprintf("%s requires sign-in or valid credentials.", target.Name),
			}
		}
		if resolved.diagnostic.Status != "ready" {
			msg := fmt.Sprintf("%s could not be verified on this Computer.", target.Name)
			if resolved.diagnostic.Error != nil && resolved.diagnostic.Error.Message != "" {
				msg = resolved.diagnostic.Error.Message
			}
			return wire.PluginDiagnostic{}, &PluginError{Code: CodeProbeFailed, Message: msg, Retryable: true}
		}
	}

	if ctx.Err() != nil {
		return wire.PluginDiagnostic{}, ctx.Err()
	}
	if !refreshOnly {
		state.Plugins[pluginID] = candidate
		if err := m.writeStore(state); err != nil {
			var diagnostic *PluginError
			if errors.As(err, &diagnostic) {
				return wire.PluginDiagnostic{}, diagnostic
			}
			return wire.PluginDiagnostic{}, &PluginError{Code: CodeProbeFailed, Message: "Could not save local plugin configuration on this Computer."}
		}
	}
	next := maps.Clone(m.active)
	next[pluginID] = resolved
	m.probes.forget(pluginID)
	maps.Copy(m.probes.runtimes, probes.runtimes)
	maps.Copy(m.probes.connectors, probes.connectors)
	m.publish(next, state.AllowUnverified)
	return m.ownerDiagnostic(next[pluginID]), nil
}

func (m *Manager) uninstallLocked(ctx context.Context, target Spec, state storedState) (wire.PluginDiagnostic, error) {
	pluginID := target.ID
	if err := ctx.Err(); err != nil {
		return wire.PluginDiagnostic{}, err
	}
	// A removed plugin can no longer run, not even to sign out.
	m.signOutAll(ctx, pluginID)
	delete(state.Plugins, pluginID)
	if err := m.writeStore(state); err != nil {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeProbeFailed, Message: "Could not update local plugin store on this Computer."}
	}
	m.revokePlugin(pluginID, state.AllowUnverified)
	for _, stage := range m.installStages(pluginID) {
		_ = os.RemoveAll(stage)
	}
	if m.hasChannelProcess(pluginID) {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeProbeFailed, Message: "Channel shutdown is pending. Retry uninstall.", Retryable: true}
	}
	if err := os.RemoveAll(filepath.Join(m.stateDir, "channel-sessions", pluginID)); err != nil {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeProbeFailed, Message: "Local channel data could not be removed. Retry uninstall.", Retryable: true}
	}
	var removeErr error
	if target.unverified {
		// The diagnostic has no trusted connector metadata. Keep the entire
		// directory outside discovery without walking its contents or links.
		var recovery string
		recovery, removeErr = os.MkdirTemp(m.pluginsDir, ".removed-"+pluginID+"-*")
		if removeErr == nil {
			removeErr = os.Rename(target.sourcePath, filepath.Join(recovery, "package"))
			if removeErr != nil {
				_ = os.Remove(recovery)
			}
		}
	} else if target.sourcePath != "" {
		removeErr = os.RemoveAll(target.sourcePath)
	}
	remaining, err := m.lookupSpecForConfigure(pluginID)
	if removeErr != nil || err != nil || remaining != nil {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeProbeFailed, Message: "Plugin files remain on this Computer. Retry uninstall.", Retryable: true}
	}
	uninstalled := true
	return wire.PluginDiagnostic{
		ID:                target.ID,
		Fingerprint:       target.fingerprint,
		Name:              target.Name,
		PluginVersion:     target.PluginVersion,
		IconSvg:           target.IconSVG,
		Description:       target.Description,
		Source:            "local",
		Enabled:           false,
		Installed:         false,
		Uninstalled:       &uninstalled,
		Status:            "not_installed",
		AllowedEnv:        []wire.PluginEnvKeySpec{},
		ConfiguredEnvKeys: []string{},
		Models:            []wire.RuntimeModel{},
	}, nil
}

func clipString(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return strings.TrimSpace(s[:limit])
}

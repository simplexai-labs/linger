package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	localworkspace "github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/workspace"
)

// StepcodeProbe is the result of one SDK handshake and model-catalog read. It
// never copies credentials or settings into a user's Stepcode configuration.
type StepcodeProbe struct {
	Version                string
	AuthenticationRequired bool
	Models                 ModelList
}

type stepcodeInitializePayload struct {
	RuntimeVersion   string   `json:"runtimeVersion"`
	SelectedProtocol int      `json:"selectedProtocol"`
	Capabilities     []string `json:"capabilities"`
	Limits           struct {
		MaxFrameBytes        int `json:"maxFrameBytes"`
		MaxConcurrentQueries int `json:"maxConcurrentQueries"`
	} `json:"limits"`
}

type stepcodeQueryResponse struct {
	QueryID   string `json:"queryId"`
	SessionID string `json:"sessionId"`
}

type stepcodeProviderAuth struct {
	Configured bool   `json:"configured"`
	Source     string `json:"source,omitempty"`
	Label      string `json:"label,omitempty"`
}

// ProbeStepcode starts one private, non-model SDK process and negotiates v1.
// The model catalog comes from runtime.supported_models and the authentication
// preflight comes from runtime.account_info. configured means a credential
// source exists, not that its token is live; model requests recheck it.
func ProbeStepcode(ctx context.Context, inv Invocation, tempBase string) (StepcodeProbe, error) {
	if err := ctx.Err(); err != nil {
		return StepcodeProbe{}, err
	}
	versionInv := inv
	if len(versionInv.Leading) == 0 {
		return StepcodeProbe{}, errors.New("Stepcode SDK bundle path is missing")
	}
	version, err := probeStepcodeFixtureVersion(ctx, versionInv)
	if err != nil {
		return StepcodeProbe{}, fmt.Errorf("Stepcode version probe failed: %w", err)
	}
	probe := StepcodeProbe{Version: version}
	if err := stepcodeInstallationError(inv.Program, stepcodeInvocationBundle(inv)); err != nil {
		return StepcodeProbe{}, err
	}
	workDir, cleanup, err := localworkspace.PrivateTempRoot(tempBase, "linger-stepcode-probe-")
	if err != nil {
		return StepcodeProbe{}, fmt.Errorf("prepare Stepcode probe workspace: %w", err)
	}
	defer cleanup()
	sessionDir := filepath.Join(workDir, "sessions")
	agentDir := filepath.Join(workDir, "agent")
	for _, dir := range []string{sessionDir, agentDir} {
		if err := privatefs.EnsureDir(dir); err != nil {
			return StepcodeProbe{}, err
		}
	}
	probeInv, err := stepcodePrivateInvocation(inv, workDir, sessionDir, agentDir, "", "", "", "", nil)
	if err != nil {
		return StepcodeProbe{}, err
	}
	proc, err := startStepcodeProcess(ctx, probeInv, workDir, sessionDir)
	if err != nil {
		return StepcodeProbe{}, err
	}
	defer proc.stop()
	if _, err := stepcodeInitialize(ctx, proc.conn); err != nil {
		return StepcodeProbe{}, withStepcodeStderr(fmt.Errorf("Stepcode SDK handshake failed: %w", err), proc)
	}
	raw, err := proc.conn.call(ctx, "runtime.supported_models", map[string]any{})
	if err != nil {
		if stepcodeAuthenticationError(err) {
			probe.AuthenticationRequired = true
			return probe, nil
		}
		return StepcodeProbe{}, withStepcodeStderr(fmt.Errorf("Stepcode model discovery failed: %w", err), proc)
	}
	probe.Models, err = stepcodeCatalog(raw)
	if err != nil {
		return StepcodeProbe{}, err
	}
	authRaw, err := proc.conn.call(ctx, "runtime.account_info", map[string]any{})
	if err != nil {
		return StepcodeProbe{}, withStepcodeStderr(fmt.Errorf("Stepcode authentication probe failed: %w", err), proc)
	}
	probe.AuthenticationRequired, err = stepcodeAuthenticationRequired(authRaw, probe.Models)
	if err != nil {
		return StepcodeProbe{}, err
	}
	return probe, nil
}

// stepcodeAuthenticationRequired evaluates the SDK's structured provider auth
// snapshot. The model catalog is a local snapshot and says nothing about login.
func stepcodeAuthenticationRequired(raw json.RawMessage, models ModelList) (bool, error) {
	var providers map[string]stepcodeProviderAuth
	if err := json.Unmarshal(raw, &providers); err != nil {
		return false, fmt.Errorf("invalid Stepcode account info: %w", err)
	}
	if len(providers) == 0 {
		return false, errors.New("Stepcode account info returned no providers")
	}
	providersInCatalog := make([]string, 0, len(models.Models))
	for _, model := range models.Models {
		provider := strings.TrimSpace(model.Provider)
		if provider == "" {
			provider, _, _ = strings.Cut(model.ID, "/")
		}
		if provider != "" && !containsStepcodeString(providersInCatalog, provider) {
			providersInCatalog = append(providersInCatalog, provider)
		}
	}
	if len(providersInCatalog) == 0 {
		// An empty catalog carries no selected provider. Step's own providers
		// are the installation's default authentication target.
		providersInCatalog = []string{"step", "step-api"}
	}
	for _, provider := range providersInCatalog {
		status, ok := providers[provider]
		if !ok {
			return true, nil
		}
		if !status.Configured {
			return true, nil
		}
	}
	return false, nil
}

func containsStepcodeString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// DiscoverStepcodeModels lists the models offered by this Stepcode profile.
func DiscoverStepcodeModels(ctx context.Context, inv Invocation, tempBase string) (ModelList, error) {
	probe, err := ProbeStepcode(ctx, inv, tempBase)
	if err != nil {
		return ModelList{}, err
	}
	if probe.AuthenticationRequired {
		return ModelList{}, errors.New("Stepcode sign-in is required to list models")
	}
	if len(probe.Models.Models) == 0 {
		return ModelList{}, errors.New("Stepcode returned no selectable models")
	}
	return probe.Models, nil
}

func stepcodeInitialize(ctx context.Context, conn *stepcodeConn) (stepcodeInitializePayload, error) {
	var out stepcodeInitializePayload
	raw, err := conn.call(ctx, "initialize", map[string]any{
		"protocolRange": map[string]any{"min": stepcodeVersion, "max": stepcodeVersion},
	})
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("invalid initialize response: %w", err)
	}
	if out.SelectedProtocol != stepcodeVersion || out.RuntimeVersion == "" {
		return out, errors.New("Stepcode did not negotiate SDK protocol v1")
	}
	required := map[string]bool{"permission-callback": false, "sessions": false}
	for _, capability := range out.Capabilities {
		if _, ok := required[capability]; ok {
			required[capability] = true
		}
	}
	if !required["permission-callback"] || !required["sessions"] {
		return out, errors.New("Stepcode lacks permission-callback or sessions capability")
	}
	if out.Limits.MaxConcurrentQueries != 1 || out.Limits.MaxFrameBytes <= 0 || out.Limits.MaxFrameBytes > stepcodeMaxFrame {
		return out, errors.New("Stepcode advertised incompatible SDK limits")
	}
	return out, nil
}

func stepcodeCatalog(raw json.RawMessage) (ModelList, error) {
	var models []struct {
		ID          string `json:"id"`
		Provider    string `json:"provider"`
		Model       string `json:"model"`
		DisplayName string `json:"displayName"`
	}
	if err := json.Unmarshal(raw, &models); err != nil {
		return ModelList{}, fmt.Errorf("invalid Stepcode model catalog: %w", err)
	}
	var catalog catalogModels
	for _, model := range models {
		id := strings.TrimSpace(model.ID)
		if id == "" {
			id = strings.TrimSpace(model.Model)
		}
		if id == "" {
			continue
		}
		provider := strings.TrimSpace(model.Provider)
		if provider == "" {
			provider, _, _ = strings.Cut(id, "/")
		}
		label := strings.TrimSpace(model.DisplayName)
		if label == "" {
			label = id
		}
		catalog.add(ModelOption{ID: id, Label: label, Provider: provider, Default: len(catalog.models) == 0})
	}
	return catalog.list(), nil
}

func stepcodePrivateInvocation(inv Invocation, dir, sessionDir, agentDir, resumeID, model, effort, systemPrompt string, mcpConfig json.RawMessage) (Invocation, error) {
	args, err := StepcodeStartArgs(dir, sessionDir, resumeID, model, effort)
	if err != nil {
		return Invocation{}, err
	}
	out := inv
	out.Leading = append([]string(nil), inv.Leading...)
	out.Leading = append(out.Leading, args...)
	env := stepcodeEnvironmentMap(inv)
	for key, value := range StepcodeEnvironment(env) {
		env[key] = value
	}
	env["STEP_CODING_AGENT_DIR"] = agentDir
	env["STEP_CODING_AGENT_SESSION_DIR"] = sessionDir
	privateRoot := filepath.Dir(agentDir)
	env["STEPCODE_STORAGE_ROOT_DIR"] = privateRoot
	env["STEPCODE_AUTH_PATH"] = filepath.Join(agentDir, "auth.json")
	env["STEPCODE_LOGIN_STATE_PATH"] = filepath.Join(agentDir, "step-login.json")
	if err := stepcodeInheritAuthFiles(env, agentDir); err != nil {
		return Invocation{}, err
	}
	if err := privatefs.WriteFile(filepath.Join(agentDir, "APPEND_SYSTEM.md"), []byte(systemPrompt), false); err != nil {
		return Invocation{}, fmt.Errorf("write Stepcode system prompt: %w", err)
	}
	if err := stepcodeProjectMCP(privateRoot, mcpConfig); err != nil {
		return Invocation{}, err
	}
	out = out.WithEnvironment(env)
	out.Env = stepcodeEnvironment(out.Env, "ELECTRON_RUN_AS_NODE", "1")
	return out, nil
}

func stepcodeInvocationBundle(inv Invocation) string {
	if len(inv.Leading) > 0 {
		return inv.Leading[0]
	}
	return StepcodeBundlePath(inv.Program)
}

func probeStepcodeFixtureVersion(ctx context.Context, inv Invocation) (string, error) {
	return ProbeVersion(ctx, inv)
}

func stepcodeAuthenticationError(err error) bool {
	var protocolErr *stepcodeError
	return errors.As(err, &protocolErr) && (protocolErr.Code == "AUTHENTICATION_REQUIRED" || strings.EqualFold(protocolErr.Message, "authentication required"))
}

func withStepcodeStderr(err error, proc *stepcodeProcess) error {
	if tail := sanitizeDiagnostic(proc.stderrTail()); tail != "" {
		return fmt.Errorf("%w; stepcode stderr: %s", err, tail)
	}
	return err
}

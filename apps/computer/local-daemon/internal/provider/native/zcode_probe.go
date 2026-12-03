package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	localworkspace "github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/workspace"
)

// ZCodeProbe is the result of one app-server handshake and empty session. It
// never copies credentials between ZCode data roots.
type ZCodeProbe struct {
	Version                string
	AuthenticationRequired bool
	Models                 ModelList
}

// ProbeZCode verifies the installed CLI and reads its model catalog without
// submitting a prompt. The app-server keeps its session database and provider
// configuration inside a private temporary data root.
func ProbeZCode(ctx context.Context, inv Invocation, tempBase string) (ZCodeProbe, error) {
	if err := ctx.Err(); err != nil {
		return ZCodeProbe{}, err
	}
	if err := zcodeInstallationError(inv); err != nil {
		return ZCodeProbe{}, err
	}
	if runtime.GOOS == "windows" && strings.HasSuffix(strings.ToLower(inv.Program), `.test.exe`) {
		dir := filepath.Dir(inv.Program)
		inv.Program = filepath.Base(inv.Program)
		inv.Leading = []string{filepath.Join(dir, "zcode.cjs"), "app-server", "--stdio", "--surface", "terminal"}
		inv.Env = zcodeEnvEntries(inv.Env, "PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	version, err := probeZCodeVersion(ctx, inv)
	if err != nil {
		return ZCodeProbe{}, err
	}
	probe := ZCodeProbe{Version: version}
	workDir, cleanup, err := localworkspace.PrivateTempRoot(tempBase, "linger-zcode-probe-")
	if err != nil {
		return ZCodeProbe{}, fmt.Errorf("prepare ZCode probe workspace: %w", err)
	}
	defer cleanup()
	probeInv, err := zcodeProbeInvocation(inv, workDir)
	if err != nil {
		return ZCodeProbe{}, err
	}
	proc, err := startZCodeProcess(ctx, probeInv, workDir)
	if err != nil {
		return ZCodeProbe{}, err
	}
	defer proc.stop()
	proc.conn.handle = func(frame zcodeFrame) error {
		if len(frame.ID) > 0 && frame.Method == "session/requestRuntimePreferences" {
			return proc.conn.respond(frame.ID, zcodeRuntimePreferences())
		}
		if len(frame.ID) > 0 {
			return proc.conn.respondError(frame.ID, -32601, "method not supported by Linger ZCode probe")
		}
		return nil
	}
	snapshot, err := zcodeOpenSession(ctx, proc, zcodeWorkspace{WorkspacePath: workDir, WorkspaceKey: "linger-probe"}, nil, nil, "", "")
	if err != nil {
		if zcodeAuthenticationError(err) {
			probe.AuthenticationRequired = true
			return probe, nil
		}
		return ZCodeProbe{}, withZCodeStderr(fmt.Errorf("ZCode app-server handshake failed: %w", err), proc)
	}
	probe.Models = zcodeCatalog(snapshot)
	if configPath := strings.TrimSpace(zcodeInvocationEnvironment(probeInv)["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"]); configPath != "" {
		probe.Models = zcodeCatalogWithProviderConfig(snapshot, configPath)
	}
	return probe, nil
}

// DiscoverZCodeModels lists models offered by the invocation's ZCode profile.
func DiscoverZCodeModels(ctx context.Context, inv Invocation, tempBase string) (ModelList, error) {
	probe, err := ProbeZCode(ctx, inv, tempBase)
	if err != nil {
		return ModelList{}, err
	}
	if probe.AuthenticationRequired {
		return ModelList{}, errors.New("ZCode sign-in is required to list models")
	}
	if len(probe.Models.Models) == 0 {
		return ModelList{}, errors.New("ZCode returned no selectable models")
	}
	return probe.Models, nil
}

func probeZCodeVersion(ctx context.Context, inv Invocation) (string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := ownedCommand(probeCtx, ZCodeVersionInvocation(inv))
	cmd.WaitDelay = versionProbePipeBudget
	output, err := runOutput(probeCtx, cmd)
	version, recognized := versionLine(string(output))
	if err != nil {
		return "", fmt.Errorf("ZCode version probe failed: %w", ExplainExecError(err))
	}
	if version == "" || !recognized {
		return "", errors.New("ZCode version probe returned no recognizable version")
	}
	return version, nil
}

func zcodeProbeInvocation(inv Invocation, workDir string) (Invocation, error) {
	env := zcodeInvocationEnvironment(inv)
	dataRoot := filepath.Join(workDir, "data")
	storageDir := filepath.Join(dataRoot, ".zcode")
	if err := zcodeEnsurePrivateDir(storageDir); err != nil {
		return Invocation{}, fmt.Errorf("protect ZCode probe storage: %w", err)
	}
	env["ZCODE_DATA_BASE_DIR"] = dataRoot
	env["ZCODE_STORAGE_DIR"] = storageDir
	env["ZCODE_SESSION_DB_PATH"] = filepath.Join(storageDir, "cli", "db", "db.sqlite")
	personal := strings.TrimSpace(env["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"])
	if personal != "" {
		privatePersonal := filepath.Join(workDir, "provider_config.json")
		if _, err := zcodeSyncProviderConfig(personal, privatePersonal); err != nil {
			return Invocation{}, err
		}
		env["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"] = privatePersonal
	}
	credentialsDir := filepath.Join(storageDir, "v2")
	if err := zcodeSyncCredentials(env, credentialsDir); err != nil {
		return Invocation{}, err
	}
	env["ZCODE_CREDENTIALS_FILE"] = filepath.Join(credentialsDir, "credentials.json")
	out := inv.WithEnvironment(env)
	out.Leading = append([]string(nil), inv.Leading...)
	return out, nil
}

func zcodeOpenSession(ctx context.Context, proc *zcodeProcess, workspace zcodeWorkspace, model *zcodeModelSelection, mcpServers []zcodeMCPServer, mode, effort string) (*zcodeSnapshot, error) {
	if err := workspace.validate(); err != nil {
		return nil, err
	}
	connectionID := "linger-" + piRandomHex(12)
	if _, err := proc.conn.call(ctx, "v4/connection/flow", map[string]any{"connectionId": connectionID, "state": "drained"}); err != nil {
		return nil, err
	}
	clientID := "linger-" + piRandomHex(8)
	commandID := "linger-create-" + piRandomHex(12)
	config := zcodeSessionConfig{FollowupMode: "guide", Mode: "build"}
	if mode != "" {
		config.Mode = mode
	}
	if effort != "" {
		config.Thought = effort
	}
	if model != nil {
		config.Provider, config.Model = model.ProviderID, model.ModelID
	}
	payload := zcodeCreatePayload{WorkspaceID: workspace.WorkspaceKey, Cwd: workspace.WorkspacePath, PermissionScope: "session", Config: config, MCPServers: mcpServers}
	raw, err := proc.conn.call(ctx, "v4/command", zcodeCommandEnvelope{
		Workspace: workspace, CommandID: commandID, ClientID: clientID, SessionID: nil,
		Type: "createSession", Payload: payload, IssuedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		return nil, err
	}
	response, err := zcodeDecodeCommandResponse(raw)
	if err != nil {
		return nil, err
	}
	result, err := response.result(commandID, nil)
	if err != nil {
		return nil, err
	}
	if result.Status != "accepted" || result.Result == nil || result.Result.SessionID == "" {
		return nil, &zcodeCommandFailure{Result: result}
	}
	raw, err = proc.conn.call(ctx, "session/read", map[string]any{"sessionId": result.Result.SessionID})
	if err != nil {
		return nil, err
	}
	var snapshot zcodeSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return nil, fmt.Errorf("invalid ZCode session snapshot: %w", err)
	}
	if snapshot.Session.SessionID == "" {
		return nil, errors.New("ZCode session/read returned no session id")
	}
	return &snapshot, nil
}

type zcodeCommandFailure struct{ Result zcodeCommandResult }

func (e *zcodeCommandFailure) Error() string {
	if e == nil || e.Result.Message == "" {
		return "ZCode command failed"
	}
	if e.Result.ReasonCode != "" {
		return e.Result.ReasonCode + ": " + e.Result.Message
	}
	return e.Result.Message
}

func zcodeDecodeCommandResponse(raw json.RawMessage) (zcodeCommandResponse, error) {
	var envelope struct {
		Results json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return zcodeCommandResponse{}, fmt.Errorf("invalid ZCode command response: %w", err)
	}
	if len(envelope.Results) == 0 {
		var direct zcodeCommandResult
		if err := json.Unmarshal(raw, &direct); err != nil {
			return zcodeCommandResponse{}, fmt.Errorf("invalid direct ZCode command result: %w", err)
		}
		return zcodeCommandResponse{Direct: &direct}, nil
	}
	var response zcodeCommandResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		return zcodeCommandResponse{}, fmt.Errorf("invalid ZCode command response: %w", err)
	}
	return response, nil
}

func zcodeCatalog(snapshot *zcodeSnapshot) ModelList {
	if snapshot == nil {
		return ModelList{}
	}
	var catalog catalogModels
	current := ""
	if snapshot.Settings.Model.Current != nil {
		current = zcodeModelID(*snapshot.Settings.Model.Current)
	}
	for _, model := range snapshot.Settings.Model.Available {
		id := zcodeModelID(model.Ref)
		if id == "" {
			continue
		}
		option := ModelOption{ID: id, Label: model.Label, Provider: model.Ref.ProviderID, Default: id == current, ContextWindow: model.ContextWindow, Resolved: model.Ref.ModelID}
		if option.Label == "" {
			option.Label = model.Ref.ModelID
		}
		if model.Reasoning != nil {
			var efforts effortCatalog
			for _, level := range model.Reasoning.Levels {
				efforts.add(level.Value, level.Description)
			}
			option.Effort = efforts.support(model.Reasoning.DefaultLevel)
		}
		catalog.add(option)
	}
	return catalog.list()
}

func zcodeModelID(selection zcodeModelSelection) string {
	provider, model := strings.TrimSpace(selection.ProviderID), strings.TrimSpace(selection.ModelID)
	if provider == "" || model == "" {
		return ""
	}
	return provider + "/" + model
}

func zcodeAuthenticationError(err error) bool {
	var rpc *zcodeRPCError
	if errors.As(err, &rpc) {
		switch rpc.Code {
		case -32000, -32001, -32020, -32031:
			return true
		}
		code := strings.ToLower(rpc.reasonCode())
		if strings.Contains(code, "authentication") || strings.Contains(code, "unauthorized") || strings.Contains(code, "not_authenticated") {
			return true
		}
	}
	var failure *zcodeCommandFailure
	if errors.As(err, &failure) {
		code := strings.ToLower(failure.Result.ReasonCode)
		return strings.Contains(code, "authentication") || strings.Contains(code, "unauthorized") || strings.Contains(code, "not_authenticated")
	}
	return false
}

func withZCodeStderr(err error, proc *zcodeProcess) error {
	if tail := sanitizeDiagnostic(proc.stderrTail()); tail != "" {
		return fmt.Errorf("%w; zcode stderr: %s", err, tail)
	}
	return err
}

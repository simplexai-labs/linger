package native

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

var errZCodeSystemPromptFallback = errors.New("ZCode createSession has no systemPrompt field; instructions were prepended to the first user input")

type zcodeRuntime struct{ profile Profile }

func newZCodeRuntime(profile Profile) Runtime {
	if profile.Logger == nil {
		profile.Logger = slog.Default()
	}
	return &zcodeRuntime{profile: profile}
}

// ZCodeRuntime returns the native ZCode V4 NDJSON adapter.
func ZCodeRuntime(profile Profile) Runtime { return newZCodeRuntime(profile) }

type zcodeStartError struct {
	Code string
	Err  error
}

func (e *zcodeStartError) Error() string {
	if e == nil || e.Err == nil {
		return "ZCode start failed"
	}
	return "ZCode " + e.Code + ": " + e.Err.Error()
}

func (e *zcodeStartError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *zcodeStartError) StartFailureCode() string {
	if e == nil {
		return ""
	}
	return e.Code
}

func (r *zcodeRuntime) Start(ctx context.Context, prompt string, spec RunSpec) (*Run, error) {
	if spec.PrepareOnly {
		return nil, ErrProviderPrepareNotEligible
	}
	if spec.AssignSessionID != "" {
		return nil, errors.New("ZCode names its own sessions")
	}
	if len(spec.ComputerArgs) > 0 || len(spec.AgentArgs) > 0 {
		return nil, errors.New("ZCode accepts no custom launch arguments")
	}
	if spec.Dir == "" || !filepath.IsAbs(spec.Dir) {
		return nil, errors.New("ZCode requires an absolute working directory")
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, errors.New("ZCode requires a non-empty prompt")
	}
	if spec.RuntimeHome != "" && !filepath.IsAbs(spec.RuntimeHome) {
		return nil, errors.New("ZCode Runtime home must be absolute")
	}
	env := environmentMap(r.profile.Env)
	inv := ZCodeInvocation(r.profile.Program, env)
	if spec.RuntimeHome == "" {
		return nil, errors.New("ZCode requires an isolated Runtime home")
	}
	inv, err := zcodePrivateInvocation(inv, spec.RuntimeHome)
	if err != nil {
		return nil, err
	}
	proc, err := startZCodeProcess(ctx, inv, spec.Dir)
	if err != nil {
		return nil, err
	}
	proc.logRuntimeLaunch(r.profile.Logger)
	runCtx, cancel := budgetContext(ctx, spec.Budget)
	turn := &zcodeTurn{
		profile: r.profile, spec: spec, proc: proc, runCtx: runCtx, cancel: cancel,
		providerConfigPath: strings.TrimSpace(zcodeInvocationEnvironment(inv)["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"]),
		turnID:             "zcode-turn-" + piRandomHex(12), clientID: "linger-" + piRandomHex(8),
		events: make(chan Event, 256), outcome: make(chan Outcome, 1), done: make(chan struct{}),
		wake: make(chan struct{}, 1), requests: newModelRequestClock(GranularityDelta),
		rows: map[int64]zcodeRow{}, emittedText: map[string]int64{}, emittedReasoning: map[string]int64{}, messageRoles: map[string]string{},
		emittedTools: map[string]zcodeToolProjection{}, tools: map[string]BackgroundTool{},
		usage: map[string]TokenCount{}, lastUsage: map[string]TokenCount{},
	}
	proc.conn.setHandle(turn.handle)
	if err := turn.open(prompt); err != nil {
		proc.stop()
		cancel()
		startErr := withZCodeStderr(err, proc)
		if zcodeAuthenticationError(startErr) {
			return nil, &zcodeStartError{Code: "authentication_required", Err: startErr}
		}
		if spec.ResumeID != "" && zcodeSessionNotFound(startErr) {
			return nil, &zcodeStartError{Code: "session_not_found", Err: errors.Join(ErrSessionNotFound, startErr)}
		}
		return nil, startErr
	}
	spec.Readiness.spawned()
	spec.Readiness.session(spec.ResumeID != "")
	turn.emitStarted()
	go turn.drive()
	return &Run{Events: turn.events, Outcome: turn.outcome, Steer: turn.steer}, nil
}

// zcodeEnsurePrivateDir creates the directory on every platform before applying
// the platform privacy check. The Unix protectPrivateDir is validation-only.
func zcodeEnsurePrivateDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return err
	}
	return protectPrivateDir(path)
}

func zcodePrivateInvocation(inv Invocation, privateRoot string) (Invocation, error) {
	if err := zcodeEnsurePrivateDir(privateRoot); err != nil {
		return Invocation{}, fmt.Errorf("protect ZCode Runtime home: %w", err)
	}
	env := zcodeInvocationEnvironment(inv)
	dataRoot := filepath.Join(privateRoot, "data")
	storageDir := filepath.Join(dataRoot, ".zcode")
	if err := zcodeEnsurePrivateDir(storageDir); err != nil {
		return Invocation{}, fmt.Errorf("protect ZCode storage: %w", err)
	}
	env["ZCODE_DATA_BASE_DIR"] = dataRoot
	env["ZCODE_STORAGE_DIR"] = storageDir
	env["ZCODE_SESSION_DB_PATH"] = filepath.Join(storageDir, "cli", "db", "db.sqlite")
	// ZCode resolves ~/.zcode/cli/config.json from the OS home. Keep user
	// hooks, plugins, and settings out of the managed Runtime home.
	env["HOME"] = privateRoot
	env["USERPROFILE"] = privateRoot
	personal := strings.TrimSpace(env["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"])
	if personal != "" {
		copyPath := filepath.Join(privateRoot, "provider_config.json")
		copied, err := zcodeSyncProviderConfig(personal, copyPath)
		if err != nil {
			return Invocation{}, err
		}
		if !copied {
			if _, err := privatefs.ReadFile(copyPath, 4<<20); err != nil {
				return Invocation{}, fmt.Errorf("ZCode personal provider configuration is unavailable in the isolated Runtime home: %w", err)
			}
		}
		env["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"] = copyPath
	}
	credentialsDir := filepath.Join(storageDir, "v2")
	credentialsPath := filepath.Join(credentialsDir, "credentials.json")
	if err := zcodeSyncCredentials(env, credentialsDir); err != nil {
		return Invocation{}, err
	}
	// The SDK resolves credentials relative to ZCODE_DATA_BASE_DIR by default.
	// Pin the isolated path so no launch can fall back to another user's HOME.
	env["ZCODE_CREDENTIALS_FILE"] = credentialsPath
	out := inv.WithEnvironment(env)
	out.Leading = append([]string(nil), inv.Leading...)
	return out, nil
}

// zcodeSyncProviderConfig refreshes the isolated provider copy only when the
// source changed. A missing source leaves the runtime-owned copy untouched so
// ZCode can persist sign-in and refreshes inside its Runtime home.
func zcodeSyncProviderConfig(source, destination string) (bool, error) {
	content, err := readNativeMetadataFile(source, "ZCode personal provider configuration", 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read ZCode personal provider configuration: %w", err)
	}
	digest := sha256.Sum256(content)
	if existing, readErr := privatefs.ReadFile(destination, 4<<20); readErr == nil {
		existingDigest := sha256.Sum256(existing)
		if digest == existingDigest {
			return false, nil
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return false, fmt.Errorf("read isolated ZCode provider configuration: %w", readErr)
	}
	if err := privatefs.WriteFile(destination, content, false); err != nil {
		return false, fmt.Errorf("prepare isolated ZCode provider configuration: %w", err)
	}
	return true, nil
}

// zcodeSyncCredentials copies only the invoking OS user's default credential
// store. ZCODE_DATA_BASE_DIR is deliberately not accepted as a source: it may
// point at another account. The destination path is always privateRoot-owned.
func zcodeSyncCredentials(env map[string]string, destinationDir string) error {
	if err := zcodeEnsurePrivateDir(destinationDir); err != nil {
		return fmt.Errorf("protect ZCode credential storage: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return errors.New("ZCode credential inheritance requires the current user's home")
	}
	sourceDir := filepath.Join(home, ".zcode", "v2")
	for _, name := range []string{"credentials.json", "credential-source"} {
		source := filepath.Join(sourceDir, name)
		destination := filepath.Join(destinationDir, name)
		copied, err := zcodeSyncProviderConfig(source, destination)
		if err != nil {
			return err
		}
		if name == "credentials.json" && copied {
			// The source pin is meaningful only beside the credential record.
			if _, err := zcodeSyncProviderConfig(filepath.Join(sourceDir, "credential-source"), filepath.Join(destinationDir, "credential-source")); err != nil {
				return err
			}
		}
	}
	return nil
}

type zcodeTurn struct {
	profile            Profile
	spec               RunSpec
	proc               *zcodeProcess
	runCtx             context.Context
	cancel             context.CancelFunc
	providerConfigPath string
	turnID             string
	clientID           string

	events  chan Event
	outcome chan Outcome
	done    chan struct{}
	wake    chan struct{}

	mu               sync.Mutex
	emitMu           sync.RWMutex
	eventsClosed     bool
	sessionID        string
	workspace        zcodeWorkspace
	rows             map[int64]zcodeRow
	emittedText      map[string]int64
	emittedReasoning map[string]int64
	emittedTools     map[string]zcodeToolProjection
	currentTurnID    string
	revision         uint64
	projectionReady  bool
	skipRowsThrough  int64
	messageRoles     map[string]string

	output              strings.Builder
	textID              string
	requests            *modelRequestClock
	tools               map[string]BackgroundTool
	usage               map[string]TokenCount
	lastUsage           map[string]TokenCount
	compactions         int64
	startedEmitted      bool
	terminal            bool
	terminalStatus      string
	terminalError       string
	permissionDenied    bool
	pendingPermissions  int
	permissionResultsMu sync.Mutex
	permissionResults   map[string]zcodePermissionResult
	permissionFlights   map[string]*zcodePermissionFlight
	sawActivity         bool
	steerMu             sync.Mutex
}

func (t *zcodeTurn) open(prompt string) error {
	workspace := zcodeWorkspace{WorkspacePath: t.spec.Dir, WorkspaceKey: t.spec.Dir}
	if err := workspace.validate(); err != nil {
		return err
	}
	connectionID := "linger-" + piRandomHex(12)
	if _, err := t.proc.conn.call(t.runCtx, "v4/connection/flow", map[string]any{"connectionId": connectionID, "state": "drained"}); err != nil {
		return err
	}
	t.mu.Lock()
	t.workspace = workspace
	t.mu.Unlock()
	servers, err := zcodeMCPServers(t.spec.MCPServers)
	if err != nil {
		return err
	}
	model := zcodeSelection(t.spec.Model)
	if model != nil && !validCatalogToken(model.ProviderID+"/"+model.ModelID) {
		return errors.New("ZCode model selector is invalid")
	}
	if t.spec.Effort != "" && !ValidEffortToken(t.spec.Effort) {
		return errors.New("ZCode reasoning effort is invalid")
	}
	effort := t.spec.Effort
	if effort == "" && model != nil {
		effort = zcodeDefaultReasoningLevel(t.spec.Model, t.providerConfigPath)
	}
	firstPrompt := prompt
	if t.spec.SystemPrompt != "" {
		firstPrompt = dshPromptWithInstructions(t.spec.SystemPrompt, prompt)
		t.profile.Logger.Warn(errZCodeSystemPromptFallback.Error())
	}
	config := zcodeSessionConfig{FollowupMode: "guide", Mode: "build"}
	if model == nil && t.spec.Model != "" && t.spec.Model != "default" && t.spec.Model != "zcode-default" {
		return errors.New("ZCode model selector must be provider/model")
	}
	if effort != "" {
		reasoningLevel := effort
		if model != nil {
			reasoningLevel = zcodeReasoningLevel(t.spec.Model, effort, t.providerConfigPath)
		}
		config.Thought = reasoningLevel
		if model != nil {
			model.Options = &struct {
				ReasoningLevel string `json:"reasoningLevel"`
			}{ReasoningLevel: reasoningLevel}
		}
	}
	if t.spec.ResumeID != "" {
		raw, err := t.proc.conn.call(t.runCtx, "session/resume", map[string]any{"sessionId": t.spec.ResumeID, "workspace": workspace})
		if err != nil {
			if zcodeAuthenticationError(err) {
				return &zcodeStartError{Code: "authentication_required", Err: err}
			}
			if zcodeSessionNotFound(err) {
				return &zcodeStartError{Code: "session_not_found", Err: errors.Join(ErrSessionNotFound, err)}
			}
			return err
		}
		var snapshot zcodeSnapshot
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			return fmt.Errorf("invalid ZCode session/resume response: %w", err)
		}
		if snapshot.Session.SessionID != t.spec.ResumeID {
			return &zcodeStartError{Code: "session_not_found", Err: fmt.Errorf("%w: resumed %q, requested %q", ErrSessionNotFound, snapshot.Session.SessionID, t.spec.ResumeID)}
		}
		sessionID := snapshot.Session.SessionID
		t.mu.Lock()
		t.sessionID = sessionID
		t.mu.Unlock()
		if _, err := t.proc.conn.call(t.runCtx, "session/subscribe", map[string]any{"sessionId": sessionID, "deliveryKind": "desktop-continuous"}); err != nil {
			return err
		}
		t.mu.Lock()
		t.applySnapshotLocked(&snapshot)
		t.skipRowsThrough = zcodeHighestRowID(snapshot.Projection.Rows)
		t.mu.Unlock()
		// The snapshot is persisted history, not output from this Run. Only
		// metadata is restored; replaying it would duplicate old assistant and
		// tool events into the current Operation.
		if t.spec.SystemPrompt != "" {
			firstPrompt = dshPromptWithInstructions(t.spec.SystemPrompt, prompt)
		}
		resumeInput := map[string]any{"text": firstPrompt, "requestedDelivery": "startNow"}
		if model != nil {
			resumeInput["modelSelection"] = model
		}
		resumed, err := t.command(t.runCtx, "zcode-resume-"+piRandomHex(12), "sendText", resumeInput, &sessionID)
		if err != nil {
			return err
		}
		if resumed.Status != "accepted" || resumed.Result == nil || resumed.Result.Type != "inputAccepted" || resumed.Result.Delivery != "startNow" || resumed.Result.SessionID != "" && resumed.Result.SessionID != t.spec.ResumeID {
			return fmt.Errorf("ZCode resume sendText did not confirm session %q", t.spec.ResumeID)
		}
		return nil
	}
	commandID := "zcode-create-" + piRandomHex(12)
	payload := zcodeCreatePayload{
		WorkspaceID: workspace.WorkspaceKey, Cwd: workspace.WorkspacePath, PermissionScope: "session",
		Config: config, MCPServers: servers,
	}
	response, err := t.command(t.runCtx, commandID, "createSession", payload, nil)
	if err != nil {
		if t.spec.ResumeID != "" && zcodeSessionNotFound(err) {
			return &zcodeStartError{Code: "session_not_found", Err: errors.Join(ErrSessionNotFound, err)}
		}
		return err
	}
	if response.Status != "accepted" || response.Result == nil || response.Result.SessionID == "" {
		return &zcodeCommandFailure{Result: response}
	}
	if t.spec.ResumeID != "" && response.Result.SessionID != t.spec.ResumeID {
		return &zcodeStartError{Code: "session_not_found", Err: fmt.Errorf("%w: resumed %q, requested %q", ErrSessionNotFound, response.Result.SessionID, t.spec.ResumeID)}
	}
	sessionID := response.Result.SessionID
	t.mu.Lock()
	t.sessionID = sessionID
	t.mu.Unlock()
	if _, err := t.proc.conn.call(t.runCtx, "session/subscribe", map[string]any{"sessionId": sessionID, "deliveryKind": "desktop-continuous"}); err != nil {
		return err
	}
	raw, err := t.proc.conn.call(t.runCtx, "session/read", map[string]any{"sessionId": sessionID})
	if err != nil {
		return err
	}
	var snapshot zcodeSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return fmt.Errorf("invalid ZCode session/read response: %w", err)
	}
	t.mu.Lock()
	t.applySnapshotLocked(&snapshot)
	t.mu.Unlock()
	t.replayHistory(snapshot)
	input := map[string]any{"text": firstPrompt, "requestedDelivery": "startNow"}
	if model != nil {
		input["modelSelection"] = model
	}
	started, err := t.command(t.runCtx, "zcode-create-"+piRandomHex(12), "sendText", input, &sessionID)
	if err != nil {
		return err
	}
	if started.Status != "accepted" || started.Result == nil || started.Result.Type != "inputAccepted" || started.Result.Delivery != "startNow" || started.Result.SessionID != "" && started.Result.SessionID != sessionID {
		return &zcodeCommandFailure{Result: started}
	}
	return nil
}

func (t *zcodeTurn) command(ctx context.Context, commandID, kind string, payload any, sessionID *string) (zcodeCommandResult, error) {
	t.mu.Lock()
	workspace := t.workspace
	t.mu.Unlock()
	raw, err := t.proc.conn.call(ctx, "v4/command", zcodeCommandEnvelope{
		Workspace: workspace, CommandID: commandID, ClientID: t.clientID, SessionID: sessionID,
		Type: kind, Payload: payload, IssuedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		return zcodeCommandResult{}, err
	}
	response, err := zcodeDecodeCommandResponse(raw)
	if err != nil {
		return zcodeCommandResult{}, err
	}
	return response.result(commandID, sessionID)
}

func (t *zcodeTurn) drive() {
	started := time.Now()
	outcome := Outcome{}
	stopHookActive := false
	for {
		for {
			t.mu.Lock()
			terminal := t.terminal
			t.mu.Unlock()
			if terminal {
				break
			}
			select {
			case <-t.wake:
				continue
			case <-t.runCtx.Done():
				outcome.Status = interruptedStatus(t.runCtx)
				outcome.Error = "ZCode turn was " + outcome.Status
			case <-t.proc.conn.closed:
				outcome.Status = statusFailed
				outcome.Error = "ZCode exited before the turn finished"
			}
			break
		}
		if err := t.waitPermissions(t.runCtx); err != nil && outcome.Status == "" {
			outcome.Status = interruptedStatus(t.runCtx)
			outcome.Error = "ZCode turn was " + outcome.Status
		}
		t.mu.Lock()
		denied := t.permissionDenied
		terminalStatus := t.terminalStatus
		terminalError := t.terminalError
		t.mu.Unlock()
		if denied && outcome.Status != statusFailed {
			outcome.Status, outcome.Error = statusFailed, "ZCode tool permission was denied"
		}
		if outcome.Status == "" {
			switch terminalStatus {
			case statusFailed, statusAborted:
				outcome.Status = terminalStatus
				outcome.Error = terminalError
				if outcome.Error == "" {
					outcome.Error = "ZCode turn " + terminalStatus
				}
			default:
				outcome.Status = statusCompleted
				if strings.TrimSpace(t.outputText()) == "" && !t.sawAnyActivity() {
					outcome.Status = statusFailed
					outcome.Error = "ZCode ended the turn without a model response"
				}
			}
		}
		if outcome.Status != statusCompleted || t.spec.StopHook == nil || t.runCtx.Err() != nil {
			break
		}
		decision := t.spec.StopHook(t.runCtx, StopHookRequest{Runtime: "zcode", StopHookActive: stopHookActive})
		reason := strings.TrimSpace(decision.Reason)
		if decision.Action != "block" || reason == "" || t.runCtx.Err() != nil {
			break
		}
		t.mu.Lock()
		t.terminal = false
		t.terminalStatus = ""
		t.terminalError = ""
		t.skipRowsThrough = zcodeHighestRowIDInMap(t.rows)
		t.mu.Unlock()
		if err := t.sendContinuation(reason); err != nil {
			outcome.Status = statusFailed
			outcome.Error = "ZCode stop-hook continuation failed: " + err.Error()
			break
		}
		stopHookActive = true
		outcome.Status = ""
		outcome.Error = ""
	}
	t.mu.Lock()
	outcome.SessionID, outcome.TurnID = t.sessionID, t.turnID
	outcome.Output = t.output.String()
	outcome.Usage, outcome.LastUsage = cloneTokenCounts(t.usage), cloneTokenCounts(t.lastUsage)
	if t.compactions > 0 {
		compactions := t.compactions
		outcome.CompactionCount = &compactions
	}
	currentTurn := t.currentTurnID
	t.mu.Unlock()
	if currentTurn != "" {
		outcome.TurnID = currentTurn
	}
	if outcome.Status == "" {
		outcome.Status = statusFailed
		outcome.Error = "ZCode turn ended without a terminal status"
	}
	if status := interruptedStatus(t.runCtx); status != "" && outcome.Status != statusCompleted {
		outcome.Status, outcome.FailureCode, outcome.Diagnostics = status, "", RuntimeFailureDiagnostics{}
		if outcome.Error == "" {
			outcome.Error = "ZCode turn was " + status
		}
	}
	outcome.ElapsedMs = time.Since(started).Milliseconds()
	confirmed := t.proc.stop()
	outcome.ExitConfirmed, outcome.ExitUnconfirmed = confirmed, !confirmed
	if outcome.Status == statusFailed && !confirmed {
		outcome.Error = withStderr(outcome.Error, "zcode", t.proc.stderrTail())
	}
	t.finish(outcome)
}

func (t *zcodeTurn) sendContinuation(text string) error {
	sessionID := t.currentSessionID()
	started, err := t.command(t.runCtx, "zcode-stop-"+piRandomHex(12), "sendText", map[string]any{
		"text": text, "requestedDelivery": "startNow",
	}, &sessionID)
	if err != nil {
		return err
	}
	if started.Status != "accepted" || started.Result == nil || started.Result.Type != "inputAccepted" || started.Result.Delivery != "startNow" || started.Result.SessionID != "" && started.Result.SessionID != sessionID {
		return &zcodeCommandFailure{Result: started}
	}
	return nil
}

func (t *zcodeTurn) sawAnyActivity() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sawActivity
}

func (t *zcodeTurn) currentSessionID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessionID
}

func (t *zcodeTurn) outputText() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.output.String()
}

func cloneTokenCounts(source map[string]TokenCount) map[string]TokenCount {
	if source == nil {
		return nil
	}
	cloned := make(map[string]TokenCount, len(source))
	for model, count := range source {
		cloned[model] = count
	}
	return cloned
}

func zcodeRuntimePreferences() map[string]any {
	return map[string]any{
		"nativeSearchEnhancementsEnabled": false, "toolSearchMode": "off",
		"totalTokensReminderEnabled": false, "agentAlwaysBackgroundEnabled": false,
		"appControlEnabled": false, "memoryEnabled": false,
		"askUserQuestionAutoResolutionEnabled": false, "modelContextBudgetStrategy": "legacy",
	}
}

func (t *zcodeTurn) handle(frame zcodeFrame) error {
	if frame.Method == "interaction/requestPermission" || frame.Method == "interaction/requestUserInput" {
		return t.handleInteractionRequest(frame)
	}
	if len(frame.ID) > 0 {
		switch frame.Method {
		case "session/requestRuntimePreferences":
			return t.proc.conn.respond(frame.ID, zcodeRuntimePreferences())
		case "session/readReplyLanguage":
			return t.proc.conn.respond(frame.ID, map[string]any{"language": nil})
		case "interaction/requestOfficialMcpAuthHeaders", "interaction/requestProviderRuntimeHeaders":
			return t.proc.conn.respond(frame.ID, map[string]any{"headers": map[string]string{}})
		default:
			return t.proc.conn.respondError(frame.ID, -32601, "method not supported by Linger ZCode adapter")
		}
	}
	switch frame.Method {
	case "session/event":
		return t.handleEvent(frame.Params)
	case "session/lifecycle/changed", "startup/storageState", "process/mcpTelemetry", "process/resourceSample", "process/toolExecResource", "v4/conversation/contextCompositionChanged":
		return nil
	case "v4/conversation/frame":
		return t.handleConversationFrame(frame.Params)
	default:
		return nil
	}
}

type zcodeEvent struct {
	EventID   string          `json:"eventId"`
	SessionID string          `json:"sessionId"`
	TurnID    string          `json:"turnId,omitempty"`
	Seq       int64           `json:"seq"`
	Type      string          `json:"type"`
	Timestamp int64           `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

func (t *zcodeTurn) handleEvent(raw json.RawMessage) error {
	sessionID := t.currentSessionID()
	var single zcodeEvent
	if json.Unmarshal(raw, &single) == nil && single.Type != "" && single.EventID != "" {
		if single.SessionID != "" && single.SessionID != sessionID {
			return nil
		}
		t.applyEvent(single, zcodeObservedAt(single.Timestamp))
		return nil
	}
	var envelope struct {
		SessionID string         `json:"sessionId"`
		EventSeq  int64          `json:"eventSeq"`
		Events    []zcodeEvent   `json:"events"`
		Snapshot  *zcodeSnapshot `json:"snapshot,omitempty"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return errors.New("invalid ZCode session/event envelope")
	}
	if envelope.SessionID != "" && envelope.SessionID != sessionID {
		return nil
	}
	if len(envelope.Events) == 0 && envelope.Snapshot == nil {
		return errors.New("empty ZCode session/event envelope")
	}
	if envelope.Snapshot != nil {
		t.mu.Lock()
		t.applySnapshotLocked(envelope.Snapshot)
		t.mu.Unlock()
	}
	for _, event := range envelope.Events {
		if event.SessionID != "" && event.SessionID != sessionID {
			continue
		}
		t.applyEvent(event, zcodeObservedAt(event.Timestamp))
	}
	return nil
}

func (t *zcodeTurn) handleConversationFrame(raw json.RawMessage) error {
	var frame zcodeConversationFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		return errors.New("invalid ZCode conversation frame")
	}
	wantTopic := "conversation/" + t.currentSessionID()
	if frame.Topic != wantTopic {
		return nil
	}
	t.mu.Lock()
	if !t.projectionReady {
		// session/read is the canonical snapshot. A later initial frame must
		// not erase text already replayed from it.
		t.mu.Unlock()
		return nil
	}
	state := zcodeProjectionState{rows: t.rows, emittedText: t.emittedText, emittedReasoning: t.emittedReasoning, emittedTools: t.emittedTools}
	state.apply(&frame)
	t.rows, t.emittedText, t.emittedReasoning, t.emittedTools = state.rows, state.emittedText, state.emittedReasoning, state.emittedTools
	if state.snapshot != nil {
		if state.snapshot.Runtime.StateRevision > 0 {
			t.revision = state.snapshot.Runtime.StateRevision
		}
		if state.snapshot.Projection.CurrentTurnID != "" {
			t.currentTurnID = state.snapshot.Projection.CurrentTurnID
		}
	}
	rows := make([]zcodeRow, 0, len(t.rows))
	for _, row := range t.rows {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].RowID < rows[j].RowID })
	t.mu.Unlock()
	for _, row := range rows {
		t.projectRow(row)
	}
	return nil
}

func (t *zcodeTurn) applySnapshotLocked(snapshot *zcodeSnapshot) {
	if snapshot == nil || snapshot.Session.SessionID != "" && snapshot.Session.SessionID != t.sessionID {
		return
	}
	if snapshot.Session.SessionID != "" {
		t.sessionID = snapshot.Session.SessionID
	}
	if snapshot.Projection.CurrentTurnID != "" {
		t.currentTurnID = snapshot.Projection.CurrentTurnID
	}
	t.revision = snapshot.Runtime.StateRevision
	if t.revision == 0 {
		t.revision = 1
	}
	t.projectionReady = true
	if snapshot.Projection.ContextWindow > 0 {
		t.spec.ContextWindow = snapshot.Projection.ContextWindow
	}
	if snapshot.Projection.Usage != nil {
		usage := snapshot.Projection.Usage.Cumulative
		t.lastUsage = map[string]TokenCount{"zcode": {
			Input: max(usage.InputTokens-usage.CacheReadTokens-usage.CacheWriteTokens, 0), Output: usage.OutputTokens,
			CacheRead: usage.CacheReadTokens, CacheWrite: usage.CacheWriteTokens,
		}}
	}
}

func (t *zcodeTurn) replayHistory(snapshot zcodeSnapshot) {
	for _, message := range snapshot.Messages {
		if message.Info.Role != "assistant" {
			continue
		}
		for _, part := range message.Parts {
			switch part.Type {
			case "text":
				if part.Text != "" {
					t.appendText(part.Text, message.Info.MessageID, zcodeObservedAt(message.Info.Time.Created))
				}
			case "reasoning":
				if part.Text != "" {
					t.appendReasoning(part.Text, message.Info.MessageID, zcodeObservedAt(message.Info.Time.Created))
				}
			case "tool":
				if part.State == nil {
					continue
				}
				row := zcodeRow{Kind: "toolCall", ToolCallID: part.CallID, ToolName: part.Tool, Status: part.State.Status, Input: part.State.Input}
				if part.State.Output != "" && row.Output == nil {
					row.Output = &struct {
						Text string `json:"text"`
					}{Text: part.State.Output}
				}
				t.projectToolRow(row, zcodeObservedAt(part.State.StartedAt))
			}
		}
	}
}

func (t *zcodeTurn) applyEvent(event zcodeEvent, observed time.Time) {
	t.requests.item("", observed)
	switch event.Type {
	case "turn.started":
		t.mu.Lock()
		if event.TurnID != "" {
			t.currentTurnID = event.TurnID
		}
		t.sawActivity = true
		emitStarted := t.spec.ExposeTurnStarted && !t.startedEmitted
		if emitStarted {
			t.startedEmitted = true
		}
		sessionID := t.sessionID
		t.mu.Unlock()
		if emitStarted {
			reused := false
			t.emit(Event{Kind: EventStatus, Status: "running", TurnID: t.nativeTurnID(), SessionID: sessionID, ProcessReused: &reused, SentAt: observed})
		}
	case "message.upserted", "part.upserted", "part.started":
		t.applyMessageEvent(event, observed)
	case "part.delta":
		var delta struct {
			MessageID string `json:"messageId"`
			PartID    string `json:"partId"`
			Field     string `json:"field"`
			Delta     string `json:"delta"`
		}
		if json.Unmarshal(event.Payload, &delta) == nil {
			switch delta.Field {
			case "text":
				t.appendText(delta.Delta, delta.MessageID, observed)
			case "reasoning":
				t.appendReasoning(delta.Delta, delta.MessageID, observed)
			}
		}
	case "model.streaming":
		var streaming struct {
			Kind               string         `json:"kind"`
			Delta              string         `json:"delta,omitempty"`
			Done               bool           `json:"done,omitempty"`
			ToolCallID         string         `json:"toolCallId,omitempty"`
			ToolName           string         `json:"toolName,omitempty"`
			Input              map[string]any `json:"input,omitempty"`
			AssistantMessageID string         `json:"assistantMessageId,omitempty"`
		}
		if json.Unmarshal(event.Payload, &streaming) == nil {
			switch streaming.Kind {
			case "text_delta":
				t.appendText(streaming.Delta, streaming.AssistantMessageID, observed)
			case "reasoning_delta":
				t.appendReasoning(streaming.Delta, streaming.AssistantMessageID, observed)
			case "tool_call":
				row := zcodeRow{Kind: "toolCall", ToolCallID: streaming.ToolCallID, ToolName: streaming.ToolName, Status: "running", Input: streaming.Input}
				t.projectToolRow(row, observed)
			}
		}
	case "tool.updated":
		t.applyToolEvent(event, observed)
	case "turn.completed", "turn.failed":
		var payload struct {
			Status      string          `json:"status"`
			Error       string          `json:"error,omitempty"`
			ErrorCode   string          `json:"errorCode,omitempty"`
			ErrorDetail json.RawMessage `json:"errorDetail,omitempty"`
		}
		_ = json.Unmarshal(event.Payload, &payload)
		t.mu.Lock()
		t.terminal = true
		if event.Type == "turn.failed" {
			t.terminalStatus = statusFailed
			if payload.Status == "interrupted" {
				t.terminalStatus = statusAborted
			}
			detail := payload.Error
			if detail == "" && len(payload.ErrorDetail) > 0 {
				var object struct {
					Message string `json:"message"`
				}
				if json.Unmarshal(payload.ErrorDetail, &object) == nil {
					detail = object.Message
				} else {
					detail = string(payload.ErrorDetail)
				}
			}
			if detail == "" {
				detail = payload.ErrorCode
			}
			t.terminalError = detail
		}
		t.mu.Unlock()
		t.signalWake()
	case "permission.requested", "permission.resolved":
		// Register before the reader can dispatch a terminal event, but keep
		// the reader free to dispatch the session/read response.
		t.permissionMuLock()
		go t.syncPermissions(observed)
	case "model.request.metrics":
		var metrics struct {
			ProviderID       string `json:"providerId"`
			ModelID          string `json:"modelId"`
			InputTokens      int64  `json:"inputTokens"`
			OutputTokens     int64  `json:"outputTokens"`
			ReasoningTokens  int64  `json:"reasoningTokens"`
			CacheReadTokens  int64  `json:"cacheReadTokens"`
			CacheWriteTokens int64  `json:"cacheWriteTokens"`
		}
		if json.Unmarshal(event.Payload, &metrics) == nil {
			usage := TokenCount{
				Input:  max(metrics.InputTokens-metrics.CacheReadTokens-metrics.CacheWriteTokens, 0),
				Output: metrics.OutputTokens, CacheRead: metrics.CacheReadTokens, CacheWrite: metrics.CacheWriteTokens,
				Reasoning: metrics.ReasoningTokens,
			}
			t.mu.Lock()
			total := t.usage["zcode"]
			addTokenCount(&total, usage)
			t.usage["zcode"] = total
			t.lastUsage["zcode"] = usage
			t.mu.Unlock()
		}
	case "compaction.terminal":
		var payload struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(event.Payload, &payload) == nil && payload.Status == "completed" {
			t.mu.Lock()
			t.compactions++
			t.mu.Unlock()
		}
	}
}

func (t *zcodeTurn) applyMessageEvent(event zcodeEvent, observed time.Time) {
	var payload struct {
		Message json.RawMessage `json:"message"`
		Part    json.RawMessage `json:"part"`
	}
	if json.Unmarshal(event.Payload, &payload) != nil {
		return
	}
	if len(payload.Message) > 0 {
		var message zcodeMessage
		if json.Unmarshal(payload.Message, &message) == nil {
			if message.Info.MessageID != "" {
				t.mu.Lock()
				if t.messageRoles == nil {
					t.messageRoles = make(map[string]string)
				}
				t.messageRoles[message.Info.MessageID] = message.Info.Role
				t.mu.Unlock()
			}
			if message.Info.Role != "" && message.Info.Role != "assistant" {
				return
			}
		}
	}
	if len(payload.Part) > 0 {
		var part zcodeMessagePart
		if json.Unmarshal(payload.Part, &part) == nil && !t.nonAssistantMessage(part.MessageID) {
			t.applyPart(part, observed)
		}
	}
	if len(payload.Message) > 0 {
		var message zcodeMessage
		if json.Unmarshal(payload.Message, &message) == nil {
			for _, part := range message.Parts {
				t.applyPart(part, observed)
			}
		}
	}
}

func (t *zcodeTurn) nonAssistantMessage(messageID string) bool {
	if messageID == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	role := t.messageRoles[messageID]
	return role != "" && role != "assistant"
}

func (t *zcodeTurn) applyPart(part zcodeMessagePart, observed time.Time) {
	switch part.Type {
	case "text":
		t.appendTextSnapshot(part.Text, part.MessageID, observed)
	case "reasoning":
		t.appendReasoningSnapshot(part.Text, part.MessageID, observed)
	case "tool":
		if part.State == nil {
			return
		}
		row := zcodeRow{Kind: "toolCall", ToolCallID: part.CallID, ToolName: part.Tool, Status: part.State.Status, Input: part.State.Input}
		if part.State.Output != "" {
			row.Output = &struct {
				Text string `json:"text"`
			}{Text: part.State.Output}
		}
		t.projectToolRow(row, observed)
	}
}

func (t *zcodeTurn) applyToolEvent(event zcodeEvent, observed time.Time) {
	var tool struct {
		ToolCallID string          `json:"toolCallId"`
		ToolName   string          `json:"toolName,omitempty"`
		Kind       string          `json:"kind"`
		Input      map[string]any  `json:"input,omitempty"`
		Result     json.RawMessage `json:"result,omitempty"`
		Error      *struct {
			Message string `json:"message"`
		} `json:"error,omitempty"`
		OutputPreview string `json:"outputPreview,omitempty"`
	}
	if json.Unmarshal(event.Payload, &tool) != nil {
		return
	}
	status := map[string]string{"scheduled": "inputStreaming", "started": "running", "progress": "running", "result": "success", "error": "failed"}[tool.Kind]
	row := zcodeRow{Kind: "toolCall", ToolCallID: tool.ToolCallID, ToolName: tool.ToolName, Status: status, Input: tool.Input}
	if len(tool.Result) > 0 {
		row.Output = &struct {
			Text string `json:"text"`
		}{Text: zcodeResultText(tool.Result)}
	}
	if tool.Error != nil {
		row.Status = "failed"
		if row.Output == nil {
			row.Output = &struct {
				Text string `json:"text"`
			}{Text: tool.Error.Message}
		}
	}
	if row.Output == nil && tool.OutputPreview != "" {
		row.Output = &struct {
			Text string `json:"text"`
		}{Text: tool.OutputPreview}
	}
	t.projectToolRow(row, observed)
}

func (t *zcodeTurn) appendText(text, messageID string, observed time.Time) {
	if text == "" {
		return
	}
	t.requests.item("", observed)
	t.mu.Lock()
	key := messageID
	if key == "" {
		key = t.sessionID
	}
	id := t.textID
	if len([]rune(text)) > 0 {
		if id == "" {
			id = "zcode-text-" + piRandomHex(12)
			t.textID = id
		}
		t.output.WriteString(text)
		t.sawActivity = true
		t.emittedText[key] += int64(len([]rune(text)))
	}
	t.mu.Unlock()
	t.emit(Event{Kind: EventText, ObservedAt: observed, ID: id, ModelMessageID: messageID, Body: text})
}

func (t *zcodeTurn) appendReasoning(text, messageID string, observed time.Time) {
	if text == "" {
		return
	}
	t.requests.item("", observed)
	t.mu.Lock()
	key := messageID
	if key == "" {
		key = t.sessionID
	}
	t.sawActivity = true
	t.emittedReasoning[key] += int64(len([]rune(text)))
	t.mu.Unlock()
	t.emit(Event{Kind: EventReasoning, ObservedAt: observed, ModelMessageID: messageID, Body: text})
}

func (t *zcodeTurn) appendTextSnapshot(text, messageID string, observed time.Time) {
	if text == "" {
		return
	}
	t.mu.Lock()
	key := messageID
	if key == "" {
		key = t.sessionID
	}
	runes := []rune(text)
	already := t.emittedText[key]
	if int64(len(runes)) <= already {
		t.mu.Unlock()
		return
	}
	delta := string(runes[already:])
	t.mu.Unlock()
	t.appendText(delta, messageID, observed)
}

func (t *zcodeTurn) appendReasoningSnapshot(text, messageID string, observed time.Time) {
	if text == "" {
		return
	}
	t.mu.Lock()
	key := messageID
	if key == "" {
		key = t.sessionID
	}
	runes := []rune(text)
	already := t.emittedReasoning[key]
	if int64(len(runes)) <= already {
		t.mu.Unlock()
		return
	}
	delta := string(runes[already:])
	t.mu.Unlock()
	t.appendReasoning(delta, messageID, observed)
}

func (t *zcodeTurn) projectRow(row zcodeRow) {
	t.mu.Lock()
	skipHistorical := t.skipRowsThrough > 0 && row.RowID <= t.skipRowsThrough
	t.mu.Unlock()
	if skipHistorical {
		return
	}
	switch row.Kind {
	case "assistantText":
		key := row.AssistantResponseID
		if key == "" {
			key = fmt.Sprintf("row:%d", row.RowID)
		}
		t.mu.Lock()
		already := t.emittedText[key]
		runes := []rune(row.Text)
		if int64(len(runes)) > already {
			delta := string(runes[already:])
			t.mu.Unlock()
			t.appendText(delta, key, zcodeObservedAt(row.CreatedAt))
		} else {
			t.mu.Unlock()
		}
	case "reasoning":
		key := row.AssistantResponseID
		if key == "" {
			key = fmt.Sprintf("row:%d", row.RowID)
		}
		t.mu.Lock()
		already := t.emittedReasoning[key]
		runes := []rune(row.Text)
		if int64(len(runes)) > already {
			delta := string(runes[already:])
			t.mu.Unlock()
			t.appendReasoning(delta, key, zcodeObservedAt(row.CreatedAt))
		} else {
			t.mu.Unlock()
		}
	case "toolCall":
		t.projectToolRow(row, zcodeObservedAt(row.StartedAt))
	case "turnHeader":
		if row.State == "completedSuccess" || row.State == "failed" || row.State == "completedInterrupted" {
			t.mu.Lock()
			current := row.TurnID != "" && row.TurnID == t.currentTurnID
			if current {
				t.terminal = true
				switch row.State {
				case "failed":
					t.terminalStatus = statusFailed
					if row.Error != nil && strings.TrimSpace(row.Error.Message) != "" {
						t.terminalError = row.Error.Message
					}
				case "completedInterrupted":
					t.terminalStatus = statusAborted
				}
			}
			t.mu.Unlock()
			if current {
				t.signalWake()
			}
		}
	}
}

func zcodeHighestRowID(rows []zcodeRow) int64 {
	var highest int64
	for _, row := range rows {
		highest = max(highest, row.RowID)
	}
	return highest
}

func zcodeHighestRowIDInMap(rows map[int64]zcodeRow) int64 {
	var highest int64
	for rowID := range rows {
		highest = max(highest, rowID)
	}
	return highest
}

func (t *zcodeTurn) projectToolRow(row zcodeRow, observed time.Time) {
	t.mu.Lock()
	previous := t.emittedTools[row.ToolCallID]
	toolName := row.ToolName
	if toolName == "" {
		toolName = "tool"
	}
	input := redact.InputMap(row.Input)
	alreadyStarted := previous.Started
	alreadyFinished := previous.Finished
	if !alreadyStarted {
		previous.Started = true
		t.tools[row.ToolCallID] = BackgroundTool{CallID: row.ToolCallID, ToolName: toolName, StartedAt: observed}
		t.sawActivity = true
	}
	t.requests.call("")
	t.mu.Unlock()
	if !alreadyStarted {
		t.emit(Event{Kind: EventToolCall, ObservedAt: observed, ToolName: toolName, InvocationID: row.ToolCallID,
			Input: input, ActivityKind: zcodeToolActivity(toolName), ActivityTitle: toolName})
	}
	status := zcodeToolStatus(row.Status)
	if status == "completed" || status == "failed" {
		output := ""
		if row.Output != nil {
			output = row.Output.Text
		}
		if row.Error != nil && output == "" {
			output = row.Error.Message
		}
		if output != "" && len([]rune(output)) > int(previous.OutputLen) {
			output = string([]rune(output)[previous.OutputLen:])
		} else if alreadyFinished {
			output = ""
		}
		if !alreadyFinished {
			t.mu.Lock()
			previous.Finished = true
			previous.OutputLen += len([]rune(output))
			t.emittedTools[row.ToolCallID] = previous
			delete(t.tools, row.ToolCallID)
			t.mu.Unlock()
			t.requests.ready("", observed)
			t.emit(Event{Kind: EventToolOutput, ObservedAt: observed, ToolName: toolName, InvocationID: row.ToolCallID, Status: status, Output: sanitizeDiagnostic(output)})
		}
		return
	}
	t.mu.Lock()
	t.emittedTools[row.ToolCallID] = previous
	t.mu.Unlock()
}

func (t *zcodeTurn) nativeTurnID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.currentTurnID != "" {
		return t.currentTurnID
	}
	return t.turnID
}

func (t *zcodeTurn) signalWake() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *zcodeTurn) emitStarted() {
	t.mu.Lock()
	if !t.spec.ExposeTurnStarted || t.startedEmitted {
		t.mu.Unlock()
		return
	}
	t.startedEmitted = true
	sessionID := t.sessionID
	t.mu.Unlock()
	reused := false
	t.emit(Event{Kind: EventStatus, Status: "running", TurnID: t.nativeTurnID(), SessionID: sessionID, ProcessReused: &reused, SentAt: time.Now()})
}

func (t *zcodeTurn) emit(event Event) {
	t.emitMu.RLock()
	defer t.emitMu.RUnlock()
	if t.eventsClosed || t.runCtx.Err() != nil {
		return
	}
	select {
	case t.events <- event:
	case <-t.runCtx.Done():
	}
}

func (t *zcodeTurn) finish(outcome Outcome) {
	t.cancel()
	t.emitMu.Lock()
	if t.eventsClosed {
		t.emitMu.Unlock()
		return
	}
	t.eventsClosed = true
	close(t.done)
	close(t.events)
	t.emitMu.Unlock()
	t.outcome <- outcome
	close(t.outcome)
}

func (t *zcodeTurn) isClosed() bool {
	t.emitMu.RLock()
	defer t.emitMu.RUnlock()
	return t.eventsClosed
}

func (t *zcodeTurn) steer(ctx context.Context, request SteerRequest) (SteerAck, error) {
	t.steerMu.Lock()
	defer t.steerMu.Unlock()
	closed := t.isClosed()
	t.mu.Lock()
	actual := t.currentTurnID
	ended := closed || t.terminal
	revision := t.revision
	sessionID := t.sessionID
	t.mu.Unlock()
	if ended {
		actual = ""
	}
	if request.ExpectedTurnID == "" || actual == "" || request.ExpectedTurnID != actual {
		return SteerAck{}, &SteerError{Effect: "definitely_not_applied", Reason: "target_mismatch", ExpectedTurnID: request.ExpectedTurnID, ActualTurnID: actual, Message: "ZCode steer requires the current native turn id"}
	}
	if strings.TrimSpace(request.Input) == "" {
		return SteerAck{}, &SteerError{Effect: "definitely_not_applied", Reason: "rejected", ExpectedTurnID: request.ExpectedTurnID, ActualTurnID: actual, Message: "ZCode steer input is empty"}
	}
	commandID := "zcode-guide-" + piRandomHex(12)
	result, err := t.command(ctx, commandID, "sendText", map[string]any{"text": request.Input, "requestedDelivery": "guide"}, &sessionID)
	if err != nil {
		return SteerAck{}, &SteerError{Effect: "definitely_not_applied", Reason: "rejected", ExpectedTurnID: request.ExpectedTurnID, ActualTurnID: actual, Message: "ZCode guide input was rejected"}
	}
	if result.Status != "accepted" || result.Result == nil || result.Result.Delivery != "guide" {
		return SteerAck{}, &SteerError{Effect: "uncertain", Reason: "ack_mismatch", ExpectedTurnID: request.ExpectedTurnID, ActualTurnID: actual, Message: "ZCode did not confirm guide delivery"}
	}
	_ = revision
	return SteerAck{TurnID: actual}, nil
}

func (t *zcodeTurn) syncPermissions(observed time.Time) {
	defer t.permissionMuUnlock()
	sessionID := t.currentSessionID()
	raw, err := t.proc.conn.call(t.runCtx, "session/read", map[string]any{"sessionId": sessionID})
	if err != nil {
		return
	}
	var snapshot zcodeSnapshot
	if json.Unmarshal(raw, &snapshot) != nil {
		return
	}
	t.mu.Lock()
	t.applySnapshotLocked(&snapshot)
	permissions := append([]zcodePermission(nil), snapshot.Projection.PendingPermissions...)
	t.mu.Unlock()
	for _, request := range permissions {
		t.resolvePermission(request, observed)
	}
}

func (t *zcodeTurn) handleInteractionRequest(frame zcodeFrame) error {
	if frame.Method == "interaction/requestPermission" {
		var request zcodePermission
		if err := json.Unmarshal(frame.Params, &request); err != nil {
			if len(frame.ID) > 0 {
				return t.proc.conn.respondError(frame.ID, -32602, "invalid ZCode permission request")
			}
			t.markPermissionFailure("invalid ZCode permission request")
			return nil
		}
		if request.InteractionID == "" {
			request.InteractionID = request.RequestID
		}
		if request.InteractionID == "" {
			if len(frame.ID) > 0 {
				return t.proc.conn.respondError(frame.ID, -32602, "ZCode permission request has no interaction id")
			}
			t.markPermissionFailure("ZCode permission request has no interaction id")
			return nil
		}
		t.permissionMuLock()
		go func() {
			defer t.permissionMuUnlock()
			t.resolvePermissionRequest(frame.ID, request)
		}()
		return nil
	}
	var request struct {
		InteractionID string `json:"interactionId"`
		RequestID     string `json:"requestId"`
		Prompt        string `json:"prompt"`
		FreeText      bool   `json:"freeText"`
	}
	if err := json.Unmarshal(frame.Params, &request); err != nil {
		if len(frame.ID) > 0 {
			return t.proc.conn.respondError(frame.ID, -32602, "invalid ZCode interaction request")
		}
		return nil
	}
	if request.InteractionID == "" {
		request.InteractionID = request.RequestID
	}
	if request.InteractionID == "" {
		if len(frame.ID) > 0 {
			return t.proc.conn.respondError(frame.ID, -32602, "ZCode interaction request has no interaction id")
		}
		return nil
	}
	if t.spec.HumanInteraction == nil {
		t.permissionMuLock()
		go func() {
			defer t.permissionMuUnlock()
			_ = t.declineUserInput(frame.ID, request.InteractionID)
		}()
		return nil
	}
	t.permissionMuLock()
	go t.handleUserInput(frame.ID, request.InteractionID, request.Prompt, request.FreeText)
	return nil
}

func (t *zcodeTurn) handleUserInput(frameID json.RawMessage, interactionID, prompt string, freeText bool) {
	defer t.permissionMuUnlock()
	responseCh := make(chan json.RawMessage, 1)
	err := t.spec.HumanInteraction.Request(interactionID, map[string]any{
		"interaction_id": interactionID, "prompt": prompt, "free_text": freeText,
	}, func(response json.RawMessage) error {
		responseCh <- response
		return nil
	})
	if err != nil {
		_ = t.declineUserInput(frameID, interactionID)
		return
	}
	select {
	case response := <-responseCh:
		if len(frameID) > 0 {
			_ = t.proc.conn.respond(frameID, response)
		} else {
			_ = t.sendInteractionAnswer(interactionID, response)
		}
	case <-t.runCtx.Done():
		t.spec.HumanInteraction.Forget(interactionID)
		_ = t.declineUserInput(frameID, interactionID)
	case <-t.proc.conn.closed:
		t.spec.HumanInteraction.Forget(interactionID)
	}
}

func (t *zcodeTurn) declineUserInput(frameID json.RawMessage, interactionID string) error {
	answer := map[string]any{"action": "decline"}
	if len(frameID) > 0 {
		return t.proc.conn.respond(frameID, answer)
	}
	return t.sendInteractionAnswer(interactionID, answer)
}

func (t *zcodeTurn) resolvePermission(request zcodePermission, observed time.Time) {
	if request.InteractionID == "" {
		request.InteractionID = request.RequestID
	}
	if request.InteractionID == "" {
		return
	}
	t.resolvePermissionRequest(nil, request)
}

type zcodePermissionResult struct {
	Allow    bool
	OptionID string
}

type zcodePermissionFlight struct {
	done chan struct{}
}

func (t *zcodeTurn) cachedPermissionResult(interactionID string) (zcodePermissionResult, bool) {
	t.permissionResultsMu.Lock()
	defer t.permissionResultsMu.Unlock()
	result, ok := t.permissionResults[interactionID]
	return result, ok
}

func (t *zcodeTurn) rememberPermissionResult(interactionID string, result zcodePermissionResult) {
	t.permissionResultsMu.Lock()
	defer t.permissionResultsMu.Unlock()
	if t.permissionResults == nil {
		t.permissionResults = make(map[string]zcodePermissionResult)
	}
	t.permissionResults[interactionID] = result
}

func (t *zcodeTurn) forgetPermissionResult(interactionID string) {
	t.permissionResultsMu.Lock()
	defer t.permissionResultsMu.Unlock()
	delete(t.permissionResults, interactionID)
}

func (t *zcodeTurn) resolvePermissionRequest(frameID json.RawMessage, request zcodePermission) {
	if request.InteractionID == "" {
		request.InteractionID = request.RequestID
	}
	if request.InteractionID == "" {
		return
	}
	if result, ok := t.cachedPermissionResult(request.InteractionID); ok {
		if len(frameID) > 0 {
			// Another arrival already resolved this interaction. A reverse RPC
			// still needs its frame answered, but an already-resolved reply must
			// not turn an approved Run into a failure.
			_ = t.respondPermissionFrame(frameID, result)
		}
		return
	}

	t.permissionResultsMu.Lock()
	if result, ok := t.permissionResults[request.InteractionID]; ok {
		t.permissionResultsMu.Unlock()
		if len(frameID) > 0 {
			_ = t.respondPermissionFrame(frameID, result)
		}
		return
	}
	if t.permissionFlights == nil {
		t.permissionFlights = make(map[string]*zcodePermissionFlight)
	}
	if flight, ok := t.permissionFlights[request.InteractionID]; ok {
		t.permissionResultsMu.Unlock()
		<-flight.done
		if result, cached := t.cachedPermissionResult(request.InteractionID); cached && len(frameID) > 0 {
			_ = t.respondPermissionFrame(frameID, result)
		}
		return
	}
	flight := &zcodePermissionFlight{done: make(chan struct{})}
	t.permissionFlights[request.InteractionID] = flight
	t.permissionResultsMu.Unlock()

	input := redact.InputMap(request.Input)
	allow := false
	if reviewer := t.spec.PermissionReviewer; reviewer != nil {
		tool, _ := zcodePermissionTool(request.ToolName, input)
		review := toolReview("zcode", request.ToolName, tool == "Bash" || tool == "PowerShell", input, t.spec.Dir)
		verdict := reviewer.Review(t.runCtx, review)
		allow = verdict.Decision == permission.Allow
	}
	optionID := ""
	if allow {
		for _, option := range request.Options {
			kind := strings.ToLower(option.Kind)
			if kind == "allowonce" || kind == "allow_once" || kind == "allow" {
				optionID = option.OptionID
				break
			}
		}
		if optionID == "" {
			allow = false
		}
	}
	if !allow {
		t.markPermissionFailure("ZCode tool permission was denied")
	}
	result := zcodePermissionResult{Allow: allow, OptionID: optionID}
	t.rememberPermissionResult(request.InteractionID, result)
	var err error
	if len(frameID) > 0 {
		err = t.respondPermissionFrame(frameID, result)
	} else {
		answer := map[string]any{"optionId": optionID}
		if !allow {
			answer = map[string]any{"action": "decline"}
		}
		err = t.sendInteractionAnswer(request.InteractionID, answer)
	}
	if err != nil {
		t.forgetPermissionResult(request.InteractionID)
		t.markPermissionFailure("ZCode permission resolution failed: " + sanitizeDiagnostic(err.Error()))
	}
	t.permissionResultsMu.Lock()
	delete(t.permissionFlights, request.InteractionID)
	close(flight.done)
	t.permissionResultsMu.Unlock()
}

func (t *zcodeTurn) respondPermissionFrame(frameID json.RawMessage, result zcodePermissionResult) error {
	answer := map[string]any{"decision": "deny", "reason": "Linger did not allow this tool call"}
	if result.Allow {
		answer = map[string]any{"decision": "allow"}
	}
	return t.proc.conn.respond(frameID, answer)
}

func (t *zcodeTurn) sendInteractionAnswer(interactionID string, answer any) error {
	sessionID := t.currentSessionID()
	resolved, err := t.command(t.runCtx, "zcode-permission-"+piRandomHex(12), "resolveInteraction", map[string]any{
		"interactionId": interactionID, "answer": answer,
	}, &sessionID)
	if err != nil {
		return err
	}
	if resolved.Status != "accepted" {
		return errors.New("ZCode permission resolution was not accepted")
	}
	return nil
}

func (t *zcodeTurn) markPermissionFailure(message string) {
	t.mu.Lock()
	t.permissionDenied = true
	t.terminalError = message
	t.mu.Unlock()
}

func (t *zcodeTurn) waitPermissions(ctx context.Context) error {
	var closed <-chan struct{}
	if t.proc != nil && t.proc.conn != nil {
		closed = t.proc.conn.closed
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		t.mu.Lock()
		pending := t.pendingPermissions
		t.mu.Unlock()
		if pending == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-closed:
			return nil
		case <-ticker.C:
		}
	}
}

func (t *zcodeTurn) permissionMuLock() {
	t.mu.Lock()
	t.pendingPermissions++
	t.mu.Unlock()
}

func (t *zcodeTurn) permissionMuUnlock() {
	t.mu.Lock()
	t.pendingPermissions--
	t.mu.Unlock()
}

func zcodeMCPServers(raw json.RawMessage) ([]zcodeMCPServer, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var namespace struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(trimmed), &namespace); err != nil {
		return nil, fmt.Errorf("ZCode MCP configuration: %w", err)
	}
	keys := make([]string, 0, len(namespace.MCPServers))
	for name := range namespace.MCPServers {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	servers := make([]zcodeMCPServer, 0, len(keys))
	for _, name := range keys {
		var input zcodeMCPServerInput
		if err := json.Unmarshal(namespace.MCPServers[name], &input); err != nil {
			return nil, fmt.Errorf("ZCode MCP server %q: %w", name, err)
		}
		if input.Command != "" && input.URL != "" {
			return nil, fmt.Errorf("ZCode MCP server %q has ambiguous stdio and HTTP transports", name)
		}
		transport := input.Type
		if transport == "" {
			if input.Command != "" {
				transport = "stdio"
			} else if input.URL != "" {
				transport = "http"
			}
		}
		if transport != "stdio" && transport != "http" && transport != "sse" {
			return nil, fmt.Errorf("ZCode MCP server %q has unsupported transport", name)
		}
		server := zcodeMCPServer{Name: name, Command: input.Command, Cwd: input.Cwd,
			URL: input.URL, Scope: input.Scope, Isolation: input.Isolation, ProtocolVersion: input.ProtocolVersion,
			AlwaysLoad: input.AlwaysLoad, TimeoutMs: input.TimeoutMs}
		if transport == "stdio" {
			if server.Command == "" {
				return nil, fmt.Errorf("ZCode MCP server %q has no command", name)
			}
			args := append([]string{}, input.Args...)
			env := make([]zcodeEnvVar, 0, len(input.Env))
			for key, value := range input.Env {
				env = append(env, zcodeEnvVar{Name: key, Value: value})
			}
			sort.Slice(env, func(i, j int) bool { return env[i].Name < env[j].Name })
			server.Args, server.Env = &args, &env
		} else {
			if server.URL == "" {
				return nil, fmt.Errorf("ZCode MCP server %q has no URL", name)
			}
			server.Type = transport
			headers := make([]zcodeEnvVar, 0, len(input.Headers))
			for key, value := range input.Headers {
				headers = append(headers, zcodeEnvVar{Name: key, Value: value})
			}
			sort.Slice(headers, func(i, j int) bool { return headers[i].Name < headers[j].Name })
			server.Headers = &headers
		}
		servers = append(servers, server)
	}
	return servers, nil
}

func zcodeSelection(value string) *zcodeModelSelection {
	value = strings.TrimSpace(value)
	if value == "" || value == "default" || value == "zcode-default" {
		return nil
	}
	provider, model, ok := strings.Cut(value, "/")
	if !ok || !validCatalogToken(provider) || !validCatalogToken(model) {
		return nil
	}
	return &zcodeModelSelection{ProviderID: provider, ModelID: model}
}

func zcodePermissionTool(name string, input map[string]any) (string, string) {
	command, _ := input["command"].(string)
	switch strings.ToLower(name) {
	case "pwsh", "powershell":
		return "PowerShell", command
	case "bash", "shell", "run_command", "terminal":
		return "Bash", command
	default:
		return name, command
	}
}

func zcodeToolActivity(name string) string {
	switch strings.ToLower(name) {
	case "pwsh", "powershell", "bash", "shell", "run_command", "terminal":
		return ActivityCommand
	case "read", "read_file", "read_image":
		return ActivityRead
	case "write", "edit", "apply_patch":
		return ActivityFileChange
	case "grep", "glob", "search":
		return ActivitySearch
	case "fetch", "web_fetch":
		return ActivityBrowse
	default:
		return ActivityTool
	}
}

func zcodeToolStatus(status string) string {
	switch status {
	case "success", "completed":
		return "completed"
	case "error", "failed":
		return "failed"
	case "cancelled":
		return "cancelled"
	default:
		return status
	}
}

func zcodeResultText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var value json.RawMessage
	if json.Unmarshal(raw, &value) == nil {
		return piText(value)
	}
	return string(raw)
}

func zcodeSessionNotFound(err error) bool {
	var failure *zcodeCommandFailure
	if errors.As(err, &failure) {
		switch failure.Result.ReasonCode {
		case "not_found", "session_not_found", "session_already_exists", "project.session-lineage-invalid":
			return true
		}
	}
	var rpc *zcodeRPCError
	if errors.As(err, &rpc) {
		switch strings.ToLower(rpc.reasonCode()) {
		case "not_found", "session_not_found", "session_already_exists", "project.session-lineage-invalid":
			return true
		}
		switch rpc.Code {
		case -32004:
			return true
		}
	}
	return false
}

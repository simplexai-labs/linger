package native

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const acpEventBuffer = 256

var (
	// acpSetupBudget bounds the handshake, session opening and option changes
	// of one turn. An Agent can start its MCP servers and replay a long history
	// in that time. Tests lower it.
	acpSetupBudget = newCodexTunable(2 * time.Minute)

	acpBeforeWakePrompt func()
	acpOnSteerQueued    func()
)

type acpHooks interface {
	bindTurn(*acpTurn, string) func()
	promptGuide() string
}

// acpDialect customizes only the provider-specific edges around the shared
// standard ACP 1.0 execution engine (launch flags, optional auth retry, and
// system-prompt attachment).
type acpDialect struct {
	LegacyHTTP             bool // Support agents that predate transport negotiation.
	LegacyLoadSession      bool // The adapter implements load without advertising it.
	HookProcessEnv         string
	ParseInput             func(json.RawMessage) map[string]any
	ToolActivity           func(string) string
	CheckTool              func(*acpTurn, acpUpdate) bool
	ID                     string
	DisplayName            string
	DefaultModel           string
	ModelsAreVariants      bool // The model list describes effort variants, not selectable routes.
	TurnIDPrefix           string
	TextIDPrefix           string
	CallIDPrefix           string
	WaitForBackgroundTools bool
	PromptUsage            func(acpTokens) TokenCount // Only when per-prompt accounting is known.
	RequireActivityOrUsage bool
	Residents              *residentTable[*acpProcess]
	ResidentKey            func(Profile) string
	ResolveProgram         func(Profile) (string, error)
	PrepareLaunch          func(RunSpec, Profile) (args []string, hookEP acpHooks, hookDir, cleanHome, storeRoot string, err error)
	AuthFingerprint        func(env map[string]string) string
	OpenCall               func(ctx context.Context, conn *acpConn, env map[string]string, open func() (json.RawMessage, error)) (json.RawMessage, error)
	WarmPrestart           func(ctx context.Context, proc *acpProcess, env map[string]string, dir string) error
	PrepareSessionParams   func(params map[string]any, systemPrompt string, force bool)
	BeginCompactionWatch   func(t *acpTurn, sessionID string) func() *int64
}

func (d *acpDialect) runtimeSession(raw json.RawMessage) acpSession {
	session := decodeACPSession(raw)
	if d != nil && d.ModelsAreVariants {
		session.Models = nil
	}
	return session
}

func (d *acpDialect) displayName() string {
	if d != nil && strings.TrimSpace(d.DisplayName) != "" {
		return d.DisplayName
	}
	return "ACP"
}

func (d *acpDialect) providerID() string {
	if d != nil && strings.TrimSpace(d.ID) != "" {
		return d.ID
	}
	return "acp"
}

func (d *acpDialect) residentKey(profile Profile) string {
	if d != nil && d.ResidentKey != nil {
		return d.ResidentKey(profile)
	}
	return strings.TrimSpace(profile.ContextKey)
}

func (d *acpDialect) isDefaultModel(model string) bool {
	return model == "" || (d != nil && d.DefaultModel != "" && model == d.DefaultModel)
}

func (d *acpDialect) openCall(ctx context.Context, conn *acpConn, env map[string]string, open func() (json.RawMessage, error)) (json.RawMessage, error) {
	if d != nil && d.OpenCall != nil {
		return d.OpenCall(ctx, conn, env, open)
	}
	return open()
}

// acpSettledRun returns a Run that never launched a turn: its events channel is
// closed and its single Outcome is ready immediately.
func acpSettledRun(outcome Outcome) *Run {
	events := make(chan Event)
	close(events)
	outcomes := make(chan Outcome, 1)
	outcomes <- outcome
	close(outcomes)
	return &Run{Events: events, Outcome: outcomes}
}

// acpRuntime manages ACP 1.0 processes for one dialect, sharing one process
// supervisor, resident pool protocol, MCP front, and session state machine.
type acpRuntime struct {
	profile Profile
	dialect *acpDialect
}

func newACPRuntime(profile Profile, dialect *acpDialect) Runtime {
	return &acpRuntime{profile: profile, dialect: dialect}
}

func acpPromptHash(prompt string) string {
	sum := sha256.Sum256([]byte(prompt))
	return hex.EncodeToString(sum[:])
}

func (r *acpRuntime) startProcess(program string, args []string, dir, name string) (*acpProcess, error) {
	if check := r.profile.CheckPluginGrant; check != nil && !check(true) {
		return nil, errors.New("local runtime plugin changed or disabled")
	}
	return startACPProcess(profileInvocation(program, nil, r.profile.Env), args, dir, r.dialect.providerID(), name, r.dialect.HookProcessEnv, r.profile.Logger, nil)
}

func (r *acpRuntime) Start(ctx context.Context, prompt string, spec RunSpec) (*Run, error) {
	name := r.dialect.displayName()
	if check := r.profile.CheckPluginGrant; check != nil && !check(false) {
		return nil, errors.New("local runtime plugin disabled")
	}
	if spec.AssignSessionID != "" {
		return nil, fmt.Errorf("%s names its own sessions", name)
	}
	if len(spec.ComputerArgs) > 0 || len(spec.AgentArgs) > 0 {
		return nil, fmt.Errorf("%s accepts no custom launch arguments", name)
	}
	if spec.Dir == "" || !filepath.IsAbs(spec.Dir) {
		return nil, fmt.Errorf("%s requires an absolute working directory", name)
	}
	if spec.PrepareOnly {
		if spec.WarmMCP {
			return nil, fmt.Errorf("%s has no MCP prepare", name)
		}
		program, err := r.dialect.ResolveProgram(r.profile)
		if err != nil {
			return nil, err
		}
		return r.prestart(ctx, spec, program, r.dialect.residentKey(r.profile))
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, fmt.Errorf("%s requires a non-empty prompt", name)
	}
	mcpConfig := mcpNamespace(spec.MCPServers)
	directServers, err := acpMCPServers(mcpConfig)
	if err != nil {
		return nil, err
	}
	mcpShape, targets, mcpEligible := residentMCPShape(mcpConfig)
	program, err := r.dialect.ResolveProgram(r.profile)
	if err != nil {
		return nil, err
	}
	key := r.dialect.residentKey(r.profile)
	fence := captureReleaseFence(r.profile)
	residents := r.dialect.Residents
	var epoch uint64
	if residents != nil {
		epoch = residents.currentEpoch()
	}
	launchArgs, hookEP, hookDir, cleanHome, storeRoot, err := r.dialect.PrepareLaunch(spec, r.profile)
	if err != nil {
		return nil, err
	}
	authFP := ""
	if r.dialect.AuthFingerprint != nil {
		authFP = r.dialect.AuthFingerprint(r.profile.Env)
	}
	wantShape := acpShapeFor(
		r.dialect.providerID(), program, launchArgs, r.profile, spec,
		authFP, hookDir, cleanHome, mcpShape, mcpEligible,
	)

	if key != "" && residents != nil && residents.enabled() {
		proc, adopted, takeErr := residents.take(key, acpMismatch(residents, r.dialect.DefaultModel, wantShape, spec), r.profile.Logger, spec.Readiness)
		if takeErr != nil {
			return nil, takeErr
		}
		if proc != nil {
			run, stale, reuseErr := r.reuse(ctx, proc, prompt, spec, mcpConfig, directServers, targets, mcpEligible, wantShape, fence, adopted)
			if reuseErr != nil || !stale {
				return run, reuseErr
			}
		}
	}

	if residents != nil {
		if err := residents.stopKey(key, r.profile.Logger, spec.Readiness); err != nil {
			return nil, err
		}
	}
	parkEligible := key != "" && mcpEligible && residents != nil && residents.enabled()
	var front *mcpFront
	servers := directServers
	if parkEligible && len(targets) > 0 {
		if front, err = newMCPFront(); err != nil {
			return nil, fmt.Errorf("%s MCP front could not start: %w", name, err)
		}
		if err = front.Bind(targets); err != nil {
			front.Close()
			return nil, err
		}
		rewritten, rewriteErr := front.Rewrite(mcpConfig)
		if rewriteErr != nil {
			front.Close()
			return nil, rewriteErr
		}
		if servers, err = acpMCPServers(rewritten); err != nil {
			front.Close()
			return nil, err
		}
	}
	var releaseTemp func() error
	if r.profile.RetainProcessTemp != nil {
		if releaseTemp, err = r.profile.RetainProcessTemp(); err != nil {
			front.Close()
			return nil, fmt.Errorf("%s process temp directory could not be retained: %w", name, err)
		}
	}
	runCtx, cancel := budgetContext(ctx, spec.Budget)
	proc, err := r.startProcess(program, launchArgs, spec.Dir, name)
	if err != nil {
		cancel()
		front.Close()
		if releaseTemp != nil {
			_ = releaseTemp()
		}
		return nil, err
	}
	proc.res.bind(key, r.profile)
	if residents != nil {
		proc.res.bindEpoch(epoch)
	}
	proc.runtimeHome = cleanHome
	proc.front = front
	proc.hookEP = hookEP
	proc.storeRoot = storeRoot
	proc.releaseTemp = releaseTemp
	var parkShape *acpShape
	if parkEligible {
		parkShape = wantShape
	}
	turn := newACPTurn(runCtx, cancel, r.profile, spec, proc, r.dialect, false, false, fence, parkShape)
	if err := proc.bind(turn); err != nil {
		cancel()
		if residents != nil {
			residents.retire(proc)
		} else {
			proc.stop()
		}
		return nil, err
	}
	spec.Readiness.spawned()
	spec.Readiness.session(spec.ResumeID != "")
	go turn.drive(prompt, servers)
	return &Run{Events: turn.events, Outcome: turn.outcome, Steer: turn.steer}, nil
}

func (r *acpRuntime) prestart(ctx context.Context, spec RunSpec, program, key string) (*Run, error) {
	name := r.dialect.displayName()
	residents := r.dialect.Residents
	if key == "" || residents == nil || !residents.enabled() {
		return nil, fmt.Errorf("%w: %s residency is unavailable", ErrProviderPrepareNotEligible, name)
	}
	fence := captureReleaseFence(r.profile)
	epoch := residents.currentEpoch()
	launchArgs, hookEP, hookDir, cleanHome, storeRoot, err := r.dialect.PrepareLaunch(spec, r.profile)
	if err != nil {
		return nil, err
	}
	authFP := ""
	if r.dialect.AuthFingerprint != nil {
		authFP = r.dialect.AuthFingerprint(r.profile.Env)
	}
	wantShape := acpShapeFor(
		r.dialect.providerID(), program, launchArgs, r.profile, spec,
		authFP, hookDir, cleanHome, "", false,
	)

	live, fields := residents.peek(key, acpMismatch(residents, r.dialect.DefaultModel, wantShape, spec))
	if live && len(fields) == 0 {
		residents.touch(key)
		return acpSettledRun(Outcome{Status: statusCompleted, SessionID: spec.ResumeID}), nil
	}
	reason := "spawn"
	if live {
		reason = "incompatible"
	}
	stopped, err := residents.stopWhere(reason, func(proc *acpProcess) bool { return proc.res.key == key }, r.profile.Logger)
	for range stopped {
		spec.Readiness.recycled(reason, fields)
	}
	if err != nil {
		return nil, err
	}

	var releaseTemp func() error
	if r.profile.RetainProcessTemp != nil {
		if releaseTemp, err = r.profile.RetainProcessTemp(); err != nil {
			return nil, fmt.Errorf("%s process temp directory could not be retained: %w", name, err)
		}
	}
	proc, err := r.startProcess(program, launchArgs, spec.Dir, name)
	if err != nil {
		if releaseTemp != nil {
			_ = releaseTemp()
		}
		return nil, err
	}
	proc.res.bind(key, r.profile)
	proc.res.bindEpoch(epoch)
	proc.runtimeHome = cleanHome
	proc.hookEP = hookEP
	proc.storeRoot = storeRoot
	proc.releaseTemp = releaseTemp
	spec.Readiness.spawned()

	caps, err := acpInitializeNamed(ctx, proc.conn, name)
	if err != nil {
		residents.retire(proc)
		return nil, fmt.Errorf("initialize %s pre-start: %w", name, err)
	}
	if !caps.supportsPrestart() {
		residents.retire(proc)
		return nil, fmt.Errorf("%w: %s ACP server lacks session list or resume support", ErrProviderPrepareNotEligible, name)
	}
	if r.dialect.WarmPrestart != nil {
		if err := r.dialect.WarmPrestart(ctx, proc, r.profile.Env, spec.Dir); err != nil {
			residents.retire(proc)
			return nil, err
		}
	}
	proc.caps = caps
	proc.shape = wantShape
	// A revocation during startup finds nothing parked to stop, so check again
	// once the process is visible to it.
	if !residents.park(proc, fence, true, r.profile.Logger, spec.Readiness) || !proc.shape.active() {
		residents.retire(proc)
		return nil, fmt.Errorf("%s provider prepare could not park the process", name)
	}
	return acpSettledRun(Outcome{Status: statusCompleted, SessionID: spec.ResumeID, Parked: true}), nil
}

// reuse runs a turn on a taken resident process. stale reports that the
// process could not be reused and the caller should fall back to a cold spawn.
func (r *acpRuntime) reuse(
	ctx context.Context, proc *acpProcess, prompt string, spec RunSpec,
	mcpConfig json.RawMessage, directServers []any, targets map[string]string, mcpEligible bool,
	wantShape *acpShape, fence releaseFence, adopted bool,
) (run *Run, stale bool, err error) {
	name := r.dialect.displayName()
	residents := r.dialect.Residents
	retireStale := func() (*Run, bool, error) {
		residents.note(proc.res.loggerOr(r.profile.Logger), proc, "recycled", "stale", nil, false)
		spec.Readiness.recycled("stale", nil)
		if !residents.retire(proc) {
			return nil, false, errResidentRecycleUnconfirmed
		}
		return nil, true, nil
	}
	if !proc.alive() {
		return retireStale()
	}
	var servers []any
	var parkShape *acpShape
	if mcpEligible {
		parkShape = wantShape
	}
	if adopted {
		switch {
		case mcpEligible && len(targets) > 0:
			front, frontErr := newMCPFront()
			if frontErr != nil {
				residents.retire(proc)
				return nil, false, fmt.Errorf("%s MCP front could not start: %w", name, frontErr)
			}
			if bindErr := front.Bind(targets); bindErr != nil {
				front.Close()
				residents.retire(proc)
				return nil, false, bindErr
			}
			rewritten, rewriteErr := front.Rewrite(mcpConfig)
			if rewriteErr != nil {
				front.Close()
				residents.retire(proc)
				return nil, false, rewriteErr
			}
			servers, err = acpMCPServers(rewritten)
			if err != nil {
				front.Close()
				residents.retire(proc)
				return nil, false, err
			}
			proc.front = front
		case mcpEligible:
			servers = []any{}
		default:
			servers = directServers
			parkShape = nil
		}
	} else {
		if len(targets) > 0 {
			if proc.front == nil {
				return retireStale()
			}
			if err := proc.front.Bind(targets); err != nil {
				residents.retire(proc)
				return nil, false, err
			}
		}
		servers = nil
	}
	runCtx, cancel := budgetContext(ctx, spec.Budget)
	turn := newACPTurn(runCtx, cancel, r.profile, spec, proc, r.dialect, true, adopted, fence, parkShape)
	if err := proc.bind(turn); err != nil {
		cancel()
		if !adopted {
			proc.front.Unbind()
		}
		return retireStale()
	}
	go turn.drive(prompt, servers)
	return &Run{Events: turn.events, Outcome: turn.outcome, Steer: turn.steer}, false, nil
}

func newACPTurn(
	runCtx context.Context, cancel context.CancelFunc, profile Profile, spec RunSpec, proc *acpProcess,
	dialect *acpDialect, reused, adopted bool, fence releaseFence, parkShape *acpShape,
) *acpTurn {
	turnPrefix := "acp-turn-"
	if dialect != nil && dialect.TurnIDPrefix != "" {
		turnPrefix = dialect.TurnIDPrefix
	}
	var hookEP acpHooks
	if proc != nil {
		hookEP = proc.hookEP
	}
	return &acpTurn{
		profile: profile, spec: spec, proc: proc, dialect: dialect, runCtx: runCtx, cancel: cancel,
		reused: reused, adopted: adopted, fence: fence, parkShape: parkShape,
		turnID: turnPrefix + piRandomHex(12),
		hookEP: hookEP,
		events: make(chan Event, acpEventBuffer), outcome: make(chan Outcome, 1),
		wakeCh: make(chan struct{}, 1), settleCh: make(chan struct{}), done: make(chan struct{}),
		tools: map[string]BackgroundTool{}, daemonTools: map[string]bool{}, phase: "running",
		requests: newModelRequestClock(GranularityDelta),
	}
}

type acpSteer struct {
	text    string
	done    chan error
	claimed bool
	once    sync.Once
}

func (s *acpSteer) resolve(err error) {
	s.once.Do(func() { s.done <- err })
}

// acpTurn is the one prompt of an Operation.
type acpTurn struct {
	profile     Profile
	spec        RunSpec
	proc        *acpProcess
	dialect     *acpDialect
	runCtx      context.Context
	cancel      context.CancelFunc
	reused      bool
	adopted     bool
	compaction  bool
	fence       releaseFence
	parkShape   *acpShape
	turnID      string
	hookEP      acpHooks
	shellTextOS string

	events       chan Event
	outcome      chan Outcome
	wakeCh       chan struct{}
	settleCh     chan struct{}
	settleOnce   sync.Once
	done         chan struct{}
	emitMu       sync.RWMutex
	eventsClosed bool
	requests     *modelRequestClock

	mu sync.Mutex
	// prompting is set once session/prompt is sent; updates before it are
	// the history session/load replays and belong to earlier turns.
	prompting bool
	// replayedPrompts counts the user prompts session/load replayed.
	replayedPrompts int
	// background is set when the turn enters background wait so the process is
	// never parked with a background continuation in flight.
	background bool
	// fullyIdle is set when the runtime's Stop hook reports fullyIdle=true, so
	// unclosed ACP tool records do not force a 30-minute background wait.
	fullyIdle bool
	// backgroundSettled is set when a background wait is settled early (either
	// daemon-only tools or a confirmed final Room reply with shell-only open
	// commands).
	backgroundSettled bool
	// backgroundReplyChecked suppresses duplicate read-only StopHook queries
	// between Stop(fullyIdle=false) and end_turn when no tool activity changed.
	backgroundReplyChecked bool
	// sawActivity records whether the prompted turn observed any reasoning,
	// tool call, or plan. Some agents surface some upstream refusals as a
	// plain agent_message_chunk followed by end_turn with no usage or activity.
	sawActivity           bool
	stopHookBlocked       bool
	phase                 string
	ended                 bool
	wokenByUser           bool
	steers                []*acpSteer
	unregisterHook        func()
	sessionID             string
	appDataDir            string
	transcriptOffset      int64
	transcriptSizeChecked int64
	turnLinked            bool
	preTokens             *int64
	textID                string
	output                strings.Builder
	tools                 map[string]BackgroundTool
	// daemonTools marks open ACP tool calls explicitly started with
	// IsDaemon=true; they still stream progress/output but never hold the turn
	// in waiting_background.
	daemonTools map[string]bool
	// Last progress per started call. Keep the IDs through the turn so a repeated
	// start cannot reopen a finished activity.
	publishedTools map[string]string
	// calls holds the merged reports of each unfinished call, by its ACP ID.
	calls map[string]acpUpdate
	// lastUpdate is when the prompted session last reported anything.
	lastUpdate time.Time
}

func (t *acpTurn) displayName() string {
	return t.dialect.displayName()
}

func (t *acpTurn) providerID() string {
	return t.dialect.providerID()
}

func (t *acpTurn) textPrefix() string {
	if t.dialect != nil && t.dialect.TextIDPrefix != "" {
		return t.dialect.TextIDPrefix
	}
	return "acp-text-"
}

func (t *acpTurn) callID(native string) string {
	prefix := "acp-call-"
	if t.dialect != nil && t.dialect.CallIDPrefix != "" {
		prefix = t.dialect.CallIDPrefix
	}
	sum := sha256.Sum256([]byte(native))
	return prefix + hex.EncodeToString(sum[:])
}

func (t *acpTurn) unregister() {
	t.mu.Lock()
	unreg := t.unregisterHook
	t.unregisterHook = nil
	t.mu.Unlock()
	if unreg != nil {
		unreg()
	}
}

func (t *acpTurn) triggerWake() {
	select {
	case t.wakeCh <- struct{}{}:
	default:
	}
}

func (t *acpTurn) triggerSettle() {
	t.settleOnce.Do(func() {
		close(t.settleCh)
	})
}

func (t *acpTurn) takeSteersLocked() []*acpSteer {
	if len(t.steers) == 0 {
		return nil
	}
	steers := t.steers
	for _, s := range steers {
		s.claimed = true
	}
	t.steers = nil
	return steers
}

func (t *acpTurn) rejectSteersLocked() {
	name := t.displayName()
	for _, s := range t.steers {
		s.resolve(&SteerError{
			Effect:         "definitely_not_applied",
			Reason:         "no_active_turn",
			ExpectedTurnID: t.turnID,
			ActualTurnID:   "",
			Message:        name + " turn ended before applying the steered input",
		})
	}
	t.steers = nil
}

func (t *acpTurn) waitingToolsLocked() []BackgroundTool {
	if len(t.tools) == 0 {
		return nil
	}
	tools := make([]BackgroundTool, 0, len(t.tools))
	for id, tool := range t.tools {
		if t.daemonTools[id] {
			continue
		}
		tools = append(tools, tool)
	}
	if len(tools) == 0 {
		return nil
	}
	sort.Slice(tools, func(i, j int) bool {
		if !tools[i].StartedAt.Equal(tools[j].StartedAt) {
			return tools[i].StartedAt.Before(tools[j].StartedAt)
		}
		return tools[i].CallID < tools[j].CallID
	})
	return tools
}

func (t *acpTurn) hasWaitingToolsLocked() bool {
	for id := range t.tools {
		if !t.daemonTools[id] {
			return true
		}
	}
	return false
}

// isShellBackgroundTool reports whether an open background tool is a shell
// command rather than an orchestration primitive (such as invoke_subagent,
// run_workflow, or schedule).
func isShellBackgroundTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "run_command", "bash", "shell", "powershell", "exec_command":
		return true
	default:
		return false
	}
}

func allShellBackgroundTools(tools []BackgroundTool) bool {
	if len(tools) == 0 {
		return false
	}
	for _, tool := range tools {
		if !isShellBackgroundTool(tool.ToolName) {
			return false
		}
	}
	return true
}

func (t *acpTurn) checkBackgroundReplyConfirmed(ctx context.Context, stopHook StopHookFunc) bool {
	if stopHook == nil || ctx.Err() != nil {
		return false
	}
	decision := stopHook(ctx, StopHookRequest{
		Runtime:        t.providerID(),
		BackgroundWait: true,
	})
	return decision.ReplyConfirmed
}

func (t *acpTurn) emit(event Event) {
	if t.compaction {
		return
	}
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

func (t *acpTurn) finish(outcome Outcome) {
	t.mu.Lock()
	t.ended = true
	t.rejectSteersLocked()
	t.mu.Unlock()
	t.unregister()
	close(t.done)
	t.cancel()
	t.emitMu.Lock()
	t.eventsClosed = true
	close(t.events)
	t.emitMu.Unlock()
	t.outcome <- outcome
	close(t.outcome)
}

func (t *acpTurn) steer(ctx context.Context, request SteerRequest) (SteerAck, error) {
	if err := ctx.Err(); err != nil {
		return SteerAck{}, err
	}
	name := t.displayName()
	t.mu.Lock()
	if t.ended || t.backgroundSettled || t.runCtx.Err() != nil || request.ExpectedTurnID != t.turnID {
		ended := t.ended || t.backgroundSettled
		actual := t.turnID
		if ended {
			actual = ""
		}
		t.mu.Unlock()
		reason := "no_active_turn"
		if !ended && request.ExpectedTurnID != actual {
			reason = "target_mismatch"
		}
		return SteerAck{}, &SteerError{
			Effect:         "definitely_not_applied",
			Reason:         reason,
			ExpectedTurnID: request.ExpectedTurnID,
			ActualTurnID:   actual,
			Message:        name + " has no matching active turn",
		}
	}
	if t.providerID() == "acp" && t.phase != "waiting_background" {
		actual := t.turnID
		t.mu.Unlock()
		return SteerAck{}, &SteerError{
			Effect:         "definitely_not_applied",
			Reason:         "rejected",
			ExpectedTurnID: request.ExpectedTurnID,
			ActualTurnID:   actual,
			Message:        name + " does not support mid-turn steering",
		}
	}
	steer := &acpSteer{text: request.Input, done: make(chan error, 1)}
	t.steers = append(t.steers, steer)
	wake := t.phase == "waiting_background"
	t.mu.Unlock()
	if fn := acpOnSteerQueued; fn != nil {
		fn()
	}
	if wake {
		t.triggerWake()
	}
	select {
	case err := <-steer.done:
		if err != nil {
			return SteerAck{}, err
		}
		return SteerAck{TurnID: t.turnID}, nil
	case <-t.done:
		select {
		case err := <-steer.done:
			if err != nil {
				return SteerAck{}, err
			}
			return SteerAck{TurnID: t.turnID}, nil
		default:
		}
		return SteerAck{}, &SteerError{
			Effect:         "definitely_not_applied",
			Reason:         "no_active_turn",
			ExpectedTurnID: request.ExpectedTurnID,
			ActualTurnID:   "",
			Message:        name + " turn ended before applying the steered input",
		}
	case <-ctx.Done():
		t.mu.Lock()
		withdrawn := false
		if !steer.claimed {
			if idx := slices.Index(t.steers, steer); idx >= 0 {
				t.steers = slices.Delete(t.steers, idx, idx+1)
				withdrawn = true
			}
		}
		t.mu.Unlock()
		if withdrawn {
			return SteerAck{}, &SteerError{
				Effect:         "definitely_not_applied",
				Reason:         "no_active_turn",
				ExpectedTurnID: request.ExpectedTurnID,
				ActualTurnID:   t.turnID,
				Message:        name + " steer request was cancelled before delivery",
			}
		}
		select {
		case err := <-steer.done:
			if err != nil {
				return SteerAck{}, err
			}
			return SteerAck{TurnID: t.turnID}, nil
		case <-t.done:
			select {
			case err := <-steer.done:
				if err != nil {
					return SteerAck{}, err
				}
				return SteerAck{TurnID: t.turnID}, nil
			default:
			}
			return SteerAck{}, &SteerError{
				Effect:         "uncertain",
				Reason:         "transport",
				ExpectedTurnID: request.ExpectedTurnID,
				ActualTurnID:   "",
				Message:        name + " steer delivery could not be confirmed",
			}
		}
	}
}

func (t *acpTurn) park(outcome Outcome) bool {
	residents := t.dialect.Residents
	p := t.proc
	t.mu.Lock()
	clean := !t.background && len(t.tools) == 0 && t.sessionID != ""
	t.mu.Unlock()
	if outcome.Status != statusCompleted || t.runCtx.Err() != nil || !clean ||
		residents == nil || !p.shape.active() || !p.alive() ||
		!residents.enabled() {
		return false
	}
	p.mu.Lock()
	if t.runCtx.Err() != nil || p.res.isStopping() || p.turn != t {
		p.mu.Unlock()
		return false
	}
	p.turn = nil
	p.mu.Unlock()
	p.front.Unbind()
	// A revocation racing publication cannot see this process until it parks.
	if !residents.park(p, t.fence, false, t.profile.Logger, t.spec.Readiness) || !p.shape.active() {
		return false
	}
	t.finish(outcome)
	return true
}

func (t *acpTurn) drive(prompt string, servers []any) {
	outcome := t.exchange(prompt, servers)
	if status := interruptedStatus(t.runCtx); status != "" && outcome.Status != statusCompleted {
		outcome.Status, outcome.FailureCode, outcome.Diagnostics = status, "", RuntimeFailureDiagnostics{}
		if outcome.Error == "" {
			outcome.Error = t.displayName() + " turn was " + status
		}
		if outcome.PublicDetail == "" {
			outcome.PublicDetail = outcome.Error
		}
	}
	t.mu.Lock()
	outcome.SessionID = t.sessionID
	t.mu.Unlock()
	if t.park(outcome) {
		return
	}
	t.proc.unbind(t)
	if outcome.Status != statusAborted && t.proc.caps.SessionClose && outcome.SessionID != "" && t.proc.alive() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Second)
		_, _ = t.proc.conn.call(closeCtx, "session/close", map[string]any{"sessionId": outcome.SessionID})
		closeCancel()
	}
	exitedBeforeStop := !t.proc.alive()
	confirmed := t.proc.stop()
	outcome.ExitConfirmed = confirmed
	outcome.ExitUnconfirmed = !confirmed
	if residents := t.dialect.Residents; residents != nil {
		if confirmed {
			residents.forget(t.proc)
		} else {
			residents.hold(t.proc)
		}
	}
	if outcome.Status == statusFailed && exitedBeforeStop && t.proc.cmd != nil && t.proc.cmd.ProcessState != nil {
		mergeProcessExitDiagnostics(&outcome.Diagnostics, t.proc.cmd.ProcessState)
	}
	t.finish(outcome)
}

// acpExchange holds the synchronous state of one turn. The reader and
// resident pool only see session state published under their own locks.
type acpExchange struct {
	turn      *acpTurn
	setupCtx  context.Context // Bounds every call before the prompt.
	started   time.Time
	sessionID string
	prompt    string
}

func (x *acpExchange) failed(code, message string) Outcome {
	return Outcome{Status: statusFailed, FailureCode: code, Error: message, PublicDetail: message, ElapsedMs: time.Since(x.started).Milliseconds()}
}

// exchange opens or updates the session, applies model and thinking options,
// and runs the prompt to its stop reason.
func (t *acpTurn) exchange(prompt string, servers []any) Outcome {
	setupCtx, cancelSetup := context.WithTimeout(t.runCtx, acpSetupBudget.get())
	defer cancelSetup()
	x := acpExchange{turn: t, setupCtx: setupCtx, started: time.Now(), prompt: prompt}
	spec := t.spec
	if t.dialect.PrepareSessionParams == nil {
		spec.SystemPrompt = acpSystemInstructions(spec)
	} else {
		spec.SystemPrompt = withPluginSkills(spec.SystemPrompt, t.profile.PluginSkillPrompt)
	}
	if t.hookEP != nil {
		if spec.SystemPrompt != "" {
			spec.SystemPrompt += "\n\n"
		}
		spec.SystemPrompt += t.hookEP.promptGuide()
	}

	resumed := spec.ResumeID != ""
	startedEarly := resumed && spec.ExposeTurnStarted
	if startedEarly {
		t.started(spec.ResumeID, x.started)
	}

	fresh := !t.reused || t.adopted
	// A session ID restores history, but only the live process can attest
	// that a previous turn received these instructions.
	promptHash := acpPromptHash(spec.SystemPrompt)
	t.proc.mu.Lock()
	refresh := fresh || t.proc.systemPromptHash != promptHash
	t.proc.mu.Unlock()
	var failure Outcome
	if fresh {
		failure = x.openSession(spec, servers)
	} else {
		failure = x.reuseSession(spec, refresh)
	}
	if failure.Status != "" {
		return failure
	}
	if failure = x.applySessionOptions(spec, fresh); failure.Status != "" {
		return failure
	}
	if t.hookEP != nil {
		unreg := t.hookEP.bindTurn(t, x.sessionID)
		t.mu.Lock()
		t.unregisterHook = unreg
		t.mu.Unlock()
	}
	defer t.unregister()

	if t.dialect.PrepareSessionParams == nil {
		if !refresh {
			spec.SystemPrompt = ""
		}
		x.prompt = acpExternalPrompt(prompt, spec, t.profile.PluginSkillPrompt)
	}

	t.mu.Lock()
	t.prompting = true
	t.mu.Unlock()
	if !startedEarly {
		t.started(x.sessionID, time.Now())
	}

	outcome := x.runPrompt()
	if outcome.Status == statusCompleted {
		t.proc.mu.Lock()
		t.proc.systemPromptHash = promptHash
		t.proc.mu.Unlock()
	}
	return outcome
}

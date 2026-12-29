package native

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

var errACPWake = errors.New("ACP turn woken by user input")

// acpQuietWindow is how long a session with no open tool call must
// stay silent before a background continuation counts as finished. Tests lower it.
var acpQuietWindow = 15 * time.Second

// acpBackgroundLimit bounds background continuation wait. Tests lower it.
var acpBackgroundLimit = 30 * time.Minute

// acpSettleCancelWait bounds waiting for a prompt response carrying usage after
// settling a background-waiting prompt via session/cancel. Tests lower it.
var acpSettleCancelWait = 2 * time.Second

type acpPromptResult struct {
	gen uint64
	raw json.RawMessage
	err error
}

// acpPromptQueue preserves wire-order prompt replies delivered on the ACP
// reader goroutine without blocking it.
type acpPromptQueue struct {
	mu    sync.Mutex
	items []acpPromptResult
	ready chan struct{}
}

func newACPPromptQueue() *acpPromptQueue {
	return &acpPromptQueue{ready: make(chan struct{}, 1)}
}

func (q *acpPromptQueue) push(res acpPromptResult) {
	q.mu.Lock()
	q.items = append(q.items, res)
	select {
	case q.ready <- struct{}{}:
	default:
	}
	q.mu.Unlock()
}

func (q *acpPromptQueue) pop() (acpPromptResult, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return acpPromptResult{}, false
	}
	res := q.items[0]
	q.items[0] = acpPromptResult{}
	q.items = q.items[1:]
	if len(q.items) == 0 {
		q.items = nil
	} else {
		select {
		case q.ready <- struct{}{}:
		default:
		}
	}
	return res, true
}

func (x *acpExchange) runPrompt() (outcome Outcome) {
	t, sessionID := x.turn, x.sessionID
	name := t.displayName()
	modelName := t.spec.Model
	if modelName == "" {
		if t.dialect != nil && t.dialect.DefaultModel != "" {
			modelName = t.dialect.DefaultModel
		} else {
			t.proc.mu.Lock()
			modelName = t.proc.appliedModel
			t.proc.mu.Unlock()
			if modelName == "" {
				modelName = "acp"
			}
		}
	}
	totalUsage := map[string]TokenCount{}
	lastUsage := map[string]TokenCount{}
	hasUsage := false
	hasNonzeroUsage := false
	var countCompactions func() *int64
	if t.dialect != nil && t.dialect.BeginCompactionWatch != nil {
		countCompactions = t.dialect.BeginCompactionWatch(t, sessionID)
	}

	defer func() {
		t.recordTurnLink(true)
		if countCompactions != nil {
			outcome.CompactionCount = countCompactions()
		}
		if hasUsage {
			outcome.Usage = totalUsage
			outcome.LastUsage = lastUsage
		}
	}()
	promptFailed := func(err error) Outcome {
		if errors.Is(err, errACPClosed) {
			return x.failed("", name+" exited before the turn finished")
		}
		code, diag := acpErrorFailure(err)
		result := x.failed(code, name+" session/prompt failed: "+err.Error())
		result.Diagnostics = diag
		return result
	}
	queue := newACPPromptQueue()
	var releases []func()
	defer func() {
		for _, release := range releases {
			release()
		}
	}()

	var activeGen uint64
	send := func(text string) error {
		activeGen++
		release, err := t.launchPrompt(sessionID, text, activeGen, queue)
		if err == nil {
			releases = append(releases, release)
		}
		return err
	}
	if err := send(x.prompt); err != nil {
		return promptFailed(err)
	}
	var stopReason string
prompts:
	for {
		res, ok := queue.pop()
		if !ok {
			select {
			case <-queue.ready:
				continue
			case <-t.settleCh:
				t.cancelPrompt(sessionID)
				stopReason = "end_turn"
				grace := time.NewTimer(acpSettleCancelWait)
			drainSettled:
				for {
					if res, ok := queue.pop(); ok {
						if res.err == nil {
							_, gotUsage, nonzeroUsage := t.recordPromptUsage(modelName, res.raw, totalUsage, lastUsage)
							hasUsage = hasUsage || gotUsage
							hasNonzeroUsage = hasNonzeroUsage || nonzeroUsage
						}
						if res.gen >= activeGen {
							break drainSettled
						}
						continue
					}
					select {
					case <-queue.ready:
						continue
					case <-grace.C:
						break drainSettled
					case <-t.proc.conn.closed:
						break drainSettled
					case <-t.runCtx.Done():
						break drainSettled
					}
				}
				grace.Stop()
				break prompts
			case <-t.wakeCh:
				if _, err := t.sendWakePrompt(send); err != nil {
					return promptFailed(err)
				}
				continue
			case <-t.runCtx.Done():
				t.cancelPrompt(sessionID)
				return x.failed("", name+" session/prompt failed: "+t.runCtx.Err().Error())
			case <-t.proc.conn.closed:
				res, ok = queue.pop()
				if !ok {
					return promptFailed(errACPClosed)
				}
			}
		}
		if res.err != nil {
			if res.gen < activeGen {
				continue
			}
			if t.runCtx.Err() != nil {
				t.cancelPrompt(sessionID)
			}
			return promptFailed(res.err)
		}
		reason, gotUsage, nonzeroUsage := t.recordPromptUsage(modelName, res.raw, totalUsage, lastUsage)
		hasUsage = hasUsage || gotUsage
		hasNonzeroUsage = hasNonzeroUsage || nonzeroUsage
		if res.gen < activeGen {
			continue
		}
		stopReason = reason
		if stopReason != "end_turn" {
			break
		}

		for {
			err := t.waitForTools()
			if errors.Is(err, errACPWake) {
				sent, sendErr := t.sendWakePrompt(send)
				if sendErr != nil {
					return promptFailed(sendErr)
				}
				if sent {
					continue prompts
				}
				// A queued steer can be withdrawn before the wake is claimed.
				continue
			}
			if errors.Is(err, errACPClosed) {
				return promptFailed(err)
			}
			if err != nil {
				t.cancelPrompt(sessionID)
				stopReason = "cancelled"
			}
			break
		}
		followup := t.stopHookFollowup()
		if followup == "" {
			break
		}
		if err := send(followup); err != nil {
			return promptFailed(err)
		}
	}
	outcome.ElapsedMs = time.Since(x.started).Milliseconds()
	t.mu.Lock()
	outcome.Output = t.output.String()
	sawActivity := t.sawActivity
	t.mu.Unlock()
	switch stopReason {
	case "end_turn":
		if t.dialect != nil && t.dialect.RequireActivityOrUsage && !hasNonzeroUsage && !sawActivity {
			outcome.Status = statusFailed
			outcome.Error = strings.TrimSpace(outcome.Output)
			if outcome.Error == "" {
				outcome.Error = name + " ended the turn without a model response"
			}
			outcome.PublicDetail = outcome.Error
			outcome.Output = ""
		} else {
			outcome.Status = statusCompleted
		}
	case "cancelled":
		outcome.Status, outcome.Error = statusAborted, name+" turn was cancelled"
	default:
		outcome.Status, outcome.Error = statusFailed, name+" stopped the turn: "+stopReason
		outcome.PublicDetail = outcome.Error
	}
	return outcome
}

func (t *acpTurn) waitForTools() error {
	if t.dialect == nil || !t.dialect.WaitForBackgroundTools {
		return nil
	}
	t.mu.Lock()
	if t.fullyIdle || t.backgroundSettled {
		stillWaiting := t.phase == "waiting_background"
		if stillWaiting {
			t.phase = "running"
		}
		t.mu.Unlock()
		if stillWaiting {
			t.emit(Event{Kind: EventBackgroundResumed, ObservedAt: time.Now(), BackgroundTrigger: "background_continuation"})
		}
		return nil
	}
	openTools := t.waitingToolsLocked()
	if len(openTools) > 0 && len(t.steers) > 0 {
		t.mu.Unlock()
		return errACPWake
	}
	checkReply := len(openTools) > 0 && !t.backgroundReplyChecked && t.spec.StopHook != nil && allShellBackgroundTools(openTools)
	stopHook := t.spec.StopHook
	if checkReply {
		t.backgroundReplyChecked = true
	}
	t.mu.Unlock()

	if checkReply && t.checkBackgroundReplyConfirmed(t.runCtx, stopHook) {
		t.mu.Lock()
		if !t.ended && t.runCtx.Err() == nil && len(t.steers) == 0 && allShellBackgroundTools(t.waitingToolsLocked()) {
			t.background = true
			t.backgroundSettled = true
			wasWaiting := t.phase == "waiting_background"
			if wasWaiting {
				t.phase = "running"
			}
			toolCount := len(t.waitingToolsLocked())
			t.mu.Unlock()
			if t.profile.Logger != nil {
				t.profile.Logger.Info("runtime.turn.background_wait_settled",
					"provider", t.providerID(), "source", "end_turn", "reason", "reply_confirmed", "tool_count", toolCount)
			}
			if wasWaiting {
				t.emit(Event{Kind: EventBackgroundResumed, ObservedAt: time.Now(), BackgroundTrigger: "background_continuation"})
			}
			return nil
		}
		t.mu.Unlock()
	}

	t.mu.Lock()
	if t.fullyIdle || t.backgroundSettled {
		stillWaiting := t.phase == "waiting_background"
		if stillWaiting {
			t.phase = "running"
		}
		t.mu.Unlock()
		if stillWaiting {
			t.emit(Event{Kind: EventBackgroundResumed, ObservedAt: time.Now(), BackgroundTrigger: "background_continuation"})
		}
		return nil
	}
	openTools = t.waitingToolsLocked()
	if len(openTools) > 0 && len(t.steers) > 0 {
		t.mu.Unlock()
		return errACPWake
	}
	wasWaiting := t.phase == "waiting_background"
	if len(openTools) > 0 {
		t.phase = "waiting_background"
		t.background = true
		t.textID = ""
		t.mu.Unlock()
		if !wasWaiting {
			t.emit(Event{Kind: EventBackgroundWaiting, ObservedAt: time.Now(), BackgroundTools: openTools})
		}
		if err := t.awaitBackgroundOrWake(); err != nil {
			return err
		}
		t.mu.Lock()
	}
	stillWaiting := t.phase == "waiting_background"
	if stillWaiting {
		t.phase = "running"
	}
	t.mu.Unlock()
	if stillWaiting {
		t.emit(Event{Kind: EventBackgroundResumed, ObservedAt: time.Now(), BackgroundTrigger: "background_continuation"})
	}

	return nil
}

func (t *acpTurn) stopHookFollowup() string {
	if t.hookEP != nil || t.spec.StopHook == nil || t.compaction || t.runCtx.Err() != nil {
		return ""
	}
	t.mu.Lock()
	if t.backgroundSettled {
		t.mu.Unlock()
		return ""
	}
	stopActive := t.stopHookBlocked
	t.mu.Unlock()
	decision := t.spec.StopHook(t.runCtx, StopHookRequest{
		Runtime:        t.providerID(),
		StopHookActive: stopActive,
	})

	reason := strings.TrimSpace(decision.Reason)
	if decision.Action != "block" || reason == "" {
		return ""
	}
	t.mu.Lock()
	t.stopHookBlocked = true
	t.textID = ""
	t.mu.Unlock()

	return reason
}

func (t *acpTurn) launchPrompt(sessionID, text string, gen uint64, queue *acpPromptQueue) (func(), error) {
	release, err := t.proc.conn.sendRequestCallback(t.runCtx, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": text}},
	}, func(frame acpFrame) {
		var rpcErr error
		if frame.Error != nil {
			rpcErr = frame.Error
		}
		queue.push(acpPromptResult{gen: gen, raw: frame.Result, err: rpcErr})
	})
	if err != nil {
		return nil, err
	}
	t.requests.begin("", time.Now())
	return release, nil
}

func (t *acpTurn) sendWakePrompt(send func(string) error) (bool, error) {
	if fn := acpBeforeWakePrompt; fn != nil {
		fn()
	}
	t.mu.Lock()
	steers := t.takeSteersLocked()
	if len(steers) == 0 {
		t.mu.Unlock()
		return false, nil
	}
	wasWaiting := t.phase == "waiting_background"
	t.phase = "running"
	t.fullyIdle = false
	t.backgroundReplyChecked = false
	t.wokenByUser = true
	t.textID = ""
	t.mu.Unlock()
	if wasWaiting {
		t.emit(Event{
			Kind:              EventBackgroundResumed,
			ObservedAt:        time.Now(),
			BackgroundTrigger: "user_input",
		})
	}
	parts := make([]string, 0, len(steers))
	for _, s := range steers {
		parts = append(parts, s.text)
	}

	if err := send(strings.Join(parts, "\n\n")); err != nil {
		name := t.displayName()
		for _, s := range steers {
			s.resolve(&SteerError{
				Effect:         "definitely_not_applied",
				Reason:         "transport",
				ExpectedTurnID: t.turnID,
				ActualTurnID:   t.turnID,
				Message:        name + " prompt wake could not be sent: " + err.Error(),
			})
		}
		return false, err
	}
	for _, s := range steers {
		s.resolve(nil)
	}
	return true, nil
}

func (t *acpTurn) recordPromptUsage(model string, raw json.RawMessage, total, last map[string]TokenCount) (string, bool, bool) {
	var result struct {
		StopReason string     `json:"stopReason"`
		Usage      *acpTokens `json:"usage"`
	}
	_ = json.Unmarshal(raw, &result)
	if result.Usage == nil || t.dialect == nil || t.dialect.PromptUsage == nil {
		return result.StopReason, false, false
	}
	count := t.dialect.PromptUsage(*result.Usage)
	prev := total[model]
	total[model] = TokenCount{
		Input:      prev.Input + count.Input,
		Output:     prev.Output + count.Output,
		CacheRead:  prev.CacheRead + count.CacheRead,
		CacheWrite: prev.CacheWrite + count.CacheWrite,
		Reasoning:  prev.Reasoning + count.Reasoning,
	}
	last[model] = count
	now := time.Now()
	response := t.requests.respond(ModelResponse{Model: model, Usage: count}, now)
	t.emit(Event{Kind: EventModelResponse, ObservedAt: now, Response: &response})
	return result.StopReason, true, result.Usage.nonzero()
}

// awaitBackgroundOrWake holds a turn that ended while a tool call still runs,
// waiting until all open tools finish and the session goes quiet, or until
// new user input wakes the turn via wakeCh.
func (t *acpTurn) awaitBackgroundOrWake() error {
	t.mu.Lock()
	open := !t.fullyIdle && !t.backgroundSettled && t.hasWaitingToolsLocked()
	t.mu.Unlock()
	if !open {
		return nil
	}
	if t.profile.Logger != nil {
		t.profile.Logger.Info("runtime.turn.background_wait", "provider", t.providerID())
	}
	limit := time.NewTimer(acpBackgroundLimit)
	defer limit.Stop()
	tick := time.NewTicker(acpQuietWindow / 30)
	defer tick.Stop()
	for {
		select {
		case <-t.settleCh:
			return nil
		case <-t.wakeCh:
			return errACPWake
		case <-t.runCtx.Done():
			return t.runCtx.Err()
		case <-t.proc.conn.closed:
			return errACPClosed
		case <-limit.C:
			if t.profile.Logger != nil {
				t.profile.Logger.Warn("runtime.turn.background_limit", "provider", t.providerID())
			}
			return nil
		case <-tick.C:
		}
		t.mu.Lock()
		settled := t.fullyIdle || t.backgroundSettled || (!t.hasWaitingToolsLocked() && time.Since(t.lastUpdate) >= acpQuietWindow)
		t.mu.Unlock()
		if settled {
			return nil
		}
	}
}

func (t *acpTurn) cancelPrompt(sessionID string) {
	_ = t.proc.conn.notify("session/cancel", map[string]any{"sessionId": sessionID})
}

type acpTokens struct {
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	ThoughtTokens     int64 `json:"thoughtTokens"`
	CachedReadTokens  int64 `json:"cachedReadTokens"`
	CachedWriteTokens int64 `json:"cachedWriteTokens"`
}

func (u acpTokens) nonzero() bool {
	return u.InputTokens > 0 || u.OutputTokens > 0 || u.ThoughtTokens > 0 || u.CachedReadTokens > 0 || u.CachedWriteTokens > 0
}

// count maps per-prompt usage for dialects where inputTokens excludes
// cachedReadTokens and cachedWriteTokens, while thoughtTokens are reported
// separately from outputTokens and merged into Output.
func (u acpTokens) count() TokenCount {
	return TokenCount{
		Input:      max(u.InputTokens, 0),
		Output:     max(u.OutputTokens, 0) + max(u.ThoughtTokens, 0),
		CacheRead:  max(u.CachedReadTokens, 0),
		CacheWrite: max(u.CachedWriteTokens, 0),
		Reasoning:  max(u.ThoughtTokens, 0),
	}
}

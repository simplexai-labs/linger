package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	// sessionCompactTimeout matches how long the Agent Service waits for the
	// receipt of one compaction.
	sessionCompactTimeout = 10 * time.Minute

	// maxCanceledSessionCompactTombstones bounds cancel-before-registration
	// memory so out-of-order compact_id cancellations cannot grow unboundedly.
	maxCanceledSessionCompactTombstones = 512
)

// sessionCompact is the Daemon's record of one in-flight session compaction for an
// execution Context. Its process is outside the resident table until done
// closes, when it is parked back or retired.
type sessionCompact struct {
	id          string
	agentID     string
	runtimeType string
	contextKey  string
	startedAt   time.Time
	cancel      context.CancelFunc
	done        chan struct{}
}

type sessionCompactTombstone struct {
	id  string
	gen uint64
}

// parkedSession is a parked native process taken out for one compaction.
type parkedSession interface {
	CompactWithPrepare(ctx context.Context, instructions string, prepare func(ctx context.Context, modelID string) error) native.CompactResult
}

func takeNativeParkedSession(runtimeType, contextKey string) parkedSession {
	if session := native.TakeParkedSession(runtimeType, contextKey); session != nil {
		return session
	}
	return nil
}

type sessionCompactRequest struct {
	CompactID    string                   `json:"compact_id"`
	Instructions string                   `json:"instructions"`
	Scheduling   *wire.SchedulingMetadata `json:"scheduling,omitempty"`
}

// handleSessionCompactCancel cancels one in-flight compaction by compact_id, or
// records a generation-aware cancel tombstone if execute:session_compact has not
// registered yet.
func (d *Daemon) handleSessionCompactCancel(command protocol.Command) error {
	var cancel wire.SessionCompactCancel
	if err := json.Unmarshal(command.Payload, &cancel); err != nil {
		return fmt.Errorf("decode session compaction cancel: %w", err)
	}
	if strings.TrimSpace(cancel.CompactID) == "" {
		return errors.New("session compaction cancel is incomplete")
	}
	reason := strings.TrimSpace(cancel.Reason)
	if reason == "" {
		reason = "remote_cancel"
	}
	d.cancelSessionCompactByID(cancel.CompactID, reason)
	return nil
}

// handleSessionCompact compacts only the process already parked for the
// Context. It never starts a process and takes no Operation slot; the take and
// the in-flight entry are admitted under admissionMu, so a start or release of
// the Context either sees the entry or finds the Context busy.
func (d *Daemon) handleSessionCompact(ctx context.Context, stream transport.Stream, command protocol.Command) error {
	var request sessionCompactRequest
	if err := json.Unmarshal(command.Payload, &request); err != nil {
		return fmt.Errorf("decode session compaction: %w", err)
	}
	if request.CompactID == "" || command.ExecutionContextKey == "" {
		return errors.New("session compaction is incomplete")
	}
	key := command.ExecutionContextKey
	receivedAt := time.Now()
	slog.Info("runner.session.compact", "phase", "received", "compact_id", request.CompactID,
		"execution_context_key", key, "agent_id", command.AgentID, "runtime_type", command.RuntimeType)
	d.admissionMu.Lock()
	if activeEntry := d.sessionCompactByID(request.CompactID); activeEntry != nil {
		// Duplicate compact_id while already running: NEVER emit a synthetic
		// no_process receipt carrying the live compact_id, because Node correlates
		// receipts by compact_id and would prematurely settle or abort the active
		// compaction waiter and release its ModelLease while still running.
		d.admissionMu.Unlock()
		slog.Warn("runner.session.compact", "phase", "duplicate_active_ignored",
			"compact_id", request.CompactID, "execution_context_key", key,
			"active_context_key", activeEntry.contextKey)
		return nil
	}
	if d.consumeCanceledSessionCompactID(request.CompactID) {
		d.admissionMu.Unlock()
		return d.sendSessionCompacted(ctx, stream, command, request.CompactID,
			native.CompactResult{Outcome: "canceled", Reason: "Session compaction was canceled before starting"}, time.Since(receivedAt))
	}
	reason := d.sessionCompactBlocked(command)
	var session parkedSession
	if reason == "" {
		if session = d.takeParkedSession(command.RuntimeType, key); session == nil {
			reason = "No process is parked for this Context"
		}
	}
	if reason != "" {
		d.admissionMu.Unlock()
		return d.sendSessionCompacted(ctx, stream, command, request.CompactID,
			native.CompactResult{Outcome: "no_process", Reason: reason}, time.Since(receivedAt))
	}
	compactCtx, cancel := context.WithTimeout(ctx, sessionCompactTimeout)
	_, roomID, _ := parseMetaRoomContextKey(key)
	compactSched := schedulingFromWire(
		request.Scheduling,
		request.CompactID,
		key,
		roomID,
		"compact",
		"background",
		schedulingIntPtr(20),
	)
	if compactSched != nil {
		compactCtx = native.WithSchedulingMetadata(compactCtx, compactSched)
	}
	entry := &sessionCompact{
		id: request.CompactID, agentID: command.AgentID, runtimeType: command.RuntimeType, contextKey: key, startedAt: receivedAt,
		cancel: cancel, done: make(chan struct{}),
	}
	d.sessionCompactMu.Lock()
	// Recheck tombstone under sessionCompactMu in case cancelSessionCompactByID
	// raced between admission check and registration.
	if d.consumeCanceledSessionCompactIDLocked(request.CompactID) {
		entry.cancel()
	}
	if d.sessionCompactsByID == nil {
		d.sessionCompactsByID = make(map[string]*sessionCompact)
	}
	d.sessionCompacts[key] = entry
	d.sessionCompactsByID[entry.id] = entry
	d.sessionCompactMu.Unlock()
	d.cancelProviderPrepares(providerPrepareParkedOnlyForContext(command.ExecutionContextKey), "session_compact")
	d.cancelRoomPrefixWarmup()
	d.admissionMu.Unlock()

	d.preparationWG.Add(1)
	go func() {
		defer d.preparationWG.Done()
		d.runSessionCompact(compactCtx, stream, command, request.Instructions, session, entry)
	}()
	return nil
}

// sessionCompactBlocked names why the Context cannot compact now. The Agent
// Service compacts only an idle Context, so a busy Context is defensive. The
// caller holds admissionMu.
func (d *Daemon) sessionCompactBlocked(command protocol.Command) string {
	if !d.runtimeEnabled(command.RuntimeType) {
		return "Runtime is not enabled on this Computer"
	}
	if d.draining {
		return "Local Computer Daemon is draining"
	}
	if d.runtimeCleanupUnconfirmed(command.RuntimeType) {
		return cleanupUnconfirmedMessage
	}
	key := command.ExecutionContextKey
	d.activeMu.Lock()
	stopped := d.locallyStopped[command.AgentID]
	busy := false
	for _, active := range d.activeOperations {
		busy = busy || active.identity.ExecutionContextKey == key
	}
	d.activeMu.Unlock()
	if stopped {
		return "Agent Runner is locally stopped"
	}
	if busy || d.providerPrepareInFlight(key) || d.sessionCompactInFlight(key) {
		return "Context is busy"
	}
	return ""
}

func (d *Daemon) runSessionCompact(ctx context.Context, stream transport.Stream, command protocol.Command, instructions string, session parkedSession, entry *sessionCompact) {
	slog.Info("runner.session.compact", "phase", "started", "compact_id", entry.id, "execution_context_key", entry.contextKey)
	result := d.executeSessionCompact(ctx, command.RuntimeType, instructions, session)
	entry.cancel()
	d.sessionCompactMu.Lock()
	if d.sessionCompacts[entry.contextKey] == entry {
		delete(d.sessionCompacts, entry.contextKey)
	}
	d.sessionCompactMu.Unlock()
	if err := d.sendSessionCompacted(context.WithoutCancel(ctx), stream, command, entry.id, result, time.Since(entry.startedAt)); err != nil {
		slog.Debug("runner.session.compact receipt unavailable", "compact_id", entry.id)
	}
	// Retain compact_id correlation across authoritative receipt dispatch so a
	// replay arriving before the receipt is sent cannot emit a competing receipt.
	d.sessionCompactMu.Lock()
	if d.sessionCompactsByID[entry.id] == entry {
		delete(d.sessionCompactsByID, entry.id)
	}
	d.sessionCompactMu.Unlock()
	close(entry.done)
}

// executeSessionCompact compacts session. For Pi, model gateway and local model
// readiness run off admissionMu only after local pre-flight checks confirm
// compaction will proceed, and a local model use lease is held for the duration
// of compaction so idle auto-unload cannot evict the model mid-call.
func (d *Daemon) executeSessionCompact(ctx context.Context, runtimeType, instructions string, session parkedSession) native.CompactResult {
	var releaseLocalModel func()
	defer func() {
		if releaseLocalModel != nil {
			releaseLocalModel()
		}
	}()
	var prepare func(ctx context.Context, modelID string) error
	if runtimeType == "pi" {
		prepare = func(prepareCtx context.Context, modelID string) error {
			_, err := d.ensureModelGateway(prepareCtx, "pi", modelID, false)
			if err == nil && modelID != "" {
				if releaseLocalModel != nil {
					releaseLocalModel()
				}
				releaseLocalModel = d.acquireLocalModelUse("pi", modelID)
				_, err = d.ensureLocalModel(prepareCtx, "pi", modelID)
			}
			return err
		}
	}
	return session.CompactWithPrepare(ctx, instructions, prepare)
}

func (d *Daemon) sessionCompactInFlight(contextKey string) bool {
	d.sessionCompactMu.Lock()
	defer d.sessionCompactMu.Unlock()
	return d.sessionCompacts[contextKey] != nil
}

func (d *Daemon) sessionCompactByID(compactID string) *sessionCompact {
	if compactID == "" {
		return nil
	}
	d.sessionCompactMu.Lock()
	defer d.sessionCompactMu.Unlock()
	return d.sessionCompactsByID[compactID]
}

func (d *Daemon) sessionCompactIDInFlight(compactID string) bool {
	return d.sessionCompactByID(compactID) != nil
}

func (d *Daemon) consumeCanceledSessionCompactID(compactID string) bool {
	if compactID == "" {
		return false
	}
	d.sessionCompactMu.Lock()
	defer d.sessionCompactMu.Unlock()
	return d.consumeCanceledSessionCompactIDLocked(compactID)
}

func (d *Daemon) consumeCanceledSessionCompactIDLocked(compactID string) bool {
	if _, ok := d.canceledSessionCompactIDs[compactID]; !ok {
		return false
	}
	delete(d.canceledSessionCompactIDs, compactID)
	return true
}

// cancelSessionCompactByID cancels one in-flight compaction by compact_id, or records
// a bounded generation-checked cancel-before-registration tombstone if the command has
// not registered yet. Callers wait on the returned done channels outside sessionCompactMu.
func (d *Daemon) cancelSessionCompactByID(compactID, source string) []chan struct{} {
	compactID = strings.TrimSpace(compactID)
	if compactID == "" {
		return nil
	}
	d.sessionCompactMu.Lock()
	defer d.sessionCompactMu.Unlock()
	if entry := d.sessionCompactsByID[compactID]; entry != nil {
		entry.cancel()
		slog.Info("runner.session.compact", "phase", "cancel_requested", "compact_id", entry.id,
			"execution_context_key", entry.contextKey, "cancellation_source", source)
		return []chan struct{}{entry.done}
	}
	if d.canceledSessionCompactIDs == nil {
		d.canceledSessionCompactIDs = make(map[string]uint64)
	}
	if _, exists := d.canceledSessionCompactIDs[compactID]; !exists {
		d.canceledSessionCompactGen++
		gen := d.canceledSessionCompactGen
		// Compact stale/consumed FIFO entries first before evicting a live tombstone.
		for len(d.canceledSessionCompactIDs) >= maxCanceledSessionCompactTombstones && len(d.canceledSessionCompactSeq) > 0 {
			evict := d.canceledSessionCompactSeq[0]
			d.canceledSessionCompactSeq = d.canceledSessionCompactSeq[1:]
			if curGen, ok := d.canceledSessionCompactIDs[evict.id]; ok && curGen == evict.gen {
				delete(d.canceledSessionCompactIDs, evict.id)
			}
		}
		// Bound slice length even when tombstones are repeatedly consumed without filling map.
		if len(d.canceledSessionCompactSeq) >= maxCanceledSessionCompactTombstones*2 {
			compacted := d.canceledSessionCompactSeq[:0]
			for _, item := range d.canceledSessionCompactSeq {
				if curGen, ok := d.canceledSessionCompactIDs[item.id]; ok && curGen == item.gen {
					compacted = append(compacted, item)
				}
			}
			d.canceledSessionCompactSeq = compacted
		}
		d.canceledSessionCompactIDs[compactID] = gen
		d.canceledSessionCompactSeq = append(d.canceledSessionCompactSeq, sessionCompactTombstone{id: compactID, gen: gen})
	}
	slog.Info("runner.session.compact", "phase", "cancel_tombstoned", "compact_id", compactID,
		"cancellation_source", source)
	return nil
}

// cancelSessionCompacts cancels every matching in-flight compaction and returns
// what to wait for. A canceled compaction retires its process instead of
// parking it back.
func (d *Daemon) cancelSessionCompacts(match func(*sessionCompact) bool, source string) []chan struct{} {
	d.sessionCompactMu.Lock()
	defer d.sessionCompactMu.Unlock()
	var done []chan struct{}
	for _, entry := range d.sessionCompacts {
		if !match(entry) {
			continue
		}
		entry.cancel()
		done = append(done, entry.done)
		slog.Info("runner.session.compact", "phase", "cancel_requested", "compact_id", entry.id,
			"execution_context_key", entry.contextKey, "cancellation_source", source)
	}
	return done
}

// waitSessionCompacts waits until each canceled compaction has parked back or
// retired its process.
func waitSessionCompacts(ctx context.Context, done []chan struct{}) {
	for _, finished := range done {
		select {
		case <-finished:
		case <-ctx.Done():
			return
		}
	}
}

// interruptSessionCompact ends the Context's in-flight compaction before work
// that needs the Context's process or session continues.
func (d *Daemon) interruptSessionCompact(ctx context.Context, contextKey, source string) {
	waitSessionCompacts(ctx, d.cancelSessionCompacts(sessionCompactForContext(contextKey), source))
}

func sessionCompactForContext(contextKey string) func(*sessionCompact) bool {
	return func(entry *sessionCompact) bool { return entry.contextKey == contextKey }
}

func sessionCompactForAgent(agentID string) func(*sessionCompact) bool {
	return func(entry *sessionCompact) bool { return entry.agentID == agentID }
}

func sessionCompactForRuntime(runtimeType string) func(*sessionCompact) bool {
	return func(entry *sessionCompact) bool { return entry.runtimeType == runtimeType }
}

func sessionCompactAll(*sessionCompact) bool { return true }

func (d *Daemon) sendSessionCompacted(ctx context.Context, stream transport.Stream, command protocol.Command, compactID string, result native.CompactResult, duration time.Duration) error {
	payload := wire.SessionCompacted{
		Type: wire.TypeExecuted, Kind: wire.KindSessionCompact, CommandID: command.CommandID, RunnerID: command.RunnerID,
		CompactID: compactID, ExecutionContextKey: command.ExecutionContextKey, Outcome: result.Outcome,
		DurationMs: uint64(max(duration.Milliseconds(), 0)), Reason: receiptReason(redact.Text(result.Reason)),
	}
	// The Gateway closes the connection on a frame its schema rejects.
	if result.PreTokens != nil && *result.PreTokens >= 0 {
		preTokens := uint64(*result.PreTokens)
		payload.PreTokens = &preTokens
	}
	if d.sessionCompactUsage.Load() {
		if model := strings.TrimSpace(result.Model); model != "" && reportedModelPattern.MatchString(model) {
			payload.Model = model
		}
		if result.Usage != nil {
			payload.Usage = wireRunTokenCounts(*result.Usage)
		}
		if entries := wireSessionCompactedUsageEntries(result.UsageByModel); len(entries) > 0 {
			payload.UsageEntries = entries
		}
	}
	slog.Info("runner.session.compact", "phase", result.Outcome, "compact_id", compactID,
		"execution_context_key", command.ExecutionContextKey, "duration_ms", duration.Milliseconds())
	return stream.Send(ctx, protocol.Event{
		Type: protocol.EventSessionCompacted, ProtocolVersion: command.ProtocolVersion, CommandID: command.CommandID,
		SentAt: time.Now().UTC(), Payload: mustJSON(payload),
	})
}

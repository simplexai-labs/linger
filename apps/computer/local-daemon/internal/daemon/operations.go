package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

func (d *Daemon) awaitOperation(ctx context.Context, command protocol.Command, spec provider.OperationSpec, resultCh <-chan provider.Result) {
	result, ok := <-resultCh
	if !ok {
		result = provider.Result{Status: "failed", Error: "provider result channel closed without a result"}
	}
	d.finishOperation(ctx, command, spec, result)
}

func (d *Daemon) finishOperation(ctx context.Context, command protocol.Command, spec provider.OperationSpec, result provider.Result) {
	d.activeMu.Lock()
	active := d.activeOperations[command.OperationID]
	var releaseLocalModel func()
	if active != nil {
		releaseLocalModel = active.releaseLocalModel
		active.releaseLocalModel = nil
	}
	d.activeMu.Unlock()
	if releaseLocalModel != nil {
		defer releaseLocalModel()
	}
	reason := ""
	mcpCleanupUnconfirmed := false
	if active != nil {
		active.inputMu.Lock()
		active.finishing = true
		pending := make([]*pendingOperationInput, 0, len(active.pendingInputs))
		for _, input := range active.pendingInputs {
			pending = append(pending, input)
		}
		active.inputMu.Unlock()
		active.cancel(nil)
		// Finish every claimed input before committing the terminal sequence.
		// Cancellation releases native confirmation waits; reconnect alone does not.
		for _, input := range pending {
			<-input.done
			if input.failure != nil {
				// A terminal cannot overtake a missing input outcome. The input
				// worker reports fatal, stops admission and closes the Gateway;
				// the restarted Daemon reports the Operation as interrupted when
				// the Gateway sends it again.
				_ = active.mcpProxies.Close()
				return
			}
		}
		if err := active.mcpProxies.Close(); err != nil {
			result.Status, result.Error = "failed", "Local MCP cleanup failed"
			if errors.Is(err, mcpproxy.ErrCleanupUnconfirmed) {
				mcpCleanupUnconfirmed = true
				result.CleanupUnconfirmed = true
			}
		}
		d.activeMu.Lock()
		reason = active.reason
		d.activeMu.Unlock()
	}
	yieldRequested := reason == schedulerYield
	if yieldRequested {
		// A natural completion can race the scheduler's cancel. Only an
		// interrupted turn with confirmed cleanup is safe to continue.
		if result.Status != "completed" && !result.CleanupConfirmed {
			result.CleanupUnconfirmed = true
		}
		if result.Status != "aborted" && result.Status != "cancelled" {
			reason = ""
		}
	}
	// Chat starts on this Runtime as soon as a yielded Task reports its
	// terminal, so a yield whose native turn may still run must hold the
	// Runtime until background recovery confirms cleanup or escalates fatally.
	// Any other stop only reports that its cleanup is unknown.
	recordedUnclean := false
	if result.CleanupUnconfirmed && yieldRequested {
		result.Status = "failed"
		d.recordUncleanOperation(operationIdentity(command), mcpCleanupUnconfirmed)
		recordedUnclean = true
	}
	// Pi reports "cancelled" for our abort RPC and "aborted" for its own interruption.
	if spec.Provider == "pi" && result.Status == "aborted" && result.CleanupConfirmed && (reason == "" || yieldRequested) {
		reason = "runtime_aborted"
	}
	terminalType := protocol.EventOperationCompleted
	if reason != "" && !result.CleanupUnconfirmed {
		terminalType = protocol.EventOperationCancelled
	} else if result.Status != "completed" {
		terminalType = protocol.EventOperationFailed
		classified := provider.ClassifyExecutionFailure(spec.Provider, spec.CodexVersion, result.Status, result.FailureCode, result.Diagnostics)
		if d.onModelUnavailable != nil && spec.Model != "" && !result.ModelLoadFailed && classified.Code == "model_unavailable" {
			d.onModelUnavailable(spec.Provider, spec.Model)
		}
		if classified.Code == "authentication_required" && d.isByokRun(spec) {
			result.FailureCode = "byok_authentication_failed"
		}
	}
	slog.Info("runner.operation.finished", "operation_id", command.OperationID, "kind", spec.OperationKind,
		"provider", spec.Provider, "status", terminalType, "provider_status", result.Status,
		"scheduler_yield_requested", yieldRequested, "failure_code", result.FailureCode,
		"error", receiptReason(redact.Text(result.Error)))
	includeDetail := d.runtimeFailureDetail.Load()
	payload := terminalPayloadFor(spec, result, includeDetail, canonicalUsageProviderFeatures)
	if terminalType == protocol.EventOperationCancelled {
		payload = terminalWithUsage(map[string]any{"reason": reason}, spec, result, canonicalUsageProviderFeatures)
	}
	terminal := withOperationIdentity(protocol.Event{
		Type:    terminalType,
		SentAt:  time.Now().UTC(),
		Payload: payload,
	}, command)
	if active != nil {
		active.inputMu.Lock()
		defer active.inputMu.Unlock()
	}
	terminal, err := d.ledger.Complete(context.WithoutCancel(ctx), operationIdentity(command), terminal)
	if errors.Is(err, ErrLedgerCapacity) {
		terminal = withOperationIdentity(protocol.Event{Type: protocol.EventOperationFailed, SentAt: time.Now().UTC(), Payload: terminalPayloadFor(spec, provider.Result{Status: "failed", Error: "Operation terminal result exceeds its reserved capacity"}, includeDetail, canonicalUsageProviderFeatures)}, command)
		terminal, err = d.ledger.Complete(context.WithoutCancel(ctx), operationIdentity(command), terminal)
	}
	if err != nil {
		d.reportFatal(fmt.Errorf("record terminal Operation %q: %w", command.OperationID, err))
		return
	}
	d.activeMu.Lock()
	if active := d.activeOperations[command.OperationID]; active != nil {
		active.terminalCommitted = true
	}
	d.activeMu.Unlock()
	d.deliverRecordedOperationEvent(context.WithoutCancel(ctx), terminal)
	d.activeMu.Lock()
	delete(d.activeOperations, command.OperationID)
	d.activeMu.Unlock()
	if recordedUnclean {
		d.startUncleanOperationRecovery()
	}
}

func (d *Daemon) handleOperationCancel(command protocol.Command) error {
	if err := d.cancelPreparedOperation(command); err != nil {
		return err
	}
	d.activeMu.Lock()
	defer d.activeMu.Unlock()
	active := d.activeOperations[command.OperationID]
	if active == nil {
		return nil
	}
	if !sameOperationIdentity(active.identity, operationIdentity(command)) {
		return ErrLedgerIdentityConflict
	}
	if active.reason == "" {
		var payload struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(command.Payload, &payload)
		if payload.Reason == "" {
			payload.Reason = "Operation cancelled"
		}
		active.reason = payload.Reason
		var cause error
		if payload.Reason == "user_stop" {
			cause = native.ErrUserStop
		}
		active.cancel(cause)
	}
	return nil
}

func (d *Daemon) activeOperationIDs() []string {
	d.activeMu.Lock()
	defer d.activeMu.Unlock()
	result := make([]string, 0, len(d.activeOperations))
	for operationID := range d.activeOperations {
		result = append(result, operationID)
	}
	sort.Strings(result)
	return result
}

func operationContextKey(identity OperationIdentity) string {
	return identity.TenantID + ":" + identity.ExecutionContextKey
}

func (d *Daemon) finishAdmissionBusy(ctx context.Context, stream transport.Stream, command protocol.Command, message string) error {
	event := withOperationIdentity(protocol.Event{
		Type: protocol.EventOperationFailed, Stage: "operation_admission", SentAt: time.Now().UTC(),
		Payload: mustJSON(map[string]any{"code": "OPERATION_CAPACITY_BUSY", "message": message, "retryable": true}),
	}, command)
	persisted, err := d.ledger.Complete(ctx, operationIdentity(command), event)
	if err != nil {
		return err
	}
	return stream.Send(ctx, persisted)
}

const (
	schedulerYield                     = "scheduler_yield"
	cleanupUnconfirmedCode             = "RUNTIME_CLEANUP_UNCONFIRMED"
	cleanupUnconfirmedMessage          = "Provider cancellation cleanup is unconfirmed"
	defaultUncleanRecoveryPollInterval = 2 * time.Second
	defaultUncleanRecoveryDeadline     = 30 * time.Second
)

type uncleanOperation struct {
	identity       OperationIdentity
	recordedAt     time.Time
	mcpUnconfirmed bool
}

// A Daemon cannot dispatch new work on a Runtime with a potentially live turn.
func (d *Daemon) runtimeCleanupUnconfirmed(runtime string) bool {
	d.activeMu.Lock()
	defer d.activeMu.Unlock()
	for _, entry := range d.uncleanOperations {
		if entry.identity.RuntimeType == runtime {
			return true
		}
	}
	return false
}

func (d *Daemon) recordUncleanOperation(identity OperationIdentity, mcpUnconfirmed bool) {
	d.admissionMu.Lock()
	d.activeMu.Lock()
	exists := false
	for i := range d.uncleanOperations {
		if d.uncleanOperations[i].identity.OperationID == identity.OperationID {
			d.uncleanOperations[i].mcpUnconfirmed = d.uncleanOperations[i].mcpUnconfirmed || mcpUnconfirmed
			exists = true
			break
		}
	}
	if !exists {
		d.uncleanOperations = append(d.uncleanOperations, uncleanOperation{
			identity:       identity,
			recordedAt:     d.now(),
			mcpUnconfirmed: mcpUnconfirmed,
		})
	}
	d.activeMu.Unlock()
	d.admissionMu.Unlock()
}

func (d *Daemon) startUncleanOperationRecovery() {
	d.admissionMu.Lock()
	d.activeMu.Lock()
	if d.closing || d.uncleanRecoveryRunning || len(d.uncleanOperations) == 0 {
		d.activeMu.Unlock()
		d.admissionMu.Unlock()
		return
	}
	d.uncleanRecoveryRunning = true
	d.cleanupWG.Add(1)
	d.activeMu.Unlock()
	d.admissionMu.Unlock()

	go func() {
		defer d.cleanupWG.Done()
		d.runUncleanOperationRecovery()
	}()
}

func (d *Daemon) snapshotUncleanOperations() []uncleanOperation {
	d.activeMu.Lock()
	defer d.activeMu.Unlock()
	if len(d.uncleanOperations) == 0 {
		return nil
	}
	return append([]uncleanOperation(nil), d.uncleanOperations...)
}

func (d *Daemon) nextUncleanRecoveryWait(pollInterval, deadline time.Duration) time.Duration {
	d.activeMu.Lock()
	defer d.activeMu.Unlock()
	if len(d.uncleanOperations) == 0 {
		return -1
	}
	now := d.now()
	wait := pollInterval
	for _, entry := range d.uncleanOperations {
		remaining := deadline - now.Sub(entry.recordedAt)
		if remaining <= 0 {
			return 0
		}
		if remaining < wait {
			wait = remaining
		}
	}
	return wait
}

func (d *Daemon) pruneUncleanOperations(operationIDs []string) {
	if len(operationIDs) == 0 {
		return
	}
	remove := make(map[string]struct{}, len(operationIDs))
	for _, id := range operationIDs {
		remove[id] = struct{}{}
	}
	d.admissionMu.Lock()
	d.activeMu.Lock()
	kept := d.uncleanOperations[:0]
	for _, entry := range d.uncleanOperations {
		if _, drop := remove[entry.identity.OperationID]; !drop {
			kept = append(kept, entry)
		}
	}
	for i := len(kept); i < len(d.uncleanOperations); i++ {
		d.uncleanOperations[i] = uncleanOperation{}
	}
	d.uncleanOperations = kept
	d.activeMu.Unlock()
	d.admissionMu.Unlock()
}

func (d *Daemon) probeUncleanOperation(ctx context.Context, entry uncleanOperation) bool {
	if d.probeUncleanCleanup != nil {
		return d.probeUncleanCleanup(ctx, entry.identity)
	}
	// MCP proxy Close uses sync.Once and already failed to confirm local child
	// cleanup, so an unconfirmed MCP proxy cannot self-heal in-process.
	if entry.mcpUnconfirmed || entry.identity.ExecutionContextKey == "" {
		return false
	}
	// Retry retiring any lingering parked/retiring resident for this Context.
	// Only positive confirmation (at least one resident retired with nil error)
	// proves the provider process exited; if none was parked, an unparked child
	// may still be running and must escalate at the recovery deadline.
	stopped, err := native.StopParkedResidentsForContext(entry.identity.ExecutionContextKey)
	return err == nil && stopped > 0
}

func (d *Daemon) runUncleanOperationRecovery() {
	pollInterval := d.uncleanRecoveryPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultUncleanRecoveryPollInterval
	}
	deadline := d.uncleanRecoveryDeadline
	if deadline <= 0 {
		deadline = defaultUncleanRecoveryDeadline
	}
	recoveryCtx, cancelRecovery := context.WithCancel(context.Background())
	defer cancelRecovery()
	stopDrainWatch := make(chan struct{})
	defer close(stopDrainWatch)
	go func() {
		select {
		case <-d.drainCh:
			cancelRecovery()
		case <-stopDrainWatch:
		}
	}()

	for {
		wait := d.nextUncleanRecoveryWait(pollInterval, deadline)
		if wait < 0 {
			d.activeMu.Lock()
			if len(d.uncleanOperations) == 0 {
				d.uncleanRecoveryRunning = false
				d.activeMu.Unlock()
				return
			}
			d.activeMu.Unlock()
			continue
		}
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-d.drainCh:
				timer.Stop()
				d.activeMu.Lock()
				d.uncleanRecoveryRunning = false
				d.activeMu.Unlock()
				return
			case <-timer.C:
			}
		}
		if recoveryCtx.Err() != nil {
			d.activeMu.Lock()
			d.uncleanRecoveryRunning = false
			d.activeMu.Unlock()
			return
		}

		snapshot := d.snapshotUncleanOperations()
		if len(snapshot) == 0 {
			d.activeMu.Lock()
			if len(d.uncleanOperations) == 0 {
				d.uncleanRecoveryRunning = false
				d.activeMu.Unlock()
				return
			}
			d.activeMu.Unlock()
			continue
		}

		var recovered []string
		var expired *uncleanOperation
		for _, entry := range snapshot {
			if recoveryCtx.Err() != nil {
				d.activeMu.Lock()
				d.uncleanRecoveryRunning = false
				d.activeMu.Unlock()
				return
			}
			if d.probeUncleanOperation(recoveryCtx, entry) {
				recovered = append(recovered, entry.identity.OperationID)
				slog.Info("runner.operation.unclean_recovered",
					"operation_id", entry.identity.OperationID,
					"runtime_type", entry.identity.RuntimeType,
					"elapsed_ms", d.now().Sub(entry.recordedAt).Milliseconds())
				continue
			}
			if d.now().Sub(entry.recordedAt) >= deadline && expired == nil {
				copyEntry := entry
				expired = &copyEntry
			}
		}

		if len(recovered) > 0 {
			d.pruneUncleanOperations(recovered)
		}

		if expired != nil {
			select {
			case <-d.drainCh:
				d.activeMu.Lock()
				d.uncleanRecoveryRunning = false
				d.activeMu.Unlock()
				return
			default:
			}
			slog.Error("runner.operation.unclean_recovery_timeout",
				"operation_id", expired.identity.OperationID,
				"runtime_type", expired.identity.RuntimeType,
				"mcp_unconfirmed", expired.mcpUnconfirmed,
				"deadline_ms", deadline.Milliseconds())
			d.activeMu.Lock()
			d.uncleanRecoveryRunning = false
			d.activeMu.Unlock()
			d.reportFatal(fmt.Errorf("unclean runtime operation %q (%s) cleanup remained unconfirmed after %s",
				expired.identity.OperationID, expired.identity.RuntimeType, deadline))
			return
		}
	}
}

// Operation failure codes for a start this Computer refused.
const (
	operationCodeRunnerStopped     = "RUNNER_STOPPED"
	operationCodeRuntimeNotEnabled = "RUNTIME_NOT_ENABLED"
	operationCodeExecutionFailed   = "RUNTIME_EXECUTION_FAILED"
)

func (d *Daemon) finishFailure(ctx context.Context, stream transport.Stream, command protocol.Command, code, message string) error {
	event := withOperationIdentity(protocol.Event{
		Type:   protocol.EventOperationFailed,
		SentAt: time.Now().UTC(),
		Payload: mustJSON(map[string]any{
			"code": code, "message": message, "retryable": false,
		}),
	}, command)
	if command.OperationID != "" {
		persisted, err := d.ledger.Complete(ctx, operationIdentity(command), event)
		if err != nil {
			return err
		}
		event = persisted
	}
	return stream.Send(ctx, event)
}

// payloadType decodes only the top-level type of an event payload for logging.
func payloadType(payload json.RawMessage) string {
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &head) != nil {
		return ""
	}
	return head.Type
}

func withOperationIdentity(event protocol.Event, command protocol.Command) protocol.Event {
	event.CommandID = command.CommandID
	event.ProtocolVersion = command.ProtocolVersion
	event.HostAccess = command.HostAccess
	event.TenantID = command.TenantID
	event.OwnerActorID = command.OwnerActorID
	event.RegistrationID = command.RegistrationID
	event.AssignmentRevision = command.AssignmentRevision
	event.AgentID = command.AgentID
	event.OperationID = command.OperationID
	event.ConnectionEpoch = command.ConnectionEpoch
	event.RunnerRevision = command.RunnerRevision
	event.Generation = command.Generation
	event.ExecutionLeaseID = command.ExecutionLeaseID
	event.RunnerID = command.RunnerID
	event.ExecutionContextKey = command.ExecutionContextKey
	event.RuntimeInstanceID = command.RuntimeInstanceID
	event.ContextViewRef = append(json.RawMessage(nil), command.ContextViewRef...)
	event.WorkspaceGrantID = command.WorkspaceGrantID
	event.RuntimeType = command.RuntimeType
	return event
}

func operationIdentity(command protocol.Command) OperationIdentity {
	identity := OperationIdentity{
		ProtocolVersion:     command.ProtocolVersion,
		HostAccess:          command.HostAccess,
		TenantID:            command.TenantID,
		RunnerID:            command.RunnerID,
		OwnerActorID:        command.OwnerActorID,
		RegistrationID:      command.RegistrationID,
		AssignmentRevision:  command.AssignmentRevision,
		AgentID:             command.AgentID,
		OperationID:         command.OperationID,
		ConnectionEpoch:     command.ConnectionEpoch,
		RunnerRevision:      command.RunnerRevision,
		Generation:          command.Generation,
		ExecutionLeaseID:    command.ExecutionLeaseID,
		WorkspaceGrantID:    command.WorkspaceGrantID,
		RuntimeType:         command.RuntimeType,
		OperationKind:       command.OperationKind,
		ExecutionContextKey: command.ExecutionContextKey,
		RuntimeInstanceID:   command.RuntimeInstanceID,
		ContextViewRef:      string(command.ContextViewRef),
	}
	if command.Type == protocol.CommandOperationStart {
		if digest, err := commandDigest(command); err == nil {
			identity.StartCommandDigest = digest
		}
	}
	return identity
}

// downgradeUnsupportedFailureCode rewrites newly added failure codes
// ("byok_authentication_failed") to their backward-compatible fallback
// ("authentication_required") on operation.failed events when delivering or
// replaying to an Agent Service whose welcome omitted the matching feature flag.
func downgradeUnsupportedFailureCode(event protocol.Event, allowByokAuthFailed bool) protocol.Event {
	if allowByokAuthFailed || event.Type != protocol.EventOperationFailed || len(event.Payload) == 0 {
		return event
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(event.Payload, &top) != nil {
		return event
	}
	rawFailure, ok := top["failure"]
	if !ok {
		return event
	}
	var failure map[string]json.RawMessage
	if json.Unmarshal(rawFailure, &failure) != nil {
		return event
	}
	var code string
	if json.Unmarshal(failure["code"], &code) != nil || code != "byok_authentication_failed" {
		return event
	}
	failure["code"] = json.RawMessage(`"authentication_required"`)
	encodedFailure, err := json.Marshal(failure)
	if err != nil {
		return event
	}
	top["failure"] = encodedFailure
	encoded, err := json.Marshal(top)
	if err != nil {
		return event
	}
	event.Payload = encoded
	return event
}

func terminalPayloadFor(spec provider.OperationSpec, result provider.Result, includeDetail bool, features usageProviderFeatures) json.RawMessage {
	if result.CleanupUnconfirmed {
		return terminalWithUsage(map[string]any{"code": cleanupUnconfirmedCode, "message": cleanupUnconfirmedMessage, "retryable": false}, spec, result, features)
	}
	if result.Status != "completed" {
		failure := provider.ClassifyExecutionFailure(spec.Provider, spec.CodexVersion, result.Status, result.FailureCode, result.Diagnostics)
		if includeDetail {
			failure.Detail = provider.FormatFailureDetail(result.PublicDetail, result.Diagnostics)
		}
		payload := map[string]any{"code": "RUNTIME_EXECUTION_FAILED", "message": "Runtime execution failed", "retryable": false, "failure": failure}
		if diagnostics := result.Diagnostics.Sanitized(); diagnostics != nil {
			payload["diagnostics"] = diagnostics
			if spec.Provider == "codex" && (diagnostics.Signal != "" || diagnostics.ExitCode != nil) {
				payload["message"] = "codex process exited"
			}
		}
		return terminalWithUsage(payload, spec, result, features)
	}
	sessionID := result.SessionID
	if sessionID == "" {
		sessionID = spec.ResumeSessionID
	}
	var session map[string]any
	switch spec.Provider {
	case "codex", "antigravity":
		session = map[string]any{"threadId": sessionID}
	case "claude", "pi":
		session = map[string]any{"provider": spec.Provider, "sessionId": sessionID, "lingerMaterialized": true}
	default:
		session = map[string]any{"thread_id": sessionID}
	}
	return terminalWithUsage(map[string]any{"type": "run", "final_response": result.Output, "session": session}, spec, result, features)
}

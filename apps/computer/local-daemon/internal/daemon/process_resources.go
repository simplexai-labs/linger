package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/resources"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func (d *Daemon) processRuns(tenant, owner string) resources.Activity {
	d.activeMu.Lock()
	defer d.activeMu.Unlock()
	result := resources.Activity{ByContext: map[string][]wire.ProcessRun{}, Shared: map[resources.Role][]wire.ProcessRun{}}
	for _, a := range d.activeOperations {
		id := a.identity
		if id.TenantID != tenant || a.ownerActorID != owner || id.ExecutionContextKey == "" || a.runID == "" || a.ctx == nil || a.ctx.Err() != nil {
			continue
		}
		ref := wire.ProcessRun{RunID: a.runID, OperationID: id.OperationID}
		result.ByContext[id.ExecutionContextKey] = append(result.ByContext[id.ExecutionContextKey], ref)
		result.Shared[resources.Daemon] = append(result.Shared[resources.Daemon], ref)
		if a.usesLocalModel && a.releaseLocalModel != nil {
			result.Shared[resources.Models] = append(result.Shared[resources.Models], ref)
		}
		if d.localTools != nil && a.mcpProxies != nil {
			result.Shared[resources.Tools] = append(result.Shared[resources.Tools], ref)
		}
	}
	return result
}

func (d *Daemon) handleProcessResources(ctx context.Context, stream transport.Stream, cmd protocol.Command) error {
	var req wire.CapabilityProcessResources
	if err := json.Unmarshal(cmd.Payload, &req); err != nil {
		return errors.New("invalid process command")
	}
	deadline, err := time.Parse(time.RFC3339Nano, req.ExpiresAt)
	if err != nil || !deadline.After(time.Now()) {
		return nil
	}
	event := protocol.Event{
		ProtocolVersion: req.ProtocolVersion, CommandID: req.CommandID,
		RunnerID: req.RunnerID, TenantID: req.TenantID,
		OwnerActorID:    req.OwnerActorID,
		ConnectionEpoch: req.ConnectionEpoch,
		SentAt:          time.Now().UTC(),
	}
	failure := wire.CapabilityProcessResourcesFailed{
		ProtocolVersion: req.ProtocolVersion, CommandID: req.CommandID,
		RunnerID: req.RunnerID, TenantID: req.TenantID,
		OwnerActorID:    req.OwnerActorID,
		ConnectionEpoch: req.ConnectionEpoch,
		ExpiresAt:       req.ExpiresAt,
		Type:            wire.TypeExecuted, Kind: wire.KindProcessResources,
		Outcome: wire.OutcomeFailed,
		Error:   wire.AgentRunnerError{Code: "process_resources_unavailable", Message: "Process counters are unavailable."},
	}
	event.Type = protocol.EventCapabilityProcessResourcesFailed
	var frame any = failure
	if req.RunnerID == d.computerID && d.ownedBy(req.TenantID, req.OwnerActorID) {
		read, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		snapshot, err := d.processSampler.Snapshot(read, func() resources.Activity { return d.processRuns(req.TenantID, req.OwnerActorID) })
		if err == nil && d.ownedBy(req.TenantID, req.OwnerActorID) {
			event.Type = protocol.EventCapabilityProcessResourcesSucceeded
			frame = wire.CapabilityProcessResourcesSucceeded{
				ProtocolVersion: req.ProtocolVersion, CommandID: req.CommandID,
				RunnerID: req.RunnerID, TenantID: req.TenantID,
				OwnerActorID:    req.OwnerActorID,
				ConnectionEpoch: req.ConnectionEpoch,
				ExpiresAt:       req.ExpiresAt,
				Type:            wire.TypeExecuted, Kind: wire.KindProcessResources,
				Outcome: wire.OutcomeSucceeded,
				Metrics: snapshot,
			}
		}
	}
	event.Payload, err = json.Marshal(frame)
	if err != nil {
		return err
	}
	return stream.Send(ctx, event)
}

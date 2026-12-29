package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

type resourceResolver struct{ fakeOperationResolver }

func (r resourceResolver) Resolve(ctx context.Context, cmd protocol.Command, request json.RawMessage) (provider.OperationSpec, error) {
	spec, err := r.fakeOperationResolver.Resolve(ctx, cmd, request)
	spec.OwnerActorID = "owner"
	spec.ExecutionRunRef = "run"
	return spec, err
}

func TestProcessResourcesUseResolvedOwnerAndOnlyLiveOperations(t *testing.T) {
	release := make(chan struct{})
	d, stream := acceptedStartDaemon(t, nil, make(chan struct{}, 1), release)
	d.operationResolver = resourceResolver{}
	cmd := daemonOperationStart("operation", "agent")
	d.owners = []ComputerOwner{{TenantID: cmd.TenantID, OwnerActorID: "owner"}}
	if err := d.handleOperationStart(t.Context(), stream, cmd); err != nil {
		t.Fatal(err)
	}
	refs := d.processRuns(cmd.TenantID, "owner").ByContext[cmd.ExecutionContextKey]
	if len(refs) != 1 || refs[0].OperationID != cmd.OperationID || refs[0].RunID != "run" || len(d.processRuns(cmd.TenantID, "other").ByContext) != 0 {
		t.Fatalf("unexpected process refs %+v", refs)
	}
	request := wire.CapabilityProcessResources{ProtocolVersion: protocol.Version, Type: wire.TypeExecute, Kind: wire.KindProcessResources, RunnerID: cmd.RunnerID, TenantID: cmd.TenantID, OwnerActorID: "other", ConnectionEpoch: 1, CommandID: "sample", ExpiresAt: time.Now().Add(time.Minute).Format(time.RFC3339Nano)}
	responses := &downloadSourceStream{}
	for _, owner := range []string{"other", "owner"} {
		request.OwnerActorID = owner
		if err := d.handleProcessResources(t.Context(), responses, protocol.Command{Payload: mustJSON(request)}); err != nil {
			t.Fatal(err)
		}
	}
	if responses.len() != 2 || responses.events[0].Type != protocol.EventCapabilityProcessResourcesFailed || responses.events[1].Type != protocol.EventCapabilityProcessResourcesSucceeded {
		t.Fatal("unexpected owner access")
	}
	close(release)
	awaitAcceptedOperationEvent(t, stream, cmd.OperationID, protocol.EventOperationCompleted)
	if len(d.processRuns(cmd.TenantID, "owner").ByContext) != 0 {
		t.Fatal("completed operation retained")
	}
}

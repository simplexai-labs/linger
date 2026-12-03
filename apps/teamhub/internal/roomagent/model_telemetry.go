package roomagent

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
)

// localModelTelemetryTimeout bounds live telemetry reads so an unreachable or
// slow Agent Service degrades gracefully without stalling the public endpoint.
const localModelTelemetryTimeout = 5 * time.Second

// ModelTelemetryReader reads live cross-runtime inference telemetry and queue
// state for one Local Computer from Agent Service.
type ModelTelemetryReader interface {
	LocalComputerModelTelemetry(ctx context.Context, target ModelSourceTarget) (nodeservicesinternal.LocalComputerLiveModelTelemetry, error)
}

// LocalComputerModelTelemetry fetches live rolling inference telemetry and
// ModelQueue state for one owned Local Computer from Agent Service.
func (g *HTTPGateway) LocalComputerModelTelemetry(ctx context.Context, target ModelSourceTarget) (nodeservicesinternal.LocalComputerLiveModelTelemetry, error) {
	if !validModelSourceTarget(target) {
		return nodeservicesinternal.LocalComputerLiveModelTelemetry{}, ErrLocalComputerNotFound
	}
	readCtx, cancel := context.WithTimeout(ctx, localModelTelemetryTimeout)
	defer cancel()
	response, err := g.client.GetLocalComputerModelTelemetryWithResponse(readCtx, target.TenantID, target.OwnerActorID, target.ComputerID)
	if err != nil {
		return nodeservicesinternal.LocalComputerLiveModelTelemetry{}, fmt.Errorf("model telemetry: %w", err)
	}
	if response.StatusCode() == http.StatusOK && response.JSON200 != nil {
		return *response.JSON200, nil
	}
	return nodeservicesinternal.LocalComputerLiveModelTelemetry{}, fmt.Errorf("AgentManagement returned status %d for model telemetry", response.StatusCode())
}

package roomagent

import (
	"context"
	"net/http"
	"time"

	api "github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
)

// ProcessReader retrieves a single owner-scoped sample from the connected daemon.
type ProcessReader interface {
	ComputerProcesses(context.Context, ModelSourceTarget) (api.ComputerProcessSnapshot, error)
}

// ComputerProcesses limits the gateway wait independently of client cancellation.
func (g *HTTPGateway) ComputerProcesses(ctx context.Context, target ModelSourceTarget) (api.ComputerProcessSnapshot, error) {
	if !validModelSourceTarget(target) {
		return api.ComputerProcessSnapshot{}, ErrLocalComputerNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 16*time.Second)
	defer cancel()
	response, err := g.localModelsClient.ReadLocalComputerProcessesWithResponse(ctx, target.TenantID, target.OwnerActorID, target.ComputerID)
	if err != nil {
		return api.ComputerProcessSnapshot{}, err
	}
	if response.StatusCode() != http.StatusOK || response.JSON200 == nil {
		return api.ComputerProcessSnapshot{}, ErrLocalComputerOffline
	}
	return *response.JSON200, nil
}

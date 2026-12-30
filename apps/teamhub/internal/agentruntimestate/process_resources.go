package agentruntimestate

import (
	"context"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

// ProcessOperation identifies one operation recorded on a Run.
type ProcessOperation struct{ RunID, OperationID string }

// ProcessTarget is an authorized destination for a single active run.
type ProcessTarget struct {
	AgentID, RoomID, ParentRoomID, RootMessageID, TaskID string
}

// ProcessTargets resolves all rows together. The operation ID is not a Task ID.
func (s *Service) ProcessTargets(ctx context.Context, computer LocalComputer, runs []string) (map[ProcessOperation][]ProcessTarget, error) {
	if len(runs) == 0 {
		return nil, nil
	}
	rows, err := store.New(s.pool).ListProcessTargets(ctx, store.ListProcessTargetsParams{TenantID: computer.Owner.TenantID, ViewerID: computer.Owner.OwnerActorID, ComputerID: computer.ComputerID, RunIds: runs})
	if err != nil {
		return nil, err
	}
	result := map[ProcessOperation][]ProcessTarget{}
	for _, r := range rows {
		op := ProcessOperation{RunID: r.RunID, OperationID: r.OperationID}
		result[op] = append(result[op], ProcessTarget{AgentID: r.AgentManagementID, RoomID: r.RoomID, ParentRoomID: r.ParentRoomID, RootMessageID: r.RootMessageID, TaskID: r.TaskID})
	}
	return result, nil
}

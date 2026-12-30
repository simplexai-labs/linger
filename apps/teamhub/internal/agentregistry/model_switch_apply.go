package agentregistry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/idempotency"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// ReadModelSwitch returns only completed results within the original caller's scope.
func (s *Service) ReadModelSwitch(ctx context.Context, scope ModelSwitchScope, id string) (api.ModelSwitchResult, error) {
	var result api.ModelSwitchResult
	if !localComputerIDPattern.MatchString(id) {
		return result, ErrInvalidModelSwitch
	}
	record, _, ok, err := idempotency.Stored(ctx, s.pool, scope.batchKey(id))
	if err != nil {
		return result, err
	}
	if !ok || record.Reserved {
		return result, pgx.ErrNoRows
	}
	err = json.Unmarshal(record.Body, &result)
	return result, err
}

// A retry cannot override either the selection or the target of the original batch.
func (s *Service) modelSwitchPlan(ctx context.Context, scope ModelSwitchScope, req api.ModelSwitchApply) (api.ModelSwitchApply, error) {
	if !localComputerIDPattern.MatchString(req.BatchId) {
		return req, ErrInvalidModelSwitch
	}
	if req.RetryBatchId != nil {
		if req.Items != nil || req.Target != nil || *req.RetryBatchId == req.BatchId {
			return req, ErrInvalidModelSwitch
		}
		prior, err := s.ReadModelSwitch(ctx, scope, *req.RetryBatchId)
		if err != nil {
			return req, err
		}
		var retry []api.ModelSwitchSelection
		for _, item := range prior.Items {
			if item.Retryable && item.ExpectedConfigurationRevision != nil {
				retry = append(retry, api.ModelSwitchSelection{AgentId: item.AgentId, ExpectedConfigurationRevision: *item.ExpectedConfigurationRevision})
			}
		}
		req.Items, req.Target = &retry, &prior.Target
	}
	if req.Target == nil || !validModelSwitchTarget(*req.Target) || req.Items == nil || switchSelectionIDs(*req.Items, true) == nil {
		return req, ErrInvalidModelSwitch
	}
	return req, nil
}

func switchSelectionIDs(items []api.ModelSwitchSelection, requireRevision bool) map[string]bool {
	if (requireRevision && len(items) == 0) || len(items) > MaxSponsorGeneralAgents+1 {
		return nil
	}
	seen := map[string]bool{}
	for _, item := range items {
		if !localComputerIDPattern.MatchString(item.AgentId) || (requireRevision && item.ExpectedConfigurationRevision < 1) || seen[item.AgentId] {
			return nil
		}
		seen[item.AgentId] = true
	}
	return seen
}

// ApplyModelSwitch reserves the batch before the first commit. Each item saves
// its receipt with its write, so a concurrent replay or interrupted request
// resumes at the first missing receipt without rerunning settled items.
func (s *Service) ApplyModelSwitch(ctx context.Context, scope ModelSwitchScope, request api.ModelSwitchApply) (api.ModelSwitchResult, error) {
	var result api.ModelSwitchResult
	plan, err := s.modelSwitchPlan(ctx, scope, request)
	if err != nil {
		return result, err
	}
	key, hash := scope.batchKey(request.BatchId), idempotency.HashRequest(request)
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := idempotency.Lock(ctx, tx, key); err != nil {
			return err
		}
		record, ok, err := idempotency.Lookup(ctx, tx, key, hash)
		if err != nil {
			return err
		}
		if !ok {
			return idempotency.Reserve(ctx, tx, key, hash, idempotency.Record{Status: http.StatusAccepted, Body: mustJSON(request)})
		}
		if record.Reserved {
			return nil
		}
		return json.Unmarshal(record.Body, &result)
	})
	if err != nil || result.BatchId != nil {
		return result, err
	}
	result.BatchId, result.Target = &plan.BatchId, *plan.Target
	var notify []string
	defer func() { s.NotifyAgentRegistrationsChanged(ctx, notify) }()
	for _, selection := range *plan.Items {
		itemKey := key
		itemKey.Operation += ":item:" + selection.AgentId
		var item api.ModelSwitchItem
		var managementID string
		err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if err := idempotency.Lock(ctx, tx, itemKey); err != nil {
				return err
			}
			record, ok, err := idempotency.Lookup(ctx, tx, itemKey, hash)
			if err != nil {
				return err
			}
			if ok {
				return json.Unmarshal(record.Body, &item)
			}
			// Roll back a transient item failure before recording its retryable outcome.
			err = pgx.BeginFunc(ctx, tx, func(work pgx.Tx) error {
				var updateErr error
				item, managementID, updateErr = scope.switchOne(ctx, store.New(work), selection, result.Target)
				return updateErr
			})
			if err != nil {
				var dbErr *pgconn.PgError
				if !errors.As(err, &dbErr) || (dbErr.Code != "40001" && dbErr.Code != "40P01" && dbErr.Code != "55P03") {
					return err
				}
				item.AgentId, item.ExpectedConfigurationRevision = selection.AgentId, &selection.ExpectedConfigurationRevision
				item.Status, item.Reason, item.Retryable = api.SwitchFailed, api.SwitchTransientFailure, true
				item.After, item.Target = item.Before, &result.Target
				managementID = ""
			}
			return idempotency.Save(ctx, tx, itemKey, hash, idempotency.Record{Status: http.StatusOK, ResourceID: selection.AgentId, Body: mustJSON(item)})
		})
		if err != nil {
			return result, err
		}
		result.Items = append(result.Items, item)
		if managementID != "" {
			notify = append(notify, managementID)
		}
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := idempotency.Lock(ctx, tx, key); err != nil {
			return err
		}
		err := idempotency.Complete(ctx, tx, key, idempotency.Record{Status: http.StatusOK, Body: mustJSON(result)})
		if errors.Is(err, idempotency.ErrNotPending) {
			return nil
		}
		return err
	})
	return result, err
}

func (scope ModelSwitchScope) switchOne(ctx context.Context, q *store.Queries, selection api.ModelSwitchSelection, target api.ModelSwitchRuntime) (api.ModelSwitchItem, string, error) {
	var item api.ModelSwitchItem
	id := selection.AgentId
	for _, lock := range []string{scope.tenant + "|agent-update|" + id, "agent-skill-bindings|" + id} {
		if err := q.AcquireAdvisoryTransactionLock(ctx, lock); err != nil {
			return item, "", err
		}
	}
	row, err := q.GetAgentRegistrationForUpdate(ctx, store.GetAgentRegistrationForUpdateParams{TenantID: scope.tenant, ActorID: id})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return item, "", err
	}
	item, err = scope.evaluate(ctx, q, agentRegistrationFromUpdateRow(row), target, selection)
	item.After = item.Before
	if err != nil || item.Status != api.SwitchReady {
		return item, "", err
	}
	// An explicit edit detaches just this Agent. Never enter follower sync or
	// Computer-wide model-source switching, even when this is Another Me.
	n, err := q.ApplyAgentConfigurationUpdate(ctx, store.ApplyAgentConfigurationUpdateParams{
		TenantID: scope.tenant, ActorID: id, ExpectedRevision: selection.ExpectedConfigurationRevision, NextRevision: row.ConfigurationRevision + 1,
		Description: row.Description, Instructions: row.Instructions, ComputerID: row.ComputerID.String, WorkspaceGrantID: row.WorkspaceGrantID.String,
		LocalRuntimeType: string(target.RuntimeType), RuntimeModel: target.RuntimeModel, RuntimeReasoningEffort: optionalAgentReasoningEffort(item.Target.ReasoningEffort),
	})
	if err != nil {
		return item, "", err
	}
	if n != 1 {
		item.Status, item.Reason = api.SwitchConflict, api.SwitchRevisionMismatch
		return item, "", nil
	}
	if row.AgentType == "anotherme" {
		if err := clearAnotherMeBackgroundFailuresTx(ctx, q, scope.tenant, id); err != nil {
			return item, "", err
		}
	}
	if err := createTenantAgentDirectoryDeliveries(ctx, q, scope.tenant); err != nil {
		return item, "", err
	}
	item.Status, item.Reason, item.After = api.SwitchApplied, api.SwitchUpdated, item.Target
	return item, row.AgentManagementID.String, nil
}

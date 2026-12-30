package agentregistry

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentauth"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/idempotency"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// ErrInvalidModelSwitch rejects missing selectors, duplicate targets and unsafe retries.
var ErrInvalidModelSwitch = errors.New("invalid model switch selection, target or batch ID")

// ModelSwitchScope binds reads, receipts and writes to the authenticated Sponsor.
// Agent tools have their own receipts and cannot read other Agents' batches.
type ModelSwitchScope struct {
	tenant, sponsor, account, caller string
}

// HumanModelSwitch resolves membership before looking up any Agent or receipt.
func (s *Service) HumanModelSwitch(ctx context.Context, tenantID, accountID string) (ModelSwitchScope, error) {
	actor, err := s.queries.GetHumanActor(ctx, store.GetHumanActorParams{TenantID: tenantID, AccountID: textValue(accountID)})
	return ModelSwitchScope{tenant: tenantID, sponsor: actor.ID, account: accountID}, err
}

// AgentModelSwitch derives authority solely from the Agent credential.
func AgentModelSwitch(auth agentauth.Authorization) ModelSwitchScope {
	return ModelSwitchScope{tenant: auth.TenantID, sponsor: auth.SponsorActorID, caller: auth.AgentActorID}
}

func (scope ModelSwitchScope) batchKey(id string) idempotency.Key {
	return idempotency.ActorKey(scope.sponsor, "modelSwitch:"+scope.tenant+":"+scope.caller, id)
}

func validModelSwitchTarget(target api.ModelSwitchRuntime) bool {
	return validLocalRuntimeType(target.RuntimeType) && strings.TrimSpace(target.RuntimeModel) != "" && len(target.RuntimeModel) <= 120 &&
		(target.ReasoningEffort == nil || isValidReasoningEffortToken(*target.ReasoningEffort))
}

// PreviewModelSwitch never locks for update or persists a selection. Only the
// explicit Actor IDs and revisions returned to the caller can become writes.
func (s *Service) PreviewModelSwitch(ctx context.Context, scope ModelSwitchScope, input api.ModelSwitchPreview) (api.ModelSwitchResult, error) {
	result := api.ModelSwitchResult{Target: input.Target, Items: []api.ModelSwitchItem{}}
	if !validModelSwitchTarget(input.Target) || input.RuntimeType != nil && !validLocalRuntimeType(*input.RuntimeType) ||
		input.RuntimeModel != nil && (strings.TrimSpace(*input.RuntimeModel) == "" || len(*input.RuntimeModel) > 120) ||
		input.AgentIds == nil && input.Items == nil && input.RuntimeModel == nil && input.RuntimeType == nil ||
		input.Items != nil && input.AgentIds != nil ||
		input.AgentIds != nil && (len(*input.AgentIds) == 0 || len(*input.AgentIds) > MaxSponsorGeneralAgents+1) {
		return result, ErrInvalidModelSwitch
	}
	// Filters, follower relationships and revisions must describe a single snapshot.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	owned, err := q.ListSponsorModelSwitchAgents(ctx, store.ListSponsorModelSwitchAgentsParams{TenantID: scope.tenant, SponsorActorID: scope.sponsor})
	if err != nil {
		return result, err
	}
	var selections []api.ModelSwitchSelection
	switch {
	case input.Items != nil:
		selections = *input.Items
	case input.AgentIds != nil:
		for _, id := range *input.AgentIds {
			selections = append(selections, api.ModelSwitchSelection{AgentId: id})
		}
	default:
		for _, r := range owned {
			selections = append(selections, api.ModelSwitchSelection{AgentId: r.ActorID})
		}
	}
	selected := switchSelectionIDs(selections, input.Items != nil)
	if selected == nil {
		return result, ErrInvalidModelSwitch
	}
	anotherMe := false
	for _, r := range owned {
		if (input.RuntimeType != nil && string(*input.RuntimeType) != r.LocalRuntimeType.String) || (input.RuntimeModel != nil && *input.RuntimeModel != r.RuntimeModel) {
			delete(selected, r.ActorID)
		}
		if selected[r.ActorID] && r.AgentType == "anotherme" {
			anotherMe = true
		}
	}
	if anotherMe {
		result.UnselectedFollowers = unselectedModelSwitchFollowers(owned, selected)
	}
	for _, selection := range selections {
		id := selection.AgentId
		if !selected[id] {
			continue
		}
		r, err := q.GetAgentRegistrationByActor(ctx, store.GetAgentRegistrationByActorParams{ActorID: id, TenantID: scope.tenant})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return result, err
		}
		item, err := scope.evaluate(ctx, q, agentRegistrationFromRow(r), input.Target, selection)
		if err != nil {
			return result, err
		}
		result.Items = append(result.Items, item)
	}
	return result, tx.Commit(ctx)
}

func unselectedModelSwitchFollowers(owned []store.ListSponsorModelSwitchAgentsRow, selected map[string]bool) *[]api.ModelSwitchFollower {
	var others []api.ModelSwitchFollower
	for _, r := range owned {
		if r.FollowsAnotherMeRuntime && !selected[r.ActorID] {
			others = append(others, api.ModelSwitchFollower{AgentId: r.ActorID, Name: r.DisplayName})
		}
	}
	if len(others) == 0 {
		return nil
	}
	return &others
}

func modelSwitchEffort(diagnostics []byte, target api.ModelSwitchRuntime) (*api.AgentReasoningEffort, api.ModelSwitchItemReason) {
	model, status := storedRuntimeModelStatus(diagnostics, string(target.RuntimeType), target.RuntimeModel)
	if status != api.LocalRuntimeDiagnosticStatusReady {
		return nil, api.SwitchModelUnavailable
	}
	effort := resolveModelReasoningEffort(model, target.ReasoningEffort)
	if target.ReasoningEffort != nil && (effort == nil || *effort != *target.ReasoningEffort) {
		return nil, api.SwitchUnsupportedEffort
	}
	return effort, api.SwitchEligible
}

func (scope ModelSwitchScope) evaluate(ctx context.Context, q *store.Queries, row store.AgentRegistration, target api.ModelSwitchRuntime, selection api.ModelSwitchSelection) (api.ModelSwitchItem, error) {
	item := api.ModelSwitchItem{AgentId: selection.AgentId, Target: &target, Status: api.SwitchInaccessible, Reason: api.SwitchMissing}
	if row.Status != "active" {
		return item, nil
	}
	if row.CreatedByActorID != scope.sponsor {
		if scope.account != "" {
			visible, err := q.AgentRegistrationCursorExists(ctx, store.AgentRegistrationCursorExistsParams{TenantID: scope.tenant, AccountID: scope.account, ActorID: row.ActorID})
			if err != nil {
				return item, err
			}
			if visible {
				item.Status, item.Reason = api.SwitchUnauthorized, api.SwitchSponsorRequired
			}
		}
		return item, nil
	}
	actor, err := q.GetActor(ctx, store.GetActorParams{TenantID: scope.tenant, ID: row.ActorID})
	if err != nil {
		return item, err
	}
	item.Name = &actor.DisplayName
	item.ExpectedConfigurationRevision = &row.ConfigurationRevision
	current := agentRuntimeConfig(row)
	item.Before = &api.ModelSwitchRuntime{RuntimeType: *current.Placement.RuntimeType, RuntimeModel: current.Model, ReasoningEffort: current.ReasoningEffort}
	if selection.ExpectedConfigurationRevision != 0 && row.ConfigurationRevision != selection.ExpectedConfigurationRevision {
		item.Status, item.Reason = api.SwitchConflict, api.SwitchRevisionMismatch
		return item, nil
	}
	computer, err := q.GetAgentRuntimeLocalComputer(ctx, row.ComputerID.String)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return item, err
	}
	if computer.OwnerTenantID != scope.tenant || computer.OwnerActorID != scope.sponsor || computer.Status == "removed" || !writableWorkspaceGrantExists(computer.WorkspaceGrants, row.WorkspaceGrantID.String) {
		item.Status, item.Reason = api.SwitchIncompatible, api.SwitchPlacementUnavailable
		return item, nil
	}
	effort, reason := modelSwitchEffort(computer.RuntimeDiagnostics, target)
	if reason != api.SwitchEligible {
		item.Status, item.Reason = api.SwitchIncompatible, reason
		return item, nil
	}
	target.ReasoningEffort = effort
	busy, err := q.HasPendingAgentLocalWork(ctx, store.HasPendingAgentLocalWorkParams{TenantID: scope.tenant, AgentActorID: row.ActorID})
	if err != nil {
		return item, err
	}
	switch {
	case busy:
		item.Status, item.Reason, item.Retryable = api.SwitchBusy, api.SwitchActiveWork, true
	case row.LocalRuntimeType.String == string(target.RuntimeType) && row.RuntimeModel == target.RuntimeModel && row.RuntimeReasoningEffort == optionalAgentReasoningEffort(effort):
		item.Status, item.Reason = api.SwitchUnchanged, api.SwitchAlreadySet
	default:
		item.Status, item.Reason = api.SwitchReady, api.SwitchEligible
	}
	return item, nil
}

// ModelSwitchConfirmation binds the Sponsor's review to the exact request.
// No writes take place until the decision worker receives an approval.
func (s *Service) ModelSwitchConfirmation(ctx context.Context, scope ModelSwitchScope, request api.ModelSwitchApply) (typedcard.AgentChangeDecision, error) {
	plan, err := s.modelSwitchPlan(ctx, scope, request)
	if err != nil {
		return typedcard.AgentChangeDecision{}, err
	}
	preview, err := s.PreviewModelSwitch(ctx, scope, api.ModelSwitchPreview{Target: *plan.Target, Items: plan.Items})
	if err != nil {
		return typedcard.AgentChangeDecision{}, err
	}
	effort := "model default"
	if plan.Target.ReasoningEffort != nil {
		effort = *plan.Target.ReasoningEffort
	}
	var details strings.Builder
	fmt.Fprintf(&details, "%s / %s / %s\nOnly listed Agents change on their next run. Busy Agents are skipped.", plan.Target.RuntimeType, plan.Target.RuntimeModel, effort)
	for _, item := range preview.Items {
		if item.Name == nil {
			fmt.Fprintf(&details, "\n%s (inaccessible)", item.AgentId)
			continue
		}
		fmt.Fprintf(&details, "\n%s (%s) · %s", *item.Name, item.AgentId, item.Status)
	}
	if details.Len() > 50000 {
		return typedcard.AgentChangeDecision{}, ErrInvalidModelSwitch
	}
	name := fmt.Sprintf("%d Agents", len(preview.Items))
	if len(preview.Items) == 1 {
		name = "1 Agent"
	}
	return typedcard.AgentChangeDecision{
		Request: typedcard.AgentChangeRequest{TargetActorID: preview.Items[0].AgentId, Change: AgentChangeRequest{ModelSwitch: &request}},
		View:    typedcard.AgentChangeView{Action: "update", AgentName: name, Changes: []typedcard.AgentChange{{Field: "models", After: details.String()}}},
	}, nil
}

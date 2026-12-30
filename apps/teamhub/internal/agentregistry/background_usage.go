package agentregistry

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/contracts-go/teamhubinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

var backgroundTasks = []httpapi.BackgroundTaskKind{
	"wiki", "memory_daily_weekly", "session_fact_extraction", "tracking_items", "proactive_dreaming",
	"personal_profile", "personal_insight", "agent_memory", "context_compaction", "voice_live_summary",
}
var backgroundModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

var computerReleaseVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// BackgroundModels resolves the signed-in Human before reading any policies.
func (s *Service) BackgroundModels(ctx context.Context, accountID, tenantID string) (httpapi.BackgroundModelList, error) {
	human, err := s.queries.GetHumanActor(ctx, store.GetHumanActorParams{TenantID: tenantID, AccountID: textValue(accountID)})
	if err != nil {
		return httpapi.BackgroundModelList{}, err
	}
	return s.backgroundModels(ctx, tenantID, human.ID)
}

// RuntimeBackgroundModels also accepts the management ID of a native session.
func (s *Service) RuntimeBackgroundModels(ctx context.Context, p teamhubinternal.GetRuntimeBackgroundModelsParams) (httpapi.BackgroundModelList, error) {
	if p.AgentId != nil {
		agent, err := s.queries.GetMaterializableAgentRuntimeRegistrationByManagementID(ctx, *p.AgentId)
		if err != nil {
			return httpapi.BackgroundModelList{}, err
		}
		return s.backgroundModels(ctx, agent.TenantID, agent.CreatedByActorID)
	}
	if p.TenantId == nil || p.OwnerActorId == nil {
		return httpapi.BackgroundModelList{}, agentruntimestate.ErrInvalid
	}
	return s.backgroundModels(ctx, *p.TenantId, *p.OwnerActorId)
}

func inheritedBackgroundModel(kind httpapi.BackgroundTaskKind, inherited string) httpapi.BackgroundModel {
	item := httpapi.BackgroundModel{TaskKind: kind, Source: "another_me", EffectiveModel: inherited, OverrideSupported: true}
	switch kind {
	case "context_compaction":
		item.Source, item.EffectiveModel, item.OverrideSupported = "native_session_locked", "", false
	case "agent_memory":
		item.Source, item.EffectiveModel = "agent_binding", ""
	}
	return item
}

func (s *Service) backgroundModels(ctx context.Context, tenantID, ownerID string) (httpapi.BackgroundModelList, error) {
	list, _, err := s.backgroundModelSnapshot(ctx, tenantID, ownerID)
	return list, err
}

func (s *Service) backgroundModelSnapshot(ctx context.Context, tenantID, ownerID string) (httpapi.BackgroundModelList, string, error) {
	result := httpapi.BackgroundModelList{Bindings: []httpapi.BackgroundAgentBinding{}}
	policies, err := s.queries.ListBackgroundModelPolicies(ctx, store.ListBackgroundModelPoliciesParams{TenantID: tenantID, OwnerActorID: ownerID})
	if err != nil {
		return result, "", err
	}
	bindings, err := s.queries.ListBackgroundBindings(ctx, store.ListBackgroundBindingsParams{TenantID: tenantID, CreatedByActorID: ownerID})
	if err != nil {
		return result, "", err
	}
	var inherited string
	for _, b := range bindings {
		if b.AgentType == "anotherme" {
			inherited = b.RuntimeModel
		}
		result.Bindings = append(result.Bindings, httpapi.BackgroundAgentBinding{AgentActorId: b.ActorID, Name: b.DisplayName, Model: b.RuntimeModel})
	}
	for _, kind := range backgroundTasks {
		item := inheritedBackgroundModel(kind, inherited)
		for _, p := range policies {
			if p.TaskKind != string(kind) {
				continue
			}
			item.Paused, item.Revision = p.Paused, p.Revision
			if p.OverrideModel != "" {
				item.Source, item.EffectiveModel = "override", p.OverrideModel
			}
		}
		result.Items = append(result.Items, item)
	}
	return result, inherited, nil
}

// Check new overrides against the owned inventory. The gateway checks its
// live capabilities again after queueing, since placements can move.
func (s *Service) validateBackgroundOverride(ctx context.Context, tenantID, ownerID, task, model string) error {
	targets, err := s.queries.ListBackgroundOverrideTargets(ctx, store.ListBackgroundOverrideTargetsParams{TenantID: tenantID, CreatedByActorID: ownerID, TaskKind: task})
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return agentruntimestate.ErrInvalid
	}
	computers, err := s.ListOwnedLocalComputers(ctx, tenantID, ownerID)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if !slices.ContainsFunc(computers, func(computer httpapi.LocalComputer) bool {
			return computer.ComputerId == target && offersBackgroundModel(computer, model)
		}) {
			return agentruntimestate.ErrInvalid
		}
	}
	return nil
}

func offersBackgroundModel(computer httpapi.LocalComputer, model string) bool {
	if computer.Status != "online" || computer.UpgradeRequired || computer.DaemonVersion == nil {
		return false
	}
	// Source builds use the current protocol. Official versions are strict releases.
	major, minor := 1, 0
	if *computer.DaemonVersion != "dev" {
		version := computerReleaseVersion.FindStringSubmatch(*computer.DaemonVersion)
		if version == nil {
			return false
		}
		major, _ = strconv.Atoi(version[1])
		minor, _ = strconv.Atoi(version[2])
	}
	for _, runtime := range computer.Runtimes {
		// The ModelInvoke model field shipped in 0.62.0 and Antigravity in 0.67.0.
		if runtime.Type == "acp" || runtime.Status != "ready" || (major == 0 && (minor < 62 || runtime.Type == "antigravity" && minor < 67)) {
			continue
		}
		if model != defaultLocalRuntimeModels[string(runtime.Type)].Id && slices.ContainsFunc(runtime.Models, func(m httpapi.AgentModel) bool { return m.Id == model }) {
			return true
		}
	}
	return false
}

// UpdateBackgroundModel preserves omitted fields and atomically tests the revision even on first write.
func (s *Service) UpdateBackgroundModel(ctx context.Context, accountID, tenantID, kind string, patch httpapi.UpdateBackgroundModel) (httpapi.BackgroundModel, error) {
	var empty httpapi.BackgroundModel
	human, err := s.queries.GetHumanActor(ctx, store.GetHumanActorParams{TenantID: tenantID, AccountID: textValue(accountID)})
	if err != nil {
		return empty, err
	}
	list, inherited, err := s.backgroundModelSnapshot(ctx, tenantID, human.ID)
	if err != nil {
		return empty, err
	}
	for _, item := range list.Items {
		if string(item.TaskKind) != kind {
			continue
		}
		if patch.ExpectedRevision < 0 || (patch.Paused == nil && patch.OverrideModel == nil) {
			return empty, agentruntimestate.ErrInvalid
		}
		// Use exactly the snapshot whose omitted fields we are retaining.
		if item.Revision != patch.ExpectedRevision {
			return empty, agentruntimestate.ErrConflict
		}
		var model string
		if item.Source == "override" {
			model = item.EffectiveModel
		}
		if patch.OverrideModel != nil {
			model = *patch.OverrideModel
			if !item.OverrideSupported || (model != "" && !backgroundModelID.MatchString(model)) {
				return empty, agentruntimestate.ErrInvalid
			}
			if model != "" {
				if err := s.validateBackgroundOverride(ctx, tenantID, human.ID, kind, model); err != nil {
					return empty, err
				}
			}
		}
		if patch.Paused != nil {
			item.Paused = *patch.Paused
		}
		row, err := s.queries.SetBackgroundModel(ctx, store.SetBackgroundModelParams{
			TenantID: tenantID, OwnerActorID: human.ID, TaskKind: kind,
			ExpectedRevision: patch.ExpectedRevision, Paused: item.Paused, OverrideModel: model,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return empty, agentruntimestate.ErrConflict
		}
		if err != nil {
			return empty, err
		}
		item = inheritedBackgroundModel(item.TaskKind, inherited)
		item.Paused, item.Revision = row.Paused, row.Revision
		if row.OverrideModel != "" {
			item.Source, item.EffectiveModel = "override", row.OverrideModel
		}
		return item, nil
	}
	return empty, agentruntimestate.ErrInvalid
}

// TokenUsage returns one owner-scoped snapshot. The cursor affects only the event page.
func (s *Service) TokenUsage(ctx context.Context, accountID, tenantID string, p httpapi.GetTokenUsageParams) (httpapi.UsageReport, error) {
	var report httpapi.UsageReport
	human, err := s.queries.GetHumanActor(ctx, store.GetHumanActorParams{TenantID: tenantID, AccountID: textValue(accountID)})
	if err != nil {
		return report, err
	}
	zone := "UTC"
	if p.Timezone != nil {
		zone = *p.Timezone
	}
	if _, err := time.LoadLocation(zone); err != nil || zone == "" || zone == "Local" {
		return report, agentruntimestate.ErrInvalid
	}
	end := time.Now().UTC()
	if p.To != nil {
		end = *p.To
	}
	start := end.AddDate(0, 0, -30)
	if p.From != nil {
		start = *p.From
	}
	limit := 50
	if p.Limit != nil {
		limit = *p.Limit
	}
	if limit < 1 || limit > 100 || !start.Before(end) {
		return report, agentruntimestate.ErrInvalid
	}
	var cursor int64
	if p.Cursor != nil {
		cursor, err = strconv.ParseInt(*p.Cursor, 10, 64)
		if err != nil || cursor <= 0 {
			return report, agentruntimestate.ErrInvalid
		}
	}
	class := optionalText(p.ExecutionClass).String
	if class != "" && class != "foreground" && class != "background" && class != "unclassified" {
		return report, agentruntimestate.ErrInvalid
	}
	raw, err := s.queries.QueryModelUsage(ctx, store.QueryModelUsageParams{
		TenantID: tenantID, OwnerActorID: human.ID, Zone: zone,
		StartTime: pgtype.Timestamptz{Time: start, Valid: true},
		EndTime:   pgtype.Timestamptz{Time: end, Valid: true},
		BeforeID:  cursor, PageSize: int32(limit + 1), ClassFilter: class,
		TaskFilter: optionalText(p.TaskKind).String, AgentFilter: optionalText(p.AgentId).String, ModelFilter: optionalText(p.Model).String,
	})
	if err != nil {
		return report, err
	}
	if err = json.Unmarshal(raw, &report); err != nil {
		return report, err
	}
	if len(report.Events) > limit {
		report.Events = report.Events[:limit]
		report.NextCursor = &report.Events[limit-1].Id
	}
	return report, nil
}

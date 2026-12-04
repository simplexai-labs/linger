package agentregistry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentauth"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/idempotency"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/skill"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubagentapi"
)

// SkillConflictKind identifies why an Agent Skill set operation conflicted.
type SkillConflictKind string

const (
	// SkillConflictDefaultName reports a Skill name reserved by a managed platform default Skill.
	SkillConflictDefaultName SkillConflictKind = "default_name_conflict"
	// SkillConflictDuplicateName reports two Skills claiming the same case-insensitive Runtime name.
	SkillConflictDuplicateName SkillConflictKind = "duplicate_name"
	// SkillConflictDuplicateSkill reports the same Skill ID selected more than once.
	SkillConflictDuplicateSkill SkillConflictKind = "duplicate_skill"
	// SkillConflictCapacityExceeded reports an effective Skill count above skill.MaxSkills.
	SkillConflictCapacityExceeded SkillConflictKind = "capacity_exceeded"
	// SkillConflictUnavailableReference reports a binding referencing an unavailable or disabled Skill.
	SkillConflictUnavailableReference SkillConflictKind = "unavailable_reference"
	// SkillConflictInvalidConfig reports a Skill binding whose saved config does not match its schema.
	SkillConflictInvalidConfig SkillConflictKind = "invalid_config"
	// SkillConflictAmbiguousName reports multiple explicit bindings matching the same Skill name.
	SkillConflictAmbiguousName SkillConflictKind = "ambiguous_name"
)

// SkillSetConflictError carries safe, actionable conflict metadata while
// unwrapping to its sentinel cause (ErrSkillDefaultNameConflict or
// ErrAgentSkillEffectiveSetInvalid).
type SkillSetConflictError struct {
	Cause                 error
	Kind                  SkillConflictKind
	SkillName             string
	ConflictingSkillID    string
	ConflictingSkillIDs   []string
	ConflictingBindingIDs []string
	References            []string
	CurrentCount          int
	Limit                 int
	Summary               string
}

// Error returns the safe conflict summary.
func (e *SkillSetConflictError) Error() string {
	if e.Summary != "" {
		return e.Summary
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return ErrAgentSkillEffectiveSetInvalid.Error()
}

// Unwrap returns the sentinel conflict cause without leaking inner resolver sentinels.
func (e *SkillSetConflictError) Unwrap() error { return e.Cause }

// ErrDefaultSkillImmutable reports an attempt to unbind a managed platform default Skill.
var ErrDefaultSkillImmutable = errors.New("managed default Skill cannot be unbound")

// DefaultSkillImmutableError identifies the managed default Skill that cannot be unbound.
type DefaultSkillImmutableError struct {
	SkillID string
	Name    string
}

// Error returns a clear explanation naming the immutable default Skill.
func (e *DefaultSkillImmutableError) Error() string {
	return fmt.Sprintf("managed default Skill %s (%s) cannot be unbound", e.Name, e.SkillID)
}

// Unwrap matches ErrDefaultSkillImmutable.
func (e *DefaultSkillImmutableError) Unwrap() error { return ErrDefaultSkillImmutable }

func skillSetConflictFromPolicy(err error) error {
	detail, ok := skill.PolicyConflictDetails(err)
	if !ok {
		return fmt.Errorf("%w: %v", ErrAgentSkillEffectiveSetInvalid, err) //nolint:errorlint // inner Skill errors must not match sentinel branches ahead of ErrAgentSkillEffectiveSetInvalid
	}
	conflict := &SkillSetConflictError{
		Cause:               ErrAgentSkillEffectiveSetInvalid,
		Kind:                SkillConflictKind(detail.Kind),
		SkillName:           detail.SkillName,
		ConflictingSkillIDs: detail.SkillIDs,
		References:          detail.References,
		CurrentCount:        detail.CurrentCount,
		Limit:               detail.Limit,
	}
	if len(detail.SkillIDs) > 0 {
		conflict.ConflictingSkillID = detail.SkillIDs[0]
	}
	switch detail.Kind {
	case skill.PolicyConflictDuplicateName:
		conflict.Summary = fmt.Sprintf("Skill name %q conflicts with existing bound Skill (%s)", detail.SkillName, strings.Join(detail.SkillIDs, ", "))
	case skill.PolicyConflictDuplicateSkill:
		conflict.Summary = fmt.Sprintf("Duplicate Skill binding for %s", strings.Join(detail.SkillIDs, ", "))
	case skill.PolicyConflictCapacityExceeded:
		conflict.Summary = fmt.Sprintf("Effective Skill count %d exceeds limit %d; unbind unused explicit Skills before adding more", detail.CurrentCount, detail.Limit)
	case skill.PolicyConflictUnavailableReference:
		conflict.Summary = fmt.Sprintf("Skill set has unavailable binding references (%s)", strings.Join(detail.References, ", "))
	case skill.PolicyConflictInvalidConfig:
		conflict.Summary = fmt.Sprintf("Skill binding has invalid configuration (%s)", strings.Join(detail.References, ", "))
	default:
		conflict.Summary = err.Error()
	}
	return conflict
}

// AgentOwnSkillUnbindInput selects one explicit Skill binding owned by the calling Agent to unbind.
type AgentOwnSkillUnbindInput struct {
	BindingRef             string
	OperationID            string
	ExpectedBindingVersion *int64
}

// ListAgentOwnSkillBindings lists managed platform defaults and explicit Skill
// bindings strictly for the calling Agent identified by token.
func (s *Service) ListAgentOwnSkillBindings(ctx context.Context, authorizer agentauth.Authorizer, token string) (api.AgentOwnSkillBindingList, error) {
	// AuthorizeInTx may touch credential metadata, so keep RepeatableRead without ReadOnly.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return api.AgentOwnSkillBindingList{}, internal("begin Agent Skill binding list", err)
	}
	defer tx.Rollback(ctx)
	auth, err := authorizer.AuthorizeInTx(ctx, tx, token, "list_skill_bindings")
	if err != nil {
		return api.AgentOwnSkillBindingList{}, err
	}
	q := store.New(tx)
	revision, err := q.GetAgentSkillBindingVersion(ctx, auth.AgentActorID)
	if err != nil {
		return api.AgentOwnSkillBindingList{}, internal("load Agent Skill binding revision", err)
	}
	defaults, err := q.ListAllowedRequiredPlatformSkillSnapshotPackagesForAgent(ctx, auth.AgentActorID)
	if err != nil {
		return api.AgentOwnSkillBindingList{}, internal("list Agent default Skills", err)
	}
	explicit, err := q.ListAgentSkillBindingsWithMetadata(ctx, store.ListAgentSkillBindingsWithMetadataParams{
		AgentActorID: auth.AgentActorID, TenantID: auth.TenantID,
	})
	if err != nil {
		return api.AgentOwnSkillBindingList{}, internal("list Agent explicit Skill bindings", err)
	}
	items := make([]api.AgentOwnSkillBinding, 0, len(defaults)+len(explicit))
	effectiveCount := 0
	for _, item := range defaults {
		effectiveCount++
		items = append(items, api.AgentOwnSkillBinding{
			SkillId:         item.SkillID,
			Name:            item.Name,
			ManifestVersion: item.ManifestVersion,
			Source:          api.AgentOwnSkillBindingSourceDefault,
			IsDefault:       true,
			Enabled:         true,
			AccessScope:     api.AgentOwnSkillBindingAccessScopePlatform,
		})
	}
	for _, row := range explicit {
		if row.Enabled {
			effectiveCount++
		}
		bindingID := row.ID
		entry := api.AgentOwnSkillBinding{
			BindingId:       &bindingID,
			SkillId:         row.SkillID,
			Name:            row.Name,
			ManifestVersion: row.ManifestVersion,
			Source:          api.AgentOwnSkillBindingSourceExplicit,
			IsDefault:       false,
			Enabled:         row.Enabled,
			AccessScope:     api.AgentOwnSkillBindingAccessScope(row.AccessScope),
		}
		if row.UpdatedAt.Valid {
			updatedAt := row.UpdatedAt.Time.UTC()
			entry.UpdatedAt = &updatedAt
		}
		items = append(items, entry)
	}
	slices.SortFunc(items, func(left, right api.AgentOwnSkillBinding) int {
		if cmp := strings.Compare(strings.ToLower(left.Name), strings.ToLower(right.Name)); cmp != 0 {
			return cmp
		}
		return strings.Compare(left.SkillId, right.SkillId)
	})
	if err := tx.Commit(ctx); err != nil {
		return api.AgentOwnSkillBindingList{}, internal("commit Agent Skill binding list", err)
	}
	return api.AgentOwnSkillBindingList{
		AgentActorId:   auth.AgentActorID,
		BindingVersion: revision,
		EffectiveCount: effectiveCount,
		Limit:          skill.MaxSkills,
		Items:          items,
	}, nil
}

// UnbindAgentOwnSkillBinding soft-removes one explicit Skill binding belonging
// strictly to the calling Agent identified by token. Managed platform default
// Skills cannot be unbound; missing, cross-agent, or cross-tenant targets
// return pgx.ErrNoRows.
func (s *Service) UnbindAgentOwnSkillBinding(ctx context.Context, authorizer agentauth.Authorizer, token string, input AgentOwnSkillUnbindInput) (api.AgentUnbindSkillBindingResponse, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	defer tx.Rollback(ctx)
	auth, err := authorizer.AuthorizeInTx(ctx, tx, token, "unbind_skill_binding")
	if err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	q := store.New(tx)
	if err = q.AcquireUnifiedSkillPolicyExclusiveLock(ctx); err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	authority, err := q.AuthorizeAgentSkillBindingRuntimeWrite(ctx, store.AuthorizeAgentSkillBindingRuntimeWriteParams{
		AgentManagementID: auth.AgentID, TenantID: auth.TenantID,
	})
	if err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	if authority.ActorID != auth.AgentActorID || authority.TenantID != auth.TenantID {
		return api.AgentUnbindSkillBindingResponse{}, pgx.ErrNoRows
	}
	actorID := authority.ActorID
	if err = q.AcquireAdvisoryTransactionLock(ctx, "agent-skill-bindings|"+actorID); err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	if _, err = q.GetSkillAgentForShare(ctx, store.GetSkillAgentForShareParams{
		AgentActorID: actorID, TenantID: auth.TenantID,
	}); err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	var opKey idempotency.Key
	var requestHash []byte
	if input.OperationID != "" {
		opKey = idempotency.AccountKey(authority.CallerAccountID.String, "unbindAgentSkillBinding:"+auth.TenantID+":"+actorID, input.OperationID)
		requestHash = idempotency.HashRequest(struct {
			BindingRef             string
			ExpectedBindingVersion *int64
		}{input.BindingRef, input.ExpectedBindingVersion})
		if replay, found, replayErr := idempotency.Replay(ctx, tx, opKey, requestHash); replayErr != nil {
			return api.AgentUnbindSkillBindingResponse{}, replayErr
		} else if found {
			var decoded api.AgentUnbindSkillBindingResponse
			if err := json.Unmarshal(replay.Body, &decoded); err != nil {
				return api.AgentUnbindSkillBindingResponse{}, internal("decode replayed unbind Skill receipt", err)
			}
			decoded.Replayed = true
			if err := tx.Commit(ctx); err != nil {
				return api.AgentUnbindSkillBindingResponse{}, err
			}
			return decoded, nil
		}
	}
	explicit, err := q.ListAgentSkillBindingsWithMetadata(ctx, store.ListAgentSkillBindingsWithMetadataParams{
		AgentActorID: actorID, TenantID: auth.TenantID,
	})
	if err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	defaults, err := q.ListAllowedRequiredPlatformSkillSnapshotPackagesForAgent(ctx, actorID)
	if err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	target, err := resolveAgentSkillUnbindTarget(input.BindingRef, explicit, defaults)
	if err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	currentRevision, err := q.GetAgentSkillBindingVersion(ctx, actorID)
	if err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	if input.ExpectedBindingVersion != nil && currentRevision != *input.ExpectedBindingVersion {
		return api.AgentUnbindSkillBindingResponse{}, ErrAgentSkillBindingConflict
	}
	nextRevision := currentRevision + 1
	if _, err = q.DeleteAgentSkillBinding(ctx, store.DeleteAgentSkillBindingParams{
		BindingVersion:   nextRevision,
		ChangedByActorID: authority.CallerActorID,
		AgentActorID:     actorID,
		TenantID:         auth.TenantID,
		SkillID:          target.SkillID,
	}); err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	response := api.AgentUnbindSkillBindingResponse{
		Unbound:         true,
		BindingId:       target.ID,
		SkillId:         target.SkillID,
		Name:            target.Name,
		ManifestVersion: target.ManifestVersion,
		BindingVersion:  nextRevision,
		Replayed:        false,
	}
	if input.OperationID != "" {
		body, err := json.Marshal(response)
		if err != nil {
			return api.AgentUnbindSkillBindingResponse{}, internal("encode unbind Skill receipt", err)
		}
		if err := idempotency.Save(ctx, tx, opKey, requestHash, idempotency.Record{
			ResourceID: target.ID, Status: http.StatusOK, Body: body,
		}); err != nil {
			return api.AgentUnbindSkillBindingResponse{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return api.AgentUnbindSkillBindingResponse{}, err
	}
	return response, nil
}

func resolveAgentSkillUnbindTarget(
	ref string,
	explicit []store.ListAgentSkillBindingsWithMetadataRow,
	defaults []store.ListAllowedRequiredPlatformSkillSnapshotPackagesForAgentRow,
) (store.ListAgentSkillBindingsWithMetadataRow, error) {
	for _, row := range explicit {
		if row.ID == ref {
			return row, nil
		}
	}
	for _, row := range explicit {
		if row.SkillID == ref {
			return row, nil
		}
	}
	var nameMatches []store.ListAgentSkillBindingsWithMetadataRow
	for _, row := range explicit {
		if strings.EqualFold(row.Name, ref) {
			nameMatches = append(nameMatches, row)
		}
	}
	if len(nameMatches) == 1 {
		return nameMatches[0], nil
	}
	if len(nameMatches) > 1 {
		bindingIDs := make([]string, 0, len(nameMatches))
		skillIDs := make([]string, 0, len(nameMatches))
		for _, match := range nameMatches {
			bindingIDs = append(bindingIDs, match.ID)
			skillIDs = append(skillIDs, match.SkillID)
		}
		return store.ListAgentSkillBindingsWithMetadataRow{}, &SkillSetConflictError{
			Cause:                 ErrAgentSkillEffectiveSetInvalid,
			Kind:                  SkillConflictAmbiguousName,
			SkillName:             nameMatches[0].Name,
			ConflictingSkillIDs:   skillIDs,
			ConflictingBindingIDs: bindingIDs,
			Summary:               fmt.Sprintf("Multiple explicit bindings match Skill name %q (%s); pass an exact binding_id", nameMatches[0].Name, strings.Join(bindingIDs, ", ")),
		}
	}
	for _, item := range defaults {
		if item.SkillID == ref || strings.EqualFold(item.Name, ref) || strings.EqualFold(item.PackageName, ref) {
			return store.ListAgentSkillBindingsWithMetadataRow{}, &DefaultSkillImmutableError{
				SkillID: item.SkillID, Name: item.Name,
			}
		}
	}
	return store.ListAgentSkillBindingsWithMetadataRow{}, pgx.ErrNoRows
}

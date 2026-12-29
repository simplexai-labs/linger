package agentruntimestate

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/contracts-go/teamhubinternal"
)

var runUsageModelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

type RunTokenCounts struct {
	Input      int64  `json:"input"`
	CacheRead  int64  `json:"cache_read"`
	CacheWrite int64  `json:"cache_write"`
	Output     int64  `json:"output"`
	Reasoning  *int64 `json:"reasoning,omitempty"`
}
type RunUsage struct {
	RunTokenCounts
	Model           string          `json:"model"`
	Provider        string          `json:"provider"`
	Last            *RunTokenCounts `json:"last,omitempty"`
	CompactionCount *int64          `json:"compaction_count,omitempty"`
}

func validTokenCounts(value RunTokenCounts) bool {
	for _, number := range []int64{value.Input, value.CacheRead, value.CacheWrite, value.Output} {
		if number < 0 || number > 9007199254740991 {
			return false
		}
	}
	return value.Reasoning == nil || (*value.Reasoning >= 0 && *value.Reasoning <= value.Output)
}

func addUsageTotals(ctx context.Context, queries *store.Queries, usages []RunUsage) error {
	for _, usage := range usages {
		var reasoning, compactions int64
		if usage.Reasoning != nil {
			reasoning = *usage.Reasoning
		}
		if usage.CompactionCount != nil {
			compactions = *usage.CompactionCount
		}
		if err := queries.AddAgentUsageTotals(ctx, store.AddAgentUsageTotalsParams{
			Provider:         usage.Provider,
			Model:            usage.Model,
			InputTokens:      usage.Input,
			CacheReadTokens:  usage.CacheRead,
			CacheWriteTokens: usage.CacheWrite,
			OutputTokens:     usage.Output,
			ReasoningTokens:  reasoning,
			CompactionCount:  compactions,
		}); err != nil {
			return err
		}
	}
	return nil
}

// recordRunUsage writes one Runner Operation's usage onto its Run and adds it
// to the totals once; the caller owns the transaction, so the
// Run's usage and the totals always commit together.
func recordRunUsage(ctx context.Context, queries *store.Queries, runID, operationID string, usages []RunUsage) error {
	raw, err := canonicalJSON(usages)
	if err != nil {
		return err
	}
	recorded, err := queries.RecordAgentLocalRunUsage(ctx, store.RecordAgentLocalRunUsageParams{
		OperationID: operationID, Usage: raw, RunID: runID,
	})
	if err != nil || recorded == 0 {
		return err
	}
	return addUsageTotals(ctx, queries, usages)
}

const (
	runUsageRejectedMalformed    = "malformed"
	runUsageRejectedInvalidEntry = "invalid_entry"
)

type runUsageRejection struct {
	reason string
	model  string
}

func validRunUsageProvider(runtimeType, provider string) bool {
	switch runtimeType {
	case "codex":
		return provider == "openai"
	case "claude":
		return provider == "anthropic"
	case "antigravity":
		return provider == "antigravity" || provider == "unknown"
	case "acp":
		return provider == "acp" || provider == "unknown"
	case "pi":
		return provider == "pi" || provider == "unknown"
	default:
		return provider == "unknown"
	}
}

// filterLocalRunUsage keeps valid entries from a terminal's usage array. Structural
// problems reject the whole array; malformed or invalid entries are skipped individually.
// The result depends only on the reported bytes, so a replay keeps the same subset.
func filterLocalRunUsage(raw json.RawMessage, runtimeType string) ([]RunUsage, []runUsageRejection) {
	malformed := []runUsageRejection{{reason: runUsageRejectedMalformed}}
	var rawItems []json.RawMessage
	if json.Unmarshal(raw, &rawItems) != nil || len(rawItems) == 0 || len(rawItems) > 32 {
		return nil, malformed
	}
	var decoded []RunUsage
	var rejected []runUsageRejection
	for _, rawItem := range rawItems {
		var fields map[string]*json.RawMessage
		if json.Unmarshal(rawItem, &fields) != nil || fields["input"] == nil || fields["cache_read"] == nil || fields["cache_write"] == nil || fields["output"] == nil {
			rejected = append(rejected, runUsageRejection{reason: runUsageRejectedMalformed})
			continue
		}
		var usage RunUsage
		elemDecoder := json.NewDecoder(bytes.NewReader(rawItem))
		elemDecoder.DisallowUnknownFields()
		if elemDecoder.Decode(&usage) != nil {
			rejected = append(rejected, runUsageRejection{reason: runUsageRejectedMalformed})
			continue
		}
		var trailing any
		if elemDecoder.Decode(&trailing) != io.EOF {
			rejected = append(rejected, runUsageRejection{reason: runUsageRejectedMalformed})
			continue
		}
		decoded = append(decoded, usage)
	}
	sort.Slice(decoded, func(i, j int) bool { return decoded[i].Model < decoded[j].Model })
	for index := 1; index < len(decoded); index++ {
		if decoded[index-1].Model == decoded[index].Model {
			return nil, malformed
		}
	}
	var valid []RunUsage
	for _, usage := range decoded {
		if !validRunUsageProvider(runtimeType, usage.Provider) || !runUsageModelPattern.MatchString(usage.Model) || !validTokenCounts(usage.RunTokenCounts) ||
			(usage.Last != nil && !validTokenCounts(*usage.Last)) || (usage.CompactionCount != nil && (*usage.CompactionCount < 0 || *usage.CompactionCount > 9007199254740991)) {
			rejected = append(rejected, runUsageRejection{reason: runUsageRejectedInvalidEntry, model: usage.Model})
			continue
		}
		valid = append(valid, usage)
	}
	return valid, rejected
}

// RecordRunOperationInput names a Runner Operation of a Run. TurnID is the
// Runtime turn it started, empty until the Runtime reports one. Usage is the
// array its terminal reported; nil records the Operation as it starts.
type RecordRunOperationInput struct {
	ContextKey  string
	Epoch       string
	RunID       string
	OperationID string
	RuntimeType string
	TurnID      string
	Outcome     string
	Usage       json.RawMessage
}

func filterAndWarnRunUsage(ctx context.Context, raw json.RawMessage, runtimeType string, extraAttrs ...any) []RunUsage {
	usages, rejected := filterLocalRunUsage(raw, runtimeType)
	for _, rejection := range rejected {
		attrs := []any{"event", "agent_run_usage_rejected", "reason", rejection.reason}
		attrs = append(attrs, extraAttrs...)
		if rejection.model != "" {
			attrs = append(attrs, "model", rejection.model)
		}
		slog.WarnContext(ctx, "agent run usage rejected", attrs...)
	}
	return usages
}

// runHasRecordedOperation reports whether operationID was already registered on
// the Run's usage map when the Operation started, allowing a late terminal
// usage write to land idempotently after a requeue cleared run.Epoch while the
// caller's Context epoch is still active.
func runHasRecordedOperation(rawUsage []byte, operationID string) bool {
	if len(rawUsage) == 0 || operationID == "" {
		return false
	}
	var byOperation map[string]json.RawMessage
	if json.Unmarshal(rawUsage, &byOperation) != nil {
		return false
	}
	_, ok := byOperation[operationID]
	return ok
}

// RecordRunOperation keeps one entry per Runner Operation on its Run, and
// lands a terminal's usage once. Invalid usage entries are logged and
// skipped; they never fail the write.
func (s *Service) RecordRunOperation(ctx context.Context, input RecordRunOperationInput) error {
	if !validText(input.RunID, 1, 256) || !validText(input.OperationID, 1, 256) || !IsSupportedLocalRuntimeType(input.RuntimeType) ||
		(input.TurnID != "" && !validText(input.TurnID, 1, 256)) {
		return ErrInvalid
	}
	_, err := executeEpochTx(ctx, s, input.Epoch, func(ctx context.Context, _ pgx.Tx, queries *store.Queries) (bool, error) {
		run, err := queries.GetAgentLocalRun(ctx, store.GetAgentLocalRunParams{ContextKey: input.ContextKey, RunID: input.RunID})
		if isNoRows(err) {
			return false, ErrNotFound
		}
		if err != nil {
			return false, err
		}
		terminal := len(input.Usage) > 0 || input.Outcome != ""
		lateRequeuedUsage := terminal &&
			run.Status == "queued" &&
			!run.Epoch.Valid &&
			runHasRecordedOperation(run.Usage, input.OperationID)
		if run.Epoch.String != input.Epoch && !lateRequeuedUsage {
			return false, ErrFenced
		}
		if err := queries.RecordAgentLocalRunOperation(ctx, store.RecordAgentLocalRunOperationParams{
			OperationID: input.OperationID, RunID: input.RunID,
		}); err != nil {
			return false, err
		}
		if input.TurnID != "" {
			if err := queries.RecordAgentLocalRunTurn(ctx, store.RecordAgentLocalRunTurnParams{
				TurnID: input.TurnID, RunID: input.RunID,
			}); err != nil {
				return false, err
			}
		}
		if !terminal {
			return true, nil
		}
		var usages []RunUsage
		if len(input.Usage) > 0 {
			usages = filterAndWarnRunUsage(ctx, input.Usage, input.RuntimeType, "operation_id", input.OperationID, "run_id", input.RunID)
		}
		execution, err := queries.GetAgentExecutionContext(ctx, input.ContextKey)
		if err != nil {
			return false, err
		}
		class := "unclassified"
		switch run.VisibilityKind.String {
		case "foreground", "starting":
			class = "foreground"
		case "background_callback", "background_check", "background_proactive", "background_routine":
			class = "background"
		}
		event := store.InsertModelUsageEventParams{
			AttemptKey:     fmt.Sprintf("run:%d:%s:%s", len(input.RunID), input.RunID, input.OperationID),
			ExecutionClass: class, TaskKind: "run", TaskSubkind: cmp.Or(run.VisibilityKind.String, execution.ContextKind),
			Outcome: cmp.Or(input.Outcome, "unknown"), Measurement: "measured",
		}
		fresh, err := recordUsageEvents(ctx, queries, execution.AgentManagementID, input.RuntimeType, event, usages)
		if err != nil || !fresh || len(usages) == 0 {
			return fresh, err
		}
		return true, recordRunUsage(ctx, queries, input.RunID, input.OperationID, usages)
	})
	return err
}

// RecordUsageTotalsInput carries standalone Runtime usage (background model
// calls, failed invocations, or idle compactions) to add to agent_usage_totals.
type RecordUsageTotalsInput struct {
	Attribution *teamhubinternal.UsageAttribution
	RuntimeType string
	Usage       json.RawMessage
}

// RecordUsageTotals adds validated usage entries directly to
// agent_usage_totals without requiring a Local Run or Operation row.
func (s *Service) RecordUsageTotals(ctx context.Context, input RecordUsageTotalsInput) error {
	if !IsSupportedLocalRuntimeType(input.RuntimeType) || len(input.Usage) == 0 {
		return ErrInvalid
	}
	var usages []RunUsage
	attr := input.Attribution
	if attr == nil || attr.Measurement != "unknown" {
		usages = filterAndWarnRunUsage(ctx, input.Usage, input.RuntimeType, "runtime_type", input.RuntimeType)
	}
	if attr == nil && len(usages) == 0 {
		return nil
	}
	_, err := executeTx(ctx, s, func(ctx context.Context, _ pgx.Tx, queries *store.Queries) (bool, error) {
		if attr != nil {
			if (attr.InvokeId == nil) == (attr.CompactId == nil) || !validText(attr.TaskKind, 1, 128) || !validText(attr.Outcome, 1, 128) ||
				(attr.ExecutionClass != "foreground" && attr.ExecutionClass != "background" && attr.ExecutionClass != "unclassified") ||
				(attr.Measurement != "measured" && attr.Measurement != "estimated" && attr.Measurement != "unknown") {
				return false, ErrInvalid
			}
			prefix, id := "invoke:", attr.InvokeId
			if attr.CompactId != nil {
				prefix, id = "compact:", attr.CompactId
			}
			if !validText(*id, 1, 256) {
				return false, ErrInvalid
			}
			event := store.InsertModelUsageEventParams{AttemptKey: prefix + *id, ExecutionClass: attr.ExecutionClass, TaskKind: attr.TaskKind, TaskSubkind: attr.TaskSubkind, Outcome: attr.Outcome, Measurement: attr.Measurement}
			if attr.Model != nil && runUsageModelPattern.MatchString(*attr.Model) {
				event.Model = *attr.Model
			}
			if attr.MissingReason != nil && attr.Measurement == "unknown" {
				event.MissingReason = *attr.MissingReason
			}
			fresh, err := recordUsageEvents(ctx, queries, attr.AgentId, input.RuntimeType, event, usages)
			if err != nil || !fresh || attr.Measurement == "estimated" {
				return fresh, err
			}
			// Count a completed compaction even if only an auxiliary model reported tokens.
			if attr.CompactId != nil && attr.Outcome == "compacted" && event.Model != "" && !slices.ContainsFunc(usages, func(u RunUsage) bool { return u.CompactionCount != nil }) {
				count := int64(1)
				usages = append(usages, RunUsage{Provider: runtimeUsageProvider(input.RuntimeType), Model: event.Model, CompactionCount: &count})
			}
		}
		return true, addUsageTotals(ctx, queries, usages)
	})
	return err
}

// Resolve ownership from the registration even for receipts arriving after
// revocation. The caller cannot attribute an attempt to an arbitrary Human.
func recordUsageEvents(ctx context.Context, q *store.Queries, agentID, runtimeType string, event store.InsertModelUsageEventParams, usages []RunUsage) (bool, error) {
	agent, err := q.GetAgentRuntimeRegistrationForRunnerByManagementID(ctx, agentID)
	if isNoRows(err) {
		return false, ErrInvalid
	}
	if err != nil {
		return false, err
	}
	event.TenantID, event.OwnerActorID, event.AgentActorID = agent.TenantID, agent.CreatedByActorID, agent.ActorID
	if len(usages) == 0 {
		event.Measurement = "unknown"
		event.MissingReason = cmp.Or(event.MissingReason, "usage_not_reported")
		event.Model = cmp.Or(event.Model, agent.RuntimeModel, runtimeType)
		event.Provider = runtimeUsageProvider(runtimeType)
		n, err := q.InsertModelUsageEvent(ctx, event)
		return n > 0, err
	}
	for i, usage := range usages {
		event.EntryIndex = int32(i)
		event.Provider, event.Model = usage.Provider, usage.Model
		// Input is uncached. Output already includes reasoning.
		event.Tokens = pgtype.Int8{Int64: usage.Input + usage.CacheRead + usage.CacheWrite + usage.Output, Valid: true}
		n, err := q.InsertModelUsageEvent(ctx, event)
		if err != nil || n == 0 {
			return false, err
		}
	}
	return true, nil
}

func runtimeUsageProvider(runtimeType string) string {
	switch runtimeType {
	case "codex":
		return "openai"
	case "claude":
		return "anthropic"
	default:
		return runtimeType
	}
}

package voice

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	idgen "github.com/simplexai-labs/linger/apps/teamhub/internal/ids"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/voicelive"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

const liveTakeoverRunCancelLifetime = 3 * time.Second

// CancelLiveTakeoverMetaRuns actively notifies the Agent execution owner to
// abort any running Meta Run whose cancellation_requested flag was set by a
// Voice Live foreground takeover (including associated Task home Rooms when
// ownerActorID is provided). Best-effort with a short bounded timeout; the
// durable cancellation_requested flag in PostgreSQL remains the fallback.
func (s *Service) CancelLiveTakeoverMetaRuns(ctx context.Context, tenantID, agentActorID, roomID, ownerActorID string) {
	if s == nil || s.agentRuns == nil || s.queries == nil || tenantID == "" || agentActorID == "" || roomID == "" {
		return
	}
	cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), liveTakeoverRunCancelLifetime)
	defer cancel()
	runs, err := s.queries.ListRunningMetaRunsForLiveTakeover(cancelCtx, store.ListRunningMetaRunsForLiveTakeoverParams{
		TenantID: tenantID, AgentActorID: agentActorID, RoomID: roomID, OwnerActorID: ownerActorID,
	})
	if err != nil {
		if s.logger != nil {
			s.logger.WarnContext(cancelCtx, "voice_live.takeover_list_runs_failed", "room_id", roomID, "error", err)
		}
		return
	}
	for _, run := range runs {
		if !run.RoomID.Valid || run.RoomID.String == "" || !run.AgentManagementID.Valid || run.AgentManagementID.String == "" {
			continue
		}
		if _, err := s.agentRuns.CancelRun(cancelCtx, roomagent.RunCancelCommand{
			RequestID: idgen.New("voice_live_takeover"),
			RunID:     run.RunID,
			AgentID:   run.AgentManagementID.String,
			RoomID:    run.RoomID.String,
		}); err != nil && s.logger != nil {
			s.logger.WarnContext(cancelCtx, "voice_live.takeover_cancel_run_failed", "run_id", run.RunID, "room_id", run.RoomID.String, "error", err)
		}
	}
}

// RoomVoiceLiveTurnActivity reads the sanitized direct Voice Live tool
// operations for one session turn (optionally filtered to one call_id).
// It reports pgx.ErrNoRows when the caller does not own the Voice Session in
// the Room, and voicelive.ErrInvalid when query identifiers are malformed.
func (s *Service) RoomVoiceLiveTurnActivity(ctx context.Context, accountID, roomID, voiceSessionID, turnID, callID string) (httpapi.VoiceLiveTurnActivity, error) {
	voiceSessionID = strings.TrimSpace(voiceSessionID)
	turnID = strings.TrimSpace(turnID)
	callID = strings.TrimSpace(callID)
	if voiceSessionID == "" || turnID == "" || len(voiceSessionID) > 64 || len(turnID) > 255 || len(callID) > 255 {
		return httpapi.VoiceLiveTurnActivity{}, voicelive.ErrInvalid
	}
	if _, err := s.queries.GetVoiceLiveSessionForActivity(ctx, store.GetVoiceLiveSessionForActivityParams{
		AccountID:      accountID,
		VoiceSessionID: voiceSessionID,
		RoomID:         roomID,
	}); err != nil {
		return httpapi.VoiceLiveTurnActivity{}, err
	}
	links, err := s.queries.GetVoiceLiveTurnActivityLinks(ctx, store.GetVoiceLiveTurnActivityLinksParams{
		VoiceSessionID: voiceSessionID,
		TurnID:         turnID,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return httpapi.VoiceLiveTurnActivity{}, internal("load live turn activity links", err)
	}
	rows, err := s.queries.ListVoiceLiveTurnToolCalls(ctx, store.ListVoiceLiveTurnToolCallsParams{
		VoiceSessionID: voiceSessionID,
		TurnID:         turnID,
		CallID:         callID,
	})
	if err != nil {
		return httpapi.VoiceLiveTurnActivity{}, internal("list live turn tool calls", err)
	}
	operations := make([]httpapi.VoiceLiveToolOperation, 0, len(rows))
	for _, row := range rows {
		operations = append(operations, sanitizeVoiceLiveToolOperation(row))
	}
	activity := httpapi.VoiceLiveTurnActivity{
		VoiceSessionId: voiceSessionID,
		TurnId:         turnID,
		RoomId:         roomID,
		Operations:     operations,
	}
	if links.HumanMessageID != "" {
		humanID := links.HumanMessageID
		activity.HumanMessageId = &humanID
	}
	if links.ReplyMessageID != "" {
		replyID := links.ReplyMessageID
		activity.ReplyMessageId = &replyID
	}
	if links.Interrupted {
		interrupted := true
		activity.Interrupted = &interrupted
	}
	if links.PlayedMs.Valid {
		played := int(links.PlayedMs.Int32)
		activity.PlayedMs = &played
	}
	return activity, nil
}

var voiceLiveRedactedKeys = map[string]struct{}{
	"authorization": {},
	"api_key":       {},
	"apikey":        {},
	"token":         {},
	"access_token":  {},
	"refresh_token": {},
	"secret":        {},
	"password":      {},
	"cookie":        {},
	"cookies":       {},
	"credential":    {},
	"credentials":   {},
	"body":          {},
	"content":       {},
	"markdown":      {},
	"html":          {},
	"email_body":    {},
	"raw_message":   {},
	"page":          {},
	"clickable":     {},
	"text":          {},
	"value":         {},
	"input":         {},
	"transcript":    {},
	"quick_notes":   {},
	"notes":         {},
	"snippet":       {},
	"excerpt":       {},
	"hits":          {},
	"results":       {},
	"messages":      {},
	"emails":        {},
	"draft":         {},
	"subject":       {},
	"to":            {},
	"cc":            {},
	"bcc":           {},
	"recipients":    {},
	"headers":       {},
	"prompt":        {},
	"details":       {},
	"requirement":   {},
}

func sanitizeVoiceLiveToolOperation(row store.ListVoiceLiveTurnToolCallsRow) httpapi.VoiceLiveToolOperation {
	toolName := row.Name
	if toolName == "record_page_read" {
		toolName = "read_page"
	}
	op := httpapi.VoiceLiveToolOperation{
		CallId:    row.CallID,
		TurnId:    row.TurnID,
		ToolName:  toolName,
		State:     httpapi.VoiceLiveToolOperationState(row.State),
		CreatedAt: row.CreatedAt.Time,
	}
	var outcome struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	if json.Unmarshal([]byte(row.Output), &outcome) == nil {
		status := strings.TrimSpace(outcome.Status)
		if status == "" {
			status = strings.TrimSpace(outcome.Error)
		}
		if status != "" {
			status = truncateVoiceActivityText(status, 64)
			op.Status = &status
		}
	}
	summary := buildVoiceLiveToolSummary(toolName, row.Arguments, row.State, op.Status)
	if summary != "" {
		op.Summary = &summary
	}
	if sanitizedArgs := sanitizeVoiceLiveJSON(row.Arguments, 1000); sanitizedArgs != "" {
		op.SanitizedArguments = &sanitizedArgs
	}
	if row.State != "running" {
		if sanitizedOutput := sanitizeVoiceLiveJSON(row.Output, 1000); sanitizedOutput != "" {
			op.SanitizedOutput = &sanitizedOutput
		}
	}
	return op
}

func buildVoiceLiveToolSummary(toolName, rawArgs, state string, status *string) string {
	label := toolName
	if toolName == "page_action" {
		var args struct {
			Action string `json:"action"`
		}
		if json.Unmarshal([]byte(rawArgs), &args) == nil && strings.TrimSpace(args.Action) != "" {
			label = "page_action (" + strings.TrimSpace(args.Action) + ")"
		}
	}
	if state == "running" {
		return truncateVoiceActivityText(label+" · running", 200)
	}
	if status != nil && *status != "" {
		return truncateVoiceActivityText(label+" · "+*status, 200)
	}
	return truncateVoiceActivityText(label+" · "+state, 200)
}

func sanitizeVoiceLiveJSON(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var decoded any
	if json.Unmarshal([]byte(trimmed), &decoded) != nil {
		return "[redacted]"
	}
	cleaned := sanitizeVoiceLiveValue(decoded, 0)
	encoded, err := json.Marshal(cleaned)
	if err != nil {
		return ""
	}
	return truncateVoiceActivityText(string(encoded), maxRunes)
}

func sanitizeVoiceLiveValue(value any, depth int) any {
	if depth > 4 {
		return "[truncated]"
	}
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			lower := strings.ToLower(strings.TrimSpace(key))
			if _, redacted := voiceLiveRedactedKeys[lower]; redacted {
				out[key] = "[redacted]"
				continue
			}
			out[key] = sanitizeVoiceLiveValue(item, depth+1)
		}
		return out
	case []any:
		limit := min(len(typed), 10)
		out := make([]any, 0, limit)
		for i := 0; i < limit; i++ {
			out = append(out, sanitizeVoiceLiveValue(typed[i], depth+1))
		}
		return out
	case string:
		return truncateVoiceActivityText(typed, 200)
	default:
		return typed
	}
}

func truncateVoiceActivityText(value string, limit int) string {
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit])
}

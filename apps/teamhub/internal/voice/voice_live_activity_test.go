package voice

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func TestSanitizeVoiceLiveToolOperationRedactsSecretsAndNormalizesPageRead(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	op := sanitizeVoiceLiveToolOperation(store.ListVoiceLiveTurnToolCallsRow{
		CallID:    "call_1",
		TurnID:    "lt_1",
		Name:      "record_page_read",
		State:     "completed",
		Arguments: `{"target":"main","authorization":"Bearer secret-token","page":"private full DOM body","api_key":"sk-123"}`,
		Output:    `{"status":"ok","body":"sensitive email contents","nested":{"access_token":"tok-999","count":2}}`,
		CreatedAt: pgtype.Timestamptz{Time: now, Valid: true},
	})
	if op.ToolName != "read_page" {
		t.Fatalf("ToolName = %q, want read_page", op.ToolName)
	}
	if op.SanitizedArguments == nil || strings.Contains(*op.SanitizedArguments, "secret-token") || strings.Contains(*op.SanitizedArguments, "private full DOM body") || strings.Contains(*op.SanitizedArguments, "sk-123") {
		t.Fatalf("SanitizedArguments leaked sensitive fields: %v", op.SanitizedArguments)
	}
	if !strings.Contains(*op.SanitizedArguments, `"target":"main"`) || !strings.Contains(*op.SanitizedArguments, `"[redacted]"`) {
		t.Fatalf("SanitizedArguments unexpected: %q", *op.SanitizedArguments)
	}
	if op.SanitizedOutput == nil || strings.Contains(*op.SanitizedOutput, "sensitive email contents") || strings.Contains(*op.SanitizedOutput, "tok-999") {
		t.Fatalf("SanitizedOutput leaked sensitive fields: %v", op.SanitizedOutput)
	}
	if op.Status == nil || *op.Status != "ok" {
		t.Fatalf("Status = %v, want ok", op.Status)
	}

	running := sanitizeVoiceLiveToolOperation(store.ListVoiceLiveTurnToolCallsRow{
		CallID:    "call_2",
		TurnID:    "lt_1",
		Name:      "page_action",
		State:     "running",
		Arguments: `{"action":"click","target":"e1"}`,
		Output:    `{"status":"ignored-while-running"}`,
		CreatedAt: pgtype.Timestamptz{Time: now, Valid: true},
	})
	if running.SanitizedOutput != nil {
		t.Fatalf("running operation should omit output, got %q", *running.SanitizedOutput)
	}
	if running.Summary == nil || !strings.Contains(*running.Summary, "page_action (click)") {
		t.Fatalf("running summary = %v", running.Summary)
	}

	docAndInput := sanitizeVoiceLiveToolOperation(store.ListVoiceLiveTurnToolCallsRow{
		CallID:    "call_3",
		TurnID:    "lt_1",
		Name:      "page_action",
		State:     "completed",
		Arguments: `{"action":"type","target":"t1","text":"super-secret-password","value":"raw-input-value"}`,
		Output:    `{"document_id":"doc_1","title":"Private Spec","text":"confidential document excerpt"}`,
		CreatedAt: pgtype.Timestamptz{Time: now, Valid: true},
	})
	if docAndInput.SanitizedArguments == nil || strings.Contains(*docAndInput.SanitizedArguments, "super-secret-password") || strings.Contains(*docAndInput.SanitizedArguments, "raw-input-value") {
		t.Fatalf("SanitizedArguments leaked typed input: %v", docAndInput.SanitizedArguments)
	}
	if docAndInput.SanitizedOutput == nil || strings.Contains(*docAndInput.SanitizedOutput, "confidential document excerpt") {
		t.Fatalf("SanitizedOutput leaked document text: %v", docAndInput.SanitizedOutput)
	}
	if !strings.Contains(*docAndInput.SanitizedOutput, `"document_id":"doc_1"`) {
		t.Fatalf("SanitizedOutput lost safe metadata: %q", *docAndInput.SanitizedOutput)
	}

	malformed := sanitizeVoiceLiveToolOperation(store.ListVoiceLiveTurnToolCallsRow{
		CallID:    "call_4",
		TurnID:    "lt_1",
		Name:      "read_document",
		State:     "completed",
		Arguments: `not-valid-json secret-argument`,
		Output:    `not-valid-json secret-document-output`,
		CreatedAt: pgtype.Timestamptz{Time: now, Valid: true},
	})
	if malformed.SanitizedArguments == nil || *malformed.SanitizedArguments != "[redacted]" {
		t.Fatalf("malformed arguments should redact, got %v", malformed.SanitizedArguments)
	}
	if malformed.SanitizedOutput == nil || *malformed.SanitizedOutput != "[redacted]" {
		t.Fatalf("malformed output should redact, got %v", malformed.SanitizedOutput)
	}
}

package agentruntimestate

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestMetaContextCursorRoundTripAndValidation(t *testing.T) {
	const agentManagementID = "agent-reviewer"
	cursor := encodeMetaContextCursor(agentManagementID)
	decoded, err := decodeMetaContextCursor(cursor)
	if err != nil || decoded != agentManagementID {
		t.Fatalf("decode meta Context cursor=%q value=%q err=%v", cursor, decoded, err)
	}
	for _, invalid := range []string{"invalid!", "_w"} {
		if _, err := decodeMetaContextCursor(invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("decode invalid meta Context cursor %q error=%v", invalid, err)
		}
	}
}

func TestContextCompactionStateValidationAndDecoding(t *testing.T) {
	ref := ContextRef{AgentID: "agent-reviewer", Kind: "meta", RoomID: "room-1"}
	key, err := EncodeContextRef(ref)
	if err != nil {
		t.Fatalf("encode ref: %v", err)
	}
	row := contextRecord{
		ContextKey:        key,
		TenantID:          "tenant-1",
		AgentActorID:      "actor-1",
		AgentManagementID: ref.AgentID,
		ContextKind:       ref.Kind,
		RoomID:            pgtype.Text{String: ref.RoomID, Valid: true},
		RoomKind:          pgtype.Text{String: "direct", Valid: true},
		TargetResidency:   "active",
		StateRevision:     1,
		NextInputSequence: 1,
		CompactionState:   []byte(`{"succeeded_runs":3,"period_started_at_ms":1000,"last_run_at_ms":2000,"notice_pending":true,"notice_message_id":"msg-1"}`),
	}
	decoded, err := contextFromRowWithTaskMetadata(row, nil, nil)
	if err != nil {
		t.Fatalf("decode valid compaction state: %v", err)
	}
	if decoded.CompactionState == nil ||
		decoded.CompactionState.SucceededRuns != 3 ||
		decoded.CompactionState.PeriodStartedAtMs == nil || *decoded.CompactionState.PeriodStartedAtMs != 1000 ||
		decoded.CompactionState.LastRunAtMs == nil || *decoded.CompactionState.LastRunAtMs != 2000 ||
		!decoded.CompactionState.NoticePending ||
		decoded.CompactionState.NoticeMessageID == nil || *decoded.CompactionState.NoticeMessageID != "msg-1" {
		t.Fatalf("unexpected decoded compaction state: %#v", decoded.CompactionState)
	}

	row.CompactionState = []byte(`{"succeeded_runs":-1,"notice_pending":false}`)
	if _, err := contextFromRowWithTaskMetadata(row, nil, nil); err == nil {
		t.Fatal("expected error for negative succeeded_runs in stored compaction state")
	}

	neg := int64(-5)
	msgID := "msg-1"
	emptyID := "   "
	tooLongID := strings.Repeat("a", 1001)
	if !validCompactionState(nil) {
		t.Fatal("expected nil compaction state to be valid")
	}
	if !validCompactionState(&CompactionState{SucceededRuns: 0, NoticePending: true, NoticeMessageID: &msgID}) {
		t.Fatal("expected compaction state with notice_message_id and notice_pending=true to be valid")
	}
	for _, invalid := range []*CompactionState{
		{SucceededRuns: -1, NoticePending: false},
		{SucceededRuns: 0, PeriodStartedAtMs: &neg, NoticePending: false},
		{SucceededRuns: 0, LastRunAtMs: &neg, NoticePending: false},
		{SucceededRuns: 0, NoticePending: false, NoticeMessageID: &msgID},
		{SucceededRuns: 0, NoticePending: true, NoticeMessageID: &emptyID},
		{SucceededRuns: 0, NoticePending: true, NoticeMessageID: &tooLongID},
	} {
		if validCompactionState(invalid) {
			t.Fatalf("validCompactionState(%#v) = true, want false", invalid)
		}
		if err := validateSetContextCompactionStateInput(SetContextCompactionStateInput{
			ContextKey:      key,
			Epoch:           "agent-epoch-v1:1:abc",
			CompactionState: invalid,
		}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("validateSetContextCompactionStateInput(%#v) error = %v, want ErrInvalid", invalid, err)
		}
	}
	if err := validateSetContextCompactionStateInput(SetContextCompactionStateInput{
		ContextKey:              key,
		Epoch:                   "agent-epoch-v1:1:abc",
		ExpectedSessionRevision: &neg,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("validateSetContextCompactionStateInput negative session revision = %v, want ErrInvalid", err)
	}
	zero := int64(0)
	if err := validateSetContextCompactionStateInput(SetContextCompactionStateInput{
		ContextKey:              key,
		Epoch:                   "agent-epoch-v1:1:abc",
		ExpectedSessionRevision: &zero,
	}); err != nil {
		t.Fatalf("validateSetContextCompactionStateInput zero session revision = %v, want nil", err)
	}
}

func TestContextPromptDeliveryStateValidationAndDecoding(t *testing.T) {
	ref := ContextRef{AgentID: "agent-reviewer", Kind: "meta", RoomID: "room-1"}
	key, err := EncodeContextRef(ref)
	if err != nil {
		t.Fatalf("encode ref: %v", err)
	}
	memHash := strings.Repeat("a", 64)
	resHash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	runID := "run-123"
	row := contextRecord{
		ContextKey:          key,
		TenantID:            "tenant-1",
		AgentActorID:        "actor-1",
		AgentManagementID:   ref.AgentID,
		ContextKind:         ref.Kind,
		RoomID:              pgtype.Text{String: ref.RoomID, Valid: true},
		RoomKind:            pgtype.Text{String: "direct", Valid: true},
		TargetResidency:     "active",
		StateRevision:       1,
		NextInputSequence:   1,
		PromptDeliveryState: []byte(`{"user_memory_sha256":"` + memHash + `","context_resources_sha256":"` + resHash + `","confirmed_run_id":"` + runID + `"}`),
		LastClaimedRunID:    pgtype.Text{String: runID, Valid: true},
	}
	decoded, err := contextFromRowWithTaskMetadata(row, nil, nil)
	if err != nil {
		t.Fatalf("decode valid prompt delivery state: %v", err)
	}
	if decoded.PromptDeliveryState == nil ||
		decoded.PromptDeliveryState.UserMemorySHA256 == nil || *decoded.PromptDeliveryState.UserMemorySHA256 != memHash ||
		decoded.PromptDeliveryState.ContextResourcesSHA256 == nil || *decoded.PromptDeliveryState.ContextResourcesSHA256 != resHash ||
		decoded.PromptDeliveryState.ConfirmedRunID == nil || *decoded.PromptDeliveryState.ConfirmedRunID != runID ||
		decoded.LastClaimedRunID != runID {
		t.Fatalf("unexpected decoded prompt delivery state=%#v lastClaimedRunID=%q", decoded.PromptDeliveryState, decoded.LastClaimedRunID)
	}

	// Confirmed-run-only state is preserved (never normalized away) for empty completed Runs.
	row.PromptDeliveryState = []byte(`{"confirmed_run_id":"` + runID + `"}`)
	decodedRunOnly, err := contextFromRowWithTaskMetadata(row, nil, nil)
	if err != nil {
		t.Fatalf("decode confirmed_run_id-only prompt delivery state: %v", err)
	}
	if decodedRunOnly.PromptDeliveryState == nil ||
		decodedRunOnly.PromptDeliveryState.ConfirmedRunID == nil ||
		*decodedRunOnly.PromptDeliveryState.ConfirmedRunID != runID ||
		decodedRunOnly.PromptDeliveryState.UserMemorySHA256 != nil ||
		decodedRunOnly.PromptDeliveryState.ContextResourcesSHA256 != nil {
		t.Fatalf("unexpected confirmed_run_id-only state: %#v", decodedRunOnly.PromptDeliveryState)
	}

	// Empty JSON object and false-only resend flags normalize to nil.
	for _, raw := range []string{
		`{}`,
		`{"user_memory_resend_required":false}`,
		`{"context_resources_resend_required":false}`,
		`{"user_memory_resend_required":false,"context_resources_resend_required":false}`,
	} {
		row.PromptDeliveryState = []byte(raw)
		decodedEmpty, err := contextFromRowWithTaskMetadata(row, nil, nil)
		if err != nil {
			t.Fatalf("decode empty prompt delivery state %s: %v", raw, err)
		}
		if decodedEmpty.PromptDeliveryState != nil {
			t.Fatalf("expected nil for %s, got %#v", raw, decodedEmpty.PromptDeliveryState)
		}
	}

	// Resend-required flags decode cleanly alone or alongside the other channel's confirmed hash.
	row.PromptDeliveryState = []byte(`{"user_memory_resend_required":true,"context_resources_sha256":"` + resHash + `"}`)
	decodedMixed, err := contextFromRowWithTaskMetadata(row, nil, nil)
	if err != nil {
		t.Fatalf("decode mixed resend prompt delivery state: %v", err)
	}
	if decodedMixed.PromptDeliveryState == nil ||
		!decodedMixed.PromptDeliveryState.UserMemoryResendRequired ||
		decodedMixed.PromptDeliveryState.UserMemorySHA256 != nil ||
		decodedMixed.PromptDeliveryState.ContextResourcesResendRequired ||
		decodedMixed.PromptDeliveryState.ContextResourcesSHA256 == nil ||
		*decodedMixed.PromptDeliveryState.ContextResourcesSHA256 != resHash {
		t.Fatalf("unexpected mixed prompt delivery state: %#v", decodedMixed.PromptDeliveryState)
	}

	// Stored JSONB tolerates unknown future fields for rolling upgrades/rollbacks.
	row.PromptDeliveryState = []byte(`{"user_memory_sha256":"` + memHash + `","future_field":"v2"}`)
	decodedForward, err := contextFromRowWithTaskMetadata(row, nil, nil)
	if err != nil {
		t.Fatalf("decode forward-compatible prompt delivery state: %v", err)
	}
	if decodedForward.PromptDeliveryState == nil ||
		decodedForward.PromptDeliveryState.UserMemorySHA256 == nil ||
		*decodedForward.PromptDeliveryState.UserMemorySHA256 != memHash ||
		decodedForward.PromptDeliveryState.ContextResourcesSHA256 != nil {
		t.Fatalf("unexpected forward-compatible prompt delivery state: %#v", decodedForward.PromptDeliveryState)
	}

	// Invalid hashes, mutually exclusive resend+sha256, and non-object JSON fail decoding.
	for _, raw := range []string{
		`[]`,
		`"not-an-object"`,
		`123`,
		`{"user_memory_sha256":"` + strings.Repeat("A", 64) + `"}`,
		`{"context_resources_sha256":"short"}`,
		`{"user_memory_sha256":""}`,
		`{"user_memory_sha256":"` + memHash + `","user_memory_resend_required":true}`,
		`{"context_resources_sha256":"` + resHash + `","context_resources_resend_required":true}`,
		`{"confirmed_run_id":""}`,
		`{"confirmed_run_id":" run-1"}`,
		`{"confirmed_run_id":"run-1 "}`,
		`{"confirmed_run_id":"` + strings.Repeat("r", 129) + `"}`,
	} {
		row.PromptDeliveryState = []byte(raw)
		if _, err := contextFromRowWithTaskMetadata(row, nil, nil); err == nil {
			t.Fatalf("expected error decoding invalid stored prompt_delivery_state %s", raw)
		}
	}

	if !validPromptDeliveryState(nil) {
		t.Fatal("expected nil prompt delivery state to be valid")
	}
	if !validPromptDeliveryState(&PromptDeliveryState{}) {
		t.Fatal("expected empty prompt delivery state to be valid")
	}
	if normalizePromptDeliveryState(&PromptDeliveryState{}) != nil {
		t.Fatal("expected empty prompt delivery state to normalize to nil")
	}
	if normalizePromptDeliveryState(&PromptDeliveryState{UserMemoryResendRequired: false, ContextResourcesResendRequired: false}) != nil {
		t.Fatal("expected false-only resend prompt delivery state to normalize to nil")
	}
	if !validPromptDeliveryState(&PromptDeliveryState{UserMemorySHA256: &memHash}) {
		t.Fatal("expected single-field prompt delivery state to be valid")
	}
	if !validPromptDeliveryState(&PromptDeliveryState{UserMemorySHA256: &memHash, ContextResourcesSHA256: &resHash}) {
		t.Fatal("expected two-field prompt delivery state to be valid")
	}
	if !validPromptDeliveryState(&PromptDeliveryState{UserMemoryResendRequired: true}) {
		t.Fatal("expected user_memory_resend_required prompt delivery state to be valid")
	}
	if !validPromptDeliveryState(&PromptDeliveryState{ContextResourcesResendRequired: true, UserMemorySHA256: &memHash}) {
		t.Fatal("expected cross-channel resend + hash prompt delivery state to be valid")
	}
	if !validPromptDeliveryState(&PromptDeliveryState{ConfirmedRunID: &runID}) {
		t.Fatal("expected confirmed_run_id-only prompt delivery state to be valid")
	}
	if normalizePromptDeliveryState(&PromptDeliveryState{ConfirmedRunID: &runID}) == nil {
		t.Fatal("expected confirmed_run_id-only prompt delivery state to be preserved by normalization")
	}

	emptyStr := ""
	paddedRunID := " run-1 "
	tooLongRunID := strings.Repeat("r", 129)
	tooShort := strings.Repeat("a", 63)
	tooLong := strings.Repeat("a", 65)
	upper := strings.Repeat("A", 64)
	nonHex := strings.Repeat("g", 64)
	for _, invalid := range []*PromptDeliveryState{
		{UserMemorySHA256: &emptyStr},
		{UserMemorySHA256: &tooShort},
		{UserMemorySHA256: &tooLong},
		{UserMemorySHA256: &upper},
		{UserMemorySHA256: &nonHex},
		{ContextResourcesSHA256: &emptyStr},
		{ContextResourcesSHA256: &tooShort},
		{ContextResourcesSHA256: &tooLong},
		{ContextResourcesSHA256: &upper},
		{ContextResourcesSHA256: &nonHex},
		{UserMemorySHA256: &memHash, UserMemoryResendRequired: true},
		{ContextResourcesSHA256: &resHash, UserMemoryResendRequired: false, ContextResourcesResendRequired: true},
		{ConfirmedRunID: &emptyStr},
		{ConfirmedRunID: &paddedRunID},
		{ConfirmedRunID: &tooLongRunID},
	} {
		if validPromptDeliveryState(invalid) {
			t.Fatalf("validPromptDeliveryState(%#v) = true, want false", invalid)
		}
		if err := validateSetContextPromptDeliveryStateInput(SetContextPromptDeliveryStateInput{
			ContextKey:          key,
			Epoch:               "agent-epoch-v1:1:abc",
			PromptDeliveryState: invalid,
		}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("validateSetContextPromptDeliveryStateInput(%#v) error = %v, want ErrInvalid", invalid, err)
		}
	}
	neg := int64(-1)
	zero := int64(0)
	if err := validateSetContextPromptDeliveryStateInput(SetContextPromptDeliveryStateInput{
		ContextKey:              key,
		Epoch:                   "agent-epoch-v1:1:abc",
		ExpectedSessionRevision: &neg,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("validateSetContextPromptDeliveryStateInput negative session revision = %v, want ErrInvalid", err)
	}
	if err := validateSetContextPromptDeliveryStateInput(SetContextPromptDeliveryStateInput{
		ContextKey:              key,
		Epoch:                   "agent-epoch-v1:1:abc",
		ExpectedSessionRevision: &zero,
		PromptDeliveryState:     &PromptDeliveryState{UserMemorySHA256: &memHash, ContextResourcesSHA256: &resHash},
	}); err != nil {
		t.Fatalf("validateSetContextPromptDeliveryStateInput valid input = %v, want nil", err)
	}
}

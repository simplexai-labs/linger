package typedcard

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func TestSecretInputDecisionDraftValidation(t *testing.T) {
	t.Parallel()
	draft, err := DecisionCommand{
		SecretInput: &SecretInputDecision{
			Title:       " Magpie API Key ",
			Purpose:     " Configure Magpie provider in ~/.config/magpie/config.json ",
			FieldLabel:  " API Key ",
			Target:      " ~/.config/magpie/config.json ",
			Placeholder: " sk-... ",
		},
	}.draft()
	if err != nil {
		t.Fatalf("valid draft failed: %v", err)
	}
	if draft.kind != DecisionKindSecretInput || draft.text != "Magpie API Key" || draft.lifetime != SecretInputDefaultTTL {
		t.Fatalf("unexpected draft: %+v", draft)
	}
	view, ok := draft.view.(secretInputView)
	if !ok || view.Title != "Magpie API Key" || view.FieldLabel != "API Key" || view.Target != "~/.config/magpie/config.json" || view.Placeholder != "sk-..." {
		t.Fatalf("unexpected view: %+v", draft.view)
	}

	custom, err := DecisionCommand{
		SecretInput: &SecretInputDecision{
			Title:      "GitHub Token",
			Purpose:    "Authenticate gh CLI",
			FieldLabel: "Personal access token",
			TTL:        5 * time.Minute,
		},
	}.draft()
	if err != nil || custom.lifetime != 5*time.Minute {
		t.Fatalf("custom TTL draft=%+v err=%v", custom, err)
	}

	for name, cmd := range map[string]SecretInputDecision{
		"empty title":          {Purpose: "p", FieldLabel: "Key"},
		"multiline title":      {Title: "line1\nline2", Purpose: "p", FieldLabel: "Key"},
		"too long title":       {Title: strings.Repeat("a", 121), Purpose: "p", FieldLabel: "Key"},
		"empty purpose":        {Title: "t", FieldLabel: "Key"},
		"too long purpose":     {Title: "t", Purpose: strings.Repeat("p", 2001), FieldLabel: "Key"},
		"empty field label":    {Title: "t", Purpose: "p"},
		"multiline field":      {Title: "t", Purpose: "p", FieldLabel: "a\nb"},
		"too long target":      {Title: "t", Purpose: "p", FieldLabel: "Key", Target: strings.Repeat("x", 241)},
		"too long placeholder": {Title: "t", Purpose: "p", FieldLabel: "Key", Placeholder: strings.Repeat("x", 121)},
		"ttl too short":        {Title: "t", Purpose: "p", FieldLabel: "Key", TTL: 30 * time.Second},
		"ttl too long":         {Title: "t", Purpose: "p", FieldLabel: "Key", TTL: 31 * time.Minute},
	} {
		if _, err := (DecisionCommand{SecretInput: &cmd}).draft(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: err=%v, want ErrInvalid", name, err)
		}
	}
}

func TestNormalizeDecisionAnswerSecretInput(t *testing.T) {
	t.Parallel()
	answer, status, err := normalizeDecisionAnswer(DecisionKindSecretInput, nil, DecisionAnswerCommand{
		Decision: "deny",
		Comment:  "Use staging instead",
	})
	if err != nil || status != "denied" || answer.Decision != "deny" || answer.Comment != "Use staging instead" {
		t.Fatalf("deny with comment: answer=%+v status=%q err=%v", answer, status, err)
	}
	answer, status, err = normalizeDecisionAnswer(DecisionKindSecretInput, nil, DecisionAnswerCommand{Decision: "deny"})
	if err != nil || status != "denied" || answer.Decision != "deny" {
		t.Fatalf("deny without comment: answer=%+v status=%q err=%v", answer, status, err)
	}
	for _, invalid := range []DecisionAnswerCommand{
		{Decision: "approve"},
		{Decision: "submit"},
		{Decision: "submitted"},
		{Decision: "configured"},
	} {
		if _, _, err := normalizeDecisionAnswer(DecisionKindSecretInput, nil, invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("command %+v: err=%v, want ErrInvalid", invalid, err)
		}
	}
}

func TestEncodeSecretInputCardAndNoticesNeverLeakSecret(t *testing.T) {
	t.Parallel()
	viewJSON, _ := json.Marshal(secretInputView{
		Title:       "Magpie API Key",
		Purpose:     "Write API key to Magpie config",
		FieldLabel:  "API Key",
		Target:      "~/.config/magpie/config.json",
		Placeholder: "sk-...",
	})
	expires := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	resultData, _ := json.Marshal(secretInputResultData{SecretID: "secret_abc123", ExpiresAt: expires})
	resultJSON, _ := json.Marshal(decisionStoredResult{Data: resultData})
	answerJSON, _ := json.Marshal(decisionAnswer{Decision: "submitted"})

	decider := store.Actor{ID: "actor_human", Kind: "human", DisplayName: "Alice"}
	requester := store.Actor{ID: "actor_agent", Kind: "agent", DisplayName: "Linger"}
	rawCard, err := encodeDecisionCard(
		store.MessageCard{CardType: "personal_notice", Intent: "decision_requested", Version: 2},
		decider, requester, &decider,
		decisionRecord{
			ID:        "decision_secret_1",
			Kind:      DecisionKindSecretInput,
			Status:    "answered",
			View:      viewJSON,
			Answer:    answerJSON,
			Result:    resultJSON,
			DecidedAt: pgtype.Timestamptz{Time: expires, Valid: true},
		},
	)
	if err != nil {
		t.Fatalf("encodeDecisionCard failed: %v", err)
	}
	if strings.Contains(string(rawCard), "secret_abc123") {
		t.Fatalf("public card projection must not expose secret_id: %s", rawCard)
	}
	var projected map[string]any
	if err := json.Unmarshal(rawCard, &projected); err != nil {
		t.Fatal(err)
	}
	if projected["kind"] != DecisionKindSecretInput || projected["title"] != "Magpie API Key" {
		t.Fatalf("unexpected projected card: %v", projected)
	}

	notice, err := decisionNoticeText("decision_secret_1", decisionRecord{
		Kind:   DecisionKindSecretInput,
		Status: "answered",
		View:   viewJSON,
		Answer: answerJSON,
		Result: resultJSON,
	})
	if err != nil {
		t.Fatalf("decisionNoticeText answered failed: %v", err)
	}
	if !strings.Contains(notice, "secret_abc123") || !strings.Contains(notice, "teamhub secret exec secret_abc123") {
		t.Fatalf("answered notice missing handle or exec hint: %q", notice)
	}

	denied, err := decisionNoticeText("decision_secret_1", decisionRecord{
		Kind:   DecisionKindSecretInput,
		Status: "denied",
		View:   viewJSON,
		Answer: []byte(`{"decision":"deny","comment":"Not now"}`),
	})
	if err != nil || !strings.Contains(denied, "declined") || !strings.Contains(denied, "Not now") {
		t.Fatalf("denied notice=%q err=%v", denied, err)
	}

	expired, err := decisionNoticeText("decision_secret_1", decisionRecord{
		Kind:           DecisionKindSecretInput,
		Status:         "expired",
		View:           viewJSON,
		AlterEgoTaskID: pgtype.Text{String: "workitem_1", Valid: true},
	})
	if err != nil || !strings.Contains(expired, "expired") || !strings.Contains(expired, "Do not ask for the secret in plain chat") {
		t.Fatalf("expired notice=%q err=%v", expired, err)
	}
}

func TestValidateSubmittedSecret(t *testing.T) {
	t.Parallel()
	if err := validateSubmittedSecret("sk-valid-secret-123"); err != nil {
		t.Fatalf("valid secret failed: %v", err)
	}
	for name, candidate := range map[string]string{
		"empty":      "",
		"whitespace": "   \t\n ",
		"too large":  strings.Repeat("a", SecretInputMaxSecretBytes+1),
		"nul byte":   "sk-abc\x00def",
	} {
		if err := validateSubmittedSecret(candidate); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: err=%v, want ErrInvalid", name, err)
		}
	}
}

func TestClassifySecretInputAuthority(t *testing.T) {
	t.Parallel()
	v1 := int64(1)
	v2 := int64(2)
	cases := []struct {
		name            string
		status          string
		open            bool
		cardVersion     int64
		expectedVersion *int64
		want            secretInputAuthorityOutcome
	}{
		{name: "pending and open proceeds", status: "pending", open: true, cardVersion: 1, expectedVersion: &v1, want: secretAuthorityProceed},
		{name: "pending past expiry triggers lazy expire", status: "pending", open: false, cardVersion: 1, expectedVersion: &v1, want: secretAuthorityExpireNow},
		{name: "already expired returns expired", status: "expired", open: false, cardVersion: 2, expectedVersion: &v1, want: secretAuthorityAlreadyExpired},
		{name: "already answered returns conflict", status: "answered", open: false, cardVersion: 2, expectedVersion: &v2, want: secretAuthorityConflict},
		{name: "denied returns conflict", status: "denied", open: false, cardVersion: 2, expectedVersion: &v2, want: secretAuthorityConflict},
		{name: "version mismatch while open returns conflict", status: "pending", open: true, cardVersion: 2, expectedVersion: &v1, want: secretAuthorityConflict},
	}
	for _, tc := range cases {
		if got := classifySecretInputAuthority(tc.status, tc.open, tc.cardVersion, tc.expectedVersion); got != tc.want {
			t.Fatalf("%s: got=%v want=%v", tc.name, got, tc.want)
		}
	}
}

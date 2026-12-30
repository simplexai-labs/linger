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

func TestBrowserTakeoverDecisionNormalizeAndTitle(t *testing.T) {
	t.Parallel()
	valid := BrowserTakeoverDecision{
		TakeoverID:   "to_123",
		AgentActorID: "actor_agent_1",
		RunID:        "run_1",
		Origin:       "https://github.com/login",
		Kind:         "login_required",
		Source:       "agent_browser",
		AppName:      "Google Chrome",
		BundleID:     "com.google.Chrome",
		CanTakeover:  true,
		HasCover:     true,
	}
	normalized, err := valid.normalize()
	if err != nil {
		t.Fatalf("normalize valid failed: %v", err)
	}
	if got := browserTakeoverTitle(normalized); got != "Sign in required (github.com)" {
		t.Fatalf("browserTakeoverTitle = %q, want Sign in required (github.com)", got)
	}

	noOrigin := valid
	noOrigin.Origin = ""
	noOrigin.Kind = "captcha"
	if got := browserTakeoverTitle(noOrigin); got != "Security check required (Google Chrome)" {
		t.Fatalf("browserTakeoverTitle without origin = %q", got)
	}

	noOrigin.Kind = "verification"
	if got := browserTakeoverTitle(noOrigin); got != "Verification required (Google Chrome)" {
		t.Fatalf("browserTakeoverTitle verification = %q", got)
	}

	desktopRequested := BrowserTakeoverDecision{
		TakeoverID:   "to_desktop_1",
		AgentActorID: "actor_agent_1",
		RunID:        "run_2",
		Kind:         "user_requested",
		Source:       "desktop_window",
		AppName:      "Calculator",
		BundleID:     "com.apple.calculator",
		CanTakeover:  true,
		HasCover:     true,
	}
	normDesktop, err := desktopRequested.normalize()
	if err != nil {
		t.Fatalf("normalize desktop user_requested failed: %v", err)
	}
	if got := browserTakeoverTitle(normDesktop); got != "Window ready to control (Calculator)" {
		t.Fatalf("browserTakeoverTitle user_requested = %q, want Window ready to control (Calculator)", got)
	}

	for name, bad := range map[string]BrowserTakeoverDecision{
		"missing takeover_id": {AgentActorID: "a", Kind: "login_required", Source: "agent_browser", AppName: "Chrome"},
		"missing agent":       {TakeoverID: "to_1", Kind: "login_required", Source: "agent_browser", AppName: "Chrome"},
		"bad kind":            {TakeoverID: "to_1", AgentActorID: "a", Kind: "unknown", Source: "agent_browser", AppName: "Chrome"},
		"bad source":          {TakeoverID: "to_1", AgentActorID: "a", Kind: "login_required", Source: "safari", AppName: "Chrome"},
		"missing app_name":    {TakeoverID: "to_1", AgentActorID: "a", Kind: "login_required", Source: "agent_browser"},
		"bundle_id too long":  {TakeoverID: "to_1", AgentActorID: "a", Kind: "login_required", Source: "agent_browser", AppName: "Chrome", BundleID: strings.Repeat("b", 201)},
	} {
		if _, err := bad.normalize(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: err=%v, want ErrInvalid", name, err)
		}
	}
}

func TestBrowserTakeoverAnswerNormalizationAndEncoding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cmd    DecisionAnswerCommand
		status string
	}{
		{DecisionAnswerCommand{Decision: "done"}, "answered"},
		{DecisionAnswerCommand{Decision: "skipped"}, "answered"},
		{DecisionAnswerCommand{Decision: "done", Comment: "note"}, ""},
		{DecisionAnswerCommand{Decision: "skipped", Comment: "note"}, ""},
		{DecisionAnswerCommand{Decision: "approve"}, ""},
		{DecisionAnswerCommand{Decision: "deny"}, ""},
		{DecisionAnswerCommand{Decision: "submit"}, ""},
	} {
		ans, status, err := normalizeDecisionAnswer(DecisionKindBrowserTakeover, nil, tc.cmd)
		if tc.status == "" {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("%+v: err=%v, want ErrInvalid", tc.cmd, err)
			}
			continue
		}
		if err != nil || status != tc.status || ans.Decision != tc.cmd.Decision {
			t.Fatalf("%+v: ans=%+v status=%q err=%v", tc.cmd, ans, status, err)
		}
	}

	viewJSON, _ := json.Marshal(BrowserTakeoverDecision{
		TakeoverID:   "to_abc",
		AgentActorID: "actor_nova",
		RunID:        "run_1",
		SessionID:    "vp_1",
		Origin:       "https://github.com",
		Kind:         "login_required",
		Source:       "agent_browser",
		AppName:      "Google Chrome",
		CanTakeover:  true,
		HasCover:     true,
	})
	decider := store.Actor{ID: "actor_alice", Kind: "human", DisplayName: "Alice"}
	requester := store.Actor{ID: "actor_nova", Kind: "agent", DisplayName: "Nova"}
	record := store.MessageCard{CardType: "personal_notice", Intent: "decision_requested", Version: 2}
	decided := pgtype.Timestamptz{Time: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC), Valid: true}

	for _, tc := range []struct {
		name          string
		terminalState string
		stoppedByUser bool
		wantStatus    string
		wantDecision  string
		wantOutcome   string
	}{
		{"returned", OutcomeCodeReturned, false, "answered", "done", OutcomeCodeReturned},
		{"cancelled", OutcomeCodeCancelled, false, "answered", "skipped", OutcomeCodeCancelled},
		{"stopped", OutcomeCodeExpired, true, "expired", "", OutcomeCodeStoppedByUser},
		{"lost", OutcomeCodeLost, false, "expired", "", OutcomeCodeLost},
		{"expired", OutcomeCodeExpired, false, "expired", "", OutcomeCodeExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, answerJSON, resultJSON, outcomeCode, err := browserTakeoverTerminalFields(tc.terminalState, tc.stoppedByUser)
			if err != nil || status != tc.wantStatus || outcomeCode != tc.wantOutcome {
				t.Fatalf("terminal fields = (%q, %q, %v), want (%q, %q)", status, outcomeCode, err, tc.wantStatus, tc.wantOutcome)
			}
			var decidedBy *store.Actor
			var decidedAt pgtype.Timestamptz
			if len(answerJSON) > 0 {
				decidedBy = &decider
				decidedAt = decided
			}
			rec := decisionRecord{
				ID:        "decision_to",
				Kind:      DecisionKindBrowserTakeover,
				Status:    status,
				View:      viewJSON,
				Answer:    answerJSON,
				Result:    resultJSON,
				DecidedAt: decidedAt,
			}
			if notice, err := decisionNoticeText("decision_to", rec); err != nil || notice != "" {
				t.Fatalf("decisionNoticeText = (%q, %v), want empty", notice, err)
			}
			encoded, err := encodeDecisionCard(record, decider, requester, decidedBy, rec)
			if err != nil {
				t.Fatalf("encodeDecisionCard failed: %v", err)
			}
			var card map[string]any
			if err := json.Unmarshal(encoded, &card); err != nil {
				t.Fatal(err)
			}
			if card["kind"] != DecisionKindBrowserTakeover || card["status"] != tc.wantStatus || card["outcome_code"] != tc.wantOutcome {
				t.Fatalf("unexpected encoded card: %s", encoded)
			}
			view, ok := card["browser_takeover"].(map[string]any)
			if !ok || view["takeover_id"] != "to_abc" || view["can_takeover"] != true || view["has_cover"] != true {
				t.Fatalf("unexpected browser_takeover view: %s", encoded)
			}
			if tc.wantDecision != "" {
				ans := card["answer"].(map[string]any)
				if ans["decision"] != tc.wantDecision {
					t.Fatalf("answer.decision = %v, want %q", ans["decision"], tc.wantDecision)
				}
			}
		})
	}
}

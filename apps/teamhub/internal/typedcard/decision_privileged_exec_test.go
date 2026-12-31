package typedcard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func TestPrivilegedExecDraftValidationAndRiskClassification(t *testing.T) {
	t.Parallel()

	draft, err := (PrivilegedExecDecision{
		Title:            "Configure Wi-Fi DNS",
		Purpose:          "Switch DNS resolvers to Cloudflare and Google DNS.",
		Argv:             []string{"networksetup", "-setdnsservers", "Wi-Fi", "1.1.1.1", "8.8.8.8"},
		Cwd:              "/Users/alice",
		ComputerID:       "comp_mac_1",
		HostName:         "Alice's MacBook Pro",
		Platform:         "darwin",
		RequiresPassword: true,
	}).draft()
	if err != nil {
		t.Fatalf("valid draft failed: %v", err)
	}
	if draft.kind != DecisionKindPrivilegedExec {
		t.Fatalf("kind = %q, want %q", draft.kind, DecisionKindPrivilegedExec)
	}
	if draft.lifetime != PrivilegedExecDefaultTTL {
		t.Fatalf("lifetime = %v, want %v", draft.lifetime, PrivilegedExecDefaultTTL)
	}
	view, ok := draft.view.(privilegedExecView)
	if !ok {
		t.Fatalf("unexpected view type %T", draft.view)
	}
	if view.CommandDisplay != "sudo networksetup -setdnsservers Wi-Fi 1.1.1.1 8.8.8.8" {
		t.Fatalf("command_display = %q", view.CommandDisplay)
	}
	if view.RiskLevel != "high" {
		t.Fatalf("risk_level = %q, want high for networksetup", view.RiskLevel)
	}
	if view.MaxAttempts != PrivilegedExecMaxAttempts || view.AttemptsUsed != 0 {
		t.Fatalf("attempts = %d/%d", view.AttemptsUsed, view.MaxAttempts)
	}
	if len(view.CommandDigest) != 64 || view.ComputerID != "comp_mac_1" {
		t.Fatalf("command_digest length = %d computer_id = %q", len(view.CommandDigest), view.ComputerID)
	}
	if view.CommandDigest == PrivilegedExecCommandDigest("comp_mac_2", view.Argv, view.Cwd) {
		t.Fatal("command_digest must bind computer_id")
	}

	// Medium-risk non-system command with special shell characters gets cleanly quoted.
	medDraft, err := (PrivilegedExecDecision{
		Title:            "List Homebrew packages",
		Purpose:          "Inspect installed packages.",
		Argv:             []string{"brew", "info", "my pkg's"},
		Cwd:              "/tmp",
		ComputerID:       "comp_mac_1",
		HostName:         "Dev Mac",
		Platform:         "darwin",
		RequiresPassword: false,
		TTL:              120 * time.Second,
	}).draft()
	if err != nil {
		t.Fatalf("medium draft failed: %v", err)
	}
	medView := medDraft.view.(privilegedExecView)
	if medView.RiskLevel != "medium" {
		t.Fatalf("risk_level = %q, want medium", medView.RiskLevel)
	}
	if medView.CommandDisplay != `brew info 'my pkg'\''s'` {
		t.Fatalf("command_display = %q", medView.CommandDisplay)
	}

	// V1 blocked interpreters, escalators, Linger internal paths, missing computer_id, invalid platform/TTL.
	invalidCases := []PrivilegedExecDecision{
		{Title: "Missing computer", Purpose: "p", Argv: []string{"brew", "list"}, Cwd: "/tmp", HostName: "Mac", Platform: "darwin"},
		{Title: "Shell", Purpose: "p", Argv: []string{"bash", "-c", "id"}, Cwd: "/tmp", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin"},
		{Title: "Python", Purpose: "p", Argv: []string{"/usr/bin/python3.12", "-c", "print(1)"}, Cwd: "/tmp", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin"},
		{Title: "Sudo", Purpose: "p", Argv: []string{"sudo", "id"}, Cwd: "/tmp", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin"},
		{Title: "Linger state", Purpose: "p", Argv: []string{"cat", "/Users/a/.linger-canary/x"}, Cwd: "/tmp", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin"},
		{Title: "Linger dotdir", Purpose: "p", Argv: []string{"cat", "/Users/a/.linger/config.json"}, Cwd: "/tmp", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin"},
		{Title: "Linger app support", Purpose: "p", Argv: []string{"ls", "/Users/a/Library/Application Support/Linger"}, Cwd: "/tmp", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin"},
		{Title: "Linger flag path", Purpose: "p", Argv: []string{"cp", "--target=/Users/a/.linger/x", "/tmp/a"}, Cwd: "/tmp", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin"},
		{Title: "Linger relative traversal", Purpose: "p", Argv: []string{"cat", "../.linger/state"}, Cwd: "/Users/a/work", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin"},
		{Title: "Linger cwd traversal", Purpose: "p", Argv: []string{"cat", "secret"}, Cwd: "/Users/a/linger/computer/x/../state", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin"},
		{Title: "Windows", Purpose: "p", Argv: []string{"netsh", "show"}, Cwd: "/tmp", ComputerID: "comp_1", HostName: "PC", Platform: "windows"},
		{Title: "Short TTL", Purpose: "p", Argv: []string{"brew", "list"}, Cwd: "/tmp", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin", TTL: 10 * time.Second},
		{Title: "Long TTL", Purpose: "p", Argv: []string{"brew", "list"}, Cwd: "/tmp", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin", TTL: 600 * time.Second},
		{Title: "Relative cwd", Purpose: "p", Argv: []string{"brew", "list"}, Cwd: "relative/dir", ComputerID: "comp_1", HostName: "Mac", Platform: "darwin"},
	}
	for _, tc := range invalidCases {
		if _, err := tc.draft(); err == nil {
			t.Errorf("expected error for invalid draft %q", tc.Title)
		}
	}
}

func TestPrivilegedExecNormalizeAnswerDenyOnly(t *testing.T) {
	t.Parallel()
	if _, _, err := normalizeDecisionAnswer(DecisionKindPrivilegedExec, nil, DecisionAnswerCommand{Decision: "approve"}); err == nil {
		t.Fatal("approve via generic decide endpoint must be rejected")
	}
	ans, status, err := normalizeDecisionAnswer(DecisionKindPrivilegedExec, nil, DecisionAnswerCommand{
		Decision: "deny",
		Comment:  "Not right now",
	})
	if err != nil {
		t.Fatalf("deny failed: %v", err)
	}
	if status != "denied" || ans.Decision != "deny" || ans.Comment != "Not right now" {
		t.Fatalf("unexpected deny result: status=%q ans=%+v", status, ans)
	}
}

func TestPrivilegedExecEncodeCardAndNotices(t *testing.T) {
	t.Parallel()
	draft, err := (PrivilegedExecDecision{
		Title:            "Restart nginx",
		Purpose:          "Apply TLS certificate renewal.",
		Argv:             []string{"systemctl", "restart", "nginx"},
		Cwd:              "/etc/nginx",
		ComputerID:       "comp_linux_1",
		HostName:         "Build Box",
		Platform:         "linux",
		RequiresPassword: true,
	}).draft()
	if err != nil {
		t.Fatal(err)
	}
	viewJSON, _ := json.Marshal(draft.view)
	exp := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	exitCode := 0
	durationMS := int64(420)
	dataJSON, _ := json.Marshal(privilegedExecResultData{ExitCode: &exitCode, DurationMS: &durationMS, Output: "restarted ok"})
	resJSON, _ := json.Marshal(decisionStoredResult{
		Outcome:     "Command succeeded on Build Box (exit code 0).",
		OutcomeCode: OutcomeCodePrivilegedSucceeded,
		Data:        dataJSON,
	})
	ansJSON, _ := json.Marshal(decisionAnswer{Decision: "approve"})

	decider := store.Actor{ID: "actor_h", Kind: "human", DisplayName: "Alice"}
	requester := store.Actor{ID: "actor_a", Kind: "agent", DisplayName: "Ops"}
	encoded, err := encodeDecisionCard(
		store.MessageCard{CardType: "personal_notice", Intent: "decision_requested", Version: 3},
		decider, requester, &decider,
		decisionRecord{
			ID:        "decision_priv_1",
			Kind:      DecisionKindPrivilegedExec,
			Status:    "succeeded",
			ExpiresAt: pgtype.Timestamptz{Time: exp, Valid: true},
			View:      viewJSON,
			Answer:    ansJSON,
			Result:    resJSON,
			DecidedAt: pgtype.Timestamptz{Time: exp, Valid: true},
		},
	)
	if err != nil {
		t.Fatalf("encodeDecisionCard failed: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["kind"] != DecisionKindPrivilegedExec || decoded["outcome_code"] != OutcomeCodePrivilegedSucceeded {
		t.Fatalf("unexpected card header: %+v", decoded)
	}
	pv, ok := decoded["privileged_exec"].(map[string]any)
	if !ok || pv["host_name"] != "Build Box" || pv["expires_at"] != exp.Format(time.RFC3339) {
		t.Fatalf("unexpected privileged_exec view: %+v", pv)
	}

	notice, err := decisionNoticeText("decision_priv_1", decisionRecord{
		Kind:   DecisionKindPrivilegedExec,
		Status: "succeeded",
		View:   viewJSON,
		Answer: ansJSON,
		Result: resJSON,
	})
	if err != nil {
		t.Fatalf("decisionNoticeText failed: %v", err)
	}
	if !strings.Contains(notice, "exit_code=0") || !strings.Contains(notice, "restarted ok") {
		t.Fatalf("unexpected notice text: %q", notice)
	}

	unknownResJSON, _ := json.Marshal(decisionStoredResult{
		Outcome:     "Execution status on Build Box is unknown because the bridge connection dropped after dispatch.",
		OutcomeCode: OutcomeCodePrivilegedExecUnknown,
	})
	unknownNotice, err := decisionNoticeText("decision_priv_1", decisionRecord{
		Kind:   DecisionKindPrivilegedExec,
		Status: "unknown",
		View:   viewJSON,
		Answer: ansJSON,
		Result: unknownResJSON,
	})
	if err != nil {
		t.Fatalf("unknown decisionNoticeText failed: %v", err)
	}
	if !strings.Contains(unknownNotice, "outcome is unknown") {
		t.Fatalf("unexpected unknown notice text: %q", unknownNotice)
	}
}

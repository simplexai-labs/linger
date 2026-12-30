package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexQuotaPause(t *testing.T) {
	for _, mode := range []string{"settled", "unknown reset", "open tool", "crash", "error timing", "retry timing"} {
		t.Run(mode, func(t *testing.T) {
			turn := codexFakeTurn{Status: "failed", Error: "private fixture detail", ErrorInfo: json.RawMessage(`"usageLimitExceeded"`), Items: []map[string]any{
				codexStartedItem(map[string]any{"id": "tool", "type": "commandExecution", "command": "record-fixture"}),
				codexCompletedItem(map[string]any{"id": "tool", "type": "commandExecution", "status": "completed", "exitCode": 0}),
			}}
			noticeTiming := mode == "error timing" || mode == "retry timing"
			if !noticeTiming && mode != "unknown reset" {
				for _, id := range []string{"codex", "other"} {
					turn.Items = append(turn.Items, map[string]any{"method": "account/rateLimits/updated", "params": map[string]any{"rateLimits": map[string]any{"limitId": id, "primary": map[string]int{"usedPercent": 100, "resetsAt": 1893456000}}}})
				}
			}
			if mode == "open tool" {
				turn.Items = append(turn.Items, codexStartedItem(map[string]any{"id": "pending", "type": "fileChange"}))
			}
			if noticeTiming || mode == "crash" {
				timing := map[string]int{"retryAfterSeconds": 42}
				if noticeTiming {
					timing["resetsAt"] = 1893456000
				} else {
					turn.Die = "17"
				}
				turn.Items = append(turn.Items, map[string]any{"method": "error", "params": map[string]any{
					"threadId": "$THREAD", "turnId": "$TURN", "willRetry": mode == "retry timing",
					"error": map[string]any{"message": turn.Error, "codexErrorInfo": map[string]any{"usageLimitExceeded": timing}},
				}})
			}
			path := filepath.Join(t.TempDir(), "commands")
			fake := newCodexFake(t, []codexFakeTurn{turn}, map[string]string{"FAKE_COUNT_COMMANDS": path})
			withResidentCap(t, codexResidents, 0)
			var log codexTestLog
			out, _ := codexDrain(t, fake.runtime(log.logger()), "one operation", fake.spec())
			if commands, err := os.ReadFile(path); err != nil || string(commands) != "x" || fake.count("turn/start") != 1 {
				t.Fatalf("commands %q, %v", commands, err)
			}
			if strings.Contains(log.String()+out.PublicDetail, turn.Error) {
				t.Fatal("provider detail leaked")
			}
			r := out.Diagnostics.Recovery
			if out.Status != statusFailed || out.Diagnostics.FailureCode() != "quota_exhausted" || r == nil || r.CompletedTools != 1 || r.AccountSwitch != "unsupported" {
				t.Fatalf("outcome=%+v recovery=%+v", out, r)
			}
			wantSafety := "review_required"
			if mode == "open tool" || mode == "crash" {
				wantSafety = "execution_outcome_unknown"
			}
			reset := "2030-01-01T00:00:00Z"
			if mode == "unknown reset" {
				reset = ""
			}
			if r.Safety != wantSafety || r.ResetAt != reset {
				t.Fatalf("recovery=%+v", r)
			}
			if (noticeTiming || mode == "crash") && (r.RetryAfterSeconds == nil || *r.RetryAfterSeconds != 42) {
				t.Fatalf("lost retry delay: %+v", r)
			}
		})
	}
}

func TestCodexQuotaTiming(t *testing.T) {
	d := codexErrorDiagnostics(json.RawMessage(`{"usageLimitExceeded":{"httpStatusCode":429,"resetsAt":1893456000,"retryAfterSeconds":42}}`))
	if d.FailureCode() != "quota_exhausted" || d.Recovery == nil || d.Recovery.ResetAt != "2030-01-01T00:00:00Z" || d.Recovery.RetryAfterSeconds == nil || *d.Recovery.RetryAfterSeconds != 42 {
		t.Fatalf("timing = %+v", d.Recovery)
	}
	clone := d.clone()
	clone.Recovery.ResetAt = ""
	*clone.Recovery.RetryAfterSeconds = 0
	if d.Recovery.ResetAt == "" || *d.Recovery.RetryAfterSeconds != 42 {
		t.Fatal("clone shares recovery state")
	}
	for _, raw := range []string{`{"usageLimitExceeded":{"resetsAt":-1,"retryAfterSeconds":-42}}`, `{"usageLimitExceeded":{"resetsAt":null,"retryAfterSeconds":null}}`} {
		d = codexErrorDiagnostics(json.RawMessage(raw))
		if d.Recovery == nil || d.Recovery.ResetAt != "" || d.Recovery.RetryAfterSeconds != nil {
			t.Fatalf("invalid timing projected from %s", raw)
		}
	}
	for _, raw := range []string{`{"limitId":"other","primary":{"usedPercent":100,"resetsAt":123}}`, `{"limitId":"codex","primary":{"usedPercent":10,"resetsAt":123}}`} {
		if reset, _ := codexWindowReset([]byte(raw)); reset != 0 {
			t.Fatal("guessed a reset from an unrelated window")
		}
	}
}

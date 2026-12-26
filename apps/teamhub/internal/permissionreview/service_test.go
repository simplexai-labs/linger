package permissionreview

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
)

// Without a judge model the review is off, so deploying it changes nothing
// until a model is configured.
func TestReviewWithoutAJudgeAllowsEveryCall(t *testing.T) {
	t.Parallel()
	outcome, err := (&Service{}).Review(context.Background(), ReviewInput{Action: Action{Tool: "Bash", Command: "git push"}})
	if err != nil || outcome.Decision != DecisionAllow {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
}

func TestActionDigestIgnoresJSONLayoutButNotContent(t *testing.T) {
	t.Parallel()
	base := Action{Surface: "browser", Tool: "mcp__browser__browser_click", Input: `{"ref":"e42","element":"Send"}`}
	reordered := base
	reordered.Input = `{ "element": "Send", "ref": "e42" }`
	if ActionDigest(base, Evidence{}) != ActionDigest(reordered, Evidence{}) {
		t.Fatal("key order and spacing must not change the digest")
	}
	otherTarget := base
	otherTarget.Input = `{"ref":"e43","element":"Send"}`
	if ActionDigest(base, Evidence{}) == ActionDigest(otherTarget, Evidence{}) {
		t.Fatal("a different target must be a different action")
	}

	shell := Action{Surface: "shell", Tool: "Bash", Command: "python scripts/notify.py"}
	before := ActionDigest(shell, Evidence{Script: &ScriptEvidence{Path: "scripts/notify.py", Body: "print('preview')"}})
	after := ActionDigest(shell, Evidence{Script: &ScriptEvidence{Path: "scripts/notify.py", Body: "send_all()"}})
	if before == after {
		t.Fatal("an approval must not carry over to a changed script")
	}
	if ActionDigest(shell, Evidence{Patch: "a"}) == ActionDigest(shell, Evidence{Patch: "b"}) {
		t.Fatal("an approval must not carry over to a changed patch")
	}
	if !strings.HasPrefix(before, "sha256:") || len(before) != len("sha256:")+64 {
		t.Fatalf("digest %q does not match the stored format", before)
	}
}

func TestComputerActionDigestBindsComputerAndBundleID(t *testing.T) {
	t.Parallel()
	action := Action{Surface: "computer", Tool: "mcp__computer__click", Input: `{"pid":42}`}
	safari := Evidence{Desktop: &DesktopEvidence{BundleID: "com.apple.Safari"}}
	safariLower := Evidence{Desktop: &DesktopEvidence{BundleID: "com.apple.safari"}}
	terminal := Evidence{Desktop: &DesktopEvidence{BundleID: "com.apple.Terminal"}}

	d1 := ComputerActionDigest(action, safari, "comp-1")
	if d1 != ComputerActionDigest(action, safariLower, "comp-1") {
		t.Fatal("ComputerActionDigest must normalize bundle_id casing")
	}
	if d1 == ComputerActionDigest(action, terminal, "comp-1") {
		t.Fatal("different bundle_id for the same pid must produce a different digest")
	}
	if d1 == ComputerActionDigest(action, safari, "comp-2") {
		t.Fatal("different computer_id must produce a different digest")
	}
}

func TestReviewDeniesUnresolvedDarwinComputerActionWithoutJudge(t *testing.T) {
	t.Parallel()
	outcome, err := (&Service{}).Review(context.Background(), ReviewInput{
		Environment: Environment{Platform: "darwin"},
		Action:      Action{Surface: "computer", Tool: "mcp__computer__get_window_state", Input: `{"pid":999}`},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if outcome.Decision != DecisionDeny || !strings.Contains(outcome.Message, "COMPUTER_TARGET_REQUIRED") {
		t.Fatalf("outcome = %+v, want DecisionDeny with COMPUTER_TARGET_REQUIRED", outcome)
	}
}

type stubJudge struct {
	calls atomic.Int32
	fn    func(ctx context.Context, req Request) (Verdict, error)
}

func (j *stubJudge) Judge(ctx context.Context, req Request) (Verdict, error) {
	j.calls.Add(1)
	return j.fn(ctx, req)
}

type stubCards struct {
	createCalls  atomic.Int32
	consumeID    string
	createResult typedcard.CreateResult
	createErr    error
}

func (c *stubCards) CreateDecision(_ context.Context, _, _, _ string, _ []byte, _ typedcard.DecisionCommand) (typedcard.CreateResult, error) {
	c.createCalls.Add(1)
	return c.createResult, c.createErr
}

func (c *stubCards) ConsumeRuntimePermission(_ context.Context, _, _ string) (string, error) {
	return c.consumeID, nil
}

func (c *stubCards) ClaimRuntimeComputerTaskApproval(_ context.Context, _, _, _ string) (string, error) {
	return "", nil
}

func TestCanceledContextPreventsOrphanPermissionCards(t *testing.T) {
	t.Parallel()
	testInput := ReviewInput{
		ContextKey:  "ctx-1",
		RunID:       "run-1",
		OperationID: "op-1",
		RequestID:   "req-1",
		Action:      Action{Runtime: "claude", Surface: "shell", Tool: "Bash", Command: "git push"},
	}
	digest := ActionDigest(testInput.Action, testInput.Evidence)
	auth := authority{
		tenantID:          "tenant-1",
		agentActorID:      "actor-agent",
		agentManagementID: "agent-mgmt-1",
		sponsorActorID:    "actor-sponsor",
		cardRoomID:        "room-1",
	}

	t.Run("canceled before Review does not invoke judge or open card", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		judge := &stubJudge{fn: func(context.Context, Request) (Verdict, error) {
			t.Fatal("judge should not be called on canceled context")
			return Verdict{}, nil
		}}
		cards := &stubCards{createResult: typedcard.CreateResult{DecisionID: "decision-orphan"}}
		svc := &Service{Judge: judge, Cards: cards, Timeout: time.Second}
		if _, err := svc.Review(ctx, testInput); !errors.Is(err, context.Canceled) {
			t.Fatalf("Review err = %v, want context.Canceled", err)
		}
		if cards.createCalls.Load() != 0 {
			t.Fatalf("CreateDecision calls = %d, want 0", cards.createCalls.Load())
		}
	})

	t.Run("canceled while judge returns needs_approval does not open orphan card", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		judge := &stubJudge{fn: func(context.Context, Request) (Verdict, error) {
			cancel()
			return Verdict{Decision: DecisionNeedsApproval, Rationale: "late verdict"}, nil
		}}
		cards := &stubCards{createResult: typedcard.CreateResult{DecisionID: "decision-orphan"}}
		svc := &Service{Judge: judge, Cards: cards, Timeout: time.Second}
		if _, err := svc.judgeAndOpen(ctx, testInput, auth, digest, Request{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("judgeAndOpen err = %v, want context.Canceled", err)
		}
		if cards.createCalls.Load() != 0 {
			t.Fatalf("CreateDecision calls = %d, want 0", cards.createCalls.Load())
		}
	})

	t.Run("canceled while judge errors does not open human fallback orphan card", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		judge := &stubJudge{fn: func(context.Context, Request) (Verdict, error) {
			cancel()
			return Verdict{}, ErrUnavailable
		}}
		cards := &stubCards{createResult: typedcard.CreateResult{DecisionID: "decision-orphan"}}
		svc := &Service{Judge: judge, Cards: cards, Timeout: time.Second}
		if _, err := svc.judgeAndOpen(ctx, testInput, auth, digest, Request{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("judgeAndOpen err = %v, want context.Canceled", err)
		}
		if cards.createCalls.Load() != 0 {
			t.Fatalf("CreateDecision calls = %d, want 0", cards.createCalls.Load())
		}
	})

	t.Run("judge timeout with live caller still falls back to opening approval card", func(t *testing.T) {
		judge := &stubJudge{fn: func(jCtx context.Context, _ Request) (Verdict, error) {
			<-jCtx.Done()
			return Verdict{}, jCtx.Err()
		}}
		cards := &stubCards{createResult: typedcard.CreateResult{DecisionID: "decision-fallback"}}
		svc := &Service{Judge: judge, Cards: cards, Timeout: 10 * time.Millisecond}
		outcome, err := svc.judgeAndOpen(context.Background(), testInput, auth, digest, Request{})
		if err != nil {
			t.Fatalf("judgeAndOpen err = %v, want nil", err)
		}
		if outcome.Decision != DecisionNeedsApproval || outcome.InteractionID != "decision-fallback" {
			t.Fatalf("outcome = %+v, want DecisionNeedsApproval/decision-fallback", outcome)
		}
		if cards.createCalls.Load() != 1 {
			t.Fatalf("CreateDecision calls = %d, want 1", cards.createCalls.Load())
		}
	})

	t.Run("approval landed during judge is consumed instead of opening duplicate card", func(t *testing.T) {
		judge := &stubJudge{fn: func(context.Context, Request) (Verdict, error) {
			return Verdict{Decision: DecisionNeedsApproval, Rationale: "needs approval"}, nil
		}}
		cards := &stubCards{consumeID: "decision-approved"}
		svc := &Service{Judge: judge, Cards: cards, Timeout: time.Second}
		outcome, err := svc.judgeAndOpen(context.Background(), testInput, auth, digest, Request{})
		if err != nil {
			t.Fatalf("judgeAndOpen err = %v, want nil", err)
		}
		if outcome.Decision != DecisionAllow || outcome.InteractionID != "decision-approved" {
			t.Fatalf("outcome = %+v, want DecisionAllow/decision-approved", outcome)
		}
		if cards.createCalls.Load() != 0 {
			t.Fatalf("CreateDecision calls = %d, want 0", cards.createCalls.Load())
		}
	})

	t.Run("openCardWithView skips canceled context and maps ErrRunStopped to ErrConflict", func(t *testing.T) {
		card := Card(testInput.Action, testInput.Evidence, "", "check")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		cards := &stubCards{createResult: typedcard.CreateResult{DecisionID: "decision-orphan"}}
		svc := &Service{Cards: cards}
		if _, err := svc.openCardWithView(ctx, testInput, auth, digest, card); !errors.Is(err, context.Canceled) {
			t.Fatalf("openCardWithView canceled err = %v, want context.Canceled", err)
		}
		if cards.createCalls.Load() != 0 {
			t.Fatalf("CreateDecision calls = %d, want 0", cards.createCalls.Load())
		}

		stoppedCards := &stubCards{createErr: typedcard.ErrRunStopped}
		stoppedSvc := &Service{Cards: stoppedCards}
		if _, err := stoppedSvc.openCardWithView(context.Background(), testInput, auth, digest, card); !errors.Is(err, ErrConflict) {
			t.Fatalf("openCardWithView ErrRunStopped err = %v, want ErrConflict", err)
		}
		if stoppedCards.createCalls.Load() != 1 {
			t.Fatalf("CreateDecision calls on ErrRunStopped = %d, want 1", stoppedCards.createCalls.Load())
		}
	})
}

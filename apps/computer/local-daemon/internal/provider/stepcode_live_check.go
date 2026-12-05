package provider

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/workspace"
)

// stepcodeLiveReply runs one read-only SDK query without approval prompts. A
// live check cannot mutate the workspace or wait for a Human decision.
func stepcodeLiveReply(ctx context.Context, executable string, environment map[string]string, timeout time.Duration) (string, error) {
	backend, err := native.Open("stepcode", native.Profile{
		Program: executable, Env: native.StepcodeEnvironment(environment),
	})
	if err != nil {
		return "", err
	}
	workDir, cleanup, err := workspace.PrivateTempRoot("", "linger-stepcode-live-")
	if err != nil {
		return "", err
	}
	defer cleanup()
	run, err := backend.Start(ctx, liveCheckPrompt, native.RunSpec{
		Dir: workDir, RuntimeHome: workDir, Budget: timeout,
		PermissionReviewer: &permission.Reviewer{Requester: stepcodeLiveDenyRequester{}, Timeout: time.Second},
	})
	if err != nil {
		return "", err
	}
	for range run.Events {
	}
	outcome, ok := <-run.Outcome
	if !ok {
		return "", errors.New("Stepcode live check ended without a result")
	}
	if outcome.Status != "completed" {
		return "", errors.New(outcome.Error)
	}
	return outcome.Output, nil
}

// stepcodeLiveDenyRequester keeps a live check from waiting for a Human. The
// reviewer still allows its read-only local tools; every reviewed action is
// denied before execution.
type stepcodeLiveDenyRequester struct{}

func (stepcodeLiveDenyRequester) Request(_ string, _ map[string]any, respond func(json.RawMessage) error) error {
	return respond(json.RawMessage(`{"decision":"deny","message":"live check is read-only"}`))
}
func (stepcodeLiveDenyRequester) Forget(string) {}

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

// zcodeLiveReply runs one read-only app-server turn without waiting for a Human.
func zcodeLiveReply(ctx context.Context, executable string, environment map[string]string, timeout time.Duration) (string, error) {
	backend, err := native.Open("zcode", native.Profile{Program: executable, Env: environment})
	if err != nil {
		return "", err
	}
	workDir, cleanup, err := workspace.PrivateTempRoot("", "linger-zcode-live-")
	if err != nil {
		return "", err
	}
	defer cleanup()
	run, err := backend.Start(ctx, liveCheckPrompt, native.RunSpec{
		Dir: workDir, RuntimeHome: workDir, Budget: timeout,
		PermissionReviewer: &permission.Reviewer{Requester: zcodeLiveDenyRequester{}, Timeout: time.Second},
	})
	if err != nil {
		return "", err
	}
	for range run.Events {
	}
	outcome, ok := <-run.Outcome
	if !ok {
		return "", errors.New("ZCode live check ended without a result")
	}
	if outcome.Status != "completed" {
		return "", errors.New(outcome.Error)
	}
	return outcome.Output, nil
}

type zcodeLiveDenyRequester struct{}

func (zcodeLiveDenyRequester) Request(_ string, _ map[string]any, respond func(json.RawMessage) error) error {
	return respond(json.RawMessage(`{"decision":"deny","message":"live check is read-only"}`))
}
func (zcodeLiveDenyRequester) Forget(string) {}

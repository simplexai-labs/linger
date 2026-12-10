package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

// finalReplyBackoff is the pause before each repeated send; its length plus
// one is the number of attempts.
var finalReplyBackoff = []time.Duration{2 * time.Second, 5 * time.Second}

// roomDelivery follows Pi's own `teamhub message send` calls. A call counts
// only when its result arrives without an error and the CLI receipt names the
// Room of this Run.
type roomDelivery struct {
	room      string
	pending   map[string]bool
	delivered bool
}

func newRoomDelivery(environment map[string]string) *roomDelivery {
	return &roomDelivery{room: runtimeRoom(environment), pending: map[string]bool{}}
}

func (d *roomDelivery) observe(message native.Event) {
	switch message.Kind {
	case native.EventToolCall:
		if message.InvocationID != "" && sendsRoomMessage(message) {
			d.pending[message.InvocationID] = true
		}
	case native.EventToolOutput:
		if !d.pending[message.InvocationID] {
			return
		}
		delete(d.pending, message.InvocationID)
		if message.Status == "completed" && acceptedInRoom(message.Output, d.room) {
			d.delivered = true
		}
	}
}

// sendsRoomMessage reports whether a tool call runs `teamhub message send`
// (or direct, emoji, sequence) as a command of its own, alone or inside a
// shell script. A command that only mentions it does not count.
func sendsRoomMessage(message native.Event) bool {
	_, command := inputCommand(message.Input)
	if command == "" {
		return false
	}
	for _, step := range scriptStepsFor(shellScript(command), false) {
		if step.kind == native.ActivityMessage {
			return true
		}
	}
	return false
}

// acceptedInRoom reports whether a CLI receipt says TeamHub accepted the
// message for the Room: its Target line names exactly that Room. An unknown
// Room accepts any accepted receipt.
func acceptedInRoom(output, room string) bool {
	if !strings.Contains(output, "Message accepted") && !strings.Contains(output, "Already accepted") {
		return false
	}
	if room == "" {
		return true
	}
	for _, line := range strings.Split(output, "\n") {
		if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "Target" && fields[1] == "--room" && fields[2] == room {
			return true
		}
	}
	return false
}

// runtimeRoom reads the Room the TeamHub CLI profile of this Run defaults to.
func runtimeRoom(environment map[string]string) string {
	path := environment["TEAMHUB_CONFIG"]
	if path == "" {
		return ""
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var config struct {
		DefaultProfile string `json:"default_profile"`
		Profiles       map[string]struct {
			Scope struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"scope"`
		} `json:"profiles"`
	}
	if json.Unmarshal(content, &config) != nil {
		return ""
	}
	profile := environment["TEAMHUB_PROFILE"]
	if profile == "" {
		profile = config.DefaultProfile
	}
	if scope := config.Profiles[profile].Scope; scope.Kind == "room" {
		return scope.ID
	}
	return ""
}

// permanentSendFailure reports a TeamHub CLI exit code that a repeat would
// meet again: usage 2, conflict 3, authorization 4, not found 5.
func permanentSendFailure(code int) bool {
	return code >= 2 && code <= 5
}

// deliverFinalReply posts a Pi turn's final text to the Room when the model
// answered in plain text and no send of its own reached the Room. Every
// attempt carries the same operation ID, so a send TeamHub accepted but whose
// receipt was lost is answered "Already accepted" and not posted twice.
func deliverFinalReply(ctx context.Context, logger *slog.Logger, spec OperationSpec, environment map[string]string, output string) error {
	if environment["TEAMHUB_CONFIG"] == "" || spec.TeamHubCLIBin == "" {
		logger.Warn("runtime.final_reply.failed", "operation_id", spec.TaskID, "reason", "teamhub_cli_unavailable")
		return errors.New("TeamHub CLI is unavailable")
	}
	env := make([]string, 0, len(environment))
	for key, value := range environment {
		env = append(env, key+"="+value)
	}
	operationID := stableEventID("reply", spec.TaskID)
	text := strings.TrimSpace(output)
	var lastErr error
	for attempt := 0; ; attempt++ {
		sendCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		command := exec.CommandContext(sendCtx, filepath.Join(spec.TeamHubCLIBin, "teamhub"),
			"message", "send", "--file", "-", "--operation-id", operationID)
		command.Dir = spec.WorkingDirectory
		command.Env = env
		command.Stdin = strings.NewReader(text)
		var stderr bytes.Buffer
		command.Stderr = &stderr
		err := command.Run()
		cancel()
		if err == nil {
			logger.Info("runtime.final_reply.delivered", "operation_id", spec.TaskID, "attempt", attempt+1)
			return nil
		}
		detail := strings.TrimSpace(stderr.String())
		lastErr = fmt.Errorf("teamhub message send: %w: %s", err, detail)
		logger.Warn("runtime.final_reply.attempt_failed", "operation_id", spec.TaskID, "attempt", attempt+1, "error", err, "stderr", detail)
		var exit *exec.ExitError
		if errors.As(err, &exit) && permanentSendFailure(exit.ExitCode()) {
			return lastErr
		}
		if attempt >= len(finalReplyBackoff) {
			return lastErr
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (stopped: %v)", lastErr, ctx.Err())
		case <-time.After(finalReplyBackoff[attempt]):
		}
	}
}

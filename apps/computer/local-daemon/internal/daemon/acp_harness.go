package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/acpharness"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// serviceFeatureAcpHarnesses in runner.welcome's service_features says the
// Agent Service accepts `acp` runtime diagnostics, registrations, and
// `acp_harness` capability outcomes.
const serviceFeatureAcpHarnesses = "acp_harnesses"

// AcpHarnessManager configures and probes locally trusted external ACP 1.0 CLI
// harnesses on this Computer.
type AcpHarnessManager interface {
	Configure(ctx context.Context, input acpharness.ConfigureInput) (wire.AcpHarnessDiagnostic, error)
}

type acpConnectorBinder interface {
	HasActiveConnectors() bool
	BindMCPConnectors(ctx context.Context, identity mcpproxy.OperationIdentity, set *mcpproxy.Set) error
}

func (d *Daemon) hasActivePluginConnectors() bool {
	if binder, ok := d.acpHarness.(acpConnectorBinder); ok {
		return binder.HasActiveConnectors()
	}
	return false
}

func (d *Daemon) handleAcpHarnessCommand(ctx context.Context, stream transport.Stream, command protocol.Command) error {
	var request wire.CapabilityAcpHarness
	if err := json.Unmarshal(command.Payload, &request); err != nil {
		return errors.New("invalid ACP harness command")
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, request.ExpiresAt)
	if err != nil {
		return errors.New("invalid ACP harness command expiry")
	}
	sendFailed := func(code, message string, retryable bool) error {
		frame := wire.CapabilityAcpHarnessFailed{
			ProtocolVersion: request.ProtocolVersion,
			CommandID:       request.CommandID,
			RunnerID:        request.RunnerID,
			TenantID:        request.TenantID,
			OwnerActorID:    request.OwnerActorID,
			ConnectionEpoch: request.ConnectionEpoch,
			ExpiresAt:       request.ExpiresAt,
			Type:            wire.TypeExecuted,
			Kind:            wire.KindAcpHarness,
			Action:          request.Action,
			Outcome:         wire.OutcomeFailed,
			Error: wire.AgentRunnerError{
				Code:      code,
				Message:   message,
				Retryable: retryable,
			},
		}
		payload, marshalErr := json.Marshal(frame)
		if marshalErr != nil {
			return marshalErr
		}
		return stream.Send(ctx, protocol.Event{
			Type:            protocol.EventCapabilityAcpHarnessFailed,
			ProtocolVersion: command.ProtocolVersion,
			CommandID:       command.CommandID,
			RunnerID:        command.RunnerID,
			TenantID:        request.TenantID,
			OwnerActorID:    request.OwnerActorID,
			ConnectionEpoch: command.ConnectionEpoch,
			SentAt:          time.Now().UTC(),
			Payload:         payload,
		})
	}

	switch {
	case request.RunnerID != d.computerID || !d.ownedBy(request.TenantID, request.OwnerActorID):
		return sendFailed("ACP_HARNESS_FORBIDDEN", "This Computer does not belong to the owner.", false)
	case !expiresAt.After(time.Now()):
		return sendFailed("ACP_HARNESS_EXPIRED", "The ACP harness configuration request expired; try again.", true)
	case !d.runtimeEnabled("acp"):
		return sendFailed("RUNTIME_NOT_ENABLED", "External ACP harnesses are not enabled on this Computer.", false)
	case d.acpHarness == nil:
		return sendFailed("ACP_HARNESS_UNAVAILABLE", "External ACP harness management is unavailable on this Computer.", false)
	case request.Action != "configure":
		return sendFailed(acpharness.CodeInvalidConfig, "Unsupported ACP harness action.", false)
	}

	commandCtx, cancel := context.WithDeadline(ctx, expiresAt)
	defer cancel()

	diagnostic, cfgErr := d.acpHarness.Configure(commandCtx, acpharness.ConfigureInput{
		HarnessID:       request.HarnessID,
		Enabled:         request.Enabled,
		AllowUnverified: request.AllowUnverified,
		Uninstall:       request.Uninstall != nil && *request.Uninstall,
		EnvEntries:      request.EnvEntries,
		ClearEnvKeys:    request.ClearEnvKeys,
	})
	if cfgErr != nil {
		var typed *acpharness.HarnessError
		if errors.As(cfgErr, &typed) {
			slog.Warn("acp_harness.command_refused", "harness_id", request.HarnessID, "code", typed.Code)
			return sendFailed(typed.Code, typed.Message, typed.Retryable)
		}
		slog.Warn("acp_harness.command_failed", "harness_id", request.HarnessID)
		return sendFailed(acpharness.CodeProbeFailed, "Could not configure the ACP harness on this Computer.", true)
	}

	slog.Info("acp_harness.command_succeeded",
		"harness_id", diagnostic.ID,
		"enabled", diagnostic.Enabled,
		"status", diagnostic.Status,
		"models", len(diagnostic.Models),
	)
	frame := wire.CapabilityAcpHarnessSucceeded{
		ProtocolVersion: request.ProtocolVersion,
		CommandID:       request.CommandID,
		RunnerID:        request.RunnerID,
		TenantID:        request.TenantID,
		OwnerActorID:    request.OwnerActorID,
		ConnectionEpoch: request.ConnectionEpoch,
		ExpiresAt:       request.ExpiresAt,
		Type:            wire.TypeExecuted,
		Kind:            wire.KindAcpHarness,
		Action:          request.Action,
		Outcome:         wire.OutcomeSucceeded,
		Harness:         diagnostic,
	}
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	return stream.Send(ctx, protocol.Event{
		Type:            protocol.EventCapabilityAcpHarnessSucceeded,
		ProtocolVersion: command.ProtocolVersion,
		CommandID:       command.CommandID,
		RunnerID:        command.RunnerID,
		TenantID:        request.TenantID,
		OwnerActorID:    request.OwnerActorID,
		ConnectionEpoch: command.ConnectionEpoch,
		SentAt:          time.Now().UTC(),
		Payload:         payload,
	})
}

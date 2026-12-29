package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/plugins"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// serviceFeaturePlugins in runner.welcome's service_features says the
// Agent Service accepts `acp` runtime diagnostics, registrations, and
// `local_plugin` capability outcomes.
const serviceFeaturePlugins = "local_plugins"

// serviceFeaturePluginSetup in runner.welcome's service_features says the
// Agent Service accepts a plugin's `install` and `sign_in` states. An older one
// closes the connection on them.
const serviceFeaturePluginSetup = "local_plugin_setup"

func (d *Daemon) negotiatedPluginInventory(inventory *wire.PluginInventory) *wire.PluginInventory {
	if inventory == nil || d.localPluginSetup.Load() ||
		!slices.ContainsFunc(inventory.Plugins, func(p wire.PluginDiagnostic) bool { return p.SignIn != "" || p.Install != nil }) {
		return inventory
	}
	filtered := *inventory
	filtered.Plugins = slices.Clone(inventory.Plugins)
	for i := range filtered.Plugins {
		filtered.Plugins[i].SignIn, filtered.Plugins[i].Install = "", nil
	}
	return &filtered
}

// PluginManager configures and probes locally trusted external ACP 1.0 CLI
// plugins on this Computer.
type PluginManager interface {
	Configure(ctx context.Context, input plugins.ConfigureInput) (wire.PluginDiagnostic, error)
}

type pluginConnectorBinder interface {
	HasActiveConnectors() bool
	BindMCPConnectors(ctx context.Context, identity mcpproxy.OperationIdentity, set *mcpproxy.Set) error
}

func (d *Daemon) hasActivePluginConnectors() bool {
	if binder, ok := d.localPlugin.(pluginConnectorBinder); ok {
		return binder.HasActiveConnectors()
	}
	return false
}

func (d *Daemon) handlePluginCommand(ctx context.Context, stream transport.Stream, command protocol.Command) error {
	var request wire.CapabilityPlugin
	if err := json.Unmarshal(command.Payload, &request); err != nil {
		return errors.New("invalid local plugin command")
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, request.ExpiresAt)
	if err != nil {
		return errors.New("invalid local plugin command expiry")
	}
	sendFailed := func(code, message string, retryable bool) error {
		frame := wire.CapabilityPluginFailed{
			ProtocolVersion: request.ProtocolVersion,
			CommandID:       request.CommandID,
			RunnerID:        request.RunnerID,
			TenantID:        request.TenantID,
			OwnerActorID:    request.OwnerActorID,
			ConnectionEpoch: request.ConnectionEpoch,
			ExpiresAt:       request.ExpiresAt,
			Type:            wire.TypeExecuted,
			Kind:            wire.KindLocalPlugin,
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
			Type:            protocol.EventCapabilityPluginFailed,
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
		return sendFailed("LOCAL_PLUGIN_FORBIDDEN", "This Computer does not belong to the owner.", false)
	case !expiresAt.After(time.Now()):
		return sendFailed("LOCAL_PLUGIN_EXPIRED", "The local plugin configuration request expired; try again.", true)
	case d.localPlugin == nil:
		return sendFailed("LOCAL_PLUGIN_UNAVAILABLE", "External local plugin management is unavailable on this Computer.", false)
	case request.Action != "configure" && request.Action != "channel":
		return sendFailed(plugins.CodeInvalidConfig, "Unsupported local plugin action.", false)
	}

	commandCtx, cancel := context.WithDeadline(ctx, expiresAt)
	defer cancel()

	var diagnostic wire.PluginDiagnostic
	var cfgErr error
	var channelResult *wire.PluginChannelResult
	if request.Action == "channel" {
		channels, ok := d.localPlugin.(interface {
			ExchangeChannel(context.Context, string, string, wire.PluginChannelRequest) (wire.PluginDiagnostic, *wire.PluginChannelResult, error)
		})
		if !ok || request.ChannelRequest == nil {
			return sendFailed(plugins.CodeInvalidConfig, "Unsupported channel request.", false)
		}
		diagnostic, channelResult, cfgErr = channels.ExchangeChannel(commandCtx, request.PluginID, request.Fingerprint, *request.ChannelRequest)
	} else {
		diagnostic, cfgErr = d.localPlugin.Configure(commandCtx, plugins.ConfigureInput{
			PluginID:            request.PluginID,
			Fingerprint:         request.Fingerprint,
			Enabled:             request.Enabled,
			SignIn:              request.SignIn,
			Install:             request.Install,
			AuthorizeConnector:  request.AuthorizeConnector,
			DisconnectConnector: request.DisconnectConnector,
			AllowUnverified:     request.AllowUnverified,
			Uninstall:           request.Uninstall != nil && *request.Uninstall,
			EnvEntries:          request.EnvEntries,
			ClearEnvKeys:        request.ClearEnvKeys,
		})
	}
	if cfgErr != nil {
		var typed *plugins.PluginError
		if errors.As(cfgErr, &typed) {
			slog.Warn("local_plugin.command_refused", "plugin_id", request.PluginID, "code", typed.Code)
			return sendFailed(typed.Code, typed.Message, typed.Retryable)
		}
		slog.Warn("local_plugin.command_failed", "plugin_id", request.PluginID)
		return sendFailed(plugins.CodeProbeFailed, "Could not configure the local plugin on this Computer.", true)
	}

	if channelResult == nil {
		slog.Info("local_plugin.command_succeeded",
			"plugin_id", diagnostic.ID,
			"enabled", diagnostic.Enabled,
			"status", diagnostic.Status,
			"models", len(diagnostic.Models),
		)
	}
	if !d.localPluginSetup.Load() {
		diagnostic.SignIn, diagnostic.Install = "", nil
	}
	frame := wire.CapabilityPluginSucceeded{
		ChannelResult:   channelResult,
		ProtocolVersion: request.ProtocolVersion,
		CommandID:       request.CommandID,
		RunnerID:        request.RunnerID,
		TenantID:        request.TenantID,
		OwnerActorID:    request.OwnerActorID,
		ConnectionEpoch: request.ConnectionEpoch,
		ExpiresAt:       request.ExpiresAt,
		Type:            wire.TypeExecuted,
		Kind:            wire.KindLocalPlugin,
		Action:          request.Action,
		Outcome:         wire.OutcomeSucceeded,
		Plugin:          diagnostic,
	}
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	return stream.Send(ctx, protocol.Event{
		Type:            protocol.EventCapabilityPluginSucceeded,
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

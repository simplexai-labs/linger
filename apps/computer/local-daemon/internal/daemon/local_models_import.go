package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

type localModelsImportProvider interface {
	DiscoverLocalModels(ctx context.Context, req localmodels.LocalImportDiscoverRequest) (wire.LocalModelImportDiscoverResult, error)
	ImportLocalModel(ctx context.Context, req localmodels.LocalImportRegisterRequest) (wire.LocalModelImportResult, error)
	RelinkLocalModel(ctx context.Context, req localmodels.LocalImportRelinkRequest) (wire.LocalModelRelinkResult, error)
	ManageLocalScanRoots(ctx context.Context, op string, rawPath string) (wire.LocalModelScanRootsResult, error)
}

func (d *Daemon) handleLocalModelsImportCommand(ctx context.Context, stream transport.Stream, command protocol.Command) error {
	var request wire.CapabilityLocalModelsImport
	if err := json.Unmarshal(command.Payload, &request); err != nil {
		return errors.New("invalid local models import command")
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, request.ExpiresAt)
	if err != nil {
		return errors.New("invalid local models import command expiry")
	}
	if !expiresAt.After(time.Now()) {
		slog.Info("local_models_import.command_expired", "action", request.Action)
		return nil
	}
	sendFailed := func(code, message string, retryable bool) error {
		frame := wire.CapabilityLocalModelsImportFailed{
			ProtocolVersion: request.ProtocolVersion,
			CommandID:       request.CommandID,
			RunnerID:        request.RunnerID,
			TenantID:        request.TenantID,
			OwnerActorID:    request.OwnerActorID,
			ConnectionEpoch: request.ConnectionEpoch,
			ExpiresAt:       request.ExpiresAt,
			Type:            wire.TypeExecuted,
			Kind:            wire.KindLocalModelsImport,
			Outcome:         wire.OutcomeFailed,
			Action:          request.Action,
			Error:           wire.AgentRunnerError{Code: code, Message: message, Retryable: retryable},
		}
		payload, marshalErr := json.Marshal(frame)
		if marshalErr != nil {
			return marshalErr
		}
		return stream.Send(ctx, protocol.Event{
			Type:            protocol.EventCapabilityLocalModelsImportFailed,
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
	if request.RunnerID != d.computerID || !d.ownedBy(request.TenantID, request.OwnerActorID) {
		return sendFailed("LOCAL_MODEL_ACTION_FORBIDDEN", "This Computer does not belong to the owner.", false)
	}
	provider, ok := d.localModels.(localModelsImportProvider)
	if !ok || d.localModels == nil {
		return sendFailed("LOCAL_IMPORT_UNSUPPORTED", "Local model import is not available on this Computer.", false)
	}
	opCtx, cancel := context.WithDeadline(ctx, expiresAt)
	defer cancel()

	reply := wire.CapabilityLocalModelsImportSucceeded{
		ProtocolVersion: request.ProtocolVersion,
		CommandID:       request.CommandID,
		RunnerID:        request.RunnerID,
		TenantID:        request.TenantID,
		OwnerActorID:    request.OwnerActorID,
		ConnectionEpoch: request.ConnectionEpoch,
		ExpiresAt:       request.ExpiresAt,
		Type:            wire.TypeExecuted,
		Kind:            wire.KindLocalModelsImport,
		Outcome:         wire.OutcomeSucceeded,
		Action:          request.Action,
	}

	var opErr error
	switch request.Action {
	case "discover":
		var res wire.LocalModelImportDiscoverResult
		res, opErr = provider.DiscoverLocalModels(opCtx, localmodels.LocalImportDiscoverRequest{
			Mode:              request.Mode,
			Path:              request.Path,
			Paths:             request.Paths,
			IncludeTier1:      request.IncludeTier1,
			IncludeSavedRoots: request.IncludeSavedRoots,
			Sources:           request.Sources,
			MaxDepth:          request.MaxDepth,
		})
		if opErr == nil {
			reply.Discover = &res
		}
	case "import":
		var res wire.LocalModelImportResult
		res, opErr = provider.ImportLocalModel(opCtx, localmodels.LocalImportRegisterRequest{
			PrimaryPath: request.PrimaryPath,
			MmprojPath:  request.MmprojPath,
			DisplayName: request.DisplayName,
			SourceTool:  request.SourceTool,
			SourceLabel: request.SourceLabel,
		})
		if opErr == nil {
			reply.Imported = &res
		}
	case "relink":
		var res wire.LocalModelRelinkResult
		res, opErr = provider.RelinkLocalModel(opCtx, localmodels.LocalImportRelinkRequest{
			ModelID:     request.ModelID,
			PrimaryPath: request.PrimaryPath,
			MmprojPath:  request.MmprojPath,
			ClearMmproj: request.ClearMmproj != nil && *request.ClearMmproj,
		})
		if opErr == nil {
			reply.Relinked = &res
		}
	case "roots_list":
		var res wire.LocalModelScanRootsResult
		res, opErr = provider.ManageLocalScanRoots(opCtx, "list", "")
		if opErr == nil {
			reply.Roots = &res
		}
	case "roots_add":
		var res wire.LocalModelScanRootsResult
		res, opErr = provider.ManageLocalScanRoots(opCtx, "add", request.Path)
		if opErr == nil {
			reply.Roots = &res
		}
	case "roots_remove":
		var res wire.LocalModelScanRootsResult
		res, opErr = provider.ManageLocalScanRoots(opCtx, "remove", request.Path)
		if opErr == nil {
			reply.Roots = &res
		}
	default:
		return sendFailed("LOCAL_PATH_INVALID", "Unsupported local model import action.", false)
	}

	if opErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var importErr *localmodels.LocalImportError
		if errors.As(opErr, &importErr) {
			return sendFailed(importErr.Code, importErr.Message, importErr.Retryable)
		}
		slog.Warn("local_models_import.failed", "action", request.Action, "error", opErr)
		return sendFailed("LOCAL_IMPORT_FAILED", "Local model import operation failed.", false)
	}

	payload, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	return stream.Send(ctx, protocol.Event{
		Type:            protocol.EventCapabilityLocalModelsImportSucceeded,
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

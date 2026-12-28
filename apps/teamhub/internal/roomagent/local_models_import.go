package roomagent

import (
	"context"
	"fmt"
	"net/http"

	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
)

// LocalModelImportError reports a structured error from Agent Service or the
// Local Computer during local GGUF discovery, zero-copy import, relink, or
// scan-root management.
type LocalModelImportError struct {
	Status    int
	Code      string
	Message   string
	Retryable bool
}

// Error returns a formatted diagnostic message for logging.
func (e *LocalModelImportError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

// LocalComputerTarget identifies an owner-scoped Local Computer for internal
// Agent Service management requests.
type LocalComputerTarget struct {
	TenantID     string
	OwnerActorID string
	ComputerID   string
}

// LocalModelsImportManagement exposes owner-scoped local GGUF discovery,
// zero-copy import, relink, and custom scan-root operations over the internal
// Agent Service management API.
type LocalModelsImportManagement interface {
	DiscoverLocalModels(ctx context.Context, target LocalComputerTarget, req nodeservicesinternal.LocalModelImportDiscoverRequest) (nodeservicesinternal.LocalModelImportDiscoverResponse, error)
	ImportLocalModel(ctx context.Context, target LocalComputerTarget, req nodeservicesinternal.LocalModelImportRequest) (nodeservicesinternal.LocalModelImportResponse, error)
	RelinkLocalModel(ctx context.Context, target LocalComputerTarget, req nodeservicesinternal.LocalModelRelinkRequest) (nodeservicesinternal.LocalModelRelinkResponse, error)
	ManageLocalScanRoots(ctx context.Context, target LocalComputerTarget, req nodeservicesinternal.LocalModelScanRootsRequest) (nodeservicesinternal.LocalModelScanRootsResponse, error)
}

func mapLocalImportErrorResponse(
	status int,
	body400 *nodeservicesinternal.BadRequest,
	body403, body409, body422, body502, body503, body504 *nodeservicesinternal.LocalModelImportErrorResponse,
	op string,
) error {
	switch status {
	case http.StatusBadRequest:
		msg := "Local model import request is invalid"
		if body400 != nil && body400.Error.Message != "" {
			msg = body400.Error.Message
		}
		return &LocalModelImportError{
			Status:  status,
			Code:    "INVALID_REQUEST",
			Message: msg,
		}
	case http.StatusForbidden:
		if body403 != nil {
			return localImportErrFrom(status, body403.Error)
		}
		return &LocalModelImportError{
			Status:  status,
			Code:    string(nodeservicesinternal.LocalModelImportErrorForbidden),
			Message: "Only the Computer's owner can import local models",
		}
	case http.StatusNotFound:
		return ErrLocalComputerNotFound
	case http.StatusServiceUnavailable:
		if body503 != nil && body503.Error.Code == nodeservicesinternal.LocalModelImportErrorLocalComputerOffline {
			return ErrLocalComputerOffline
		}
		if body503 != nil {
			return localImportErrFrom(status, body503.Error)
		}
	case http.StatusConflict:
		if body409 != nil {
			return localImportErrFrom(status, body409.Error)
		}
	case http.StatusUnprocessableEntity:
		if body422 != nil {
			return localImportErrFrom(status, body422.Error)
		}
	case http.StatusBadGateway:
		if body502 != nil {
			return localImportErrFrom(status, body502.Error)
		}
	case http.StatusGatewayTimeout:
		if body504 != nil {
			return localImportErrFrom(status, body504.Error)
		}
	}
	return fmt.Errorf("AgentManagement returned status %d for local-import %s", status, op)
}

func localImportErrFrom(status int, value nodeservicesinternal.LocalModelImportError) *LocalModelImportError {
	retryable := value.Retryable != nil && *value.Retryable
	return &LocalModelImportError{
		Status:    status,
		Code:      string(value.Code),
		Message:   value.Message,
		Retryable: retryable,
	}
}

// DiscoverLocalModels scans local model directories or explicit paths on an owned Computer.
func (g *HTTPGateway) DiscoverLocalModels(
	ctx context.Context,
	target LocalComputerTarget,
	req nodeservicesinternal.LocalModelImportDiscoverRequest,
) (nodeservicesinternal.LocalModelImportDiscoverResponse, error) {
	if !opaqueIDPattern.MatchString(target.TenantID) || !opaqueIDPattern.MatchString(target.OwnerActorID) || !opaqueIDPattern.MatchString(target.ComputerID) {
		return nodeservicesinternal.LocalModelImportDiscoverResponse{}, ErrLocalComputerNotFound
	}
	resp, err := g.localModelsClient.DiscoverLocalComputerImportModelsWithResponse(ctx, target.TenantID, target.OwnerActorID, target.ComputerID, req)
	if err != nil {
		return nodeservicesinternal.LocalModelImportDiscoverResponse{}, fmt.Errorf("local-import discover: %w", err)
	}
	if resp.StatusCode() == http.StatusOK && resp.JSON200 != nil {
		return *resp.JSON200, nil
	}
	return nodeservicesinternal.LocalModelImportDiscoverResponse{}, mapLocalImportErrorResponse(
		resp.StatusCode(), resp.JSON400, resp.JSON403, resp.JSON409, resp.JSON422, resp.JSON502, resp.JSON503, resp.JSON504, "discover",
	)
}

// ImportLocalModel registers an external local GGUF model zero-copy on an owned Computer.
func (g *HTTPGateway) ImportLocalModel(
	ctx context.Context,
	target LocalComputerTarget,
	req nodeservicesinternal.LocalModelImportRequest,
) (nodeservicesinternal.LocalModelImportResponse, error) {
	if !opaqueIDPattern.MatchString(target.TenantID) || !opaqueIDPattern.MatchString(target.OwnerActorID) || !opaqueIDPattern.MatchString(target.ComputerID) {
		return nodeservicesinternal.LocalModelImportResponse{}, ErrLocalComputerNotFound
	}
	resp, err := g.localModelsClient.ImportLocalComputerModelWithResponse(ctx, target.TenantID, target.OwnerActorID, target.ComputerID, req)
	if err != nil {
		return nodeservicesinternal.LocalModelImportResponse{}, fmt.Errorf("local-import import: %w", err)
	}
	if resp.StatusCode() == http.StatusOK && resp.JSON200 != nil {
		return *resp.JSON200, nil
	}
	return nodeservicesinternal.LocalModelImportResponse{}, mapLocalImportErrorResponse(
		resp.StatusCode(), resp.JSON400, resp.JSON403, resp.JSON409, resp.JSON422, resp.JSON502, resp.JSON503, resp.JSON504, "import",
	)
}

// RelinkLocalModel rebinds an imported local model to moved external weight files on an owned Computer.
func (g *HTTPGateway) RelinkLocalModel(
	ctx context.Context,
	target LocalComputerTarget,
	req nodeservicesinternal.LocalModelRelinkRequest,
) (nodeservicesinternal.LocalModelRelinkResponse, error) {
	if !opaqueIDPattern.MatchString(target.TenantID) || !opaqueIDPattern.MatchString(target.OwnerActorID) || !opaqueIDPattern.MatchString(target.ComputerID) {
		return nodeservicesinternal.LocalModelRelinkResponse{}, ErrLocalComputerNotFound
	}
	resp, err := g.localModelsClient.RelinkLocalComputerModelWithResponse(ctx, target.TenantID, target.OwnerActorID, target.ComputerID, req)
	if err != nil {
		return nodeservicesinternal.LocalModelRelinkResponse{}, fmt.Errorf("local-import relink: %w", err)
	}
	if resp.StatusCode() == http.StatusOK && resp.JSON200 != nil {
		return *resp.JSON200, nil
	}
	return nodeservicesinternal.LocalModelRelinkResponse{}, mapLocalImportErrorResponse(
		resp.StatusCode(), resp.JSON400, resp.JSON403, resp.JSON409, resp.JSON422, resp.JSON502, resp.JSON503, resp.JSON504, "relink",
	)
}

// ManageLocalScanRoots lists, adds, or removes persistent custom scan folders on an owned Computer.
func (g *HTTPGateway) ManageLocalScanRoots(
	ctx context.Context,
	target LocalComputerTarget,
	req nodeservicesinternal.LocalModelScanRootsRequest,
) (nodeservicesinternal.LocalModelScanRootsResponse, error) {
	if !opaqueIDPattern.MatchString(target.TenantID) || !opaqueIDPattern.MatchString(target.OwnerActorID) || !opaqueIDPattern.MatchString(target.ComputerID) {
		return nodeservicesinternal.LocalModelScanRootsResponse{}, ErrLocalComputerNotFound
	}
	resp, err := g.localModelsClient.ManageLocalComputerImportScanRootsWithResponse(ctx, target.TenantID, target.OwnerActorID, target.ComputerID, req)
	if err != nil {
		return nodeservicesinternal.LocalModelScanRootsResponse{}, fmt.Errorf("local-import roots: %w", err)
	}
	if resp.StatusCode() == http.StatusOK && resp.JSON200 != nil {
		return *resp.JSON200, nil
	}
	return nodeservicesinternal.LocalModelScanRootsResponse{}, mapLocalImportErrorResponse(
		resp.StatusCode(), resp.JSON400, resp.JSON403, resp.JSON409, resp.JSON422, resp.JSON502, resp.JSON503, resp.JSON504, "roots",
	)
}

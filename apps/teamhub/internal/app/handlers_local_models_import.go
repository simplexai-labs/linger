package app

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func (a *App) localModelsImportManagement() (roomagent.LocalModelsImportManagement, bool) {
	management, ok := a.localComputers.(roomagent.LocalModelsImportManagement)
	return management, ok && management != nil
}

func validLocalImportBoundedString(value string, maxRunes int) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > maxRunes {
		return false
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validLocalImportPath(value string) bool {
	return validLocalImportBoundedString(value, 4096)
}

func (a *App) requireOwnedOnlineLocalImportTarget(c *gin.Context) (roomagent.LocalComputerTarget, roomagent.LocalModelsImportManagement, bool) {
	tenantID, computerID := c.Param("tenantId"), c.Param("computerId")
	viewerID, ok := a.spaceHuman(c, tenantID)
	if !ok {
		return roomagent.LocalComputerTarget{}, nil, false
	}
	reader := a.localModelsReader()
	management, hasMgmt := a.localModelsImportManagement()
	if reader == nil || !hasMgmt {
		a.writeLocalModelImportError(c, http.StatusServiceUnavailable, httpapi.LocalModelImportErrorServiceUnavailable, "Local model import is unavailable")
		return roomagent.LocalComputerTarget{}, nil, false
	}
	computer, err := reader.GetLocalComputer(c.Request.Context(), computerID)
	switch {
	case errors.Is(err, agentruntimestate.ErrNotFound), errors.Is(err, agentruntimestate.ErrInvalid),
		err == nil && computer.Owner.TenantID != tenantID:
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
		return roomagent.LocalComputerTarget{}, nil, false
	case err != nil:
		a.internalError(c, "read Local Computer for local model import", err)
		return roomagent.LocalComputerTarget{}, nil, false
	}
	if computer.Owner.OwnerActorID != viewerID {
		a.writeLocalModelImportError(c, http.StatusForbidden, httpapi.LocalModelImportErrorForbidden, "Only the Computer's owner can import local models")
		return roomagent.LocalComputerTarget{}, nil, false
	}
	if !localComputerOnline(computer.Status, computer.LastSeenAt, time.Now()) {
		a.writeLocalModelImportError(c, http.StatusServiceUnavailable, httpapi.LocalModelImportErrorLocalComputerOffline, "Local Computer is offline")
		return roomagent.LocalComputerTarget{}, nil, false
	}
	return roomagent.LocalComputerTarget{
		TenantID:     tenantID,
		OwnerActorID: viewerID,
		ComputerID:   computerID,
	}, management, true
}

func (a *App) writeLocalModelImportError(c *gin.Context, status int, code httpapi.LocalModelImportErrorCode, message string) {
	a.writeError(c, status, string(code), message)
}

func (a *App) handleLocalModelImportCallError(c *gin.Context, op string, err error) {
	switch {
	case errors.Is(err, roomagent.ErrLocalComputerNotFound):
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
	case errors.Is(err, roomagent.ErrLocalComputerOffline):
		a.writeLocalModelImportError(c, http.StatusServiceUnavailable, httpapi.LocalModelImportErrorLocalComputerOffline, "Local Computer is offline")
	default:
		var importErr *roomagent.LocalModelImportError
		if errors.As(err, &importErr) {
			if importErr.Status == http.StatusBadRequest {
				msg := strings.TrimSpace(scrubComputerMessage(importErr.Message))
				if msg == "" {
					msg = "Local model import request is invalid"
				}
				a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", msg)
				return
			}
			code := httpapi.LocalModelImportErrorCode(importErr.Code)
			if !code.Valid() {
				code = httpapi.LocalModelImportErrorFailed
			}
			status := importErr.Status
			if status < 400 || status >= 600 {
				status = http.StatusBadGateway
			}
			msg := strings.TrimSpace(scrubComputerMessage(importErr.Message))
			if msg == "" {
				msg = "Local model import operation failed"
			}
			a.writeLocalModelImportError(c, status, code, msg)
			return
		}
		a.logger.Error("local_models_import.call_failed", "op", op, "error", err)
		a.writeLocalModelImportError(c, http.StatusServiceUnavailable, httpapi.LocalModelImportErrorServiceUnavailable, "Local model import is unavailable")
	}
}

func (a *App) discoverLocalComputerImportModels(c *gin.Context) {
	var request httpapi.LocalModelImportDiscoverRequest
	if err := decodeJSON(c, &request); err != nil {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Local model discovery request is invalid")
		return
	}
	if request.Mode != nil && !request.Mode.Valid() {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Invalid discovery mode")
		return
	}
	if request.Path != nil && !validLocalImportPath(*request.Path) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Invalid discovery path")
		return
	}
	if request.Paths != nil {
		if len(*request.Paths) > 32 {
			a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Too many discovery paths")
			return
		}
		for _, p := range *request.Paths {
			if !validLocalImportPath(p) {
				a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Invalid discovery path")
				return
			}
		}
	}
	if request.Sources != nil {
		if len(*request.Sources) > 16 {
			a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Too many discovery sources")
			return
		}
		for _, src := range *request.Sources {
			if !validLocalImportBoundedString(src, 64) {
				a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Invalid discovery source")
				return
			}
		}
	}
	if request.MaxDepth != nil && (*request.MaxDepth < 1 || *request.MaxDepth > 10) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "max_depth must be between 1 and 10")
		return
	}
	target, management, ok := a.requireOwnedOnlineLocalImportTarget(c)
	if !ok {
		return
	}
	internalReq, err := reencodeJSON[nodeservicesinternal.LocalModelImportDiscoverRequest](request)
	if err != nil {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Local model discovery request is invalid")
		return
	}
	result, err := management.DiscoverLocalModels(c.Request.Context(), target, internalReq)
	if err != nil {
		a.handleLocalModelImportCallError(c, "discover", err)
		return
	}
	publicResp, err := reencodeJSON[httpapi.LocalModelImportDiscoverResponse](result)
	if err != nil {
		a.internalError(c, "project local model discovery response", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, publicResp)
}

func (a *App) importLocalComputerModel(c *gin.Context) {
	var request httpapi.LocalModelImportRequest
	if err := decodeJSON(c, &request); err != nil || !validLocalImportPath(request.PrimaryPath) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "primary_path is required")
		return
	}
	if request.MmprojPath != nil && !validLocalImportPath(*request.MmprojPath) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "mmproj_path is invalid")
		return
	}
	if request.DisplayName != nil && !validLocalImportBoundedString(*request.DisplayName, 120) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "display_name is invalid")
		return
	}
	if request.SourceTool != nil && !validLocalImportBoundedString(*request.SourceTool, 64) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "source_tool is invalid")
		return
	}
	if request.SourceLabel != nil && !validLocalImportBoundedString(*request.SourceLabel, 120) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "source_label is invalid")
		return
	}
	target, management, ok := a.requireOwnedOnlineLocalImportTarget(c)
	if !ok {
		return
	}
	internalReq, err := reencodeJSON[nodeservicesinternal.LocalModelImportRequest](request)
	if err != nil {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Local model import request is invalid")
		return
	}
	result, err := management.ImportLocalModel(c.Request.Context(), target, internalReq)
	if err != nil {
		a.handleLocalModelImportCallError(c, "import", err)
		return
	}
	publicResp, err := reencodeJSON[httpapi.LocalModelImportResponse](result)
	if err != nil {
		a.internalError(c, "project local model import response", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, publicResp)
}

func (a *App) relinkLocalComputerModel(c *gin.Context) {
	var request httpapi.LocalModelRelinkRequest
	if err := decodeJSON(c, &request); err != nil || !localModelIDPattern.MatchString(request.ModelId) || !validLocalImportPath(request.PrimaryPath) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "model_id and primary_path are required")
		return
	}
	if request.MmprojPath != nil && !validLocalImportPath(*request.MmprojPath) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "mmproj_path is invalid")
		return
	}
	target, management, ok := a.requireOwnedOnlineLocalImportTarget(c)
	if !ok {
		return
	}
	internalReq, err := reencodeJSON[nodeservicesinternal.LocalModelRelinkRequest](request)
	if err != nil {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Local model relink request is invalid")
		return
	}
	result, err := management.RelinkLocalModel(c.Request.Context(), target, internalReq)
	if err != nil {
		a.handleLocalModelImportCallError(c, "relink", err)
		return
	}
	publicResp, err := reencodeJSON[httpapi.LocalModelRelinkResponse](result)
	if err != nil {
		a.internalError(c, "project local model relink response", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, publicResp)
}

func (a *App) manageLocalComputerImportScanRoots(c *gin.Context) {
	var request httpapi.LocalModelScanRootsRequest
	if err := decodeJSON(c, &request); err != nil || !request.Op.Valid() {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "op must be list, add, or remove")
		return
	}
	if request.Op != httpapi.LocalModelScanRootOpList && (request.Path == nil || !validLocalImportPath(*request.Path)) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "path is required for add and remove")
		return
	}
	target, management, ok := a.requireOwnedOnlineLocalImportTarget(c)
	if !ok {
		return
	}
	internalReq, err := reencodeJSON[nodeservicesinternal.LocalModelScanRootsRequest](request)
	if err != nil {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Scan roots request is invalid")
		return
	}
	result, err := management.ManageLocalScanRoots(c.Request.Context(), target, internalReq)
	if err != nil {
		a.handleLocalModelImportCallError(c, "roots", err)
		return
	}
	publicResp, err := reencodeJSON[httpapi.LocalModelScanRootsResponse](result)
	if err != nil {
		a.internalError(c, "project local model scan roots response", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, publicResp)
}

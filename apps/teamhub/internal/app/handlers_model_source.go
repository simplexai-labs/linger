package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/ids"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// modelSourceRunStopLifetime bounds the best-effort requests that stop the
// live processes of Runs a switch ended.
const modelSourceRunStopLifetime = 10 * time.Second

// modelSourceApplyLifetime bounds an in-flight model-source switch and the
// Agent registration reconciliation that follows it. Detached from the client
// request so navigating away mid-switch cannot leave the Computer switched
// while TeamHub Agents remain stuck on the old Runtime model.
const modelSourceApplyLifetime = 190 * time.Second

// modelSourceRefusalCodes maps the Computer's and Agent Service's refusals a
// Human can act on to their public code; any other is MODEL_SOURCE_FAILED.
var modelSourceRefusalCodes = map[string]httpapi.ModelSourceErrorCode{
	"TOOL_NOT_INSTALLED":       httpapi.ModelSourceErrorCodeModelSourceUnavailable,
	"MODEL_SOURCE_UNAVAILABLE": httpapi.ModelSourceErrorCodeModelSourceUnavailable,
	"MODEL_SOURCE_UNSUPPORTED": httpapi.ModelSourceErrorCodeModelSourceUnavailable,
	"RUNTIME_NOT_ENABLED":      httpapi.ModelSourceErrorCodeRuntimeNotEnabled,
	"LOAD_NO_ROOM":             httpapi.ModelSourceErrorCodeLocalModelNoRoom,
	"MEMORY_INSUFFICIENT":      httpapi.ModelSourceErrorCodeLocalModelNoRoom,
	"MODEL_UNKNOWN":            httpapi.ModelSourceErrorCodeLocalModelUnknown,
	"BYOK_INVALID_CONFIG":      httpapi.ModelSourceErrorCodeByokInvalidConfig,
	"BYOK_AUTH_FAILED":         httpapi.ModelSourceErrorCodeByokAuthFailed,
	"BYOK_NOT_FOUND":           httpapi.ModelSourceErrorCodeByokNotFound,
	"BYOK_UNREACHABLE":         httpapi.ModelSourceErrorCodeByokUnreachable,
	"BYOK_UPSTREAM_REJECTED":   httpapi.ModelSourceErrorCodeByokUpstreamRejected,
	"BYOK_GATEWAY_FAILED":      httpapi.ModelSourceErrorCodeByokGatewayFailed,
	"MODEL_SOURCE_TIMEOUT":     httpapi.ModelSourceErrorCodeModelSourceUnconfirmed,
	"MODEL_SOURCE_EXPIRED":     httpapi.ModelSourceErrorCodeModelSourceUnconfirmed,
	"BYOK_CHECK_TIMEOUT":       httpapi.ModelSourceErrorCodeModelSourceUnconfirmed,
}

var modelSourceErrorMessages = map[httpapi.ModelSourceErrorCode]string{
	httpapi.ModelSourceErrorCodeLocalComputerOffline:          "Local Computer is offline",
	httpapi.ModelSourceErrorCodeModelSourceForbidden:          "Only the Computer's owner can change its model source",
	httpapi.ModelSourceErrorCodeModelSourceUnavailable:        "This Computer cannot switch model sources",
	httpapi.ModelSourceErrorCodeAgentHasActiveRuns:            "Agents on this Computer are working on tasks",
	httpapi.ModelSourceErrorCodeRuntimeNotEnabled:             "The selected AI runtime is not enabled on this Computer",
	httpapi.ModelSourceErrorCodeLocalModelNoRoom:              "There is not enough free memory on the Computer to load this model",
	httpapi.ModelSourceErrorCodeLocalModelUnknown:             "The Computer does not know this model",
	httpapi.ModelSourceErrorCodeByokInvalidConfig:             "The Computer rejected this endpoint configuration",
	httpapi.ModelSourceErrorCodeByokAuthFailed:                "The endpoint rejected the API key",
	httpapi.ModelSourceErrorCodeByokNotFound:                  "Nothing answered at the endpoint address, or it does not serve this model",
	httpapi.ModelSourceErrorCodeByokUnreachable:               "The Computer could not reach the endpoint",
	httpapi.ModelSourceErrorCodeByokUpstreamRejected:          "The endpoint rejected the test request",
	httpapi.ModelSourceErrorCodeByokGatewayFailed:             "The Computer could not configure its local BYOK gateway",
	httpapi.ModelSourceErrorCodeModelSourceFailed:             "The Computer could not change its model source",
	httpapi.ModelSourceErrorCodeModelSourceServiceUnavailable: "Model sources are unavailable",
	httpapi.ModelSourceErrorCodeModelSourceUnconfirmed:        "The Computer did not answer in time",
}

// For these refusals the Computer's own message carries actionable detail
// (the address and HTTP status for endpoint refusals, or the local gateway
// failure reason for BYOK_GATEWAY_FAILED). It never holds the key, and only
// the Computer's owner can send a BYOK request.
var modelSourceComputerMessageCodes = map[httpapi.ModelSourceErrorCode]bool{
	httpapi.ModelSourceErrorCodeByokAuthFailed:       true,
	httpapi.ModelSourceErrorCodeByokNotFound:         true,
	httpapi.ModelSourceErrorCodeByokUnreachable:      true,
	httpapi.ModelSourceErrorCodeByokUpstreamRejected: true,
	httpapi.ModelSourceErrorCodeByokGatewayFailed:    true,
}

const maxComputerMessageLength = 1024

var modelSourceErrorStatuses = map[httpapi.ModelSourceErrorCode]int{
	httpapi.ModelSourceErrorCodeLocalComputerOffline:          http.StatusServiceUnavailable,
	httpapi.ModelSourceErrorCodeModelSourceForbidden:          http.StatusForbidden,
	httpapi.ModelSourceErrorCodeByokGatewayFailed:             http.StatusBadGateway,
	httpapi.ModelSourceErrorCodeModelSourceFailed:             http.StatusBadGateway,
	httpapi.ModelSourceErrorCodeModelSourceServiceUnavailable: http.StatusServiceUnavailable,
	httpapi.ModelSourceErrorCodeModelSourceUnconfirmed:        http.StatusGatewayTimeout,
}

// getLocalComputerModelSource shows any member of the Tenant whether the
// Computer is online; only its owner sees the model source, because the BYOK
// endpoint is theirs.
func (a *App) getLocalComputerModelSource(c *gin.Context) {
	computer, viewerID, ok := a.modelSourceComputer(c)
	if !ok {
		return
	}
	view := httpapi.ModelSourceView{
		ComputerId: computer.ComputerID, ViewerIsOwner: computer.Owner.OwnerActorID == viewerID,
		Online: localComputerOnline(computer.Status, computer.LastSeenAt, time.Now()),
	}
	if !view.ViewerIsOwner || !view.Online {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, view)
		return
	}
	management, ok := a.modelSourceManagement(c)
	if !ok {
		return
	}
	status, err := management.LocalComputerModelSource(c.Request.Context(), modelSourceTarget(computer))
	var refusal *roomagent.ModelSourceError
	switch {
	case errors.Is(err, roomagent.ErrLocalComputerOffline):
		view.Online = false
	case errors.As(err, &refusal) && modelSourceRefusalCodes[refusal.Code] == httpapi.ModelSourceErrorCodeModelSourceUnavailable:
		// A Computer without model sources still shows as online.
	case err != nil:
		a.writeModelSourceFailure(c, computer.ComputerID, "status", err)
		return
	default:
		public, err := publicModelSourceStatus(status)
		if err != nil {
			a.internalError(c, "project Local Computer model source", err)
			return
		}
		view.Status = &public
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, view)
}

// switchLocalComputerModelSource switches the owner's Computer to another
// model source, then updates the affected Agents on it to the model it now
// serves. BYOK and local model switches apply only to Pi Agents so external
// subscription Runtimes (Codex, Claude, Antigravity) stay untouched. Running
// work on targeted Agents blocks the switch unless the owner chose to end it;
// work that starts while the Computer switches keeps its Agent where it is,
// and the owner is asked about it again.
func (a *App) switchLocalComputerModelSource(c *gin.Context) {
	var request httpapi.ModelSourceSwitchRequest
	if err := decodeJSON(c, &request); err != nil || !validModelSourceSwitch(request) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Model source switch is invalid")
		return
	}
	computer, _, ok := a.ownedOnlineModelSourceComputer(c)
	if !ok {
		return
	}
	management, ok := a.modelSourceManagement(c)
	if !ok {
		return
	}
	directPi := false
	if request.Mode == httpapi.ModelSourceModeByok || request.Mode == httpapi.ModelSourceModeLocal {
		currentStatus, err := management.LocalComputerModelSource(c.Request.Context(), modelSourceTarget(computer))
		if err != nil {
			a.writeModelSourceFailure(c, computer.ComputerID, "status", err)
			return
		}
		directPi = currentStatus.DirectPi != nil && *currentStatus.DirectPi
		if (request.SelfHosted != nil || request.ForgetSelfHosted != nil) && (!directPi || currentStatus.SelfHosted == nil) {
			a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceUnavailable)
			return
		}
	}
	terminate := request.ForceTerminate != nil && *request.ForceTerminate
	if !terminate && request.ForgetSelfHosted == nil && !a.requireIdleAgents(c, computer, modelSourceSwitchScope(request.Mode, directPi)) {
		return
	}
	commandRuntime := modelSourceCommandRuntime(request, directPi)
	command, err := reencodeJSON[nodeservicesinternal.ModelSourceApplyCommand](httpapi.ModelSourceSwitchRequest{
		Mode: request.Mode, Runtime: commandRuntime, LocalModelId: request.LocalModelId, Byok: request.Byok, ByokEndpointId: request.ByokEndpointId,
		SelfHosted: request.SelfHosted, KitAudio: request.KitAudio, ForgetSelfHosted: request.ForgetSelfHosted,
	})
	if err != nil {
		a.internalError(c, "encode model source switch", err)
		return
	}
	applyCtx, cancelApply := context.WithTimeout(context.WithoutCancel(c.Request.Context()), modelSourceApplyLifetime)
	defer cancelApply()
	status, err := management.ApplyLocalComputerModelSource(applyCtx, modelSourceTarget(computer), command)
	if err != nil {
		a.writeModelSourceFailure(c, computer.ComputerID, "apply", err)
		return
	}
	public, err := publicModelSourceStatus(status)
	if err == nil && request.ForgetSelfHosted != nil {
		if public.SelfHosted == nil || public.SelfHosted.Active || public.SelfHosted.Endpoint.Configured {
			a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceFailed)
			return
		}
		c.JSON(http.StatusOK, httpapi.ModelSourceView{ComputerId: computer.ComputerID, ViewerIsOwner: true, Online: true, Status: &public})
		return
	}
	if err != nil || status.RuntimeModel == "" || public.Mode != request.Mode || !matchesHostedSelection(request, status) ||
		request.ByokEndpointId != nil && !savedByokEndpoint(public, *request.ByokEndpointId).Active {
		a.logger.Warn("model_source.status_invalid", "computer_id", computer.ComputerID, "requested_mode", request.Mode, "returned_mode", public.Mode, "runtime", status.Runtime)
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceFailed)
		return
	}
	effectiveDirectPi := directPi || (status.DirectPi != nil && *status.DirectPi)
	a.moveAgentsToModelSource(applyCtx, c, computer, public, agentregistry.ComputerRuntimeSwitch{
		Scope:       modelSourceSwitchScope(request.Mode, effectiveDirectPi),
		RuntimeType: string(status.Runtime), Model: status.RuntimeModel, ReasoningEffort: valueOrEmpty(status.ReasoningEffort),
		TerminateWork: terminate,
	})
}

// saveLocalComputerByokEndpoint checks and saves one BYOK endpoint on the
// owner's Computer. The Computer keeps its model source; only the Agents whose
// model this endpoint no longer enables move, to its default model. A new
// address or key also affects the Agents that keep their model. Running work of
// an affected Agent blocks the save unless the owner chose to end it.
func (a *App) saveLocalComputerByokEndpoint(c *gin.Context) {
	var request httpapi.ByokEndpointSaveRequest
	endpointID := c.Param("endpointId")
	if err := decodeJSON(c, &request); err != nil || !byokEndpointIDPattern.MatchString(endpointID) || !validByokInput(request.Byok) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "BYOK endpoint is invalid")
		return
	}
	computer, _, ok := a.ownedOnlineModelSourceComputer(c)
	if !ok {
		return
	}
	management, ok := a.modelSourceManagement(c)
	if !ok {
		return
	}
	current, err := management.LocalComputerModelSource(c.Request.Context(), modelSourceTarget(computer))
	if err != nil {
		a.writeModelSourceFailure(c, computer.ComputerID, "status", err)
		return
	}
	before, err := publicModelSourceStatus(current)
	if err != nil {
		a.internalError(c, "project Local Computer model source", err)
		return
	}
	replaced := savedByokEndpoint(before, endpointID)
	unaffected := unaffectedByokModels(replaced, request.Byok)
	terminate := request.ForceTerminate != nil && *request.ForceTerminate
	if !terminate && replaced.RuntimeModel != nil && !a.requireIdleAgents(c, computer, byokEndpointScope(*replaced.RuntimeModel, unaffected)) {
		return
	}
	input, err := reencodeJSON[nodeservicesinternal.ByokInput](request.Byok)
	if err != nil {
		a.internalError(c, "encode BYOK endpoint", err)
		return
	}
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(c.Request.Context()), modelSourceApplyLifetime)
	defer cancelSave()
	status, err := management.SaveLocalComputerByokEndpoint(saveCtx, modelSourceTarget(computer), endpointID, input)
	if err != nil {
		a.writeModelSourceFailure(c, computer.ComputerID, "save_byok_endpoint", err)
		return
	}
	public, err := publicModelSourceStatus(status)
	saved := savedByokEndpoint(public, endpointID)
	if err != nil || valueOrEmpty(saved.RuntimeModel) == "" {
		a.logger.Warn("model_source.status_invalid", "computer_id", computer.ComputerID, "byok_endpoint_id", endpointID)
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceFailed)
		return
	}
	a.moveAgentsToModelSource(saveCtx, c, computer, public, agentregistry.ComputerRuntimeSwitch{
		Scope:       byokEndpointScope(*saved.RuntimeModel, unaffected),
		RuntimeType: string(httpapi.ModelSourceRuntimePi), Model: *saved.RuntimeModel, ReasoningEffort: valueOrEmpty(saved.ReasoningEffort),
		KeptModels: byokRuntimeModels(saved), TerminateWork: terminate,
	})
}

// removeLocalComputerByokEndpoint deletes one saved BYOK endpoint and its key
// from the owner's Computer. Agents that use it keep their model until someone
// selects another one, and their running work is not ended.
func (a *App) removeLocalComputerByokEndpoint(c *gin.Context) {
	endpointID := c.Param("endpointId")
	if !byokEndpointIDPattern.MatchString(endpointID) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "BYOK endpoint is invalid")
		return
	}
	computer, _, ok := a.ownedOnlineModelSourceComputer(c)
	if !ok {
		return
	}
	management, ok := a.modelSourceManagement(c)
	if !ok {
		return
	}
	status, err := management.RemoveLocalComputerByokEndpoint(c.Request.Context(), modelSourceTarget(computer), endpointID)
	if err != nil {
		a.writeModelSourceFailure(c, computer.ComputerID, "remove_byok_endpoint", err)
		return
	}
	public, err := publicModelSourceStatus(status)
	if err != nil || savedByokEndpoint(public, endpointID).Id != "" {
		a.logger.Warn("model_source.status_invalid", "computer_id", computer.ComputerID, "byok_endpoint_id", endpointID)
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceFailed)
		return
	}
	c.JSON(http.StatusOK, httpapi.ModelSourceView{ComputerId: computer.ComputerID, ViewerIsOwner: true, Online: true, Status: &public})
}

// requireIdleAgents answers with the busy Agents and reports false when an
// Agent in scope has running work that a change would end.
func (a *App) requireIdleAgents(c *gin.Context, computer agentruntimestate.LocalComputer, scope agentregistry.ModelSourceScope) bool {
	busy, err := a.agents.BusyComputerAgents(c.Request.Context(), computer.Owner.TenantID, computer.Owner.OwnerActorID, computer.ComputerID, scope)
	if err != nil {
		a.internalError(c, "read busy Agents on a Local Computer", err)
		return false
	}
	if len(busy) > 0 {
		a.writeAgentsBusy(c, busy)
		return false
	}
	return true
}

// moveAgentsToModelSource moves the Agents in change's scope to the model the
// Computer now serves and answers the request with status and the outcome.
func (a *App) moveAgentsToModelSource(ctx context.Context, c *gin.Context, computer agentruntimestate.LocalComputer, status httpapi.ModelSourceStatus, change agentregistry.ComputerRuntimeSwitch) {
	change.TenantID, change.OwnerActorID, change.ComputerID = computer.Owner.TenantID, computer.Owner.OwnerActorID, computer.ComputerID
	result, err := a.agents.SwitchComputerRuntime(ctx, change)
	if err != nil {
		a.internalError(c, "switch Agents to a Local Computer's model source", err)
		return
	}
	a.stopTerminatedRuns(c.Request.Context(), result.TerminatedRuns)
	if len(result.BusyAgents) > 0 {
		// Work started after the first check. The Computer has switched and
		// the idle Agents moved; a retry that ends that work moves the rest.
		a.writeAgentsBusy(c, result.BusyAgents)
		return
	}
	updated, terminated := result.UpdatedAgents, len(result.TerminatedRuns)
	c.JSON(http.StatusOK, httpapi.ModelSourceView{
		ComputerId: computer.ComputerID, ViewerIsOwner: true, Online: true, Status: &status,
		UpdatedAgentCount: &updated, TerminatedRunCount: &terminated,
	})
}

// testLocalComputerModelSource probes a BYOK endpoint from the owner's
// Computer without saving it anywhere.
func (a *App) testLocalComputerModelSource(c *gin.Context) {
	var request httpapi.ByokTestRequest
	if err := decodeJSON(c, &request); err != nil || !validByokInput(request.Byok) || !validSavedByokReference(request.ByokEndpointId) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "BYOK configuration is invalid")
		return
	}
	computer, _, ok := a.ownedOnlineModelSourceComputer(c)
	if !ok {
		return
	}
	management, ok := a.modelSourceManagement(c)
	if !ok {
		return
	}
	input, err := reencodeJSON[nodeservicesinternal.ByokTestRequest](request)
	if err != nil {
		a.internalError(c, "encode BYOK test", err)
		return
	}
	result, err := management.TestLocalComputerByok(c.Request.Context(), modelSourceTarget(computer), input)
	if err != nil {
		a.writeModelSourceFailure(c, computer.ComputerID, "test", err)
		return
	}
	public, err := reencodeJSON[httpapi.ByokTestResult](result)
	if err != nil {
		a.internalError(c, "project BYOK test", err)
		return
	}
	c.JSON(http.StatusOK, public)
}

// listLocalComputerByokModels lists the models a BYOK endpoint serves, asked
// from the owner's Computer.
func (a *App) listLocalComputerByokModels(c *gin.Context) {
	var endpoint httpapi.ByokEndpointInput
	if err := decodeJSON(c, &endpoint); err != nil ||
		!validByokAddress(endpoint.BaseUrl, endpoint.Path, endpoint.Endpoint, endpoint.Protocol) ||
		(endpoint.ApiKey != nil && len(*endpoint.ApiKey) > 4096) || !validSavedByokReference(endpoint.ByokEndpointId) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "BYOK endpoint is invalid")
		return
	}
	computer, _, ok := a.ownedOnlineModelSourceComputer(c)
	if !ok {
		return
	}
	management, ok := a.modelSourceManagement(c)
	if !ok {
		return
	}
	input, err := reencodeJSON[nodeservicesinternal.ByokEndpointInput](endpoint)
	if err != nil {
		a.internalError(c, "encode BYOK endpoint", err)
		return
	}
	list, err := management.ListLocalComputerByokModels(c.Request.Context(), modelSourceTarget(computer), input)
	if err != nil {
		a.writeModelSourceFailure(c, computer.ComputerID, "models", err)
		return
	}
	public, err := reencodeJSON[httpapi.ByokModelList](list)
	if err != nil {
		a.internalError(c, "project BYOK models", err)
		return
	}
	c.JSON(http.StatusOK, public)
}

func (a *App) modelSourceComputer(c *gin.Context) (agentruntimestate.LocalComputer, string, bool) {
	tenantID, computerID := c.Param("tenantId"), c.Param("computerId")
	viewerID, ok := a.spaceHuman(c, tenantID)
	if !ok {
		return agentruntimestate.LocalComputer{}, "", false
	}
	if a.agentRuntimeState == nil {
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceServiceUnavailable)
		return agentruntimestate.LocalComputer{}, "", false
	}
	computer, err := a.agentRuntimeState.GetLocalComputer(c.Request.Context(), computerID)
	switch {
	case errors.Is(err, agentruntimestate.ErrNotFound), errors.Is(err, agentruntimestate.ErrInvalid),
		err == nil && (computer.Owner.TenantID != tenantID || computer.Status == "removed"):
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
		return agentruntimestate.LocalComputer{}, "", false
	case err != nil:
		a.internalError(c, "read Local Computer for its model source", err)
		return agentruntimestate.LocalComputer{}, "", false
	}
	return computer, viewerID, true
}

func (a *App) ownedOnlineModelSourceComputer(c *gin.Context) (agentruntimestate.LocalComputer, string, bool) {
	computer, viewerID, ok := a.modelSourceComputer(c)
	switch {
	case !ok:
		return agentruntimestate.LocalComputer{}, "", false
	case computer.Owner.OwnerActorID != viewerID:
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceForbidden)
		return agentruntimestate.LocalComputer{}, "", false
	case !localComputerOnline(computer.Status, computer.LastSeenAt, time.Now()):
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeLocalComputerOffline)
		return agentruntimestate.LocalComputer{}, "", false
	}
	return computer, viewerID, true
}

func (a *App) modelSourceManagement(c *gin.Context) (roomagent.ModelSourceManagement, bool) {
	management, ok := a.localComputers.(roomagent.ModelSourceManagement)
	if !ok || a.agents == nil {
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceServiceUnavailable)
		return nil, false
	}
	return management, true
}

func modelSourceTarget(computer agentruntimestate.LocalComputer) roomagent.ModelSourceTarget {
	return roomagent.ModelSourceTarget{
		TenantID: computer.Owner.TenantID, OwnerActorID: computer.Owner.OwnerActorID, ComputerID: computer.ComputerID,
	}
}

// stopTerminatedRuns asks Agent Service to stop the live processes of the
// Runs a switch ended. TeamHub already ended them; a failure only leaves a
// process running until its next exchange with TeamHub fences it.
func (a *App) stopTerminatedRuns(ctx context.Context, runs []agentruntimestate.TerminatedLocalRun) {
	gateway, ok := a.agentManagement.(roomagent.RunManagement)
	if !ok || len(runs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), modelSourceRunStopLifetime)
	defer cancel()
	for _, run := range runs {
		if run.RoomID == "" {
			continue
		}
		if _, err := gateway.CancelRun(ctx, roomagent.RunCancelCommand{
			RequestID: ids.New("model_source_stop"), RunID: run.RunID, AgentID: run.AgentManagementID, RoomID: run.RoomID,
		}); err != nil {
			a.logger.Warn("model_source.run_stop_failed", "run_id", run.RunID, "error", err)
		}
	}
}

func (a *App) writeAgentsBusy(c *gin.Context, agents []agentregistry.BusyComputerAgent) {
	code := string(httpapi.ModelSourceErrorCodeAgentHasActiveRuns)
	details := make([]httpapi.ErrorDetail, len(agents))
	for index, agent := range agents {
		details[index] = httpapi.ErrorDetail{Code: &code, Field: "agent", Reason: agent.Name}
	}
	a.writeErrorWithDetails(c, http.StatusConflict, code, modelSourceErrorMessages[httpapi.ModelSourceErrorCodeAgentHasActiveRuns], details)
}

func (a *App) writeModelSourceFailure(c *gin.Context, computerID, action string, err error) {
	var refusal *roomagent.ModelSourceError
	switch {
	case errors.Is(err, roomagent.ErrLocalComputerNotFound):
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
	case errors.Is(err, roomagent.ErrLocalComputerOffline):
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeLocalComputerOffline)
	case errors.Is(err, context.DeadlineExceeded):
		a.logger.Warn("model_source.timeout", "computer_id", computerID, "action", action)
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceUnconfirmed)
	case errors.Is(err, context.Canceled) && c.Request != nil && c.Request.Context().Err() != nil:
		a.logger.Info("model_source.canceled", "computer_id", computerID, "action", action)
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceUnconfirmed)
	case errors.As(err, &refusal):
		code, known := modelSourceRefusalCodes[refusal.Code]
		if !known {
			a.logger.Warn("model_source.refused", "computer_id", computerID, "action", action, "refusal_code", refusal.Code)
			code = httpapi.ModelSourceErrorCodeModelSourceFailed
		} else if code == httpapi.ModelSourceErrorCodeByokGatewayFailed {
			a.logger.Warn("model_source.gateway_failed", "computer_id", computerID, "action", action, "refusal_code", refusal.Code)
		}
		message := modelSourceErrorMessages[code]
		var details []httpapi.ErrorDetail
		safeMessage := safeComputerMessage(refusal.Message)
		if modelSourceComputerMessageCodes[code] && safeMessage != "" {
			message = safeMessage
			if code == httpapi.ModelSourceErrorCodeByokGatewayFailed {
				details = []httpapi.ErrorDetail{{Field: "gateway", Reason: safeMessage}}
			}
		}
		a.writeModelSourceErrorDetails(c, code, message, details)
	default:
		a.logger.Error("model_source.failed", "computer_id", computerID, "action", action, "error", err)
		a.writeModelSourceError(c, httpapi.ModelSourceErrorCodeModelSourceServiceUnavailable)
	}
}

var (
	computerMessageURLQueryPattern     = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^\s?#"'\)\]}]+)\?[^\s"'<>)\]}]*`)
	computerMessageURLUserinfoPattern  = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://)[^\s/@"'<>]+:[^\s/@"'<>]*@`)
	computerMessageBearerPattern       = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[^\s,;\"'<>)\]}]+`)
	computerMessageTokenPattern        = regexp.MustCompile(`\b(?:(?:sk|pk|rk)-[A-Za-z0-9_-]{16,}|(?:gh[pousr]|glpat)[-_][A-Za-z0-9_-]{16,}|github_pat_[A-Za-z0-9_-]{20,}|AIza[A-Za-z0-9_-]{35}|AKIA[A-Z0-9]{16})\b`)
	computerMessageSecretAssignPattern = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|auth[_-]?token|refresh[_-]?token|secret|password|passwd|authorization)\b(\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\s,;\"'<>)\]}]+)`)
	computerMessageWinHomeSingleQuoted = regexp.MustCompile(`(?i)'(?:\\\\\?\\)?[A-Z]:(?:\\|/)Users(?:\\|/)[^']*'`)
	computerMessageWinHomeDoubleQuoted = regexp.MustCompile(`(?i)"(?:\\\\\?\\)?[A-Z]:(?:\\|/)Users(?:\\|/)[^"]*"`)
	computerMessageWinHomePathPattern  = regexp.MustCompile(`(?i)(^|[\s"'(\[=,:])(?:\\\\\?\\)?[A-Z]:(?:\\|/)Users(?:\\|/)[^\s"'<>)\]}]+`)
	computerMessageUnixHomeSingleQuote = regexp.MustCompile(`'/(?:home|Users|root)/[^']*'`)
	computerMessageUnixHomeDoubleQuote = regexp.MustCompile(`"/(?:home|Users|root)/[^"]*"`)
	computerMessageUnixHomePathPattern = regexp.MustCompile(`(^|[\s"'(\[=,:])/(?:home|Users|root)/[^\s"'<>)\]}]+`)
	computerMessageHomeRelSingleQuoted = regexp.MustCompile(`'~[/\\][^']*'`)
	computerMessageHomeRelDoubleQuoted = regexp.MustCompile(`"~[/\\][^"]*"`)
	computerMessageHomeRelPathPattern  = regexp.MustCompile(`(^|[\s"'(\[=,:])~[/\\][^\s"'<>)\]}]+`)
)

// scrubComputerMessage removes secrets, URL query strings/userinfo, and
// user-home paths while preserving benign system binary paths such as /bin/ps.
func scrubComputerMessage(message string) string {
	scrubbed := computerMessageURLQueryPattern.ReplaceAllString(message, "${1}?[REDACTED]")
	scrubbed = computerMessageURLUserinfoPattern.ReplaceAllString(scrubbed, "${1}[REDACTED]@")
	scrubbed = computerMessageBearerPattern.ReplaceAllString(scrubbed, "${1} [REDACTED]")
	scrubbed = computerMessageSecretAssignPattern.ReplaceAllString(scrubbed, "${1}${2}[REDACTED]")
	scrubbed = computerMessageTokenPattern.ReplaceAllString(scrubbed, "[REDACTED]")
	scrubbed = computerMessageWinHomeSingleQuoted.ReplaceAllString(scrubbed, "'[REDACTED PATH]'")
	scrubbed = computerMessageWinHomeDoubleQuoted.ReplaceAllString(scrubbed, `"[REDACTED PATH]"`)
	scrubbed = computerMessageWinHomePathPattern.ReplaceAllString(scrubbed, "${1}[REDACTED PATH]")
	scrubbed = computerMessageUnixHomeSingleQuote.ReplaceAllString(scrubbed, "'[REDACTED PATH]'")
	scrubbed = computerMessageUnixHomeDoubleQuote.ReplaceAllString(scrubbed, `"[REDACTED PATH]"`)
	scrubbed = computerMessageUnixHomePathPattern.ReplaceAllString(scrubbed, "${1}[REDACTED PATH]")
	scrubbed = computerMessageHomeRelSingleQuoted.ReplaceAllString(scrubbed, "'[REDACTED PATH]'")
	scrubbed = computerMessageHomeRelDoubleQuoted.ReplaceAllString(scrubbed, `"[REDACTED PATH]"`)
	scrubbed = computerMessageHomeRelPathPattern.ReplaceAllString(scrubbed, "${1}[REDACTED PATH]")
	return strings.Join(strings.Fields(scrubbed), " ")
}

// safeComputerMessage scrubs secrets/paths and drops overlong text.
func safeComputerMessage(message string) string {
	cleaned := scrubComputerMessage(message)
	if cleaned == "" || len(cleaned) > maxComputerMessageLength {
		return ""
	}
	return cleaned
}

func (a *App) writeModelSourceError(c *gin.Context, code httpapi.ModelSourceErrorCode) {
	a.writeModelSourceErrorDetails(c, code, modelSourceErrorMessages[code], nil)
}

func (a *App) writeModelSourceErrorDetails(c *gin.Context, code httpapi.ModelSourceErrorCode, message string, details []httpapi.ErrorDetail) {
	status, found := modelSourceErrorStatuses[code]
	if !found {
		status = http.StatusConflict
	}
	if len(details) > 0 {
		a.writeErrorWithDetails(c, status, string(code), message, details)
		return
	}
	a.writeError(c, status, string(code), message)
}

func modelSourceSwitchScope(mode httpapi.ModelSourceMode, directPi bool) agentregistry.ModelSourceScope {
	if directPi && (mode == httpapi.ModelSourceModeByok || mode == httpapi.ModelSourceModeLocal) {
		return agentregistry.ModelSourceScope{RuntimeType: string(httpapi.ModelSourceRuntimePi)}
	}
	return agentregistry.ModelSourceScope{}
}

// byokEndpointScope covers the Agents that use the saved endpoint serving
// runtimeModel, whichever of its models they name, except unaffected ones.
func byokEndpointScope(runtimeModel string, unaffected []string) agentregistry.ModelSourceScope {
	provider, _, _ := strings.Cut(runtimeModel, "/")
	return agentregistry.ModelSourceScope{
		RuntimeType: string(httpapi.ModelSourceRuntimePi), ModelProvider: provider, UnaffectedModels: unaffected,
	}
}

// byokRuntimeModels lists the models Agents can select on a saved endpoint, its
// default one first.
func byokRuntimeModels(endpoint httpapi.ByokEndpointStatus) []string {
	if endpoint.RuntimeModel == nil {
		return nil
	}
	models := []string{*endpoint.RuntimeModel}
	if endpoint.OtherModelIds != nil {
		provider, _, _ := strings.Cut(*endpoint.RuntimeModel, "/")
		for _, id := range *endpoint.OtherModelIds {
			models = append(models, provider+"/"+id)
		}
	}
	return models
}

// unaffectedByokModels lists the models of a saved endpoint that input keeps
// enabled at the same address with the same key.
func unaffectedByokModels(saved httpapi.ByokEndpointStatus, input httpapi.ByokInput) []string {
	address := saved.Endpoint
	dropsKey := address.KeySaved && input.ReuseSavedKey != nil && !*input.ReuseSavedKey
	if address.Protocol == nil || *address.Protocol != input.Protocol || valueOrEmpty(address.BaseUrl) != input.BaseUrl ||
		valueOrEmpty(address.Path) != input.Path || valueOrEmpty(address.Endpoint) != input.Endpoint ||
		valueOrEmpty(input.ApiKey) != "" || dropsKey {
		return nil
	}
	enabled := []string{input.ModelId}
	if input.OtherModelIds != nil {
		enabled = append(enabled, *input.OtherModelIds...)
	}
	return slices.DeleteFunc(byokRuntimeModels(saved), func(model string) bool {
		_, id, _ := strings.Cut(model, "/")
		return !slices.Contains(enabled, id)
	})
}

// savedByokEndpoint returns the saved endpoint with that ID, or the zero value.
func savedByokEndpoint(status httpapi.ModelSourceStatus, endpointID string) httpapi.ByokEndpointStatus {
	if status.ByokEndpoints != nil {
		for _, endpoint := range *status.ByokEndpoints {
			if endpoint.Id == endpointID {
				return endpoint
			}
		}
	}
	return httpapi.ByokEndpointStatus{}
}

func modelSourceCommandRuntime(request httpapi.ModelSourceSwitchRequest, directPi bool) *httpapi.ModelSourceRuntime {
	if request.ForgetSelfHosted != nil {
		return nil
	}
	if directPi && (request.Mode == httpapi.ModelSourceModeByok || request.Mode == httpapi.ModelSourceModeLocal) {
		pi := httpapi.ModelSourceRuntimePi
		return &pi
	}
	if !directPi && request.Mode == httpapi.ModelSourceModeByok && request.Runtime == nil && request.Byok != nil {
		var legacy httpapi.ModelSourceRuntime
		switch request.Byok.Protocol {
		case httpapi.ByokProtocolAnthropic:
			legacy = httpapi.ModelSourceRuntimeClaude
		case httpapi.ByokProtocolOpenaiResponses:
			legacy = httpapi.ModelSourceRuntimeCodex
		default:
			legacy = httpapi.ModelSourceRuntimePi
		}
		return &legacy
	}
	return request.Runtime
}

func matchesHostedSelection(request httpapi.ModelSourceSwitchRequest, status nodeservicesinternal.ModelSourceStatus) bool {
	if request.SelfHosted == nil {
		return true
	}
	hosted := status.SelfHosted
	if status.Runtime != "pi" || hosted == nil || !hosted.Active || hosted.Kit != (request.Mode == httpapi.ModelSourceModeLocal) ||
		hosted.Endpoint.ModelId == nil || *hosted.Endpoint.ModelId != request.SelfHosted.ModelId {
		return false
	}
	provider, model, ok := strings.Cut(status.RuntimeModel, "/")
	return ok && model == request.SelfHosted.ModelId && (hosted.Kit || strings.HasPrefix(provider, "localmodels-byok-"))
}

func validModelSourceSwitch(request httpapi.ModelSourceSwitchRequest) bool {
	if request.ByokEndpointId != nil {
		return byokEndpointIDPattern.MatchString(*request.ByokEndpointId) && request.Mode == httpapi.ModelSourceModeByok &&
			(request.Runtime == nil || *request.Runtime == httpapi.ModelSourceRuntimePi) &&
			request.Byok == nil && request.SelfHosted == nil && request.ForgetSelfHosted == nil &&
			request.LocalModelId == nil && request.KitAudio == nil
	}
	if request.ForgetSelfHosted != nil {
		return *request.ForgetSelfHosted && request.Mode == httpapi.ModelSourceModeByok && request.Runtime == nil && request.SelfHosted == nil &&
			request.LocalModelId == nil && request.Byok == nil && request.KitAudio == nil && request.ForceTerminate == nil
	}
	if hosted := request.SelfHosted; hosted != nil {
		kit := request.Mode == httpapi.ModelSourceModeLocal
		return (kit || request.Mode == httpapi.ModelSourceModeByok) &&
			request.Byok == nil && request.LocalModelId == nil && (kit || request.KitAudio == nil) &&
			(request.Runtime == nil || *request.Runtime == httpapi.ModelSourceRuntimePi) &&
			validByokInput(*hosted) && hosted.OtherModelIds == nil && (!kit || localModelIDPattern.MatchString(hosted.ModelId))
	}
	if request.KitAudio != nil {
		return false
	}
	if request.Runtime != nil && !request.Runtime.Valid() {
		return false
	}
	switch request.Mode {
	case httpapi.ModelSourceModeByok:
		return request.LocalModelId == nil && request.Byok != nil && validByokInput(*request.Byok)
	case httpapi.ModelSourceModeSubscription:
		return request.Runtime != nil && *request.Runtime != httpapi.ModelSourceRuntimePi &&
			request.LocalModelId == nil && request.Byok == nil
	case httpapi.ModelSourceModeLocal:
		return (request.Runtime == nil || *request.Runtime == httpapi.ModelSourceRuntimePi) && request.Byok == nil &&
			(request.LocalModelId == nil || localModelIDPattern.MatchString(*request.LocalModelId))
	}
	return false
}

// byokURLPathPattern matches a BYOK path or endpoint: empty, or whole
// segments each led by one slash, so it can only extend the base URL's path.
// Keep in sync with BYOK_URL_PATH_PATTERN in packages/service-kit/src/byok-endpoint.ts.
var byokURLPathPattern = regexp.MustCompile(`^(/[^/?#\s\\]+)*$`)

// byokEndpointIDPattern matches the contract's ByokEndpointId.
var byokEndpointIDPattern = regexp.MustCompile(`^(default|[0-9a-f]{8})$`)

func validSavedByokReference(endpointID *string) bool {
	return endpointID == nil || byokEndpointIDPattern.MatchString(*endpointID)
}

func validByokAddress(baseURL, path, endpoint string, protocol httpapi.ByokProtocol) bool {
	return strings.TrimSpace(baseURL) != "" && len(baseURL) <= 2048 && protocol.Valid() &&
		len(path) <= 256 && byokURLPathPattern.MatchString(path) &&
		len(endpoint) <= 256 && byokURLPathPattern.MatchString(endpoint)
}

// maxByokOtherModels is the contract's limit for ByokOtherModelIds.
const maxByokOtherModels = 63

func validByokModelID(modelID string) bool {
	return strings.TrimSpace(modelID) != "" && len(modelID) <= 256
}

func validByokInput(input httpapi.ByokInput) bool {
	return validByokAddress(input.BaseUrl, input.Path, input.Endpoint, input.Protocol) && validByokModelID(input.ModelId) &&
		(input.OtherModelIds == nil || len(*input.OtherModelIds) <= maxByokOtherModels &&
			!slices.ContainsFunc(*input.OtherModelIds, func(id string) bool { return !validByokModelID(id) })) &&
		(input.ApiKey == nil || len(*input.ApiKey) <= 4096) &&
		(input.ContextWindow == nil || *input.ContextWindow >= 1)
}

func publicModelSourceStatus(status nodeservicesinternal.ModelSourceStatus) (httpapi.ModelSourceStatus, error) {
	public, err := reencodeJSON[httpapi.ModelSourceStatus](status)
	if err == nil && (!public.Mode.Valid() || !public.Runtime.Valid()) {
		err = errors.New("model source status has an unknown mode or Runtime")
	}
	return public, err
}

// reencodeJSON converts between generated contract types that share a wire
// shape.
func reencodeJSON[T any](value any) (T, error) {
	var converted T
	encoded, err := json.Marshal(value)
	if err == nil {
		err = json.Unmarshal(encoded, &converted)
	}
	return converted, err
}

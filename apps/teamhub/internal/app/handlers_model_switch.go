package app

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentauth"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/idempotency"
	agentapi "github.com/simplexai-labs/linger/contracts-go/teamhubagentapi"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func (a *App) tenantModelSwitchPreview(c *gin.Context) {
	var req api.ModelSwitchPreview
	scope, ok := a.tenantSwitchScope(c, &req)
	if !ok {
		return
	}
	result, err := a.agents.PreviewModelSwitch(c.Request.Context(), scope, req)
	a.writeModelSwitch(c, result, err)
}

func (a *App) tenantModelSwitchApply(c *gin.Context) {
	var req api.ModelSwitchApply
	scope, ok := a.tenantSwitchScope(c, &req)
	if !ok {
		return
	}
	result, err := a.agents.ApplyModelSwitch(c.Request.Context(), scope, req)
	a.writeModelSwitch(c, result, err)
}

func (a *App) tenantModelSwitchGet(c *gin.Context) {
	scope, ok := a.tenantSwitchScope(c, nil)
	if !ok {
		return
	}
	result, err := a.agents.ReadModelSwitch(c.Request.Context(), scope, c.Param("batchId"))
	a.writeModelSwitch(c, result, err)
}

func (a *App) tenantSwitchScope(c *gin.Context, req any) (agentregistry.ModelSwitchScope, bool) {
	scope, err := a.agents.HumanModelSwitch(c.Request.Context(), c.Param("tenantId"), currentPrincipal(c).Session.AccountID)
	if err == nil && req != nil && decodeJSON(c, req) != nil {
		err = agentregistry.ErrInvalidModelSwitch
	}
	if err != nil {
		a.writeModelSwitch(c, api.ModelSwitchResult{}, err)
	}
	return scope, err == nil
}

func (a *App) writeModelSwitch(c *gin.Context, result api.ModelSwitchResult, err error) {
	switch {
	case err == nil:
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, result)
	case errors.Is(err, agentregistry.ErrInvalidModelSwitch):
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
	case errors.Is(err, pgx.ErrNoRows):
		a.writeError(c, http.StatusNotFound, "AGENT_NOT_FOUND", "Agent or model switch batch not found")
	case errors.Is(err, idempotency.ErrConflict):
		a.writeError(c, http.StatusConflict, "IDEMPOTENCY_KEY_REUSED", "Batch ID was used with different input")
	default:
		a.internalError(c, "switch Agent models", err)
	}
}

func (a *App) authorizeModelSwitch(c *gin.Context, req any, action string) (agentauth.Authorization, bool) {
	token, ok := a.agentCommandBearer(c)
	if !ok || !a.decodeAgentRequest(c, req) {
		return agentauth.Authorization{}, false
	}
	auth, err := a.agentAuth.Authorize(c.Request.Context(), token, action)
	return auth, !a.writeAgentChangeError(c, "authorize model switch", err)
}

func (a *App) agentModelSwitchPreview(c *gin.Context) {
	var req api.ModelSwitchPreview
	auth, ok := a.authorizeModelSwitch(c, &req, "get_agent")
	if !ok {
		return
	}
	result, err := a.agents.PreviewModelSwitch(c.Request.Context(), agentregistry.AgentModelSwitch(auth), req)
	if !a.agentSwitchError(c, err) {
		a.writeModelSwitch(c, result, nil)
	}
}

func (a *App) agentModelSwitchGet(c *gin.Context) {
	var req agentapi.ModelSwitchLookup
	auth, ok := a.authorizeModelSwitch(c, &req, "get_agent")
	if !ok {
		return
	}
	result, err := a.agents.ReadModelSwitch(c.Request.Context(), agentregistry.AgentModelSwitch(auth), req.BatchId)
	if !a.agentSwitchError(c, err) {
		a.writeModelSwitch(c, result, nil)
	}
}

func (a *App) agentModelSwitchApply(c *gin.Context) {
	var req struct {
		InvocationID string               `json:"invocation_id"`
		Request      api.ModelSwitchApply `json:"request"`
	}
	auth, ok := a.authorizeModelSwitch(c, &req, "update_agent")
	if !ok {
		return
	}
	if !agentregistry.AgentInvocationPattern.MatchString(req.InvocationID) {
		a.agentSwitchError(c, agentregistry.ErrInvalidModelSwitch)
		return
	}
	change, err := a.agents.ModelSwitchConfirmation(c.Request.Context(), agentregistry.AgentModelSwitch(auth), req.Request)
	if !a.agentSwitchError(c, err) {
		a.requestAgentChangeConfirmation(c, auth, req.InvocationID, change)
	}
}

func (a *App) agentSwitchError(c *gin.Context, err error) bool {
	if errors.Is(err, agentregistry.ErrInvalidModelSwitch) {
		a.writeAgentAPIError(c, http.StatusBadRequest, agentapi.AgentApiErrorCodeInvalidRequest, err.Error())
		return true
	}
	return a.writeAgentChangeError(c, "switch Agent models", err)
}

package app

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/contracts-go/teamhubinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func (a *App) listBackgroundModels(c *gin.Context) {
	list, err := a.agents.BackgroundModels(c.Request.Context(), currentPrincipal(c).Session.AccountID, c.Param("tenantId"))
	a.writeBackgroundResult(c, list, err)
}

func (a *App) getRuntimeBackgroundModels(c *gin.Context) {
	list, err := a.agents.RuntimeBackgroundModels(c.Request.Context(), contractParams[teamhubinternal.GetRuntimeBackgroundModelsParams](c))
	// Agent bindings contain product identities that stay on the public API.
	a.writeBackgroundResult(c, struct {
		Items []httpapi.BackgroundModel `json:"items"`
	}{Items: list.Items}, err)
}

func (a *App) updateBackgroundModel(c *gin.Context) {
	var request struct {
		httpapi.UpdateBackgroundModel
		ExpectedRevision *int64 `json:"expected_revision"`
	}
	if decodeJSON(c, &request) != nil || request.ExpectedRevision == nil {
		a.writeBackgroundResult(c, nil, agentruntimestate.ErrInvalid)
		return
	}
	request.UpdateBackgroundModel.ExpectedRevision = *request.ExpectedRevision
	model, err := a.agents.UpdateBackgroundModel(c.Request.Context(), currentPrincipal(c).Session.AccountID, c.Param("tenantId"), c.Param("taskKind"), request.UpdateBackgroundModel)
	a.writeBackgroundResult(c, model, err)
}

func (a *App) getTokenUsage(c *gin.Context) {
	report, err := a.agents.TokenUsage(c.Request.Context(), currentPrincipal(c).Session.AccountID, c.Param("tenantId"), contractParams[httpapi.GetTokenUsageParams](c))
	a.writeBackgroundResult(c, report, err)
}

func (a *App) writeBackgroundResult(c *gin.Context, result any, err error) {
	switch {
	case err == nil:
		c.JSON(http.StatusOK, result)
	case errors.Is(err, pgx.ErrNoRows):
		a.writeError(c, http.StatusNotFound, "TENANT_NOT_FOUND", "Space was not found")
	case errors.Is(err, agentruntimestate.ErrInvalid):
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Invalid background model or usage request")
	case errors.Is(err, agentruntimestate.ErrConflict):
		a.writeError(c, http.StatusConflict, "CONFLICT", "The background model policy changed")
	default:
		a.internalError(c, "background models and usage", err)
	}
}

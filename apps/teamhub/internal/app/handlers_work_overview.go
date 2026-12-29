package app

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func (a *App) getWorkOverview(c *gin.Context) {
	tenantID := c.Param("tenantId")
	actorID, ok := a.spaceHuman(c, tenantID)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	result, err := a.collaboration.WorkOverview(ctx, tenantID, actorID, a.overviewTakeoverRun(ctx))
	if a.notFoundOrError(c, "load work overview", err) {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, result)
}

// The optional Daemon probe must leave the request context available for the database read.
func (a *App) overviewTakeoverRun(ctx context.Context) string {
	probe, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	notice := pendingTakeover(probe, a.cfg.Mobile)
	if notice.ID == "" {
		return ""
	}
	return notice.RunID
}

func (a *App) listTenantAutomations(c *gin.Context) {
	tenantID := c.Param("tenantId")
	actorID, ok := a.spaceHuman(c, tenantID)
	if !ok {
		return
	}
	params := contractParams[httpapi.ListTenantAutomationsParams](c)
	limit := int32(50)
	if params.Limit != nil {
		limit = int32(*params.Limit)
	}
	page, err := a.reminders.Automations(c.Request.Context(), tenantID, actorID, optionalString(params.Cursor), limit)
	if a.writeReminderError(c, "list automations", err) {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, page)
}

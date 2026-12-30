package app

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/collaboration"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func (a *App) getChatLayout(c *gin.Context) {
	layout, err := a.collaboration.ChatLayout(c.Request.Context(), currentPrincipal(c).Session.AccountID, c.Param("tenantId"))
	a.writeChatLayout(c, layout, err)
}

func (a *App) updateChatLayout(c *gin.Context) {
	// Revision zero is a valid precondition, but an omitted one never is.
	var request struct {
		ExpectedRevision *int64                  `json:"expected_revision"`
		Groups           []httpapi.ChatGroup     `json:"groups"`
		Placements       []httpapi.ChatPlacement `json:"placements"`
	}
	if decodeJSON(c, &request) != nil || request.ExpectedRevision == nil {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Expected a chat layout and revision")
		return
	}
	layout, err := a.collaboration.UpdateChatLayout(c.Request.Context(), currentPrincipal(c).Session.AccountID, c.Param("tenantId"), httpapi.ChatLayout{
		Revision: *request.ExpectedRevision, Groups: request.Groups, Placements: request.Placements,
	})
	a.writeChatLayout(c, layout, err)
}

func (a *App) writeChatLayout(c *gin.Context, layout httpapi.ChatLayout, err error) {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		a.writeError(c, http.StatusNotFound, "TENANT_NOT_FOUND", "Tenant not found")
	case errors.Is(err, collaboration.ErrInvalidChatLayout):
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Invalid chat groups or Room placements")
	case errors.Is(err, collaboration.ErrChatLayoutConflict):
		a.writeError(c, http.StatusConflict, "CHAT_LAYOUT_CONFLICT", "Reload the chat layout before editing")
	case err != nil:
		a.internalError(c, "chat layout", err)
	default:
		c.JSON(http.StatusOK, layout)
	}
}

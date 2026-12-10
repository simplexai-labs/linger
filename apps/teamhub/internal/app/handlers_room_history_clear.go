package app

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/collaboration"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/idempotency"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func (a *App) clearRoomHistory(c *gin.Context) {
	result, err := a.collaboration.ClearDirectRoomHistory(
		c.Request.Context(),
		currentPrincipal(c).Session.AccountID,
		c.Param("roomId"),
		contractParams[httpapi.ClearRoomHistoryParams](c).IdempotencyKey,
	)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		a.writeError(c, http.StatusNotFound, "NOT_FOUND", "Room was not found")
	case errors.Is(err, collaboration.ErrRoomOwnerRequired):
		a.writeError(c, http.StatusForbidden, "ROOM_OWNER_REQUIRED", "only a Room owner can clear its history")
	case errors.Is(err, collaboration.ErrDirectRoomRequired):
		a.writeError(c, http.StatusConflict, "DIRECT_ROOM_REQUIRED", "history clearing is only available for Direct Rooms")
	case errors.Is(err, collaboration.ErrRoomHistoryClearBusy):
		a.writeError(c, http.StatusConflict, "ROOM_HISTORY_CLEAR_BUSY", "wait for active work before clearing this Direct Room")
	case errors.Is(err, collaboration.ErrRoomHistoryClearConflict), errors.Is(err, idempotency.ErrConflict):
		a.writeError(c, http.StatusConflict, "ROOM_HISTORY_CLEAR_CONFLICT", "the Direct Room changed while clearing history")
	case err != nil:
		a.internalError(c, "clear room history", err)
	default:
		c.Data(result.Status, "application/json", result.Body)
	}
}

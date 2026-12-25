package app

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/collaboration"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// updateRoomPushMode sets or clears a per-Room mobile push mode override for
// the calling Human on a collaboration Room.
func (a *App) updateRoomPushMode(c *gin.Context) {
	var request struct {
		PushMode optionalNullableString `json:"push_mode"`
	}
	if decodeJSON(c, &request) != nil || !request.PushMode.Set {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "push_mode must be all, mentions, mute, or null")
		return
	}
	var mode *httpapi.RoomPushMode
	if request.PushMode.Value != nil {
		value := httpapi.RoomPushMode(*request.PushMode.Value)
		switch value {
		case httpapi.RoomPushModeAll, httpapi.RoomPushModeMentions, httpapi.RoomPushModeMute:
			mode = &value
		default:
			a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "push_mode must be all, mentions, mute, or null")
			return
		}
	}
	state, err := a.collaboration.UpdateRoomPushMode(
		c.Request.Context(), currentPrincipal(c).Session.AccountID, c.Param("roomId"), mode,
	)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		a.writeError(c, http.StatusNotFound, "ROOM_NOT_FOUND", "Room membership was not found")
	case errors.Is(err, collaboration.ErrRoomPushModeUnsupported):
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "per-room push_mode is only supported on collaboration Rooms")
	case err != nil:
		a.internalError(c, "update Room push mode", err)
	default:
		c.JSON(http.StatusOK, state)
	}
}

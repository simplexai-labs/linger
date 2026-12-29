package app

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/collaboration"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/imchannel"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomcreation"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func (a *App) openDirectRoom(c *gin.Context) {
	var request httpapi.DirectRoomOpenRequest
	if decodeJSON(c, &request) != nil || request.PeerActorId == "" {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Direct Room peer is invalid")
		return
	}
	accountID := currentPrincipal(c).Session.AccountID
	result, err := a.collaboration.OpenDirectRoom(
		c.Request.Context(), accountID, c.Param("tenantId"), request.PeerActorId,
	)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		a.writeError(c, http.StatusNotFound, "AGENT_NOT_FOUND", "Agent is unavailable")
	case errors.Is(err, roomcreation.ErrDirectRoomDeleting):
		a.writeError(c, http.StatusConflict, "DIRECT_ROOM_DELETING", "Direct Room is being deleted")
	case errors.Is(err, roomcreation.ErrInvalid):
		a.writeError(c, http.StatusConflict, "DIRECT_ROOM_INVALID", "Direct Room could not be created")
	case err != nil:
		a.internalError(c, "open Direct Room", err)
	default:
		a.prepareOpenedDirectRoom(c, accountID, result)
		c.JSON(result.Status, result.Room)
	}
}

func (a *App) prepareOpenedDirectRoom(c *gin.Context, accountID string, result collaboration.DirectRoom) {
	if a.collaboration == nil {
		return
	}
	a.prepareOpenedDirectRoomWith(c, accountID, result, a.collaboration)
}

func (a *App) prepareOpenedDirectRoomWith(c *gin.Context, accountID string, result collaboration.DirectRoom, preparer roomPresencePreparer) {
	if preparer == nil || result.Room.Id == "" {
		return
	}
	throttleKey := accountID + "\x00" + result.Room.Id
	now := time.Now()
	switch result.Status {
	case http.StatusCreated:
		if !a.roomComposePresence.allow(throttleKey, now) {
			return
		}
		sent, err := preparer.PrepareRoomPresenceContextsWithIntent(
			c.Request.Context(), result.Room.Id, nil, collaboration.RoomPresenceIntentCompose,
		)
		if err != nil {
			a.roomComposePresence.forget(throttleKey)
			if a.logger != nil {
				a.logger.Warn("Direct Room creation presence prepare failed", "room_id", result.Room.Id, "error", err)
			}
			return
		}
		if sent == 0 {
			a.roomComposePresence.forget(throttleKey)
			return
		}
		if a.logger != nil {
			a.logger.Info("Direct Room creation sent compose presence prepare", "room_id", result.Room.Id, "count", sent)
		}
	case http.StatusOK:
		if a.roomPresence.presentFor(accountID, result.Room.Id, now) {
			return
		}
		if !a.directRoomOpenPresence.allow(throttleKey, now) {
			return
		}
		sent, err := preparer.PrepareRoomPresenceContexts(c.Request.Context(), result.Room.Id, nil)
		if err != nil {
			a.directRoomOpenPresence.forget(throttleKey)
			if a.logger != nil {
				a.logger.Warn("Direct Room open presence prepare failed", "room_id", result.Room.Id, "error", err)
			}
			return
		}
		if sent == 0 {
			a.directRoomOpenPresence.forget(throttleKey)
			return
		}
		if a.logger != nil {
			a.logger.Info("Direct Room open sent presence prepare", "room_id", result.Room.Id, "count", sent)
		}
	}
}

func (a *App) openAnotherMeChannel(c *gin.Context) {
	channel := c.Param("channel")
	label, ok := collaboration.ChannelRoomDisplayName(channel)
	if !ok {
		var lookupErr error
		label, lookupErr = a.imChannels.PluginName(c.Request.Context(), channel)
		if errors.Is(lookupErr, imchannel.ErrUnavailable) {
			a.writeIMChannelError(c, "resolve channel", lookupErr)
			return
		}
		ok = lookupErr == nil
	}
	if !ok || collaboration.IsPluginChannel(channel) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Channel is invalid")
		return
	}
	result, err := a.collaboration.OpenAnotherMeChannel(
		c.Request.Context(), currentPrincipal(c).Session.AccountID, c.Param("tenantId"), channel, label,
	)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		a.writeError(c, http.StatusNotFound, "ANOTHER_ME_NOT_FOUND", "Another Me is unavailable")
	case errors.Is(err, roomcreation.ErrChannelRoomDeleting):
		a.writeError(c, http.StatusConflict, "CHANNEL_ROOM_DELETING", "Channel Room is being deleted")
	case errors.Is(err, roomcreation.ErrInvalid):
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Channel is invalid")
	case err != nil:
		a.internalError(c, "open Another Me channel Room", err)
	default:
		c.JSON(result.Status, result.Room)
	}
}

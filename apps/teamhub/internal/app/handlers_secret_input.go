package app

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentauth"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubagentapi"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// registerSecretInput wires the AES-256-GCM box that seals burn-on-read
// ephemeral secrets. It prefers TEAMHUB_SECRET_ENCRYPTION_KEY and falls back
// to the HKDF subkey derived from LINGER_SECRET_SEED.
func (a *App) registerSecretInput(cfg config.Config) error {
	encodedKey := cfg.ExternalApps.SecretEncryptionKey
	if encodedKey == "" {
		encodedKey = cfg.EphemeralSecretKey
	}
	box, err := secretBox(encodedKey)
	if err != nil {
		return fmt.Errorf("configure ephemeral secret encryption: %w", err)
	}
	a.typedCards.SetSecretBox(box)
	return nil
}

// submitDecisionSecret accepts an out-of-band secret for a pending
// secret_input card. The secret is sealed at rest in ephemeral_secrets and is
// never logged, echoed, or written to decisions.answer or Room messages.
func (a *App) submitDecisionSecret(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var request httpapi.SubmitDecisionSecretRequest
	if decodeJSON(c, &request) != nil {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Secret submission request is invalid")
		return
	}
	result, err := a.typedCards.SubmitDecisionSecret(
		c.Request.Context(),
		currentPrincipal(c).Session.AccountID,
		c.Param("decisionId"),
		typedcard.SubmitSecretCommand{
			ExpectedVersion: request.ExpectedVersion,
			Secret:          request.Secret,
		},
	)
	switch {
	case errors.Is(err, typedcard.ErrSecretStorageUnavailable):
		a.writeError(c, http.StatusServiceUnavailable, "SECRET_STORAGE_UNAVAILABLE", "This deployment cannot store ephemeral secrets")
		return
	case errors.Is(err, typedcard.ErrExpired):
		a.writeError(c, http.StatusGone, "CARD_EXPIRED", "secret input card has expired")
		return
	case a.writeTypedCardError(c, err):
		return
	case err != nil:
		a.internalError(c, "submit decision secret", err)
		return
	}
	c.Data(result.Status, "application/json; charset=utf-8", result.Body)
}

// createAgentSecretRequest posts a secret_input decision card for the Agent's
// sponsor in its active Room (or a Thread of it, or the sponsor's confirmation
// Room when invoked from a delegated Task).
func (a *App) createAgentSecretRequest(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	token, ok := a.agentCommandBearer(c)
	if !ok {
		return
	}
	var request api.AgentSecretRequestCreateRequest
	if !a.decodeAgentRequest(c, &request) {
		return
	}
	if !agentregistry.AgentInvocationPattern.MatchString(request.InvocationId) {
		a.writeAgentAPIError(c, http.StatusBadRequest, api.AgentApiErrorCodeInvalidRequest, "Secret request is invalid")
		return
	}
	ctx := c.Request.Context()
	auth, err := a.agentAuth.Authorize(ctx, token, "request_secret")
	if a.writeAgentAuthError(c, "request secret", err) {
		return
	}
	if auth.Principal == nil || auth.SponsorActorID == "" {
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "Secret requests require an Agent with a Sponsor")
		return
	}
	roomID, ok := a.resolveSecretRequestRoom(c, auth, request.ThreadId)
	if !ok {
		return
	}
	ttl := typedcard.SecretInputDefaultTTL
	if request.TtlSeconds != nil {
		ttl = time.Duration(*request.TtlSeconds) * time.Second
	}
	target := ""
	if request.Target != nil {
		target = *request.Target
	}
	placeholder := ""
	if request.Placeholder != nil {
		placeholder = *request.Placeholder
	}
	decision := typedcard.SecretInputDecision{
		Title:       request.Title,
		Purpose:     request.Purpose,
		FieldLabel:  request.FieldLabel,
		Target:      target,
		Placeholder: placeholder,
		TTL:         ttl,
	}
	encoded, _ := json.Marshal(struct {
		RoomID      string `json:"room_id"`
		Title       string `json:"title"`
		Purpose     string `json:"purpose"`
		FieldLabel  string `json:"field_label"`
		Target      string `json:"target,omitempty"`
		Placeholder string `json:"placeholder,omitempty"`
		TTLSeconds  int64  `json:"ttl_seconds"`
	}{
		RoomID:      roomID,
		Title:       strings.TrimSpace(decision.Title),
		Purpose:     strings.TrimSpace(decision.Purpose),
		FieldLabel:  strings.TrimSpace(decision.FieldLabel),
		Target:      strings.TrimSpace(decision.Target),
		Placeholder: strings.TrimSpace(decision.Placeholder),
		TTLSeconds:  int64(ttl / time.Second),
	})
	hash := sha256.Sum256(encoded)
	result, err := a.typedCards.CreateDecision(ctx, roomID, auth.AgentID, "secret-request-"+request.InvocationId, hash[:], typedcard.DecisionCommand{
		Principal:      auth.Principal,
		DeciderActorID: auth.SponsorActorID,
		AlterEgoTaskID: auth.ParticipantTaskID,
		SecretInput:    &decision,
	})
	switch {
	case errors.Is(err, typedcard.ErrAssigneeNotMember):
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "Your Sponsor isn't in this chat, so there is nobody to ask here")
		return
	case errors.Is(err, typedcard.ErrInvalid):
		a.writeAgentAPIError(c, http.StatusBadRequest, api.AgentApiErrorCodeInvalidRequest, "The secret request breaks the secret_input card rules")
		return
	case errors.Is(err, typedcard.ErrIdempotencyConflict):
		a.writeAgentAPIError(c, http.StatusConflict, api.AgentApiErrorCodeIdempotencyConflict, "This operation already posted a different secret request")
		return
	case errors.Is(err, typedcard.ErrForbidden), errors.Is(err, typedcard.ErrNotFound):
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "Secret requests are unavailable in this chat")
		return
	case err != nil:
		if a.logger != nil {
			a.logger.Error("create secret request", "request_id", c.GetString("request_id"), "error_type", fmt.Sprintf("%T", err))
		}
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Secret requests are temporarily unavailable")
		return
	}
	expiresAt := time.Now().UTC().Add(ttl)
	if result.ExpiresAt != nil {
		expiresAt = result.ExpiresAt.UTC()
	}
	c.JSON(http.StatusOK, api.AgentSecretRequestCreateResponse{
		InteractionId: result.DecisionID,
		MessageId:     result.MessageID,
		RoomId:        roomID,
		Status:        api.AgentSecretRequestCreateResponseStatusPending,
		ExpiresAt:     expiresAt,
	})
}

func (a *App) resolveSecretRequestRoom(c *gin.Context, auth agentauth.Authorization, threadID *string) (string, bool) {
	ctx := c.Request.Context()
	if threadID != nil {
		if auth.ParticipantTaskID != "" {
			a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "A Task cannot target a Thread for a secret request")
			return "", false
		}
		thread, err := a.collaboration.AgentThreadRoom(ctx, auth.TenantID, auth.AgentActorID, *threadID)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !agentauth.AllowsRoomTarget(auth, thread.ParentRoomID) {
			a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "That Thread isn't in this chat")
			return "", false
		}
		if err != nil {
			a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Secret requests are temporarily unavailable")
			return "", false
		}
		return thread.RoomID, true
	}
	if auth.ParticipantTaskID == "" && auth.RoomID != "" {
		return auth.RoomID, true
	}
	roomID, err := a.sponsorConfirmationRoom(ctx, auth)
	if err != nil || roomID == "" {
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "Your Sponsor has no chat with this Agent to show the secret request card")
		return "", false
	}
	return roomID, true
}

// redeemAgentSecret atomically burns and returns one ephemeral secret to the
// requesting Agent (and originating AlterEgo Task when present).
func (a *App) redeemAgentSecret(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	token, ok := a.agentCommandBearer(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	auth, err := a.agentAuth.Authorize(ctx, token, "redeem_secret")
	if a.writeAgentAuthError(c, "redeem secret", err) {
		return
	}
	if auth.Principal == nil {
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "Secret redemption requires an Agent identity")
		return
	}
	secret, err := a.typedCards.RedeemEphemeralSecret(
		ctx,
		auth.TenantID,
		auth.AgentActorID,
		auth.ParticipantTaskID,
		c.Param("secretId"),
	)
	switch {
	case errors.Is(err, typedcard.ErrSecretStorageUnavailable):
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Secret encryption storage is unavailable")
		return
	case errors.Is(err, typedcard.ErrNotFound):
		a.writeAgentAPIError(c, http.StatusNotFound, api.AgentApiErrorCodeNotFound, "The ephemeral secret was not found, has expired, or was already consumed")
		return
	case err != nil:
		if a.logger != nil {
			a.logger.Error("redeem ephemeral secret", "request_id", c.GetString("request_id"), "error_type", fmt.Sprintf("%T", err))
		}
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Secret redemption is temporarily unavailable")
		return
	}
	c.JSON(http.StatusOK, api.AgentSecretRedeemResponse{
		SecretId:   secret.SecretID,
		DecisionId: secret.DecisionID,
		Secret:     secret.Secret,
		ExpiresAt:  secret.ExpiresAt,
	})
}

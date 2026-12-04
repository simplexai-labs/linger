package app

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentauth"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/idempotency"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubagentapi"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

var agentSkillBindingRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

type agentOwnSkillService interface {
	ListAgentOwnSkillBindings(ctx context.Context, authorizer agentauth.Authorizer, token string) (api.AgentOwnSkillBindingList, error)
	UnbindAgentOwnSkillBinding(ctx context.Context, authorizer agentauth.Authorizer, token string, input agentregistry.AgentOwnSkillUnbindInput) (api.AgentUnbindSkillBindingResponse, error)
}

func (a *App) ownSkillService() agentOwnSkillService {
	if a.agentSkills != nil {
		return a.agentSkills
	}
	return a.agents
}

func (a *App) listAgentOwnSkillBindings(c *gin.Context) {
	token, ok := a.agentCommandBearer(c)
	if !ok {
		return
	}
	service := a.ownSkillService()
	if service == nil {
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Agent Skill bindings are temporarily unavailable")
		return
	}
	result, err := service.ListAgentOwnSkillBindings(c.Request.Context(), a.agentAuth, token)
	if errors.Is(err, pgx.ErrNoRows) {
		a.writeAgentAPIError(c, http.StatusNotFound, api.AgentApiErrorCodeNotFound, "Agent was not found")
		return
	}
	if a.writeAgentAuthError(c, "list Agent Skill bindings", err) {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, result)
}

func (a *App) unbindAgentOwnSkillBinding(c *gin.Context) {
	token, ok := a.agentCommandBearer(c)
	if !ok {
		return
	}
	bindingRef := c.Param("bindingRef")
	if !agentSkillBindingRefPattern.MatchString(bindingRef) {
		a.writeAgentAPIError(c, http.StatusBadRequest, api.AgentApiErrorCodeInvalidInput, "Provide a valid Skill binding_id, skill_id, or Skill name")
		return
	}
	params := contractParams[api.UnbindAgentOwnSkillBindingParams](c)
	if params.ExpectedBindingVersion != nil && *params.ExpectedBindingVersion < 1 {
		a.writeAgentAPIError(c, http.StatusBadRequest, api.AgentApiErrorCodeInvalidRequest, "expected_binding_version must be at least 1")
		return
	}
	operationID := ""
	if params.XTeamHubOperationId != nil {
		operationID = *params.XTeamHubOperationId
		if !agentCLIOperationPattern.MatchString(operationID) {
			a.writeAgentAPIError(c, http.StatusBadRequest, api.AgentApiErrorCodeInvalidRequest, "X-TeamHub-Operation-Id is invalid")
			return
		}
	}
	service := a.ownSkillService()
	if service == nil {
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Agent Skill bindings are temporarily unavailable")
		return
	}
	result, err := service.UnbindAgentOwnSkillBinding(c.Request.Context(), a.agentAuth, token, agentregistry.AgentOwnSkillUnbindInput{
		BindingRef:             bindingRef,
		OperationID:            operationID,
		ExpectedBindingVersion: params.ExpectedBindingVersion,
	})
	if a.writeAgentOwnSkillUnbindError(c, err) {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, result)
}

func (a *App) writeAgentOwnSkillUnbindError(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	var immutable *agentregistry.DefaultSkillImmutableError
	switch {
	case errors.As(err, &immutable):
		a.writeAgentAPIErrorWithIssues(
			c, http.StatusForbidden, api.AgentApiErrorCodeOperationForbidden,
			immutable.Error(),
			[]api.AgentApiErrorIssue{{
				Path:    immutable.Name,
				Code:    "default_skill_immutable",
				Message: immutable.Error(),
			}},
		)
	case errors.Is(err, pgx.ErrNoRows):
		a.writeAgentAPIError(c, http.StatusNotFound, api.AgentApiErrorCodeNotFound, "Skill binding was not found for this Agent")
	case errors.Is(err, agentregistry.ErrAgentSkillBindingConflict):
		a.writeAgentAPIError(c, http.StatusConflict, api.AgentApiErrorCodeVersionConflict, "Skill bindings changed since you read them; run teamhub skill list and retry")
	case errors.Is(err, idempotency.ErrConflict):
		a.writeAgentAPIError(c, http.StatusConflict, api.AgentApiErrorCodeIdempotencyConflict, "This Operation ID was already used with a different Skill unbind request")
	case errors.Is(err, agentregistry.ErrSkillDefaultNameConflict), errors.Is(err, agentregistry.ErrAgentSkillEffectiveSetInvalid):
		message, issues := skillSetConflictAgentIssues(err)
		a.writeAgentAPIErrorWithIssues(c, http.StatusConflict, api.AgentApiErrorCodeSkillSetConflict, message, issues)
	default:
		return a.writeAgentAuthError(c, "unbind Agent Skill binding", err)
	}
	return true
}

func skillSetConflictAgentIssues(err error) (string, []api.AgentApiErrorIssue) {
	const fallback = "The resulting Skill set has a name, identity, availability, or capacity conflict"
	var conflict *agentregistry.SkillSetConflictError
	if !errors.As(err, &conflict) {
		return fallback, nil
	}
	message := conflict.Error()
	if message == "" {
		message = fallback
	}
	path := conflict.SkillName
	if path == "" && conflict.ConflictingSkillID != "" {
		path = conflict.ConflictingSkillID
	}
	if path == "" {
		path = "skills"
	}
	code := string(conflict.Kind)
	if code == "" {
		code = "skill_set_conflict"
	}
	return message, []api.AgentApiErrorIssue{{
		Path:    path,
		Code:    code,
		Message: message,
	}}
}

func skillSetConflictPublicDetails(err error) (string, []httpapi.ErrorDetail) {
	const fallback = "The resulting Skill set has a name, identity, availability, or capacity conflict"
	var conflict *agentregistry.SkillSetConflictError
	if !errors.As(err, &conflict) {
		return fallback, nil
	}
	message := conflict.Error()
	if message == "" {
		message = fallback
	}
	field := conflict.SkillName
	if field == "" && len(conflict.ConflictingSkillIDs) > 0 {
		field = strings.Join(conflict.ConflictingSkillIDs, ",")
	}
	if field == "" {
		field = "skills"
	}
	code := string(conflict.Kind)
	if code == "" {
		code = "skill_set_conflict"
	}
	return message, []httpapi.ErrorDetail{{
		Code:   &code,
		Field:  field,
		Reason: message,
	}}
}

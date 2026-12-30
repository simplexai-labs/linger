package app

import (
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/configuration"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func (a *App) configurationMirror(refresh, download bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		tenant := c.Param("tenantId")
		human, ok := a.spaceHuman(c, tenant)
		if !ok {
			return
		}
		if data, err := io.ReadAll(io.LimitReader(c.Request.Body, 1)); err != nil || len(data) != 0 {
			a.configurationResult(c, nil, configuration.ErrInvalid)
			return
		}
		result, err := a.configuration.Mirror(c.Request.Context(), tenant, human, refresh, download)
		if download {
			a.configurationResult(c, result, err)
		} else {
			a.configurationResult(c, result.Mirror, err)
		}
	}
}

func (a *App) configurationImport(apply bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		tenant := c.Param("tenantId")
		human, ok := a.spaceHuman(c, tenant)
		if !ok {
			return
		}
		reader := http.MaxBytesReader(c.Writer, c.Request.Body, 12<<20)
		var bundle, digest, key string
		if apply {
			var req api.ConfigurationApplyRequest
			if decodeStrictJSON(reader, &req, "invalid import") != nil || req.PreviewDigest == "" {
				a.configurationResult(c, nil, configuration.ErrInvalid)
				return
			}
			key = contractParams[api.ApplyConfigurationImportParams](c).IdempotencyKey
			bundle, digest = req.Bundle, req.PreviewDigest
		} else {
			var req api.ConfigurationPreviewRequest
			if decodeStrictJSON(reader, &req, "invalid import") != nil {
				a.configurationResult(c, nil, configuration.ErrInvalid)
				return
			}
			bundle = req.Bundle
		}
		result, err := a.configuration.Import(c.Request.Context(), tenant, human, bundle, digest, key)
		a.configurationResult(c, result, err)
	}
}

func (a *App) enableConfigurationAutomation(c *gin.Context) {
	tenant := c.Param("tenantId")
	human, ok := a.spaceHuman(c, tenant)
	if !ok {
		return
	}
	var req api.ConfigurationEnableRequest
	if decodeJSON(c, &req) != nil {
		a.configurationResult(c, nil, configuration.ErrInvalid)
		return
	}
	result, err := a.configuration.Enable(c.Request.Context(), tenant, human, req)
	a.configurationResult(c, result, err)
}

func (a *App) dismissConfigurationAutomation(c *gin.Context) {
	tenant := c.Param("tenantId")
	human, ok := a.spaceHuman(c, tenant)
	if !ok {
		return
	}
	var req api.ConfigurationDismissRequest
	if decodeJSON(c, &req) != nil {
		a.configurationResult(c, nil, configuration.ErrInvalid)
		return
	}
	result, err := a.configuration.Dismiss(c.Request.Context(), tenant, human, req.PortableId)
	a.configurationResult(c, result, err)
}

func (a *App) configurationResult(c *gin.Context, result any, err error) {
	c.Header("Cache-Control", "no-store")
	var field configuration.SensitiveField
	switch {
	case err == nil:
		c.JSON(http.StatusOK, result)
	case errors.Is(err, configuration.ErrInvalid):
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Check the configuration bundle, format version and checksums.")
	case errors.As(err, &field):
		a.writeErrorWithDetails(c, http.StatusBadRequest, "CONFIGURATION_SENSITIVE", "Remove credentials and local paths from configuration text before transferring it.",
			[]api.ErrorDetail{{Field: string(field), Reason: "Contains a credential or private path."}})
	case errors.Is(err, configuration.ErrForbidden):
		a.writeError(c, http.StatusForbidden, "FORBIDDEN", "Only the installation owner can transfer configuration.")
	case errors.Is(err, configuration.ErrConflict):
		a.writeError(c, http.StatusConflict, "CONFIGURATION_CONFLICT", "Review the current configuration and local bindings before trying again.")
	case errors.Is(err, configuration.ErrReuse):
		a.writeError(c, http.StatusConflict, "IDEMPOTENCY_KEY_REUSED", "This key belongs to another configuration import.")
	default:
		a.internalError(c, "configuration.operation", err)
	}
}

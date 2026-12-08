package app

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

var (
	publicAcpHarnessIDPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	publicAcpHarnessEnvKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

var acpHarnessRefusalCodes = map[string]httpapi.AcpHarnessErrorCode{
	"ACP_HARNESS_FORBIDDEN":      httpapi.AcpHarnessErrorCodeForbidden,
	"ACP_HARNESS_NOT_FOUND":      httpapi.AcpHarnessErrorCodeNotFound,
	"ACP_HARNESS_UNAVAILABLE":    httpapi.AcpHarnessErrorCodeUnavailable,
	"RUNTIME_NOT_ENABLED":        httpapi.AcpHarnessErrorCodeUnavailable,
	"ACP_HARNESS_INVALID_CONFIG": httpapi.AcpHarnessErrorCodeInvalidConfig,
	"ACP_HARNESS_AUTH_FAILED":    httpapi.AcpHarnessErrorCodeAuthFailed,
	"ACP_HARNESS_PROBE_FAILED":   httpapi.AcpHarnessErrorCodeProbeFailed,
	"ACP_HARNESS_TIMEOUT":        httpapi.AcpHarnessErrorCodeUnconfirmed,
	"ACP_HARNESS_EXPIRED":        httpapi.AcpHarnessErrorCodeUnconfirmed,
}

var acpHarnessErrorMessages = map[httpapi.AcpHarnessErrorCode]string{
	httpapi.AcpHarnessErrorCodeLocalComputerOffline: "Local Computer is offline",
	httpapi.AcpHarnessErrorCodeForbidden:            "Only the Computer's owner can configure its ACP harnesses",
	httpapi.AcpHarnessErrorCodeNotFound:             "The requested ACP harness is not registered on this Computer",
	httpapi.AcpHarnessErrorCodeUnavailable:          "This Computer does not support external ACP harness configuration",
	httpapi.AcpHarnessErrorCodeInvalidConfig:        "The Computer rejected this ACP harness configuration",
	httpapi.AcpHarnessErrorCodeAuthFailed:           "The ACP harness rejected the configured credentials",
	httpapi.AcpHarnessErrorCodeProbeFailed:          "The Computer could not probe the ACP harness",
	httpapi.AcpHarnessErrorCodeServiceUnavailable:   "ACP harness management is unavailable",
	httpapi.AcpHarnessErrorCodeUnconfirmed:          "The Computer did not answer in time",
}

var acpHarnessComputerMessageCodes = map[httpapi.AcpHarnessErrorCode]bool{
	httpapi.AcpHarnessErrorCodeInvalidConfig: true,
	httpapi.AcpHarnessErrorCodeAuthFailed:    true,
	httpapi.AcpHarnessErrorCodeProbeFailed:   true,
}

var acpHarnessErrorStatuses = map[httpapi.AcpHarnessErrorCode]int{
	httpapi.AcpHarnessErrorCodeLocalComputerOffline: http.StatusServiceUnavailable,
	httpapi.AcpHarnessErrorCodeForbidden:            http.StatusForbidden,
	httpapi.AcpHarnessErrorCodeNotFound:             http.StatusNotFound,
	httpapi.AcpHarnessErrorCodeUnavailable:          http.StatusConflict,
	httpapi.AcpHarnessErrorCodeInvalidConfig:        http.StatusConflict,
	httpapi.AcpHarnessErrorCodeAuthFailed:           http.StatusBadGateway,
	httpapi.AcpHarnessErrorCodeProbeFailed:          http.StatusBadGateway,
	httpapi.AcpHarnessErrorCodeServiceUnavailable:   http.StatusServiceUnavailable,
	httpapi.AcpHarnessErrorCodeUnconfirmed:          http.StatusGatewayTimeout,
}

func (a *App) configureLocalComputerAcpHarness(c *gin.Context) {
	harnessID := c.Param("harnessId")
	if !publicAcpHarnessIDPattern.MatchString(harnessID) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "ACP harness identifier is invalid")
		return
	}
	var request httpapi.AcpHarnessConfigureRequest
	if err := decodeJSON(c, &request); err != nil || !validAcpHarnessConfigureRequest(request) {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "ACP harness configuration request is invalid")
		return
	}
	computer, ok := a.ownedOnlineAcpHarnessComputer(c)
	if !ok {
		return
	}
	management, ok := a.localComputers.(roomagent.AcpHarnessManagement)
	if !ok {
		a.writeAcpHarnessError(c, httpapi.AcpHarnessErrorCodeServiceUnavailable)
		return
	}
	internalReq, err := reencodeJSON[nodeservicesinternal.AcpHarnessConfigureRequest](request)
	if err != nil {
		a.internalError(c, "encode ACP harness configuration", err)
		return
	}
	updated, err := management.ConfigureLocalComputerAcpHarness(
		c.Request.Context(),
		modelSourceTarget(computer),
		harnessID,
		internalReq,
	)
	if err != nil {
		a.writeAcpHarnessFailure(c, computer.ComputerID, harnessID, err)
		return
	}
	publicHarness, err := reencodeJSON[httpapi.LocalComputerAcpHarness](updated)
	if err != nil {
		a.internalError(c, "project Local Computer ACP harness", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, httpapi.AcpHarnessConfigureView{
		ComputerId:      computer.ComputerID,
		ViewerIsOwner:   true,
		Online:          true,
		AllowUnverified: publicHarness.AllowUnverified,
		Harness:         publicHarness,
	})
}

func validAcpHarnessConfigureRequest(request httpapi.AcpHarnessConfigureRequest) bool {
	if request.Env != nil {
		if len(*request.Env) > 16 {
			return false
		}
		for k, v := range *request.Env {
			if !publicAcpHarnessEnvKeyPattern.MatchString(k) || len(v) > 4096 {
				return false
			}
		}
	}
	if request.ClearEnvKeys != nil {
		if len(*request.ClearEnvKeys) > 16 {
			return false
		}
		for _, k := range *request.ClearEnvKeys {
			if !publicAcpHarnessEnvKeyPattern.MatchString(k) {
				return false
			}
		}
	}
	return true
}

func (a *App) ownedOnlineAcpHarnessComputer(c *gin.Context) (agentruntimestate.LocalComputer, bool) {
	tenantID, computerID := c.Param("tenantId"), c.Param("computerId")
	viewerID, ok := a.spaceHuman(c, tenantID)
	if !ok {
		return agentruntimestate.LocalComputer{}, false
	}
	if a.agentRuntimeState == nil {
		a.writeAcpHarnessError(c, httpapi.AcpHarnessErrorCodeServiceUnavailable)
		return agentruntimestate.LocalComputer{}, false
	}
	computer, err := a.agentRuntimeState.GetLocalComputer(c.Request.Context(), computerID)
	switch {
	case errors.Is(err, agentruntimestate.ErrNotFound), errors.Is(err, agentruntimestate.ErrInvalid),
		err == nil && (computer.Owner.TenantID != tenantID || computer.Status == "removed"):
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
		return agentruntimestate.LocalComputer{}, false
	case err != nil:
		a.internalError(c, "read Local Computer for ACP harness configuration", err)
		return agentruntimestate.LocalComputer{}, false
	case computer.Owner.OwnerActorID != viewerID:
		a.writeAcpHarnessError(c, httpapi.AcpHarnessErrorCodeForbidden)
		return agentruntimestate.LocalComputer{}, false
	case !localComputerOnline(computer.Status, computer.LastSeenAt, time.Now()):
		a.writeAcpHarnessError(c, httpapi.AcpHarnessErrorCodeLocalComputerOffline)
		return agentruntimestate.LocalComputer{}, false
	}
	return computer, true
}

func (a *App) writeAcpHarnessFailure(c *gin.Context, computerID, harnessID string, err error) {
	var refusal *roomagent.AcpHarnessError
	switch {
	case errors.Is(err, roomagent.ErrLocalComputerNotFound):
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
	case errors.Is(err, roomagent.ErrLocalComputerOffline):
		a.writeAcpHarnessError(c, httpapi.AcpHarnessErrorCodeLocalComputerOffline)
	case errors.Is(err, context.DeadlineExceeded):
		a.logger.Warn("acp_harness.timeout", "computer_id", computerID, "harness_id", harnessID)
		a.writeAcpHarnessError(c, httpapi.AcpHarnessErrorCodeUnconfirmed)
	case errors.Is(err, context.Canceled) && c.Request != nil && c.Request.Context().Err() != nil:
		a.logger.Info("acp_harness.canceled", "computer_id", computerID, "harness_id", harnessID)
		a.writeAcpHarnessError(c, httpapi.AcpHarnessErrorCodeUnconfirmed)
	case errors.As(err, &refusal):
		code, known := acpHarnessRefusalCodes[refusal.Code]
		if !known {
			a.logger.Warn("acp_harness.refused", "computer_id", computerID, "harness_id", harnessID, "refusal_code", refusal.Code)
			code = httpapi.AcpHarnessErrorCodeProbeFailed
		}
		message := acpHarnessErrorMessages[code]
		if acpHarnessComputerMessageCodes[code] {
			if safe := safeComputerMessage(refusal.Message); safe != "" {
				message = safe
			}
		}
		status := acpHarnessErrorStatuses[code]
		if status == 0 {
			status = http.StatusConflict
		}
		a.writeError(c, status, string(code), message)
	default:
		a.logger.Error("acp_harness.failed", "computer_id", computerID, "harness_id", harnessID, "error", err)
		a.writeAcpHarnessError(c, httpapi.AcpHarnessErrorCodeServiceUnavailable)
	}
}

func (a *App) writeAcpHarnessError(c *gin.Context, code httpapi.AcpHarnessErrorCode) {
	status := acpHarnessErrorStatuses[code]
	if status == 0 {
		status = http.StatusConflict
	}
	a.writeError(c, status, string(code), acpHarnessErrorMessages[code])
}

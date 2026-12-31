package app

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilegateway"
	privhelperipc "github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
)

const defaultPrivilegedHelperAuditLimit = 100

// privilegedHelperOwnerOwnsComputer verifies that computerID belongs to ownerID
// inside tenantID. Returns (true, nil) when owned, (false, nil) when missing.
func (a *App) privilegedHelperOwnerOwnsComputer(ctx context.Context, tenantID, ownerID, computerID string) (bool, error) {
	if a.agents == nil || computerID == "" {
		return false, nil
	}
	items, err := a.agents.ListOwnedLocalComputers(ctx, tenantID, ownerID)
	if err != nil {
		return false, err
	}
	for _, item := range items {
		if item.ComputerId == computerID {
			return true, nil
		}
	}
	return false, nil
}

func (a *App) privilegedHelperStatus(ctx context.Context, computerID, phoneID string) (privhelperipc.HelperStatus, error) {
	if a == nil || a.privilegedHelper == nil {
		return privhelperipc.NotInstalledStatus(computerID), nil
	}
	status, err := a.privilegedHelper.Status(ctx, computerID, phoneID)
	if err != nil {
		if errors.Is(err, privhelperipc.ErrHelperNotInstalled) {
			return privhelperipc.NotInstalledStatus(computerID), nil
		}
		return privhelperipc.HelperStatus{}, err
	}
	return status, nil
}

func (a *App) privilegedHelperSummary(ctx context.Context, computerID, phoneID string) *httpapi.PrivilegedHelperSummary {
	status, err := a.privilegedHelperStatus(ctx, computerID, phoneID)
	if err != nil {
		return nil
	}
	summary := privilegedHelperSummaryFromIPC(status)
	return &summary
}

func (a *App) privilegedHelperConflictDetails(ctx context.Context, computerID, phoneID string) []httpapi.ErrorDetail {
	status, err := a.privilegedHelperStatus(ctx, computerID, phoneID)
	if err != nil {
		status = privhelperipc.HelperStatus{
			ComputerID: computerID,
			Platform:   privhelperipc.NotInstalledStatus(computerID).Platform,
			Mode:       "none",
			State:      "error",
		}
	}
	installed := status.State != "not_installed"
	details := []httpapi.ErrorDetail{
		{Field: "computer_id", Reason: computerID},
		{Field: "helper_installed", Reason: strconv.FormatBool(installed)},
		{Field: "helper_state", Reason: status.State},
		{Field: "phone_authorized", Reason: strconv.FormatBool(status.CurrentPhoneAuthorized)},
		{Field: "platform", Reason: status.Platform},
		{Field: "mode", Reason: status.Mode},
		{Field: "supports_sas", Reason: strconv.FormatBool(status.Capabilities.SendSAS)},
		{Field: "supports_screen_sharing_bridge", Reason: strconv.FormatBool(status.Capabilities.ScreenSharingBridge)},
	}
	if status.ActionRequired != nil && strings.TrimSpace(*status.ActionRequired) != "" {
		details = append(details, httpapi.ErrorDetail{
			Field:  "action_required",
			Reason: strings.TrimSpace(*status.ActionRequired),
		})
	}
	return details
}

func isPrivilegedBoundaryConflict(code string) bool {
	switch code {
	case "DESKTOP_LOCKED", "SYSTEM_PROMPT_BLOCKED", "ELEVATED_WINDOW_BLOCKED":
		return true
	default:
		return false
	}
}

func (a *App) getLocalComputerPrivilegedHelperStatus(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	tenantID, computerID := c.Param("tenantId"), c.Param("computerId")
	ownerID, ok := a.spaceHuman(c, tenantID)
	if !ok {
		return
	}
	owned, err := a.privilegedHelperOwnerOwnsComputer(c.Request.Context(), tenantID, ownerID, computerID)
	if err != nil {
		a.internalError(c, "verify computer ownership", err)
		return
	}
	if !owned {
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
		return
	}
	phoneID, fromPhone := mobilegateway.PhoneID(c.Request.Context())
	status, err := a.privilegedHelperStatus(c.Request.Context(), computerID, phoneID)
	if err != nil {
		if a.logger != nil {
			a.logger.Warn("privileged_helper.status_unavailable", "computer_id", computerID, "error", err)
		}
		// Never fail closed into an unhandled 500: report degraded error state so clients fall back cleanly.
		fallback := privhelperipc.NotInstalledStatus(computerID)
		fallback.State = "error"
		fallback.ActionRequired = nil
		fallback.DetailCode = "HELPER_UNREACHABLE"
		c.JSON(http.StatusOK, privilegedHelperStatusModel(fallback, fromPhone))
		return
	}
	c.JSON(http.StatusOK, privilegedHelperStatusModel(status, fromPhone))
}

func (a *App) revokeLocalComputerPrivilegedHelperPhone(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	tenantID, computerID := c.Param("tenantId"), c.Param("computerId")
	ownerID, ok := a.spaceHuman(c, tenantID)
	if !ok {
		return
	}
	owned, err := a.privilegedHelperOwnerOwnsComputer(c.Request.Context(), tenantID, ownerID, computerID)
	if err != nil {
		a.internalError(c, "verify computer ownership", err)
		return
	}
	if !owned {
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
		return
	}
	targetPhoneID := ""
	phoneID, fromPhone := mobilegateway.PhoneID(c.Request.Context())
	if fromPhone {
		// Paired phones may only self-revoke their own privileged authorization.
		targetPhoneID = phoneID
	} else {
		params := contractParams[httpapi.RevokeLocalComputerPrivilegedHelperPhoneParams](c)
		if params.PhoneId != nil {
			targetPhoneID = strings.TrimSpace(*params.PhoneId)
		}
	}
	if targetPhoneID == "" {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "phone_id is required")
		return
	}
	if a.privilegedHelper == nil {
		a.writeError(c, http.StatusServiceUnavailable, "PRIVILEGED_HELPER_UNAVAILABLE", "Privileged remote helper is not available")
		return
	}
	status, err := a.privilegedHelper.RevokePhone(c.Request.Context(), computerID, targetPhoneID)
	if err != nil {
		a.writePrivilegedHelperError(c, "revoke privileged phone authorization", err)
		return
	}
	c.JSON(http.StatusOK, privilegedHelperStatusModel(status, fromPhone))
}

func (a *App) setLocalComputerPrivilegedHelperEnabled(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if _, fromPhone := mobilegateway.PhoneSession(c.Request.Context()); fromPhone {
		a.writeError(c, http.StatusForbidden, "DESKTOP_ONLY", "Privileged helper toggle can only be changed on the desktop")
		return
	}
	tenantID, computerID := c.Param("tenantId"), c.Param("computerId")
	ownerID, ok := a.spaceHuman(c, tenantID)
	if !ok {
		return
	}
	var req httpapi.PrivilegedHelperToggleRequest
	if err := decodeJSON(c, &req); err != nil {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Privileged helper toggle request is invalid")
		return
	}
	owned, err := a.privilegedHelperOwnerOwnsComputer(c.Request.Context(), tenantID, ownerID, computerID)
	if err != nil {
		a.internalError(c, "verify computer ownership", err)
		return
	}
	if !owned {
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
		return
	}
	if a.privilegedHelper == nil {
		a.writeError(c, http.StatusServiceUnavailable, "PRIVILEGED_HELPER_UNAVAILABLE", "Privileged remote helper is not available")
		return
	}
	status, err := a.privilegedHelper.SetEnabled(c.Request.Context(), computerID, req.Enabled)
	if err != nil {
		a.writePrivilegedHelperError(c, "set privileged helper enabled", err)
		return
	}
	c.JSON(http.StatusOK, privilegedHelperStatusModel(status, false))
}

func (a *App) getLocalComputerPrivilegedHelperAuditLog(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if _, fromPhone := mobilegateway.PhoneSession(c.Request.Context()); fromPhone {
		a.writeError(c, http.StatusForbidden, "DESKTOP_ONLY", "Privileged helper audit log can only be viewed on the desktop")
		return
	}
	tenantID, computerID := c.Param("tenantId"), c.Param("computerId")
	ownerID, ok := a.spaceHuman(c, tenantID)
	if !ok {
		return
	}
	owned, err := a.privilegedHelperOwnerOwnsComputer(c.Request.Context(), tenantID, ownerID, computerID)
	if err != nil {
		a.internalError(c, "verify computer ownership", err)
		return
	}
	if !owned {
		a.writeError(c, http.StatusNotFound, "LOCAL_COMPUTER_NOT_FOUND", "Local Computer was not found")
		return
	}
	params := contractParams[httpapi.GetLocalComputerPrivilegedHelperAuditLogParams](c)
	limit := defaultPrivilegedHelperAuditLimit
	if params.Limit != nil {
		if *params.Limit < 1 || *params.Limit > 500 {
			a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "limit must be between 1 and 500")
			return
		}
		limit = *params.Limit
	}
	if a.privilegedHelper == nil {
		a.writeError(c, http.StatusServiceUnavailable, "PRIVILEGED_HELPER_UNAVAILABLE", "Privileged remote helper is not available")
		return
	}
	page, err := a.privilegedHelper.AuditLog(c.Request.Context(), limit)
	if err != nil {
		a.writePrivilegedHelperError(c, "read privileged helper audit log", err)
		return
	}
	c.JSON(http.StatusOK, privilegedHelperAuditPageModel(page))
}

func (a *App) closePrivilegedTunnelSession(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	roomID, sessionID := c.Param("roomId"), c.Param("sessionId")
	if roomID == "" || sessionID == "" {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "roomId and sessionId are required")
		return
	}
	if a.collaboration != nil {
		if _, err := a.collaboration.GetRoom(c.Request.Context(), currentPrincipal(c).Session.AccountID, roomID); err != nil {
			if a.notFoundOrError(c, "authorize privileged tunnel teardown", err) {
				return
			}
		}
	}
	if a.privilegedHelper == nil {
		c.Status(http.StatusNoContent)
		return
	}
	if err := a.privilegedHelper.KillSession(c.Request.Context(), sessionID); err != nil && !errors.Is(err, privhelperipc.ErrHelperNotInstalled) {
		a.writePrivilegedHelperError(c, "kill privileged tunnel session", err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (a *App) writePrivilegedHelperError(c *gin.Context, action string, err error) {
	if errors.Is(err, privhelperipc.ErrHelperNotInstalled) {
		a.writeError(c, http.StatusNotFound, "PRIVILEGED_HELPER_NOT_INSTALLED", "Privileged remote helper is not installed on this computer")
		return
	}
	var helperErr *privhelperipc.HelperError
	if errors.As(err, &helperErr) {
		switch helperErr.Code {
		case "NOT_FOUND":
			a.writeError(c, http.StatusNotFound, "NOT_FOUND", helperErr.Message)
		case "INVALID_REQUEST":
			a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", helperErr.Message)
		default:
			a.writeError(c, http.StatusServiceUnavailable, helperErr.Code, helperErr.Message)
		}
		return
	}
	if a.logger != nil {
		a.logger.Warn("privileged_helper.ipc_failed", "action", action, "error", err)
	}
	a.writeError(c, http.StatusServiceUnavailable, "PRIVILEGED_HELPER_UNAVAILABLE", "Privileged remote helper is unavailable")
}

// appPrivilegedTunnelOpener bridges mobilegateway's frameSocket tunnel dispatch
// to TeamHub's room/computer authorization and the local privileged helper IPC.
type appPrivilegedTunnelOpener struct {
	app *App
}

func (o appPrivilegedTunnelOpener) OpenPrivilegedTunnel(ctx context.Context, req mobilegateway.PrivilegedTunnelRequest) (net.Conn, error) {
	a := o.app
	if a == nil || a.privilegedHelper == nil {
		return nil, &mobilegateway.PrivilegedTunnelRejection{
			Status:  http.StatusNotFound,
			Code:    "NOT_AVAILABLE_ON_MOBILE",
			Message: "Privileged remote helper is not enabled on this computer",
		}
	}
	if a.sessions == nil || len(req.Phone.SessionDigest) == 0 {
		return nil, &mobilegateway.PrivilegedTunnelRejection{
			Status:  http.StatusForbidden,
			Code:    "FORBIDDEN",
			Message: "Phone session is invalid",
		}
	}
	session, err := a.sessions.Active(ctx, req.Phone.SessionDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &mobilegateway.PrivilegedTunnelRejection{
			Status:  http.StatusForbidden,
			Code:    "SESSION_EXPIRED",
			Message: "Phone session is no longer active",
		}
	}
	if err != nil {
		return nil, &mobilegateway.PrivilegedTunnelRejection{
			Status:  http.StatusServiceUnavailable,
			Code:    "PRIVILEGED_HELPER_UNAVAILABLE",
			Message: "Unable to verify phone session",
		}
	}
	if a.collaboration != nil {
		if _, err := a.collaboration.GetRoom(ctx, session.AccountID, req.RoomID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, &mobilegateway.PrivilegedTunnelRejection{
					Status:  http.StatusForbidden,
					Code:    "ROOM_FORBIDDEN",
					Message: "This phone does not have access to the requested room",
				}
			}
			return nil, &mobilegateway.PrivilegedTunnelRejection{
				Status:  http.StatusServiceUnavailable,
				Code:    "PRIVILEGED_HELPER_UNAVAILABLE",
				Message: "Unable to verify room membership",
			}
		}
	}
	owned, err := a.privilegedHelperOwnerOwnsComputer(ctx, session.HumanTenantID, session.HumanActorID, req.ComputerID)
	if err != nil {
		return nil, &mobilegateway.PrivilegedTunnelRejection{
			Status:  http.StatusServiceUnavailable,
			Code:    "PRIVILEGED_HELPER_UNAVAILABLE",
			Message: "Unable to verify computer ownership",
		}
	}
	if !owned {
		return nil, &mobilegateway.PrivilegedTunnelRejection{
			Status:  http.StatusForbidden,
			Code:    "COMPUTER_FORBIDDEN",
			Message: "This computer does not belong to the paired phone owner",
		}
	}
	conn, err := a.privilegedHelper.OpenTunnel(ctx, privhelperipc.TunnelOpenRequest{
		ComputerID: req.ComputerID,
		RoomID:     req.RoomID,
		TakeoverID: req.TakeoverID,
		Trigger:    req.Trigger,
	})
	if err != nil {
		if errors.Is(err, privhelperipc.ErrHelperNotInstalled) {
			return nil, &mobilegateway.PrivilegedTunnelRejection{
				Status:  http.StatusNotFound,
				Code:    "PRIVILEGED_HELPER_NOT_INSTALLED",
				Message: "Privileged remote helper is not installed on this computer",
			}
		}
		var helperErr *privhelperipc.HelperError
		if errors.As(err, &helperErr) {
			status := http.StatusConflict
			if helperErr.Code == "UNAUTHORIZED_CALLER" {
				status = http.StatusForbidden
			}
			return nil, &mobilegateway.PrivilegedTunnelRejection{
				Status:  status,
				Code:    helperErr.Code,
				Message: helperErr.Message,
			}
		}
		return nil, &mobilegateway.PrivilegedTunnelRejection{
			Status:  http.StatusServiceUnavailable,
			Code:    "PRIVILEGED_HELPER_UNAVAILABLE",
			Message: "Privileged remote helper is unavailable",
		}
	}
	return conn, nil
}

func privilegedHelperStatusModel(s privhelperipc.HelperStatus, fromPhone bool) httpapi.PrivilegedHelperStatus {
	out := httpapi.PrivilegedHelperStatus{
		ComputerId:             s.ComputerID,
		Platform:               httpapi.PrivilegedHelperPlatform(s.Platform),
		Mode:                   httpapi.PrivilegedHelperMode(s.Mode),
		State:                  httpapi.PrivilegedHelperState(s.State),
		VerifierMode:           httpapi.PrivilegedHelperVerifierMode(s.VerifierMode),
		HelperVersion:          s.HelperVersion,
		ProtocolVersion:        s.ProtocolVersion,
		ProtocolCompatible:     s.ProtocolCompatible,
		EnabledByUser:          s.EnabledByUser,
		AuthorizedPhoneCount:   s.AuthorizedPhoneCount,
		CurrentPhoneAuthorized: s.CurrentPhoneAuthorized,
		Capabilities: httpapi.PrivilegedHelperCapabilities{
			ElevatedWindows:     s.Capabilities.ElevatedWindows,
			UacSecureDesktop:    s.Capabilities.UACSecureDesktop,
			LockScreen:          s.Capabilities.LockScreen,
			SendSas:             s.Capabilities.SendSAS,
			SecurityAgent:       s.Capabilities.SecurityAgent,
			ScreenSharingBridge: s.Capabilities.ScreenSharingBridge,
		},
		ActiveSession: httpapi.PrivilegedHelperActiveSession{
			Active:    s.ActiveSession.Active,
			StartedAt: s.ActiveSession.StartedAt,
			ExpiresAt: s.ActiveSession.ExpiresAt,
		},
	}
	if s.HelperStaticPubkeyB64 != "" {
		v := s.HelperStaticPubkeyB64
		out.HelperStaticPubkeyB64 = &v
	}
	if s.HelperPubkeyFingerprint != "" {
		v := s.HelperPubkeyFingerprint
		out.HelperPubkeyFingerprint = &v
	}
	if s.DetailCode != "" {
		v := s.DetailCode
		out.DetailCode = &v
	}
	if s.ActionRequired != nil && *s.ActionRequired != "" {
		a := httpapi.PrivilegedHelperActionRequired(*s.ActionRequired)
		out.ActionRequired = &a
	}
	if s.ActiveSession.SessionID != "" {
		v := s.ActiveSession.SessionID
		out.ActiveSession.SessionId = &v
	}
	if s.ActiveSession.PhoneID != "" {
		v := s.ActiveSession.PhoneID
		out.ActiveSession.PhoneId = &v
	}
	if s.ActiveSession.PhoneName != "" {
		v := s.ActiveSession.PhoneName
		out.ActiveSession.PhoneName = &v
	}
	if s.ActiveSession.DesktopContext != "" {
		v := httpapi.PrivilegedDesktopContext(s.ActiveSession.DesktopContext)
		out.ActiveSession.DesktopContext = &v
	}
	if !fromPhone && len(s.AuthorizedPhones) > 0 {
		phones := make([]httpapi.PrivilegedHelperAuthorizedPhone, 0, len(s.AuthorizedPhones))
		for _, p := range s.AuthorizedPhones {
			phones = append(phones, httpapi.PrivilegedHelperAuthorizedPhone{
				PhoneId:           p.PhoneID,
				PhoneName:         p.PhoneName,
				PubkeyFingerprint: p.PubkeyFingerprint,
				AuthorizedAt:      p.AuthorizedAt,
			})
		}
		out.AuthorizedPhones = &phones
	}
	return out
}

func privilegedHelperSummaryFromIPC(s privhelperipc.HelperStatus) httpapi.PrivilegedHelperSummary {
	out := httpapi.PrivilegedHelperSummary{
		HelperInstalled:             s.State != "not_installed",
		HelperState:                 httpapi.PrivilegedHelperState(s.State),
		PhoneAuthorized:             s.CurrentPhoneAuthorized,
		Platform:                    httpapi.PrivilegedHelperPlatform(s.Platform),
		Mode:                        httpapi.PrivilegedHelperMode(s.Mode),
		SupportsSas:                 s.Capabilities.SendSAS,
		SupportsScreenSharingBridge: s.Capabilities.ScreenSharingBridge,
	}
	if s.HelperStaticPubkeyB64 != "" {
		v := s.HelperStaticPubkeyB64
		out.HelperStaticPubkeyB64 = &v
	}
	if s.ActionRequired != nil && *s.ActionRequired != "" {
		a := httpapi.PrivilegedHelperActionRequired(*s.ActionRequired)
		out.ActionRequired = &a
	}
	return out
}

func privilegedHelperAuditPageModel(page privhelperipc.AuditPage) httpapi.PrivilegedHelperAuditPage {
	items := make([]httpapi.PrivilegedHelperAuditEntry, 0, len(page.Items))
	for _, entry := range page.Items {
		item := httpapi.PrivilegedHelperAuditEntry{
			Seq:       entry.Seq,
			Timestamp: entry.Timestamp,
			Event:     entry.Event,
			PrevHash:  entry.PrevHash,
			EntryHash: entry.EntryHash,
			CallerPid: entry.CallerPID,
		}
		if entry.PhoneID != "" {
			v := entry.PhoneID
			item.PhoneId = &v
		}
		if entry.PhoneName != "" {
			v := entry.PhoneName
			item.PhoneName = &v
		}
		if entry.SessionID != "" {
			v := entry.SessionID
			item.SessionId = &v
		}
		if entry.DesktopContext != "" {
			v := httpapi.PrivilegedDesktopContext(entry.DesktopContext)
			item.DesktopContext = &v
		}
		if entry.Reason != "" {
			v := entry.Reason
			item.Reason = &v
		}
		if entry.CallerPath != "" {
			v := entry.CallerPath
			item.CallerPath = &v
		}
		items = append(items, item)
	}
	return httpapi.PrivilegedHelperAuditPage{
		Items:      items,
		ChainValid: page.ChainValid,
	}
}

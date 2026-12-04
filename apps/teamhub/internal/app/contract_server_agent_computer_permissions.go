package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentauth"
	idgen "github.com/simplexai-labs/linger/apps/teamhub/internal/ids"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomagent"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubagentapi"
)

// getAgentComputerPermissions reads the macOS permissions of the Agent's
// Local Computer. The Computer and its owner come from the Agent's current
// placement, never from the request.
func (a *App) getAgentComputerPermissions(c *gin.Context) {
	auth, computerID, ownerID, ok := a.agentComputerPermissionPlacement(c, "read_computer_permissions")
	if !ok {
		return
	}
	status, ok := a.readAgentComputerPermissions(c, auth.TenantID, ownerID, computerID)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"computer_id":         computerID,
		"permissions":         status,
		"subject_diagnostics": computerPermissionSubjectDiagnostics(status),
	})
}

func computerPermissionSubjectDiagnostics(status roomagent.LocalComputerPermissionStatus) []api.ComputerPermissionSubjectDiagnostic {
	diagnostics := make([]api.ComputerPermissionSubjectDiagnostic, 0, len(status.Subjects))
	if status.Platform != "darwin" || len(status.Subjects) == 0 {
		return diagnostics
	}
	embedded := status.Host == "desktop" && len(status.Subjects) == 1 && status.Subjects[0].Subject == typedcard.ComputerPermissionSubjectLinger
	for _, subject := range status.Subjects {
		missing := make([]api.ComputerPermissionId, 0, len(subject.Permissions))
		denied := make([]string, 0, len(subject.Permissions))
		notDetermined := make([]string, 0, len(subject.Permissions))
		relaunchRequired := false
		for _, entry := range subject.Permissions {
			if entry.RelaunchRequired {
				relaunchRequired = true
			}
			if entry.State == "granted" {
				continue
			}
			if entry.ID == typedcard.ComputerPermissionScreenRecording || entry.ID == typedcard.ComputerPermissionAccessibility {
				missing = append(missing, api.ComputerPermissionId(entry.ID))
			}
			switch entry.State {
			case "denied":
				denied = append(denied, entry.ID)
			case "not_determined":
				notDetermined = append(notDetermined, entry.ID)
			}
		}
		switch subject.Subject {
		case typedcard.ComputerPermissionSubjectLinger:
			requiredFor := []api.ComputerPermissionSubjectDiagnosticRequiredFor{api.ComputerPermissionUseHostShellActions}
			scopeText := "host shell actions such as screencapture and osascript"
			if embedded {
				requiredFor = append(requiredFor, api.ComputerPermissionUseDesktopAutomation)
				scopeText = "host shell actions (such as screencapture and osascript) and embedded desktop automation (ui.window and ui.computer in ui_exec)"
			}
			diag := api.ComputerPermissionSubjectDiagnostic{
				Subject:            api.ComputerPermissionSubjectLinger,
				AppName:            "Linger.app",
				BundleRole:         api.ComputerPermissionBundleRoleDesktopHost,
				RequiredFor:        requiredFor,
				RequestForFlag:     api.ComputerPermissionRequestForShell,
				MissingPermissions: missing,
				RelaunchRequired:   relaunchRequired,
				Guidance:           computerPermissionGuidance("Linger.app", scopeText, false, missing, denied, notDetermined, relaunchRequired),
			}
			if len(missing) > 0 {
				cmd := "teamhub computer permissions request --for shell --permissions " + joinPermissionIDs(missing)
				diag.RemediationCommand = &cmd
			}
			diagnostics = append(diagnostics, diag)
		case typedcard.ComputerPermissionSubjectComputerUse:
			diag := api.ComputerPermissionSubjectDiagnostic{
				Subject:            api.ComputerPermissionSubjectComputerUse,
				AppName:            "CuaDriver.app",
				BundleRole:         api.ComputerPermissionBundleRoleComputerUseHelper,
				RequiredFor:        []api.ComputerPermissionSubjectDiagnosticRequiredFor{api.ComputerPermissionUseDesktopAutomation},
				RequestForFlag:     api.ComputerPermissionRequestForComputerUse,
				MissingPermissions: missing,
				RelaunchRequired:   relaunchRequired,
				Guidance:           computerPermissionGuidance("CuaDriver.app", "desktop automation (ui.window and ui.computer in ui_exec)", true, missing, denied, notDetermined, relaunchRequired),
			}
			if len(missing) > 0 {
				cmd := "teamhub computer permissions request --for computer-use --permissions " + joinPermissionIDs(missing)
				diag.RemediationCommand = &cmd
			}
			diagnostics = append(diagnostics, diag)
		}
	}
	return diagnostics
}

func joinPermissionIDs(ids []api.ComputerPermissionId) string {
	parts := make([]string, len(ids))
	for index, id := range ids {
		parts[index] = string(id)
	}
	return strings.Join(parts, ",")
}

func computerPermissionGuidance(appName, scopeText string, helperBundle bool, missing []api.ComputerPermissionId, denied, notDetermined []string, relaunchRequired bool) string {
	identity := appName
	if helperBundle {
		identity = appName + " (helper bundle, separate macOS privacy entry from Linger.app)"
	}
	if len(missing) == 0 {
		return identity + " has all required macOS permissions granted for " + scopeText + "."
	}
	var notes []string
	if len(denied) > 0 {
		notes = append(notes, strings.Join(denied, ", ")+" denied in macOS System Settings -> Privacy & Security")
	}
	if len(notDetermined) > 0 {
		notes = append(notes, strings.Join(notDetermined, ", ")+" not yet requested")
	}
	if relaunchRequired {
		notes = append(notes, "relaunch "+appName+" after granting Screen Recording")
	}
	detail := ""
	if len(notes) > 0 {
		detail = " (" + strings.Join(notes, "; ") + ")"
	}
	return "Grant " + joinPermissionIDs(missing) + " to " + identity + detail + " for " + scopeText + ". Managed browser tools (ui.page and ui.browser) do not require these grants."
}

// requestAgentComputerPermissions posts a computer_permission card that asks
// the owner of the Agent's Local Computer to grant macOS permissions on that
// Mac. Nothing is granted remotely; the card settles once the Computer reports
// every permission granted.
func (a *App) requestAgentComputerPermissions(c *gin.Context) {
	auth, computerID, ownerID, ok := a.agentComputerPermissionPlacement(c, "request_computer_permission")
	if !ok {
		return
	}
	var request api.RequestAgentComputerPermissionsJSONRequestBody
	if !a.decodeAgentRequest(c, &request) {
		return
	}
	decision, ok := computerPermissionDecision(computerID, request)
	if !ok {
		a.writeAgentAPIError(c, http.StatusBadRequest, api.AgentApiErrorCodeInvalidRequest, "Ask for screen_recording or accessibility of linger or computer_use, each once, with a reason of at most 200 characters")
		return
	}
	ctx := c.Request.Context()
	status, ok := a.readAgentComputerPermissions(c, auth.TenantID, ownerID, computerID)
	if !ok {
		return
	}
	if decision.Subject == typedcard.ComputerPermissionSubjectComputerUse && status.Platform == "darwin" && status.Host == "desktop" &&
		len(status.Subjects) == 1 && status.Subjects[0].Subject == typedcard.ComputerPermissionSubjectLinger {
		decision.Subject = typedcard.ComputerPermissionSubjectLinger
	}
	if status.Granted(decision.Subject, decision.Permissions) {
		c.JSON(http.StatusOK, gin.H{"status": "ready", "subject": decision.Subject, "computer_id": computerID, "permissions": status})
		return
	}
	roomID, err := a.humanConfirmationRoom(ctx, auth, ownerID)
	if err != nil || roomID == "" {
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "The Computer owner has no chat with this Agent to show the permission card")
		return
	}
	// The card's result wakes the Agent where the card is. In a Room the owner
	// is not in, that would be another chat, so this chat would never resume.
	if auth.ParticipantTaskID == "" && auth.RoomID != "" && roomID != auth.RoomID {
		a.writeAgentAPIError(c, http.StatusConflict, api.AgentApiErrorCodeOperationForbidden, "The owner of this Computer is not in this chat, so they cannot grant its permissions here; tell the user the task needs the Computer owner")
		return
	}
	digest := sha256.Sum256([]byte(roomID + "\x00" + auth.AgentActorID + "\x00" + computerID + "\x00" + decision.Subject + "\x00" + strings.Join(decision.Permissions, ",")))
	// A fresh key allows a new card after a decline; the service reuses a
	// pending card under the Room membership lock.
	result, err := a.typedCards.CreateDecision(ctx, roomID, auth.AgentID, "computer-permission-"+idgen.New("request"), digest[:], typedcard.DecisionCommand{
		Principal: auth.Principal, DeciderActorID: ownerID, AlterEgoTaskID: auth.ParticipantTaskID, ComputerPermission: &decision,
	})
	switch {
	case errors.Is(err, typedcard.ErrAssigneeNotMember), errors.Is(err, typedcard.ErrForbidden), errors.Is(err, typedcard.ErrNotFound), errors.Is(err, typedcard.ErrInvalid):
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "Permission cards are unavailable in this chat")
		return
	case err != nil:
		a.logger.Error("create computer permission card", "error", err)
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Computer permissions are temporarily unavailable")
		return
	}
	// The owner may have granted while the card was posted. Settle it now.
	if after, err := a.localComputers.LocalComputerPermissions(ctx, roomagent.LocalComputerPermissionCommand{
		Action: roomagent.LocalComputerPermissionStatusAction, TenantID: auth.TenantID, OwnerActorID: ownerID, ComputerID: computerID,
	}); err == nil {
		status = after
		a.settleComputerPermissionCards(ctx, auth.TenantID, ownerID, computerID, after)
	}
	c.JSON(http.StatusOK, gin.H{
		"status": "permission_requested", "subject": decision.Subject, "computer_id": computerID, "permissions": status,
		"room_id": roomID, "message_id": result.MessageID, "interaction_id": result.DecisionID,
	})
}

func (a *App) agentComputerPermissionPlacement(c *gin.Context, action string) (auth agentauth.Authorization, computerID, ownerID string, ok bool) {
	token, ok := a.agentCommandBearer(c)
	if !ok {
		return auth, "", "", false
	}
	ctx := c.Request.Context()
	auth, err := a.agentAuth.Authorize(ctx, token, action)
	if a.writeAgentAuthError(c, strings.ReplaceAll(action, "_", " "), err) {
		return auth, "", "", false
	}
	if auth.Principal == nil {
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "Computer permissions require an Agent identity")
		return auth, "", "", false
	}
	computerID, ownerID, err = a.agents.LocalComputerPlacement(ctx, auth.TenantID, auth.AgentActorID)
	if errors.Is(err, pgx.ErrNoRows) {
		a.writeAgentAPIError(c, http.StatusConflict, api.AgentApiErrorCodeOperationForbidden, "This Agent does not run on a Local Computer, so it has no macOS permissions to ask for")
		return auth, "", "", false
	}
	if err != nil || a.localComputers == nil || a.typedCards == nil {
		if err != nil {
			a.logger.Error("read computer permission placement", "error", err)
		}
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Computer permissions are temporarily unavailable")
		return auth, "", "", false
	}
	return auth, computerID, ownerID, true
}

// readAgentComputerPermissions reads the Computer's permissions and settles
// the owner's cards that they already satisfy.
func (a *App) readAgentComputerPermissions(c *gin.Context, tenantID, ownerID, computerID string) (roomagent.LocalComputerPermissionStatus, bool) {
	ctx := c.Request.Context()
	status, err := a.localComputers.LocalComputerPermissions(ctx, roomagent.LocalComputerPermissionCommand{
		Action: roomagent.LocalComputerPermissionStatusAction, TenantID: tenantID, OwnerActorID: ownerID, ComputerID: computerID,
	})
	switch {
	case errors.Is(err, roomagent.ErrLocalComputerPermissionsUnsupported):
		a.writeAgentAPIError(c, http.StatusConflict, api.AgentApiErrorCodeOperationForbidden, "This Computer must be upgraded before it can report macOS permissions")
		return status, false
	case errors.Is(err, roomagent.ErrLocalComputerOffline), errors.Is(err, roomagent.ErrLocalComputerNotFound):
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "The Local Computer is offline")
		return status, false
	case err != nil:
		a.logger.Error("read computer permissions", "error", err)
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Computer permissions are temporarily unavailable")
		return status, false
	}
	a.settleComputerPermissionCards(ctx, tenantID, ownerID, computerID, status)
	return status, true
}

// computerPermissionDecision validates the request before any card exists, so
// the Agent gets a precise error instead of a refused card.
func computerPermissionDecision(computerID string, request api.RequestAgentComputerPermissionsJSONRequestBody) (typedcard.ComputerPermissionDecision, bool) {
	decision := typedcard.ComputerPermissionDecision{ComputerID: computerID, Subject: string(request.Subject)}
	if decision.Subject != typedcard.ComputerPermissionSubjectLinger && decision.Subject != typedcard.ComputerPermissionSubjectComputerUse ||
		len(request.Permissions) == 0 || len(request.Permissions) > 2 {
		return decision, false
	}
	for _, permission := range request.Permissions {
		value := string(permission)
		if value != typedcard.ComputerPermissionScreenRecording && value != typedcard.ComputerPermissionAccessibility || slices.Contains(decision.Permissions, value) {
			return decision, false
		}
		decision.Permissions = append(decision.Permissions, value)
	}
	if request.Reason != nil {
		decision.Reason = strings.TrimSpace(*request.Reason)
		if decision.Reason == "" || utf8.RuneCountInString(decision.Reason) > 200 {
			return decision, false
		}
	}
	return decision, true
}

// settleComputerPermissionCards answers the owner's waiting permission cards
// that the Computer's current state satisfies. A failure leaves the cards for
// the next read; it never fails the read itself.
func (a *App) settleComputerPermissionCards(ctx context.Context, tenantID, ownerID, computerID string, status roomagent.LocalComputerPermissionStatus) {
	if a.typedCards == nil {
		return
	}
	if err := a.typedCards.SettleComputerPermissions(ctx, tenantID, ownerID, computerID, status.Granted); err != nil {
		a.logger.Error("settle computer permission cards", "error", err)
	}
}

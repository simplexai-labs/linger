package roomagent

import (
	"context"
	"fmt"
	"net/http"
	"regexp"

	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
)

var acpHarnessIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// AcpHarnessError is a structured refusal reported by the Computer or Agent
// Service for an owner-scoped ACP harness configuration command.
type AcpHarnessError struct {
	Code    string
	Message string
}

func (e *AcpHarnessError) Error() string { return "ACP harness refused: " + e.Code }

// AcpHarnessManagement configures and probes a locally trusted ACP 1.0 CLI
// harness on the owner's connected Computer. Secret values stay inside the
// transient request body and are never logged or persisted in TeamHub.
type AcpHarnessManagement interface {
	ConfigureLocalComputerAcpHarness(
		ctx context.Context,
		target ModelSourceTarget,
		harnessID string,
		request nodeservicesinternal.AcpHarnessConfigureRequest,
	) (nodeservicesinternal.LocalComputerAcpHarness, error)
}

// ConfigureLocalComputerAcpHarness forwards an owner-scoped ACP harness
// configuration update to the Computer through Agent Management and returns its
// redacted diagnostic view.
func (g *HTTPGateway) ConfigureLocalComputerAcpHarness(
	ctx context.Context,
	target ModelSourceTarget,
	harnessID string,
	request nodeservicesinternal.AcpHarnessConfigureRequest,
) (nodeservicesinternal.LocalComputerAcpHarness, error) {
	if !validModelSourceTarget(target) || !acpHarnessIDPattern.MatchString(harnessID) {
		return nodeservicesinternal.LocalComputerAcpHarness{}, ErrLocalComputerNotFound
	}
	timeout := localModelSourceProbeTimeout
	if harnessID == "workbuddy" {
		timeout = localModelSourceRequestTimeout
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	response, err := g.modelSourceClient.ConfigureLocalComputerAcpHarnessWithResponse(
		probeCtx,
		target.TenantID,
		target.OwnerActorID,
		target.ComputerID,
		harnessID,
		request,
	)
	if err != nil {
		return nodeservicesinternal.LocalComputerAcpHarness{}, fmt.Errorf("ACP harness configure: %w", err)
	}
	if response.StatusCode() == http.StatusOK && response.JSON200 != nil {
		return *response.JSON200, nil
	}
	return nodeservicesinternal.LocalComputerAcpHarness{}, acpHarnessGatewayError(
		response.StatusCode(),
		firstError(response.JSON400, response.JSON404, response.JSON409, response.JSON502, response.JSON503),
	)
}

func acpHarnessGatewayError(status int, body *nodeservicesinternal.ErrorResponse) error {
	switch {
	case status == http.StatusNotFound && (body == nil || body.Error.Code == "" || body.Error.Code == "LOCAL_COMPUTER_NOT_FOUND"):
		return ErrLocalComputerNotFound
	case body != nil && body.Error.Code == "LOCAL_COMPUTER_OFFLINE":
		return ErrLocalComputerOffline
	case body != nil && body.Error.Code != "":
		return &AcpHarnessError{Code: body.Error.Code, Message: body.Error.Message}
	}
	return fmt.Errorf("AgentManagement returned status %d for an ACP harness command", status)
}

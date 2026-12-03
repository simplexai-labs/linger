package provider

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

// probeDSH verifies DSH's protocol handshake and reads the model catalog from
// the same process so discovery does not start it a second time.
func probeDSH(ctx context.Context, executable string, environment map[string]string, timeout time.Duration, options probeOptions) runtimeProbeOutcome {
	ctx, cancel := context.WithTimeout(ctx, boundedAuthTimeout(timeout))
	defer cancel()
	probe, err := native.ProbeDSH(ctx, native.DSHInvocation(executable, environment), options.tempBase)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return runtimeProbeOutcome{Status: "error", Code: "RUNTIME_DIAGNOSTIC_FAILED", Message: "DSH Runtime probe timed out"}
		}
		slog.Warn("runner.runtime_auth.probe_failed", "runtime_type", "dsh", "error", redact.Text(err.Error()))
		return runtimeProbeOutcome{Status: "error", Code: "RUNTIME_DIAGNOSTIC_FAILED", Message: "DSH Runtime probe failed"}
	}
	return dshProbeOutcome(probe, options.skipModelCatalog)
}

func dshProbeOutcome(probe native.DSHProbe, skipModelCatalog bool) runtimeProbeOutcome {
	outcome := runtimeProbeOutcome{Status: "ready", catalog: &probe.Models, protocolVerified: true}
	if probe.AuthenticationRequired {
		outcome.Status = "authentication_required"
		outcome.Code = "RUNTIME_AUTHENTICATION_REQUIRED"
		outcome.Message = "Sign in to DSH before using this Runtime"
		return outcome
	}
	if !skipModelCatalog && len(probe.Models.Models) == 0 {
		outcome.Status = "error"
		outcome.Code = "RUNTIME_DIAGNOSTIC_FAILED"
		outcome.Message = "DSH returned no selectable models"
	}
	return outcome
}

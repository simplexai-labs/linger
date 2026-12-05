package provider

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

// probeZCode verifies the V4 NDJSON handshake and reads the model catalog from
// the same private app-server process.
func probeZCode(ctx context.Context, executable string, environment map[string]string, timeout time.Duration, options probeOptions) runtimeProbeOutcome {
	ctx, cancel := context.WithTimeout(ctx, boundedAuthTimeout(timeout))
	defer cancel()
	probe, err := native.ProbeZCode(ctx, native.ZCodeInvocation(executable, environment), options.tempBase)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return runtimeProbeOutcome{Status: "error", Code: "RUNTIME_DIAGNOSTIC_FAILED", Message: "ZCode Runtime probe timed out"}
		}
		slog.Warn("runner.runtime_auth.probe_failed", "runtime_type", "zcode", "error", redact.Text(err.Error()))
		return runtimeProbeOutcome{Status: "error", Code: "RUNTIME_DIAGNOSTIC_FAILED", Message: "ZCode Runtime probe failed"}
	}
	return zcodeProbeOutcome(probe, options.skipModelCatalog)
}

func zcodeProbeOutcome(probe native.ZCodeProbe, skipModelCatalog bool) runtimeProbeOutcome {
	outcome := runtimeProbeOutcome{Status: "ready", catalog: &probe.Models, protocolVerified: true}
	if probe.AuthenticationRequired {
		outcome.Status = "authentication_required"
		outcome.Code = "RUNTIME_AUTHENTICATION_REQUIRED"
		outcome.Message = "Sign in to ZCode before using this Runtime"
		return outcome
	}
	if !skipModelCatalog && len(probe.Models.Models) == 0 {
		outcome.Status = "error"
		outcome.Code = "RUNTIME_DIAGNOSTIC_FAILED"
		outcome.Message = "ZCode returned no selectable models"
	}
	return outcome
}

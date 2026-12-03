package provider

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

// probeStepcode verifies the SDK v1 handshake and reads the model catalog from
// the same private process so discovery does not start it a second time.
func probeStepcode(ctx context.Context, executable string, environment map[string]string, timeout time.Duration, options probeOptions) runtimeProbeOutcome {
	ctx, cancel := context.WithTimeout(ctx, boundedAuthTimeout(timeout))
	defer cancel()
	bundlePath := native.StepcodeBundlePath(executable)
	probe, err := native.ProbeStepcode(ctx, native.StepcodeInvocationWithBundle(executable, bundlePath, environment), options.tempBase)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return runtimeProbeOutcome{Status: "error", Code: "RUNTIME_DIAGNOSTIC_FAILED", Message: "Stepcode Runtime probe timed out"}
		}
		slog.Warn("runner.runtime_auth.probe_failed", "runtime_type", "stepcode", "error", redact.Text(err.Error()))
		return runtimeProbeOutcome{Status: "error", Code: "RUNTIME_DIAGNOSTIC_FAILED", Message: "Stepcode Runtime probe failed"}
	}
	return stepcodeProbeOutcome(probe, options.skipModelCatalog)
}

func stepcodeProbeOutcome(probe native.StepcodeProbe, skipModelCatalog bool) runtimeProbeOutcome {
	outcome := runtimeProbeOutcome{Status: "ready", catalog: &probe.Models, protocolVerified: true}
	if probe.AuthenticationRequired {
		outcome.Status = "authentication_required"
		outcome.Code = "RUNTIME_AUTHENTICATION_REQUIRED"
		outcome.Message = "Sign in to Stepcode before using this Runtime"
		return outcome
	}
	if !skipModelCatalog && len(probe.Models.Models) == 0 {
		outcome.Status = "error"
		outcome.Code = "RUNTIME_DIAGNOSTIC_FAILED"
		outcome.Message = "Stepcode returned no selectable models"
	}
	return outcome
}

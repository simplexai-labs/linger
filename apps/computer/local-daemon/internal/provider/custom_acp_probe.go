package provider

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/harnessdescriptor"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

// diagnoseCustomACPCandidate probes one Computer-local custom ACP harness
// executable via a bounded ACP initialize handshake without passing any
// built-in runtime flags (such as Antigravity's --gemini-dir or --log-file).
func diagnoseCustomACPCandidate(
	ctx context.Context,
	desc harnessdescriptor.Descriptor,
	candidate executableCandidate,
	options DiscoveryOptions,
	budget time.Duration,
) (RuntimeDiagnostic, bool) {
	observation := RuntimeDiagnostic{
		Type:           desc.ID,
		Protocol:       desc.Protocol,
		CheckedAt:      time.Now().UTC(),
		Models:         []RuntimeModel{},
		EntryPath:      candidate.entry,
		ExecutablePath: candidate.canonical,
		ExecutionPath:  options.Environment["PATH"],
	}
	observation.executable, _ = os.Stat(candidate.canonical)

	probeCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	probe, err := native.ProbeCustomACP(probeCtx, desc, candidate.canonical, options.Environment)
	if err != nil {
		slog.Warn("runner.runtime_probe.custom_acp_failed",
			"runtime_type", desc.ID,
			"error", redact.Text(err.Error()),
		)
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			observation.Status = "error"
			observation.Error = &DiagnosticError{
				Code:    "RUNTIME_DIAGNOSTIC_FAILED",
				Message: "Custom ACP protocol handshake could not be completed within its deadline",
			}
			return observation, false
		}
		observation.Status = "incompatible"
		observation.Error = &DiagnosticError{
			Code:    "RUNTIME_INCOMPATIBLE",
			Message: "Custom ACP protocol handshake failed",
		}
		return observation, true
	}

	observation.Status = "ready"
	observation.Version = probe.AgentVersion
	if !options.SkipModelCatalog && len(desc.Quirks.Models) > 0 {
		observation.Models = customDescriptorModels(desc)
	}
	return observation, false
}

func customDescriptorModels(desc harnessdescriptor.Descriptor) []RuntimeModel {
	options := make([]native.ModelOption, 0, len(desc.Quirks.Models))
	for _, entry := range desc.Quirks.Models {
		var effort *native.EffortSupport
		if len(entry.Efforts) > 0 {
			opts := make([]native.EffortOption, 0, len(entry.Efforts))
			for _, value := range entry.Efforts {
				opts = append(opts, native.EffortOption{Value: value, Label: value})
			}
			effort = &native.EffortSupport{Options: opts, Default: entry.DefaultEffort}
		}
		options = append(options, native.ModelOption{
			ID:            entry.ID,
			Label:         entry.Label,
			Provider:      desc.ID,
			Default:       entry.Default,
			ContextWindow: entry.ContextWindow,
			Effort:        effort,
		})
	}
	models := normalizeRuntimeModels(options)
	link := linkSubscription
	if desc.EffectiveAuth() == harnessdescriptor.AuthAPIKey {
		link = linkAPI
	}
	for i := range models {
		models[i].Link = link
	}
	return models
}

package daemon

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

const (
	uiAdvisorInvokeTimeout  = 20 * time.Second
	uiAdvisorMaxOutputChars = 1200
)

func isKVSafeLocalUIAdvisorBinding(binding localmodels.PiModelBinding) bool {
	return binding.RoomWarmup || binding.Concurrency >= 2
}

func extractUIAdvisorInvokeText(res provider.ModelInvokeResult) (string, error) {
	text := strings.TrimSpace(res.Text)
	if (res.Outcome == provider.ModelInvokeCompleted || res.Outcome == provider.ModelInvokeOutputLimited) && text != "" {
		return text, nil
	}
	if res.Reason != "" {
		return "", errors.New(res.Reason)
	}
	return "", errors.New("UI advisor call did not complete")
}

// invokeUIAdvisor executes one bounded, stateless out-of-band high-effort
// guidance call for Computer-Use or Browser-Use while protecting single-slot
// local KV caches and never unloading an active local Executor model.
func (d *Daemon) invokeUIAdvisor(ctx context.Context, spec provider.OperationSpec, instructions, input string) (string, error) {
	if strings.TrimSpace(input) == "" {
		return "", errors.New("UI advisor input is empty")
	}
	d.admissionMu.Lock()
	draining := d.draining
	invoker := d.modelInvoker
	advisorOverride := strings.TrimSpace(d.uiAdvisorModel)
	d.admissionMu.Unlock()
	if draining || invoker == nil {
		return "", errors.New("UI advisor model invoker is unavailable")
	}
	runtimeType := strings.TrimSpace(spec.Provider)
	if runtimeType == "" {
		runtimeType = "pi"
	}
	if advisorOverride != "" && (localmodels.IsByokRuntimeModel(advisorOverride) || localmodels.IsLocalRuntimeModel(advisorOverride) || native.IsManagedLocalKitModel(advisorOverride)) {
		runtimeType = "pi"
	}
	if d.runtimeCleanupUnconfirmed(runtimeType) {
		return "", errors.New("UI advisor runtime cleanup is unconfirmed")
	}

	advCtx, cancel := context.WithTimeout(ctx, uiAdvisorInvokeTimeout)
	defer cancel()

	if runtimeType != "pi" {
		targetModel := advisorOverride
		if targetModel == "" {
			targetModel = strings.TrimSpace(spec.Model)
		}
		res := invoker.Invoke(advCtx, provider.ModelInvokeRequest{
			RuntimeType:     runtimeType,
			Model:           targetModel,
			Mode:            provider.ModelInvokeText,
			ReasoningEffort: "high",
			Instructions:    instructions,
			Input:           input,
			Timeout:         uiAdvisorInvokeTimeout,
			MaxOutputChars:  uiAdvisorMaxOutputChars,
		})
		return extractUIAdvisorInvokeText(res)
	}

	activeSelector := managedPiSelector("pi", spec.Model, spec.DefaultModel)
	requestedModel := advisorOverride
	if requestedModel == "" {
		requestedModel = activeSelector
	}
	if isPiDefault(requestedModel) && d.modelSource != nil {
		if source, err := d.modelSource.Status(advCtx); err == nil && source.Mode == "local" {
			requestedModel = managedPiSelector("pi", requestedModel, source.RuntimeModel)
		}
	}
	binding := d.resolvePiModel("pi", requestedModel)
	piDir, resolvedModel := binding.Directory, binding.Selector(requestedModel)
	selector := managedPiSelector("pi", resolvedModel, spec.DefaultModel)
	caps := binding.PiCapabilities

	isLocal := localmodels.IsLocalRuntimeModel(selector) ||
		localmodels.IsLocalRuntimeModel(requestedModel) ||
		native.IsManagedLocalKitModel(selector) ||
		(isPiDefault(selector) && ((d.modelSource != nil && d.modelSource.GatewayMode("pi") == "local") || (d.modelInvokeUnready != nil && d.modelInvokeUnready("pi"))))
	if isLocal {
		leaseTarget := selector
		if leaseTarget == "" {
			leaseTarget = requestedModel
		}
		// Hold the use lease before checking health so an idle sweeper tick
		// cannot start unloading the model between IsLoadedHealthy and Invoke.
		releaseLease := d.acquireLocalModelUse("pi", leaseTarget)
		if releaseLease == nil {
			return "", provider.ErrUIAdvisorKVUnsafe
		}
		defer releaseLease()
		if !d.isLocalModelLoadedHealthy(advCtx, "pi", leaseTarget) {
			return "", provider.ErrUIAdvisorKVUnsafe
		}
		binding = d.resolvePiModel("pi", requestedModel)
		piDir, resolvedModel = binding.Directory, binding.Selector(requestedModel)
		selector = managedPiSelector("pi", resolvedModel, spec.DefaultModel)
		caps = binding.PiCapabilities
		if !isKVSafeLocalUIAdvisorBinding(binding) {
			return "", provider.ErrUIAdvisorKVUnsafe
		}
	} else if localmodels.IsByokRuntimeModel(selector) || (advisorOverride == "" && d.isByokRun(spec)) {
		if _, err := d.ensureModelGateway(advCtx, "pi", selector, false); err != nil {
			return "", err
		}
	}

	var envOverrides map[string]string
	if piDir != "" {
		envOverrides = map[string]string{"PI_CODING_AGENT_DIR": piDir}
	}
	effort := caps.InvokeThinking("high", false, false)
	if effort == "" || effort == "none" || effort == "off" {
		if len(caps.Efforts) == 0 {
			effort = "high"
		}
	}
	var priority string
	if native.IsManagedLocalKitModel(resolvedModel) || native.IsManagedLocalKitModel(selector) {
		priority = native.SkydivePriorityForeground
	}

	res := invoker.Invoke(advCtx, provider.ModelInvokeRequest{
		RuntimeType:       "pi",
		Model:             resolvedModel,
		Mode:              provider.ModelInvokeText,
		ReasoningEffort:   effort,
		Instructions:      instructions,
		Input:             input,
		Timeout:           uiAdvisorInvokeTimeout,
		MaxOutputChars:    uiAdvisorMaxOutputChars,
		LocalEngine:       caps.Engine,
		InferencePriority: priority,
		Environment:       envOverrides,
	})
	return extractUIAdvisorInvokeText(res)
}

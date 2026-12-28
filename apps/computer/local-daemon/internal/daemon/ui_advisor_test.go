package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
)

type recordingAdvisorInvoker struct {
	calls      []provider.ModelInvokeRequest
	reply      string
	outcome    string
	failReason string
}

func (r *recordingAdvisorInvoker) Invoke(_ context.Context, req provider.ModelInvokeRequest) provider.ModelInvokeResult {
	r.calls = append(r.calls, req)
	if r.failReason != "" {
		return provider.ModelInvokeResult{Outcome: provider.ModelInvokeFailed, Reason: r.failReason}
	}
	outcome := r.outcome
	if outcome == "" {
		outcome = provider.ModelInvokeCompleted
	}
	return provider.ModelInvokeResult{
		Outcome: outcome,
		Model:   req.Model,
		Text:    r.reply,
	}
}

func (r *recordingAdvisorInvoker) Close() {}

type advisorFakeLocalModels struct {
	fakeLocalModels
	loadedHealthy bool
	binding       localmodels.PiModelBinding
	events        []string
}

func (f *advisorFakeLocalModels) AcquireUse(string) func() {
	f.events = append(f.events, "acquire")
	return func() {
		f.events = append(f.events, "release")
	}
}

func (f *advisorFakeLocalModels) IsLoadedHealthy(context.Context, string) bool {
	f.events = append(f.events, "health")
	return f.loadedHealthy
}

func (f *advisorFakeLocalModels) ResolvePiModel(string) localmodels.PiModelBinding {
	return f.binding
}

func TestInvokeUIAdvisorKVSafeRoutingAndOverride(t *testing.T) {
	t.Parallel()

	// 1. Single-slot llama.cpp (Concurrency=1, Engine="llama.cpp") skips side-call with ErrUIAdvisorKVUnsafe!
	invSingle := &recordingAdvisorInvoker{reply: "should not run"}
	lmSingle := &advisorFakeLocalModels{
		loadedHealthy: true,
		binding: localmodels.PiModelBinding{
			PiCapabilities: localmodels.PiCapabilities{
				PiModel:     "localmodels-library/localmodels-lib-qwen4/Qwen4",
				Engine:      "llama.cpp",
				Concurrency: 1,
				Efforts:     []string{"low", "high"},
				Reasoning:   true,
			},
		},
	}
	dSingle := &Daemon{modelInvoker: invSingle, localModels: lmSingle}
	_, err := dSingle.invokeUIAdvisor(t.Context(), provider.OperationSpec{
		Provider: "pi",
		Model:    "localmodels-library/localmodels-lib-qwen4/Qwen4",
	}, "sys", "capsule")
	if !errors.Is(err, provider.ErrUIAdvisorKVUnsafe) || len(invSingle.calls) != 0 {
		t.Fatalf("single-slot llama.cpp must return ErrUIAdvisorKVUnsafe without invoking model: err=%v calls=%d", err, len(invSingle.calls))
	}
	if gotOrder := strings.Join(lmSingle.events, ","); gotOrder != "acquire,health,release" {
		t.Fatalf("expected TOCTOU-safe lease order acquire,health,release, got %q", gotOrder)
	}

	// 1b. Two-segment localmodels/<id> selector on single-slot llama.cpp is also guarded against KV eviction!
	lmTwoSeg := &advisorFakeLocalModels{
		loadedHealthy: true,
		binding: localmodels.PiModelBinding{
			PiCapabilities: localmodels.PiCapabilities{
				PiModel:     "localmodels/qwen3-32b",
				Engine:      "llama.cpp",
				Concurrency: 1,
				Efforts:     []string{"low", "high"},
				Reasoning:   true,
			},
		},
	}
	dTwoSeg := &Daemon{modelInvoker: invSingle, localModels: lmTwoSeg}
	_, err = dTwoSeg.invokeUIAdvisor(t.Context(), provider.OperationSpec{
		Provider: "pi",
		Model:    "localmodels/qwen3-32b",
	}, "sys", "capsule")
	if !errors.Is(err, provider.ErrUIAdvisorKVUnsafe) || len(invSingle.calls) != 0 {
		t.Fatalf("localmodels/<id> single-slot model must return ErrUIAdvisorKVUnsafe: err=%v calls=%d", err, len(invSingle.calls))
	}

	// 2. Kit-declared RoomWarmup=true local model runs out-of-band at effort="high" even with Concurrency=1 (and empty Engine on remote Kits)!
	invPoly := &recordingAdvisorInvoker{reply: "1. Dismiss floating panel; 2. Click Save"}
	lmPoly := &advisorFakeLocalModels{
		loadedHealthy: true,
		binding: localmodels.PiModelBinding{
			RoomWarmup: true,
			PiCapabilities: localmodels.PiCapabilities{
				PiModel:     "localmodels-library/localmodels-lib-qwen4-35b-a3b/Qwen4-35B-A3B",
				Concurrency: 1,
				Efforts:     []string{"low", "high"},
				Reasoning:   true,
			},
		},
	}
	dPoly := &Daemon{modelInvoker: invPoly, localModels: lmPoly}
	got, err := dPoly.invokeUIAdvisor(t.Context(), provider.OperationSpec{
		Provider: "pi",
		Model:    "localmodels-library/localmodels-lib-qwen4-35b-a3b/Qwen4-35B-A3B",
	}, "sys", "capsule")
	if err != nil || !strings.Contains(got, "Dismiss floating panel") {
		t.Fatalf("PolyStrata advisor failed: got=%q err=%v", got, err)
	}
	if len(invPoly.calls) != 1 || invPoly.calls[0].ReasoningEffort != "high" {
		t.Fatalf("expected 1 high-effort call on PolyStrata, got %+v", invPoly.calls)
	}

	// 3. Explicit cloud/BYOK UIAdvisorModel override bypasses single-slot local model restriction cleanly (including when active runtime is non-Pi)!
	invByok := &recordingAdvisorInvoker{reply: "Use app.saveSheet('/tmp/out.pdf')"}
	dOverride := &Daemon{
		modelInvoker:   invByok,
		localModels:    lmSingle,
		uiAdvisorModel: "localmodels-byok/gpt-5",
	}
	gotByok, err := dOverride.invokeUIAdvisor(t.Context(), provider.OperationSpec{
		Provider: "pi",
		Model:    "localmodels-library/localmodels-lib-qwen4/Qwen4",
	}, "sys", "capsule")
	if err != nil || !strings.Contains(gotByok, "saveSheet") {
		t.Fatalf("explicit BYOK advisor override failed: got=%q err=%v", gotByok, err)
	}
	if len(invByok.calls) != 1 || invByok.calls[0].RuntimeType != "pi" || invByok.calls[0].Model != "localmodels-byok/gpt-5" || invByok.calls[0].ReasoningEffort != "high" {
		t.Fatalf("unexpected BYOK override request: %+v", invByok.calls)
	}
	gotNonPiOverride, err := dOverride.invokeUIAdvisor(t.Context(), provider.OperationSpec{
		Provider: "codex",
		Model:    "gpt-5-codex",
	}, "sys", "capsule")
	if err != nil || !strings.Contains(gotNonPiOverride, "saveSheet") {
		t.Fatalf("non-Pi BYOK advisor override failed: got=%q err=%v", gotNonPiOverride, err)
	}
	if len(invByok.calls) != 2 || invByok.calls[1].RuntimeType != "pi" || invByok.calls[1].Model != "localmodels-byok/gpt-5" {
		t.Fatalf("non-Pi provider with localmodels-byok override must route RuntimeType=pi, got %+v", invByok.calls[1])
	}

	// 4. Non-empty ModelInvokeOutputLimited replies (e.g. Antigravity capped at MaxOutputChars) still succeed cleanly.
	invLimited := &recordingAdvisorInvoker{
		outcome: provider.ModelInvokeOutputLimited,
		reply:   "1. Scroll target into center view; 2. Click Apply",
	}
	dLimited := &Daemon{modelInvoker: invLimited}
	gotLimited, err := dLimited.invokeUIAdvisor(t.Context(), provider.OperationSpec{
		Provider: "antigravity",
		Model:    "gemini-2.5-pro",
	}, "sys", "capsule")
	if err != nil || !strings.Contains(gotLimited, "Scroll target") {
		t.Fatalf("ModelInvokeOutputLimited with non-empty text must succeed: got=%q err=%v", gotLimited, err)
	}
}

type recordingPreparedToolAdopter struct {
	LocalToolBinder
	adopted []provider.OperationSpec
}

func (r *recordingPreparedToolAdopter) AdoptOperationSpec(_ mcpproxy.OperationIdentity, spec provider.OperationSpec) {
	r.adopted = append(r.adopted, spec)
}

func TestAttachUIAdvisorAndPreparedAdoption(t *testing.T) {
	t.Parallel()

	inv := &recordingAdvisorInvoker{reply: "1. Click Export PDF"}
	adopter := &recordingPreparedToolAdopter{}
	d := &Daemon{
		modelInvoker: inv,
		localTools:   adopter,
	}
	startSpec := provider.OperationSpec{
		Provider: "codex",
		Model:    "gpt-5-codex",
		Prompt:   "Export the monthly invoice PDF",
	}
	d.attachUIAdvisor(&startSpec)
	adopter.AdoptOperationSpec(mcpproxy.OperationIdentity{
		OperationID:      "op-prepared-1",
		ExecutionLeaseID: "lease-1",
		RuntimeType:      "codex",
	}, startSpec)
	if len(adopter.adopted) != 1 || adopter.adopted[0].Prompt != "Export the monthly invoice PDF" || adopter.adopted[0].UIAdvisor == nil {
		t.Fatalf("adopted spec missing start-time Prompt or UIAdvisor: %+v", adopter.adopted)
	}
	reply, err := adopter.adopted[0].UIAdvisor(t.Context(), "sys", "capsule")
	if err != nil || !strings.Contains(reply, "Export PDF") {
		t.Fatalf("adopted UIAdvisor closure failed: reply=%q err=%v", reply, err)
	}
}

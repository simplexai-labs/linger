package app

import (
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
	"github.com/simplexai-labs/linger/contracts-go/teamhubinternal"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestParseModelTelemetryWindow(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	window, since, ok := parseModelTelemetryWindow("", now)
	if !ok || window != httpapi.ModelTelemetryUsageWindow30d || since == nil || !since.Equal(now.Add(-30*24*time.Hour)) {
		t.Fatalf("default window = (%q, %v, %v), want 30d", window, since, ok)
	}

	window, since, ok = parseModelTelemetryWindow("24h", now)
	if !ok || window != httpapi.ModelTelemetryUsageWindow24h || since == nil || !since.Equal(now.Add(-24*time.Hour)) {
		t.Fatalf("24h window = (%q, %v, %v)", window, since, ok)
	}

	window, since, ok = parseModelTelemetryWindow("7d", now)
	if !ok || window != httpapi.ModelTelemetryUsageWindow7d || since == nil || !since.Equal(now.Add(-7*24*time.Hour)) {
		t.Fatalf("7d window = (%q, %v, %v)", window, since, ok)
	}

	window, since, ok = parseModelTelemetryWindow("all", now)
	if !ok || window != httpapi.ModelTelemetryUsageWindowAll || since != nil {
		t.Fatalf("all window = (%q, %v, %v), want nil since", window, since, ok)
	}

	if _, _, ok = parseModelTelemetryWindow("99d", now); ok {
		t.Fatal("expected invalid window 99d to be rejected")
	}
}

func TestBuildModelTelemetryViewOfflineAndOnline(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	pct := 62.5
	usageRows := []agentruntimestate.TenantModelUsageTotal{
		{
			Provider:          "pi",
			Model:             "localmodels-lib-qwen3-4b/qwen3-4b",
			InputTokens:       300,
			CacheReadTokens:   500,
			CacheWriteTokens:  20,
			OutputTokens:      150,
			ReasoningTokens:   40,
			RunCount:          3,
			PrefixCacheHitPct: &pct,
			LastUsedAt:        now.Add(-5 * time.Minute),
		},
	}

	// Offline / nil live telemetry still returns non-nil slices and valid usage totals.
	offline := buildModelTelemetryView("comp_1", now, httpapi.ModelTelemetryUsageWindow30d, nil, usageRows)
	if offline.Online || offline.ComputerId != "comp_1" || offline.UsageWindow != httpapi.ModelTelemetryUsageWindow30d {
		t.Fatalf("offline view = %+v", offline)
	}
	if offline.Runtimes == nil || len(offline.Runtimes) != 0 || offline.LiveModels == nil || len(offline.LiveModels) != 0 {
		t.Fatalf("offline slices must be empty non-nil, got runtimes=%#v live=%#v", offline.Runtimes, offline.LiveModels)
	}
	if len(offline.UsageTotals) != 1 || offline.UsageTotals[0].PrefixCacheHitPct == nil || *offline.UsageTotals[0].PrefixCacheHitPct != 62.5 {
		t.Fatalf("offline usage_totals = %+v", offline.UsageTotals)
	}

	// Online live telemetry maps runtimes and live_models cleanly.
	p50 := float32(180.5)
	thinkP50 := float32(180.5)
	visibleP50 := float32(420.0)
	decodeTps := float32(55.4)
	baseline := float32(115.2)
	live := &nodeservicesinternal.LocalComputerLiveModelTelemetry{
		ComputerId:    "comp_1",
		ObservedAt:    now.Add(-2 * time.Second),
		Online:        true,
		WindowSeconds: 3600,
		Runtimes: []nodeservicesinternal.ModelRuntimeQueueState{
			{
				Runtime:               nodeservicesinternal.LocalRuntimeTypePi,
				Active:                1,
				Suspended:             0,
				Waiting:               2,
				Limit:                 2,
				BaselineMsPerThousand: &baseline,
			},
		},
		LiveModels: []nodeservicesinternal.LiveModelTelemetry{
			{
				Runtime:           nodeservicesinternal.LocalRuntimeTypePi,
				Model:             "localmodels-lib-qwen3-4b/qwen3-4b",
				Granularity:       nodeservicesinternal.ModelTelemetryGranularityDelta,
				SampleCount:       10,
				LastRequestAt:     now.Add(-10 * time.Second),
				P50TtftMs:         &p50,
				P50ThinkingTtftMs: &thinkP50,
				P50VisibleTtftMs:  &visibleP50,
				P50DecodeTokS:     &decodeTps,
				ErrorRatePct:      0,
				TimeoutRatePct:    0,
			},
		},
	}
	online := buildModelTelemetryView("comp_1", now, httpapi.ModelTelemetryUsageWindow7d, live, usageRows)
	if !online.Online || len(online.Runtimes) != 1 || len(online.LiveModels) != 1 || len(online.UsageTotals) != 1 {
		t.Fatalf("online view = %+v", online)
	}
	if online.Runtimes[0].Waiting != 2 || online.Runtimes[0].BaselineMsPerThousand == nil || *online.Runtimes[0].BaselineMsPerThousand != 115.2 {
		t.Fatalf("online runtime = %+v", online.Runtimes[0])
	}
	if online.LiveModels[0].P50DecodeTokS == nil || *online.LiveModels[0].P50DecodeTokS != 55.4 || online.LiveModels[0].P50VisibleTtftMs == nil || *online.LiveModels[0].P50VisibleTtftMs != 420.0 {
		t.Fatalf("online live model = %+v", online.LiveModels[0])
	}
}

func TestSanitizeAndValidateLocalModelLifecycleFields(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	neg := int64(-5)
	pos := int64(250)
	badConc := 99
	goodConc := 2
	badReason := teamhubinternal.LocalModelUnloadReason("bogus")
	goodReason := teamhubinternal.LocalModelUnloadReasonIdleTimeout
	leases := 1
	cold := true

	snapshot := teamhubinternal.LocalModelsSnapshot{
		Available:  true,
		ObservedAt: now,
		Pools:      []teamhubinternal.LocalModelPool{},
		Models: []teamhubinternal.LocalModel{
			{
				Id:               "qwen3-4b:Q4_K_M",
				Name:             "Qwen3 4B",
				Quant:            "Q4_K_M",
				Fit:              teamhubinternal.LocalModelFitGpu,
				State:            teamhubinternal.LocalModelStateLoaded,
				LoadedAt:         &now,
				UptimeS:          &neg,
				LoadDurationMs:   &pos,
				LoadBreakdownMs:  &teamhubinternal.LocalModelLoadBreakdown{EngineLoadMs: &pos, WarmMs: &neg},
				ColdLoad:         &cold,
				ActiveLeases:     &leases,
				LastUnloadReason: &goodReason,
				ConcurrencyProbe: &teamhubinternal.LocalModelConcurrencyProbe{
					ConfiguredConcurrency: &badConc,
					DetectedConcurrency:   &goodConc,
					ProbedAt:              &now,
					BaselineMs:            &pos,
				},
			},
			{
				Id:               "gemma3-4b:Q4_K_M",
				Name:             "Gemma3 4B",
				Quant:            "Q4_K_M",
				Fit:              teamhubinternal.LocalModelFitGpu,
				State:            teamhubinternal.LocalModelStateIdle,
				LoadedAt:         &now,
				LastUnloadReason: &badReason,
			},
			{
				Id:               "llama3-8b:Q4_K_M",
				Name:             "Llama3 8B",
				Quant:            "Q4_K_M",
				Fit:              teamhubinternal.LocalModelFitGpu,
				State:            teamhubinternal.LocalModelStateIdle,
				LastUnloadReason: &goodReason,
			},
		},
	}

	sanitizeLocalModelsSnapshot(&snapshot)
	if !validLocalModelsSnapshot(snapshot) {
		t.Fatalf("expected sanitized snapshot to pass validLocalModelsSnapshot: %+v", snapshot)
	}
	loaded := snapshot.Models[0]
	if loaded.UptimeS != nil || loaded.LastUnloadReason != nil {
		t.Fatalf("loaded model invalid fields not cleared: %+v", loaded)
	}
	if loaded.LoadBreakdownMs == nil || loaded.LoadBreakdownMs.EngineLoadMs == nil || *loaded.LoadBreakdownMs.EngineLoadMs != 250 || loaded.LoadBreakdownMs.WarmMs != nil {
		t.Fatalf("loaded breakdown = %+v", loaded.LoadBreakdownMs)
	}
	if loaded.ConcurrencyProbe == nil || loaded.ConcurrencyProbe.ConfiguredConcurrency != nil || loaded.ConcurrencyProbe.DetectedConcurrency == nil || *loaded.ConcurrencyProbe.DetectedConcurrency != 2 {
		t.Fatalf("loaded concurrency_probe = %+v", loaded.ConcurrencyProbe)
	}
	if snapshot.Models[1].LoadedAt != nil || snapshot.Models[1].LastUnloadReason != nil {
		t.Fatalf("idle model bogus reason/loaded_at not cleared: %+v", snapshot.Models[1])
	}
	if snapshot.Models[2].LastUnloadReason == nil || *snapshot.Models[2].LastUnloadReason != teamhubinternal.LocalModelUnloadReasonIdleTimeout {
		t.Fatalf("idle model valid unload reason lost: %+v", snapshot.Models[2])
	}
}

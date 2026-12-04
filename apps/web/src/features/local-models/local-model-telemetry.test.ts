import { describe, expect, it } from "vitest";

import type { SystemTelemetrySnapshot } from "@/features/system-telemetry/telemetry-types";
import { translate } from "@/i18n/language";

import {
  buildLoadBreakdownPhases,
  computeModelLifecycleClock,
  deriveModelLiveTelemetry,
  formatCompactDuration,
  formatCompactTokens,
  formatLatencyMs,
  formatLiveTokS,
  formatRatePct,
  matchByokLiveModelTelemetry,
  matchLocalLiveModelTelemetry,
  matchTelemetryComponent,
} from "./local-model-telemetry";
import { gb, localModel } from "./local-models-test-support";
import type { ModelSourceStatus } from "./model-source-queries";
import type { LiveModelTelemetry } from "./model-telemetry-queries";

function baseSnapshot(
  overrides: Partial<SystemTelemetrySnapshot> = {},
): SystemTelemetrySnapshot {
  return {
    generated_at: "2026-12-01T12:00:00Z",
    schema: "localmodels.stack-view/v1",
    schema_version: "1.1",
    source: "live",
    ...overrides,
  };
}

describe("matchTelemetryComponent", () => {
  const coder = localModel({
    id: "qwen3-coder-30b:Q4_K_M",
    name: "Qwen3 Coder 30B (Q4_K_M)",
    pi_model: "localmodels-library/qwen3-coder-30b",
    quant: "Q4_K_M",
    state: "loaded",
  });

  it("prefers exact library_id match over id or name fallbacks", () => {
    const snapshot = baseSnapshot({
      components: [
        { id: "chat-0", model: "qwen3-coder-30b", title: "Qwen3 Coder 30B" },
        {
          id: "chat-1",
          library_id: "qwen3-coder-30b:Q4_K_M",
          model: "other-alias",
        },
      ],
    });
    expect(matchTelemetryComponent(snapshot, coder)?.id).toBe("chat-1");
  });

  it("falls back to library:<id> and case-insensitive name match for older kits", () => {
    const prefixed = baseSnapshot({
      components: [{ id: "library:qwen3-coder-30b:Q4_K_M", slots: 2 }],
    });
    expect(matchTelemetryComponent(prefixed, coder)?.id).toBe(
      "library:qwen3-coder-30b:Q4_K_M",
    );

    const legacy = baseSnapshot({
      components: [
        { id: "embedding-0", model: "qwen3-coder-30b", role: "embedding" },
        { id: "chat-legacy", title: "qwen3 coder 30b" },
      ],
    });
    expect(matchTelemetryComponent(legacy, coder)?.id).toBe("chat-legacy");
  });

  it("does not mismatch sibling model sizes when no component matches", () => {
    const small = localModel({
      id: "gemma3-4b:Q4_K_M",
      name: "Gemma 3 4B",
      state: "loaded",
    });
    const snapshot = baseSnapshot({
      components: [
        {
          id: "chat-0",
          library_id: "gemma3-27b:Q4_K_M",
          model: "gemma3-27b",
          title: "Gemma 3 27B",
        },
      ],
    });
    expect(matchTelemetryComponent(snapshot, small)).toBeUndefined();
  });
});

describe("deriveModelLiveTelemetry", () => {
  const model = localModel({
    concurrency: 2,
    id: "qwen3-coder-30b:Q4_K_M",
    name: "Qwen3 Coder 30B",
    pi_model: "localmodels-library/qwen3-coder-30b",
    state: "loaded",
  });

  it("extracts live decode TPS, slot TTFT, phase, KV cache, prefix hit, and engine metrics", () => {
    const snapshot = baseSnapshot({
      bottleneck: "balanced",
      components: [
        {
          gpu: 0,
          id: "chat-0",
          library_id: "qwen3-coder-30b:Q4_K_M",
          live_slots: [
            {
              busy: true,
              cached: 4000,
              decoded: 120,
              id: 0,
              phase: "decoding",
              prompt_done: 5000,
              tok_s: 42.6,
              ttft_ms: 210,
            },
            {
              busy: false,
              id: 1,
              phase: "idle",
            },
          ],
          perf: {
            counters: {
              kv_cache_usage_ratio: 0.376,
              processing: 1,
            },
            decode_tok_s: { basis: "live", value: 42.6 },
            expert_cache_hit_pct: 91.2,
            pcie_share_pct: 12.4,
            spec_decode_acceptance_pct: 74.6,
          },
          slots: 2,
        },
      ],
      gpu_load: [{ basis: "live", index: 0, temp_c: 72 }],
      gpus: [
        { index: 0, name: "RTX 4090", total_bytes: gb(24), used_bytes: gb(18) },
      ],
    });

    const live = deriveModelLiveTelemetry(snapshot, model);
    expect(live).toEqual({
      activeSlots: 1,
      anomalies: [],
      componentId: "chat-0",
      decodeTokS: 42.6,
      expertCacheHitPct: 91,
      kvCacheUsagePct: 38,
      maxSlots: 2,
      p50TtftMs: 210,
      pcieSharePct: 12,
      phase: "decoding",
      prefixHitPct: 80,
      specDecodeAcceptancePct: 75,
    });
  });

  it("never fabricates zeros when metrics have basis 'none' or are missing", () => {
    const snapshot = baseSnapshot({
      components: [
        {
          id: "chat-0",
          library_id: "qwen3-coder-30b:Q4_K_M",
          perf: {
            decode_tok_s: { basis: "none", value: null },
          },
          slots: 2,
        },
      ],
      gpu_load: [{ basis: "none", index: 0, temp_c: 99 }],
      kv_cache_usage_ratio: { basis: "none", value: null },
      p50_ttft_ms: { basis: "none", value: null },
      prefix_hit_pct: { basis: "none", value: null },
    });

    const live = deriveModelLiveTelemetry(snapshot, model);
    expect(live).toBeDefined();
    expect(live?.decodeTokS).toBeNull();
    expect(live?.p50TtftMs).toBeNull();
    expect(live?.kvCacheUsagePct).toBeNull();
    expect(live?.prefixHitPct).toBeNull();
    expect(live?.specDecodeAcceptancePct).toBeNull();
    expect(live?.expertCacheHitPct).toBeNull();
    expect(live?.pcieSharePct).toBeNull();
    // Thermal reading with basis "none" must not raise an anomaly pill.
    expect(live?.anomalies).toEqual([]);
  });

  it("flags only real thermal (>= 85°C), WDDM spill (> 0), and io_bound anomalies", () => {
    const healthy = baseSnapshot({
      bottleneck: "memory_bw_bound",
      components: [{ gpu: 0, id: "chat-0", library_id: model.id }],
      gpu_load: [
        { basis: "live", index: 0, temp_c: 84, wddm_shared_spill_bytes: 0 },
      ],
      gpus: [
        {
          index: 0,
          name: "RTX 4090",
          total_bytes: gb(24),
          used_bytes: gb(20),
          wddm_shared_spill_bytes: 0,
        },
      ],
    });
    expect(deriveModelLiveTelemetry(healthy, model)?.anomalies).toEqual([]);

    const anomalous = baseSnapshot({
      bottleneck: "io_bound",
      components: [{ gpu: 0, id: "chat-0", library_id: model.id }],
      gpu_load: [
        {
          basis: "live",
          index: 0,
          temp_c: 88.4,
          wddm_shared_spill_bytes: gb(2.1),
        },
      ],
    });
    expect(deriveModelLiveTelemetry(anomalous, model)?.anomalies).toEqual([
      { kind: "thermal", tempC: 88 },
      { kind: "wddm_spill", spillBytes: gb(2.1) },
      { kind: "io_bound" },
    ]);
  });
});

describe("lifecycle clock, breakdown, and cross-runtime matchers", () => {
  it("ticks uptime up and idle countdown down from observed_at, freezing when offline or leased", () => {
    const observedAt = "2026-12-01T12:00:00.000Z";
    const nowPlus90s = Date.parse("2026-12-01T12:01:30.000Z");

    const ticking = computeModelLifecycleClock(
      {
        active_leases: 0,
        idle_remaining_seconds: 480,
        idle_unload_seconds: 900,
        uptime_s: 720,
      },
      observedAt,
      nowPlus90s,
      false,
    );
    expect(ticking).toEqual({
      activeLeases: 0,
      idleRemainingSeconds: 390,
      idleUnloadSeconds: 900,
      uptimeSeconds: 810,
    });

    const leased = computeModelLifecycleClock(
      {
        active_leases: 2,
        idle_remaining_seconds: 480,
        idle_unload_seconds: 900,
        uptime_s: 720,
      },
      observedAt,
      nowPlus90s,
      false,
    );
    expect(leased.activeLeases).toBe(2);
    expect(leased.idleRemainingSeconds).toBeUndefined();

    const frozen = computeModelLifecycleClock(
      {
        active_leases: 0,
        idle_remaining_seconds: 480,
        uptime_s: 720,
      },
      observedAt,
      nowPlus90s,
      true,
    );
    expect(frozen.uptimeSeconds).toBe(720);
    expect(frozen.idleRemainingSeconds).toBe(480);
  });

  it("orders present load breakdown phases and formats durations and tokens cleanly", () => {
    expect(
      buildLoadBreakdownPhases({
        concurrency_probe_ms: 610,
        engine_load_ms: 2800,
        prepare_ms: 120,
        register_ms: 90,
        touch_verify_ms: 310,
        warm_ms: 520,
      }),
    ).toEqual([
      { key: "prepare", ms: 120 },
      { key: "engine_load", ms: 2800 },
      { key: "touch_verify", ms: 310 },
      { key: "warm", ms: 520 },
      { key: "register", ms: 90 },
      { key: "concurrency_probe", ms: 610 },
    ]);

    expect(formatLatencyMs(240)).toBe("240 ms");
    expect(formatLatencyMs(3920)).toBe("3.9s");
    expect(formatLatencyMs(72_000)).toBe("1m 12s");
    expect(formatLatencyMs(undefined)).toBe("\u2014");

    expect(formatCompactDuration(45, translate)).toBe("45s");
    expect(formatCompactDuration(720, translate, "floor")).toBe("12m");
    expect(formatCompactDuration(479, translate, "ceil")).toBe("8m");
    expect(formatCompactDuration(3900, translate)).toBe("1h 5m");

    expect(formatCompactTokens(842)).toBe("842");
    expect(formatCompactTokens(12_400)).toBe("12.4K");
    expect(formatCompactTokens(1_850_000)).toBe("1.9M");
    expect(formatLiveTokS(46.24)).toBe("46.2 tok/s");
    expect(formatLiveTokS(null)).toBe("\u2014");
    expect(formatRatePct(0)).toBe("0%");
    expect(formatRatePct(2.5)).toBe("2.5%");
  });

  it("matches local and BYOK live_models entries across runtime prefixes", () => {
    const liveModels: LiveModelTelemetry[] = [
      {
        error_rate_pct: 0,
        granularity: "delta",
        last_request_at: "2026-12-01T12:00:00Z",
        model: "localmodels-library/qwen3-coder-30b",
        p50_decode_tok_s: 44.2,
        p50_thinking_ttft_ms: 190,
        p50_ttft_ms: 190,
        p50_visible_ttft_ms: 1420,
        runtime: "pi",
        sample_count: 14,
        timeout_rate_pct: 0,
      },
      {
        error_rate_pct: 1.5,
        granularity: "delta",
        last_request_at: "2026-12-01T12:00:00Z",
        model: "openai/gpt-5.4",
        p50_decode_tok_s: 82.0,
        p50_ttft_ms: 340,
        runtime: "pi",
        sample_count: 8,
        timeout_rate_pct: 0,
      },
    ];

    const matchedLocal = matchLocalLiveModelTelemetry(liveModels, {
      id: "qwen3-coder-30b:Q4_K_M",
      pi_model: "localmodels-library/qwen3-coder-30b",
    });
    expect(matchedLocal?.p50_visible_ttft_ms).toBe(1420);

    const byokStatus: ModelSourceStatus = {
      byok: {
        base_url: "https://api.openai.com/v1",
        configured: true,
        key_saved: true,
        model_id: "gpt-5.4",
        protocol: "openai-chat",
      },
      direct_pi: true,
      mode: "byok",
      runtime: "pi",
      runtime_model: "byok/gpt-5.4",
    };
    const matchedByok = matchByokLiveModelTelemetry(liveModels, byokStatus);
    expect(matchedByok?.p50_ttft_ms).toBe(340);
  });
});

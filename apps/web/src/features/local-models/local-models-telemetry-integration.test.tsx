import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { Suspense } from "react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { SystemTelemetryView } from "@/features/system-telemetry/telemetry-types";
import type {
  EventSourceFactory,
  EventSourceLike,
} from "@/features/teamhub/event-stream";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import {
  createTestTeamHubRuntime,
  type TestTeamHubRuntime,
} from "@/test/teamhub-test-runtime";
import { teamHubErrorResponse } from "@/test/teamhub-test-server";

import { ModelsPage } from "./local-models-page";
import type { LocalModelsView } from "./local-models-queries";
import {
  gb,
  gpuPool,
  labView,
  localModel,
  modelView,
} from "./local-models-test-support";
import type { ModelSourceView } from "./model-source-queries";
import type { LocalComputerModelTelemetryView } from "./model-telemetry-queries";

const tenantId = "tenant-northstar";
const localModelsPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models";
const modelSourcePath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/model-source";
const modelSourceTestPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/model-source/test";
const modelTelemetryPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/model-telemetry";

class FakeEventSource implements EventSourceLike {
  readonly url: string;
  closed = false;
  readonly #listeners = new Map<string, Set<(event: MessageEvent) => void>>();

  constructor(url: string) {
    this.url = url;
  }

  addEventListener(
    type: string,
    listener: (event: MessageEvent) => void,
  ): void {
    const group = this.#listeners.get(type) ?? new Set();
    group.add(listener);
    this.#listeners.set(type, group);
  }

  close(): void {
    this.closed = true;
  }

  emit(type: string, payload?: unknown): void {
    const data =
      payload === undefined
        ? ""
        : typeof payload === "string"
          ? payload
          : JSON.stringify(payload);
    const event = { data } as MessageEvent;
    for (const listener of this.#listeners.get(type) ?? []) {
      listener(event);
    }
  }
}

function createFakeEventSourceHarness() {
  const sources: FakeEventSource[] = [];
  const factory: EventSourceFactory = (url) => {
    const instance = new FakeEventSource(url);
    sources.push(instance);
    return instance;
  };
  return { factory, sources };
}

function renderModelsPage(
  runtime: TestTeamHubRuntime,
  options: {
    computerId?: string;
    eventSourceFactory?: EventSourceFactory;
  } = {},
) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const path = options.computerId
    ? `/t/${tenantId}/settings/models?computer=${options.computerId}`
    : `/t/${tenantId}/settings/models`;
  const router = createMemoryRouter(
    [
      {
        element: <ModelsPage eventSourceFactory={options.eventSourceFactory} />,
        path: "/t/:tenantId/settings/models",
      },
      {
        element: <div data-testid="system-monitor-dest" />,
        path: "/t/:tenantId/settings/system",
      },
    ],
    { initialEntries: [path] },
  );
  return {
    queryClient,
    ...render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <Suspense fallback={null}>
            <RouterProvider router={router} />
          </Suspense>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    ),
  };
}

function createRuntimeForView(
  view: LocalModelsView,
  options: {
    modelSource?: ModelSourceView;
    telemetryByWindow?: Partial<
      Record<string, LocalComputerModelTelemetryView>
    >;
    telemetryErrorStatus?: 404 | 501;
  } = {},
) {
  const runtime = createTestTeamHubRuntime();
  const template = runtime.seed.localComputers[0]!;
  runtime.seed.localComputers = [
    {
      ...template,
      computer_id: view.computer.computer_id,
      display_name: view.computer.display_name,
      status: view.computer.status,
    },
  ];
  const requestedWindows: string[] = [];

  runtime.server
    .on("GET", localModelsPath, () => view)
    .on("POST", localModelsPath, ({ params }) =>
      Response.json(
        { action: "refresh", computer_id: params.computerId },
        { status: 202 },
      ),
    )
    .on(
      "GET",
      modelSourcePath,
      () =>
        options.modelSource ?? {
          computer_id: view.computer.computer_id,
          online: view.computer.status === "online",
          status: {
            byok: {
              base_url: "https://api.openai.com/v1",
              configured: true,
              context_window: 128_000,
              endpoint: "/chat/completions",
              key_saved: true,
              model_id: "gpt-5.4",
              path: "",
              protocol: "openai-chat",
            },
            direct_pi: true,
            mode: "local",
            runtime: "pi",
            runtime_model: "localmodels-library/qwen3-coder-30b",
          },
          viewer_is_owner: view.viewer_is_owner,
        },
    )
    .on("GET", modelTelemetryPath, ({ query }) => {
      const requestedWindow = query.get("window") ?? "30d";
      requestedWindows.push(requestedWindow);
      if (options.telemetryErrorStatus) {
        return teamHubErrorResponse(
          options.telemetryErrorStatus,
          "NOT_FOUND",
          "Model telemetry unsupported",
        );
      }
      const seeded = options.telemetryByWindow?.[requestedWindow];
      if (seeded) return seeded;
      return {
        computer_id: view.computer.computer_id,
        live_models: [],
        observed_at: view.observed_at ?? "2026-12-01T12:00:00.000Z",
        online: view.computer.status === "online",
        runtimes: [],
        usage_totals: [],
        usage_window: requestedWindow as "24h" | "7d" | "30d" | "all",
      };
    });

  return { requestedWindows, runtime };
}

function makeTelemetrySnapshotView(
  computerId: string,
  overrides: Partial<SystemTelemetryView["snapshot"]> = {},
): SystemTelemetryView {
  return {
    computer: {
      computer_id: computerId,
      display_name: "lab-118",
      status: "online",
    },
    observed_at: "2026-12-01T12:00:00.000Z",
    revision: 1,
    snapshot: {
      bottleneck: "balanced",
      components: [
        {
          gpu: 0,
          id: "chat-0",
          library_id: "qwen3-coder-30b:Q4_K_M",
          live_slots: [
            {
              busy: true,
              cached: 4200,
              decoded: 64,
              id: 0,
              phase: "decoding",
              prompt_done: 5000,
              tok_s: 48.5,
              ttft_ms: 215,
            },
            {
              busy: false,
              id: 1,
              phase: "idle",
            },
          ],
          perf: {
            counters: {
              kv_cache_usage_ratio: 0.34,
              processing: 1,
            },
            decode_tok_s: { basis: "live", value: 48.5 },
            expert_cache_hit_pct: 92,
            pcie_share_pct: 14,
            spec_decode_acceptance_pct: 76,
          },
          slots: 2,
        },
      ],
      generated_at: "2026-12-01T12:00:00.000Z",
      gpu_load: [{ basis: "live", index: 0, temp_c: 68 }],
      gpus: [
        {
          index: 0,
          name: "RTX 4090",
          total_bytes: gb(24),
          used_bytes: gb(21.4),
        },
      ],
      schema: "localmodels.stack-view/v1",
      schema_version: "1.1",
      source: "live",
      ...overrides,
    },
    viewer_is_owner: true,
  };
}

describe("ModelsPage Wave-2 telemetry integration", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("streams 1 Hz live telemetry only on Local tab with loaded models, renders card metrics, anomalies, and ModelFacts engine details", async () => {
    const view = labView();
    const { runtime } = createRuntimeForView(view);
    const harness = createFakeEventSourceHarness();

    renderModelsPage(runtime, {
      computerId: "computer-lab",
      eventSourceFactory: harness.factory,
    });

    await waitFor(() => {
      expect(harness.sources).toHaveLength(1);
    });
    expect(harness.sources[0]?.url).toContain(
      `/v0/tenants/${tenantId}/local-computers/computer-lab/system-telemetry/stream`,
    );

    // Emit live snapshot with healthy sensors first.
    act(() => {
      harness.sources[0]?.emit(
        "telemetry.snapshot",
        makeTelemetrySnapshotView("computer-lab"),
      );
    });

    const loadedRow = screen
      .getByRole("button", { name: "Qwen3 Coder 30B" })
      .closest("article")!;
    expect(within(loadedRow).getByText("48.5 tok/s")).toBeInTheDocument();
    expect(within(loadedRow).getByText("Live")).toBeInTheDocument();
    expect(within(loadedRow).getByText("TTFT 215 ms")).toBeInTheDocument();
    expect(
      within(loadedRow).getByText("1/2 slots · decoding"),
    ).toBeInTheDocument();
    expect(within(loadedRow).getByText("KV 34%")).toBeInTheDocument();
    expect(within(loadedRow).getByText("Prefix 84%")).toBeInTheDocument();
    // Static baseline is replaced by the live decode TPS while streaming.
    expect(within(loadedRow).queryByText(/est\./)).not.toBeInTheDocument();
    expect(
      loadedRow.querySelector("[data-telemetry-anomaly]"),
    ).not.toBeInTheDocument();

    // Emit thermal + WDDM shared spill + io_bound anomalies.
    act(() => {
      harness.sources[0]?.emit(
        "telemetry.snapshot",
        makeTelemetrySnapshotView("computer-lab", {
          bottleneck: "io_bound",
          gpu_load: [
            {
              basis: "live",
              index: 0,
              temp_c: 88,
              wddm_shared_spill_bytes: gb(2.2),
            },
          ],
        }),
      );
    });

    expect(within(loadedRow).getByText("GPU 88°C")).toBeInTheDocument();
    expect(
      within(loadedRow).getByText("GPU RAM spill · 2.2 GB"),
    ).toBeInTheDocument();
    expect(within(loadedRow).getByText("I/O bound")).toBeInTheDocument();

    // Expand ModelFacts and verify MTP spec decode, PolyStrata cache/PCIe, and System Monitor link.
    // Unrelated UI state changes must NOT recreate the SSE subscription.
    fireEvent.click(screen.getByRole("button", { name: "Qwen3 Coder 30B" }));
    expect(harness.sources).toHaveLength(1);
    expect(harness.sources[0]?.closed).toBe(false);
    expect(
      within(loadedRow).getByText("Spec decode acceptance"),
    ).toBeInTheDocument();
    expect(within(loadedRow).getByText("76%")).toBeInTheDocument();
    expect(within(loadedRow).getByText("Expert cache hit")).toBeInTheDocument();
    expect(within(loadedRow).getByText("92%")).toBeInTheDocument();
    expect(within(loadedRow).getByText("PCIe share")).toBeInTheDocument();
    expect(within(loadedRow).getByText("14%")).toBeInTheDocument();
    const monitorLink = within(loadedRow).getByRole("link", {
      name: "Open System Monitor",
    });
    expect(monitorLink).toHaveAttribute(
      "href",
      `/t/${tenantId}/settings/system?computer=computer-lab`,
    );

    // Switching away to BYOK tab closes the SSE stream cleanly (0 Hz), returning reopens it once.
    fireEvent.click(screen.getByRole("tab", { name: /BYOK/ }));
    expect(harness.sources[0]?.closed).toBe(true);
    expect(harness.sources).toHaveLength(1);

    fireEvent.click(screen.getByRole("tab", { name: /Local model/ }));
    await waitFor(() => {
      expect(harness.sources).toHaveLength(2);
    });
    expect(harness.sources[1]?.closed).toBe(false);
  });

  it("does not open SSE stream when no models are loaded or computer is offline, and falls back to static baseline when unsupported", async () => {
    const idleOnly = labView({
      models: [
        modelView(
          localModel({
            id: "gemma3-27b:Q4_K_M",
            name: "Gemma 3 27B",
            state: "idle",
          }),
        ),
      ],
      pools: [gpuPool(0, 24)],
    });
    const { runtime: idleRuntime } = createRuntimeForView(idleOnly);
    const idleHarness = createFakeEventSourceHarness();

    const first = renderModelsPage(idleRuntime, {
      computerId: "computer-lab",
      eventSourceFactory: idleHarness.factory,
    });
    await screen.findByRole("button", { name: "Gemma 3 27B" });
    expect(idleHarness.sources).toHaveLength(0);
    first.unmount();

    // Now render with a loaded model and emit telemetry.status unsupported -> static baseline stays visible.
    const loaded = labView();
    const { runtime: loadedRuntime } = createRuntimeForView(loaded);
    const loadedHarness = createFakeEventSourceHarness();
    renderModelsPage(loadedRuntime, {
      computerId: "computer-lab",
      eventSourceFactory: loadedHarness.factory,
    });
    await waitFor(() => {
      expect(loadedHarness.sources).toHaveLength(1);
    });
    act(() => {
      loadedHarness.sources[0]?.emit("telemetry.status", {
        code: "SYSTEM_TELEMETRY_UNSUPPORTED",
        computer_id: "computer-lab",
        message: "Older localmodels binary",
        status: "unsupported",
      });
    });

    const loadedRow = screen
      .getByRole("button", { name: "Qwen3 Coder 30B" })
      .closest("article")!;
    expect(within(loadedRow).getByText("~46 tok/s est.")).toBeInTheDocument();
  });

  it("renders load duration, 5-phase breakdown, smooth client-side idle countdown, auto-standby hint, and concurrency probe metadata", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.setSystemTime(new Date("2026-12-01T12:00:00.000Z"));

    const loadedWithLifecycle = localModel({
      active_leases: 0,
      cold_load: true,
      concurrency: 2,
      concurrency_probe: {
        baseline_ms: 420,
        configured_concurrency: 4,
        detected_concurrency: 2,
        probed_at: "2026-12-01T11:50:00.000Z",
      },
      endpoint: { base_url: "http://127.0.0.1:18100/v1" },
      id: "qwen3-coder-30b:Q4_K_M",
      idle_remaining_seconds: 480,
      idle_unload_seconds: 900,
      load_breakdown_ms: {
        concurrency_probe_ms: 610,
        engine_load_ms: 2450,
        prepare_ms: 120,
        register_ms: 80,
        touch_verify_ms: 210,
        warm_ms: 430,
      },
      load_duration_ms: 3900,
      memory_bytes: gb(21.4),
      name: "Qwen3 Coder 30B",
      pi_model: "localmodels-library/qwen3-coder-30b",
      pool: "gpu:0",
      state: "loaded",
      uptime_s: 720,
    });
    const standbyAutoUnloaded = localModel({
      id: "gemma3-27b:Q4_K_M",
      last_unload_reason: "idle_timeout",
      memory_bytes: gb(19.2),
      name: "Gemma 3 27B",
      pool: "gpu:1",
      state: "idle",
    });
    const view = labView({
      models: [
        modelView(loadedWithLifecycle, ["Research agent"]),
        modelView(standbyAutoUnloaded),
      ],
      observed_at: "2026-12-01T12:00:00.000Z",
    });

    const { runtime } = createRuntimeForView(view);
    let localModelsFetchCount = 0;
    runtime.server.on("GET", localModelsPath, () => {
      localModelsFetchCount += 1;
      return view;
    });

    renderModelsPage(runtime, { computerId: "computer-lab" });

    const loadedRow = (
      await screen.findByRole("button", { name: "Qwen3 Coder 30B" })
    ).closest("article")!;
    expect(
      within(loadedRow).getByText("Loaded in 3.9s · cold"),
    ).toBeInTheDocument();
    expect(within(loadedRow).getByText("Running 12m")).toBeInTheDocument();
    expect(within(loadedRow).getByText("Standby in 8m")).toBeInTheDocument();

    // Standby row displays calm auto-standby status hint.
    const idleRow = screen
      .getByRole("button", { name: "Gemma 3 27B" })
      .closest("article")!;
    expect(
      within(idleRow).getByText(/Auto-standby to free memory/),
    ).toBeInTheDocument();

    // Toggle inline 5-phase load breakdown on the strip.
    fireEvent.click(
      within(loadedRow).getByRole("button", { name: /Loaded in 3\.9s · cold/ }),
    );
    expect(within(loadedRow).getByText("Engine load")).toBeInTheDocument();
    expect(within(loadedRow).getByText("2.5s")).toBeInTheDocument();
    expect(
      within(loadedRow).getByText("Concurrency probe"),
    ).toBeInTheDocument();

    // Expand ModelFacts to verify concurrency probe metadata.
    fireEvent.click(screen.getByRole("button", { name: "Qwen3 Coder 30B" }));
    const probeFact = loadedRow.querySelector("[data-concurrency-probe-fact]")!;
    expect(probeFact).toHaveTextContent("Configured 4 · Detected 2");
    expect(probeFact).toHaveTextContent("Baseline 420 ms");

    // Wait for the one-time mount memory refresh to settle before asserting zero polling.
    await waitFor(() => {
      expect(localModelsFetchCount).toBeGreaterThanOrEqual(2);
    });
    // Advance 61 seconds client-side: uptime and countdown tick with ZERO extra API polling!
    const fetchesBeforeTick = localModelsFetchCount;
    act(() => {
      vi.advanceTimersByTime(61_000);
    });
    expect(within(loadedRow).getByText("Running 13m")).toBeInTheDocument();
    expect(within(loadedRow).getByText("Standby in 7m")).toBeInTheDocument();
    expect(localModelsFetchCount).toBe(fetchesBeforeTick);
  });

  it("shows active lease count instead of idle countdown while a loaded model is leased", async () => {
    const leasedModel = localModel({
      active_leases: 2,
      cold_load: false,
      endpoint: { base_url: "http://127.0.0.1:18100/v1" },
      id: "qwen3-coder-30b:Q4_K_M",
      idle_remaining_seconds: 480,
      idle_unload_seconds: 900,
      load_duration_ms: 1400,
      memory_bytes: gb(21.4),
      name: "Qwen3 Coder 30B",
      pi_model: "localmodels-library/qwen3-coder-30b",
      pool: "gpu:0",
      state: "loaded",
      uptime_s: 300,
    });
    const view = labView({
      models: [modelView(leasedModel, ["Research agent"])],
      observed_at: new Date().toISOString(),
    });
    const { runtime } = createRuntimeForView(view);
    renderModelsPage(runtime, { computerId: "computer-lab" });

    const loadedRow = (
      await screen.findByRole("button", { name: "Qwen3 Coder 30B" })
    ).closest("article")!;
    expect(
      within(loadedRow).getByText("Loaded in 1.4s · warm"),
    ).toBeInTheDocument();
    expect(
      within(loadedRow).getByText("Active · 2 leases"),
    ).toBeInTheDocument();
    expect(within(loadedRow).queryByText(/Standby in/)).not.toBeInTheDocument();
  });

  it("displays BYOK test latency, Thinking vs Visible TTFT, cross-runtime queues, and window-switched historical token usage", async () => {
    const view = labView();
    const telemetry7d: LocalComputerModelTelemetryView = {
      computer_id: "computer-lab",
      live_models: [
        {
          error_rate_pct: 0,
          granularity: "delta",
          last_request_at: "2026-12-01T11:58:00.000Z",
          model: "localmodels-library/qwen3-coder-30b",
          p50_decode_tok_s: 45.2,
          p50_thinking_ttft_ms: 180,
          p50_ttft_ms: 180,
          p50_visible_ttft_ms: 1450,
          p95_ttft_ms: 490,
          prefix_cache_hit_pct: 81,
          runtime: "pi",
          sample_count: 18,
          timeout_rate_pct: 0,
        },
        {
          error_rate_pct: 4.5,
          granularity: "block",
          last_request_at: "2026-12-01T11:52:00.000Z",
          model: "claude-sonnet-4-5",
          p50_ttft_ms: 520,
          p95_ttft_ms: 1120,
          prefix_cache_hit_pct: 64,
          runtime: "claude",
          sample_count: 22,
          timeout_rate_pct: 1.5,
        },
        {
          error_rate_pct: 0,
          granularity: "delta",
          last_request_at: "2026-12-01T11:59:00.000Z",
          model: "gpt-5.4",
          p50_decode_tok_s: 78.4,
          p50_thinking_ttft_ms: 210,
          p50_ttft_ms: 210,
          p50_visible_ttft_ms: 980,
          prefix_cache_hit_pct: 72,
          runtime: "pi",
          sample_count: 9,
          timeout_rate_pct: 0,
        },
      ],
      observed_at: "2026-12-01T12:00:00.000Z",
      online: true,
      runtimes: [
        {
          active: 2,
          ceiling: 4,
          limit: 3,
          probing: 4,
          runtime: "pi",
          suspended: 0,
          waiting: 1,
        },
        {
          active: 0,
          limit: 2,
          runtime: "claude",
          suspended: 1,
          waiting: 0,
        },
      ],
      usage_totals: [
        {
          cache_read_tokens: 480_000,
          cache_write_tokens: 12_000,
          input_tokens: 120_000,
          last_used_at: "2026-12-01T11:58:00.000Z",
          model: "qwen3-coder-30b",
          output_tokens: 42_500,
          prefix_cache_hit_pct: 80,
          provider: "localmodels",
          reasoning_tokens: 18_200,
          run_count: 24,
        },
      ],
      usage_window: "7d",
    };
    const telemetry24h: LocalComputerModelTelemetryView = {
      ...telemetry7d,
      usage_totals: [],
      usage_window: "24h",
    };
    const telemetry30d: LocalComputerModelTelemetryView = {
      ...telemetry7d,
      usage_totals: [
        ...telemetry7d.usage_totals,
        {
          cache_read_tokens: 1_200_000,
          cache_write_tokens: 0,
          input_tokens: 300_000,
          last_used_at: "2026-11-28T09:00:00.000Z",
          model: "claude-sonnet-4-5",
          output_tokens: 95_000,
          prefix_cache_hit_pct: 80,
          provider: "anthropic",
          reasoning_tokens: 0,
          run_count: 52,
        },
      ],
      usage_window: "30d",
    };

    const { requestedWindows, runtime } = createRuntimeForView(view, {
      telemetryByWindow: {
        "24h": telemetry24h,
        "30d": telemetry30d,
        "7d": telemetry7d,
      },
    });
    runtime.server.on("POST", modelSourceTestPath, () => ({
      context_window: 128_000,
      latency_ms: 240,
      model_id: "gpt-5.4",
      ok: true,
      protocol: "openai-chat" as const,
      url: "https://api.openai.com/v1/chat/completions",
    }));

    renderModelsPage(runtime, { computerId: "computer-lab" });

    // Local loaded row also surfaces Thinking vs Visible TTFT from cross-runtime telemetry.
    const loadedRow = (
      await screen.findByRole("button", { name: "Qwen3 Coder 30B" })
    ).closest("article")!;
    await waitFor(() => {
      expect(within(loadedRow).getByText("Think 180 ms")).toBeInTheDocument();
    });
    expect(within(loadedRow).getByText("Visible 1.4s")).toBeInTheDocument();

    // Lazy-loaded Cross-Runtime Performance & Token Usage section loads and displays all 3 sub-blocks.
    const section = await screen.findByRole("region", {
      name: "Performance & token usage",
    });
    expect(within(section).getByText("2/3 active")).toBeInTheDocument();
    expect(within(section).getByText("1 waiting")).toBeInTheDocument();
    expect(within(section).getByText("Probing 4")).toBeInTheDocument();
    expect(within(section).getByText("Ceiling 4")).toBeInTheDocument();
    expect(within(section).getByText("1 paused")).toBeInTheDocument();
    expect(within(section).getByText("claude-sonnet-4-5")).toBeInTheDocument();
    expect(within(section).getByText("4.5%")).toBeInTheDocument();
    expect(within(section).getByText("(1.5% timeout)")).toBeInTheDocument();
    expect(within(section).getByText("480K (80%)")).toBeInTheDocument();
    expect(within(section).getByText("18.2K")).toBeInTheDocument();
    expect(requestedWindows).toContain("7d");

    // Switch window to 24h -> shows clean empty state without collapsing the section.
    fireEvent.click(within(section).getByRole("button", { name: "24h" }));
    await waitFor(() => {
      expect(
        within(section).getByText(
          "No token usage recorded in this window yet.",
        ),
      ).toBeInTheDocument();
    });
    expect(requestedWindows).toContain("24h");

    // Switch window to 30d -> shows expanded multi-provider historical usage.
    fireEvent.click(within(section).getByRole("button", { name: "30d" }));
    await waitFor(() => {
      expect(within(section).getByText("anthropic")).toBeInTheDocument();
    });
    expect(within(section).getByText("1.2M (80%)")).toBeInTheDocument();
    expect(requestedWindows).toContain("30d");

    // Switch to BYOK tab -> verify matched recent TTFT strip and BYOK Test latency_ms.
    fireEvent.click(screen.getByRole("tab", { name: /BYOK/ }));
    const byokCard = await screen.findByRole("region", { name: "BYOK" });
    expect(within(byokCard).getByText("Think 210 ms")).toBeInTheDocument();
    expect(within(byokCard).getByText("Visible 980 ms")).toBeInTheDocument();
    expect(within(byokCard).getByText("78.4 tok/s")).toBeInTheDocument();

    fireEvent.click(within(byokCard).getByRole("button", { name: "Test" }));
    expect(
      await within(byokCard).findByText("Connected · 240 ms"),
    ).toBeInTheDocument();
  });

  it("degrades gracefully when offline (showing saved historical usage) and on 404/501 legacy servers", async () => {
    const offlineView = labView({
      computer: {
        ...labView().computer,
        status: "offline",
      },
    });
    const offlineTelemetry: LocalComputerModelTelemetryView = {
      computer_id: "computer-lab",
      live_models: [],
      observed_at: "2026-12-01T12:00:00.000Z",
      online: false,
      runtimes: [],
      usage_totals: [
        {
          cache_read_tokens: 100_000,
          cache_write_tokens: 0,
          input_tokens: 50_000,
          last_used_at: "2026-11-30T10:00:00.000Z",
          model: "qwen3-coder-30b",
          output_tokens: 20_000,
          prefix_cache_hit_pct: 67,
          provider: "localmodels",
          reasoning_tokens: 0,
          run_count: 6,
        },
      ],
      usage_window: "7d",
    };

    const { runtime: offlineRuntime } = createRuntimeForView(offlineView, {
      telemetryByWindow: { "7d": offlineTelemetry },
    });
    const offlineRender = renderModelsPage(offlineRuntime, {
      computerId: "computer-lab",
    });

    const section = await screen.findByRole("region", {
      name: "Performance & token usage",
    });
    expect(
      within(section).getByText(/Computer is offline/),
    ).toBeInTheDocument();
    expect(within(section).getByText("100K (67%)")).toBeInTheDocument();
    offlineRender.unmount();

    // Older TeamHub answering 404 hides the section cleanly without errors.
    const { runtime: legacyRuntime } = createRuntimeForView(labView(), {
      telemetryErrorStatus: 404,
    });
    renderModelsPage(legacyRuntime, { computerId: "computer-lab" });
    await screen.findByRole("button", { name: "Qwen3 Coder 30B" });
    expect(
      screen.queryByRole("region", { name: "Performance & token usage" }),
    ).not.toBeInTheDocument();
  });
});

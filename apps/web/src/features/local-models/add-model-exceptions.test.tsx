import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { translate } from "@/i18n/language";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";
import { teamHubErrorResponse } from "@/test/teamhub-test-server";

import { AddModelModal } from "./add-model-modal";
import { parseAddModelInput } from "./custom-model-fit";
import { customModelsMessages as cm } from "./custom-models.messages";
import type {
  CustomModelDownloadInput,
  CustomModelProbeRequest,
  CustomModelProbeResponse,
  CustomModelQuantVariant,
  CustomModelSearchRequest,
  CustomModelSearchResultItem,
} from "./custom-models-queries";
import { localModelsMessages as m } from "./local-models.messages";
import type { LocalModelsView } from "./local-models-queries";
import {
  gb,
  localModel,
  macView,
  memoryPool,
  modelView,
} from "./local-models-test-support";

const tenantId = "tenant-northstar";
const searchPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/custom/search";
const probePath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/custom/probe";
const downloadPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/custom/download";
const discoverPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/discover";
const rootsPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/roots";

afterEach(() => {
  cleanup();
});

function makeView(models: LocalModelsView["models"] = []): LocalModelsView {
  const base = macView();
  return macView({
    computer: {
      ...base.computer,
      host: {
        ...base.computer.host!,
        disk_free_bytes: gb(150),
        ram_total_bytes: gb(24),
      },
    },
    models,
    pools: [memoryPool("unified", 24)],
  });
}

function makeVariant(
  overrides: Partial<CustomModelQuantVariant> &
    Pick<
      CustomModelQuantVariant,
      "id" | "label" | "quant" | "total_download_bytes"
    >,
): CustomModelQuantVariant {
  const weightsBytes =
    overrides.weights_bytes ?? overrides.total_download_bytes;
  return {
    already_installed: false,
    bits_per_weight: 4.5,
    custom_model_id: `custom:hf:${overrides.id}`,
    disk_ok: true,
    disk_required_bytes: Math.ceil(overrides.total_download_bytes * 1.1),
    estimated_memory_bytes: Math.round(weightsBytes * 1.2 + gb(0.8)),
    files: [{ path: `${overrides.id}.gguf`, size_bytes: weightsBytes }],
    memory_estimate_basis: "gguf_header",
    memory_status: "comfortable",
    mmproj_bytes: 0,
    shard_count: 1,
    sharded: false,
    weights_bytes: weightsBytes,
    ...overrides,
  };
}

function makeProbeReady(
  repoId: string,
  title: string,
  variants: CustomModelQuantVariant[],
): CustomModelProbeResponse {
  return {
    host: {
      arch: "arm64",
      disk_free_bytes: gb(150),
      platform: "darwin",
      pool_hard_ceiling_bytes: gb(24),
      pool_soft_budget_bytes: gb(18.7),
      pool_total_bytes: gb(24),
      supported_formats: ["gguf"],
    },
    outcome: "ready",
    quant_variants: variants,
    recommended_variant_id: variants[0]?.id,
    repo: {
      format: "gguf",
      hub: "huggingface",
      owner: repoId.split("/")[0] ?? "unsloth",
      repo_id: repoId,
      revision: "main",
      title,
      url: `https://huggingface.co/${repoId}`,
    },
  };
}

function setupModal(options?: {
  initialInput?: string;
  offline?: boolean;
  onDownload?: (body: CustomModelDownloadInput) => Response | Promise<Response>;
  onProbe?: (
    body: CustomModelProbeRequest,
    signal: AbortSignal,
  ) => Response | Promise<Response>;
  onSearch?: (
    body: CustomModelSearchRequest,
    signal: AbortSignal,
  ) => Response | Promise<Response>;
  view?: LocalModelsView;
}) {
  const runtime = createTestTeamHubRuntime();
  const searches: CustomModelSearchRequest[] = [];
  const probes: CustomModelProbeRequest[] = [];
  const downloads: CustomModelDownloadInput[] = [];
  const onClose = vi.fn();
  const onDownloadStarted = vi.fn();

  runtime.server
    .on("POST", searchPath, ({ body, request }) => {
      const req = body as CustomModelSearchRequest;
      searches.push(req);
      if (options?.onSearch) return options.onSearch(req, request.signal);
      return Response.json({ results: [], warnings: [] });
    })
    .on("POST", probePath, ({ body, request }) => {
      const req = body as CustomModelProbeRequest;
      probes.push(req);
      if (options?.onProbe) return options.onProbe(req, request.signal);
      return Response.json({ outcome: "not_found" });
    })
    .on("POST", downloadPath, ({ body }) => {
      const req = body as CustomModelDownloadInput;
      downloads.push(req);
      if (options?.onDownload) return options.onDownload(req);
      return Response.json(
        {
          action: "custom_download",
          computer_id: "computer-mac",
          model_id: `custom:hf:${req.repo_id}:${req.variant_id}`,
        },
        { status: 202 },
      );
    })
    .on("POST", discoverPath, () =>
      Response.json({
        candidates: [],
        host: {
          arch: "arm64",
          gpu_supported: true,
          platform: "darwin",
          pool_hard_ceiling_bytes: gb(24),
          pool_soft_budget_bytes: gb(18),
          pool_total_bytes: gb(24),
        },
        mode: "auto",
        scanned_at: "2026-12-30T10:00:00Z",
        sources: [],
        truncated: false,
        warnings: [],
      }),
    )
    .on("POST", rootsPath, () => Response.json({ max_roots: 16, roots: [] }));

  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const view = options?.view ?? makeView();
  const renderWith = (offline: boolean) => (
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <AddModelModal
          initialInput={options?.initialInput}
          offline={offline}
          onClose={onClose}
          onDownloadStarted={onDownloadStarted}
          tenantId={tenantId}
          view={view}
        />
      </TeamHubRuntimeProvider>
    </QueryClientProvider>
  );

  const rendered = render(renderWith(options?.offline ?? false));
  return {
    ...rendered,
    downloads,
    onClose,
    probes,
    rerenderOffline: (nextOffline: boolean) =>
      rendered.rerender(renderWith(nextOffline)),
    searches,
  };
}

describe("AddModelModal Download exception scenarios", () => {
  it("parses hf-mirror.com, /tree/<rev>, trailing slashes, query params, and rejects reserved HF prefixes", () => {
    expect(
      parseAddModelInput("https://hf-mirror.com/unsloth/Qwen3-8B-GGUF/"),
    ).toMatchObject({
      fromUrl: true,
      hub: "huggingface",
      mode: "repo",
      repoId: "unsloth/Qwen3-8B-GGUF",
    });

    expect(
      parseAddModelInput(
        "https://huggingface.co/unsloth/Qwen3-8B-GGUF/tree/quant-v2?tab=readme",
      ),
    ).toMatchObject({
      fileName: undefined,
      fromUrl: true,
      hub: "huggingface",
      mode: "repo",
      repoId: "unsloth/Qwen3-8B-GGUF",
      revision: "quant-v2",
    });

    expect(
      parseAddModelInput(
        "https://modelscope.cn/models/Qwen/Qwen3-8B-GGUF/tree/master?utm=1",
      ),
    ).toMatchObject({
      fromUrl: true,
      hub: "modelscope",
      mode: "repo",
      repoId: "Qwen/Qwen3-8B-GGUF",
      revision: "master",
    });

    expect(
      parseAddModelInput("https://huggingface.co/models/owner/repo"),
    ).toMatchObject({
      fromUrl: true,
      hub: "huggingface",
      mode: "repo",
      repoId: "owner/repo",
    });

    for (const reserved of [
      "https://huggingface.co/datasets/org/my-dataset",
      "https://huggingface.co/spaces/org/demo",
      "https://huggingface.co/docs/transformers/index",
      "https://huggingface.co/collections/org/list",
      "https://huggingface.co/organizations/org/settings",
      "https://huggingface.co/models/foo",
    ]) {
      expect(parseAddModelInput(reserved)).toEqual({
        mode: "search",
        query: reserved,
      });
    }
  });

  it("clamps overlong and multi-byte search queries to 256 characters before sending to search", async () => {
    const ctx = setupModal();
    const input = await screen.findByLabelText(translate(cm.inputLabel));
    const longCjk = "\u6a21".repeat(300);
    fireEvent.change(input, { target: { value: longCjk } });
    fireEvent.submit(input.closest("form")!);

    await waitFor(() =>
      expect(ctx.searches.some((req) => req.query?.length === 256)).toBe(true),
    );
    expect(ctx.searches.every((req) => (req.query?.length ?? 0) <= 256)).toBe(
      true,
    );
  });

  it("ignores Enter submit during IME composition on search and gated token inputs", async () => {
    const ctx = setupModal({
      onProbe: () =>
        Response.json({
          access_reason: "gated",
          hub: "huggingface",
          hub_http_status: 401,
          outcome: "gated",
        }),
    });
    const input = await screen.findByLabelText(translate(cm.inputLabel));
    fireEvent.change(input, { target: { value: "meta-llama/Llama-4-GGUF" } });

    const composingEnter = new KeyboardEvent("keydown", {
      bubbles: true,
      cancelable: true,
      key: "Enter",
    });
    Object.defineProperty(composingEnter, "isComposing", { value: true });
    input.dispatchEvent(composingEnter);
    expect(composingEnter.defaultPrevented).toBe(true);
    expect(ctx.probes).toHaveLength(0);

    fireEvent.submit(input.closest("form")!);
    const tokenInput = await screen.findByLabelText(translate(cm.tokenLabel));
    fireEvent.change(tokenInput, { target: { value: "hf_secret_123" } });

    const tokenComposingEnter = new KeyboardEvent("keydown", {
      bubbles: true,
      cancelable: true,
      key: "Enter",
    });
    Object.defineProperty(tokenComposingEnter, "isComposing", { value: true });
    tokenInput.dispatchEvent(tokenComposingEnter);
    expect(tokenComposingEnter.defaultPrevented).toBe(true);
    expect(ctx.probes).toHaveLength(1);
  });

  it("aborts stale search queries on rapid keyword switching so older responses never overwrite newer results", async () => {
    const resolvers = new Map<string, () => void>();
    const abortedQueries: string[] = [];

    setupModal({
      onSearch: (req, signal) => {
        const q = req.query ?? "";
        signal.addEventListener("abort", () => abortedQueries.push(q));
        if (q === "alpha") {
          return new Promise<Response>((resolve) => {
            resolvers.set(q, () =>
              resolve(
                Response.json({
                  results: [
                    {
                      compatible: true,
                      downloads: 9000,
                      format: "gguf",
                      gated: false,
                      hub: "huggingface",
                      likes: 10,
                      owner: "org",
                      repo_id: "org/Alpha-Stale-GGUF",
                      title: "Alpha-Stale-GGUF",
                      url: "https://huggingface.co/org/Alpha-Stale-GGUF",
                    },
                  ],
                  warnings: [],
                }),
              ),
            );
          });
        }
        if (q === "beta") {
          return Response.json({
            results: [
              {
                compatible: true,
                downloads: 5000,
                format: "gguf",
                gated: false,
                hub: "huggingface",
                likes: 10,
                owner: "org",
                repo_id: "org/Beta-Fresh-GGUF",
                title: "Beta-Fresh-GGUF",
                url: "https://huggingface.co/org/Beta-Fresh-GGUF",
              },
            ],
            warnings: [],
          });
        }
        return Response.json({ results: [], warnings: [] });
      },
    });

    const input = await screen.findByLabelText(translate(cm.inputLabel));
    fireEvent.change(input, { target: { value: "alpha" } });
    fireEvent.submit(input.closest("form")!);
    await waitFor(() => expect(resolvers.has("alpha")).toBe(true));

    fireEvent.change(input, { target: { value: "beta" } });
    fireEvent.submit(input.closest("form")!);

    expect(await screen.findByText("Beta-Fresh")).toBeVisible();
    expect(abortedQueries).toContain("alpha");

    resolvers.get("alpha")?.();
    await waitFor(() =>
      expect(screen.queryByText("Alpha-Stale")).not.toBeInTheDocument(),
    );
  });

  it("shows rate-limit warning banner when search returns 200 with empty results and RATE_LIMITED warning", async () => {
    setupModal({
      onSearch: () =>
        Response.json({
          results: [],
          warnings: [
            {
              code: "RATE_LIMITED",
              detail: "429 Too Many Requests",
              hub: "huggingface",
            },
          ],
        }),
    });

    expect(
      await screen.findByText(translate(cm.searchRateLimited)),
    ).toBeVisible();
    expect(
      screen.queryByText(translate(cm.noSearchResults)),
    ).not.toBeInTheDocument();
  });

  it("treats informational HUB_FALLBACK warning as normal empty search results rather than a search error", async () => {
    setupModal({
      onSearch: () =>
        Response.json({
          results: [],
          warnings: [
            {
              code: "HUB_FALLBACK",
              detail: "fell back",
              hub: "huggingface",
            },
          ],
        }),
    });

    expect(
      await screen.findByText(translate(cm.noSearchResults)),
    ).toBeVisible();
    expect(
      screen.queryByText(translate(cm.searchFailed)),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByText(translate(cm.searchRateLimited)),
    ).not.toBeInTheDocument();
  });

  it("maps structured custom/download and probe error codes instead of generic copy", async () => {
    const cases: {
      readonly code: string;
      readonly detail?: string;
      readonly expected: string;
      readonly status: number;
    }[] = [
      {
        code: "LOCAL_MODEL_UNSUPPORTED_ARCHITECTURE",
        expected: translate(m.errorUnsupportedArchitecture),
        status: 409,
      },
      {
        code: "LOCAL_MODEL_JOB_RUNNING",
        expected: translate(m.refusalJobRunning),
        status: 409,
      },
      {
        code: "LOCAL_MODEL_INVALID_STATE",
        detail: "This custom variant is already installed.",
        expected: "This custom variant is already installed.",
        status: 409,
      },
      {
        code: "LOCAL_MODEL_HUB_AUTH_REQUIRED",
        expected: translate(m.errorHubAuthRequired),
        status: 409,
      },
      {
        code: "LOCAL_COMPUTER_OFFLINE",
        expected: translate(m.refusalOffline),
        status: 503,
      },
      {
        code: "LOCAL_MODEL_DISK_INSUFFICIENT",
        expected: translate(cm.blockedDiskHintSimple),
        status: 409,
      },
      {
        code: "LOCAL_MODEL_ACTION_UNCONFIRMED",
        expected: translate(m.refusalUnconfirmed),
        status: 504,
      },
    ];

    let caseIndex = 0;
    const ctx = setupModal({
      initialInput: "https://huggingface.co/openbmb/MiniCPM-o-5_5-GGUF",
      onDownload: () => {
        const current = cases[caseIndex++]!;
        return current.detail
          ? Response.json(
              {
                error: {
                  code: current.code,
                  details: [{ field: "detail", reason: current.detail }],
                  message: "backend refusal",
                  request_id: "req-err",
                },
              },
              { status: current.status },
            )
          : teamHubErrorResponse(
              current.status,
              current.code,
              "backend refusal",
            );
      },
      onProbe: () =>
        Response.json(
          makeProbeReady("openbmb/MiniCPM-o-5_5-GGUF", "MiniCPM-o-5_5-GGUF", [
            makeVariant({
              id: "Q4_K_M",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(5),
            }),
          ]),
        ),
    });

    const dlBtn = await screen.findByRole("button", { name: "Download" });
    for (const current of cases) {
      fireEvent.click(dlBtn);
      expect(await screen.findByText(current.expected)).toBeVisible();
      expect(
        screen.queryByText(translate(cm.downloadFailed)),
      ).not.toBeInTheDocument();
    }
    expect(ctx.onClose).not.toHaveBeenCalled();

    // Probe structured timeout error also surfaces clear unconfirmed copy.
    cleanup();
    setupModal({
      initialInput: "https://huggingface.co/openbmb/MiniCPM-o-5_5-GGUF",
      onProbe: () =>
        teamHubErrorResponse(
          504,
          "LOCAL_MODEL_ACTION_UNCONFIRMED",
          "timed out",
        ),
    });
    expect(
      await screen.findByText(translate(m.refusalUnconfirmed)),
    ).toBeVisible();
  });

  it("prevents duplicate download when variant is already installed or downloading, while allowing retry for failed models", async () => {
    const installedView = makeView([
      modelView(
        localModel({
          custom: {
            format: "gguf",
            hub: "huggingface",
            repo_id: "unsloth/Qwen3-8B-GGUF",
            shard_count: 1,
            standby_on_restart: true,
            variant_id: "Q4_K_M",
          },
          id: "custom-qwen3:Q4_K_M",
          name: "Qwen3 8B",
          origin: "custom",
          state: "idle",
        }),
      ),
      modelView(
        localModel({
          custom: {
            format: "gguf",
            hub: "huggingface",
            repo_id: "unsloth/Qwen3-8B-GGUF",
            shard_count: 1,
            standby_on_restart: true,
            variant_id: "Q8_0",
          },
          id: "custom-qwen3:Q8_0",
          name: "Qwen3 8B",
          origin: "custom",
          state: "downloading",
        }),
      ),
      modelView(
        localModel({
          custom: {
            format: "gguf",
            hub: "huggingface",
            repo_id: "unsloth/Qwen3-8B-GGUF",
            shard_count: 1,
            standby_on_restart: true,
            variant_id: "Q5_K_M",
          },
          error: { code: "DOWNLOAD_FAILED" },
          id: "custom-qwen3:Q5_K_M",
          name: "Qwen3 8B",
          origin: "custom",
          state: "failed",
        }),
      ),
    ]);

    const variants = [
      makeVariant({
        custom_model_id: "custom-qwen3:Q4_K_M",
        id: "Q4_K_M",
        label: "Q4_K_M",
        quant: "Q4_K_M",
        total_download_bytes: gb(5),
      }),
      makeVariant({
        custom_model_id: "custom-qwen3:Q5_K_M",
        id: "Q5_K_M",
        label: "Q5_K_M",
        quant: "Q5_K_M",
        total_download_bytes: gb(6),
      }),
      makeVariant({
        custom_model_id: "custom-qwen3:Q8_0",
        id: "Q8_0",
        label: "Q8_0",
        quant: "Q8_0",
        total_download_bytes: gb(8),
      }),
    ];

    const ctx = setupModal({
      onProbe: () =>
        Response.json(
          makeProbeReady("unsloth/Qwen3-8B-GGUF", "Qwen3-8B-GGUF", variants),
        ),
      onSearch: () =>
        Response.json({
          results: [
            {
              compatible: true,
              downloads: 12000,
              format: "gguf",
              gated: false,
              hub: "huggingface",
              likes: 40,
              owner: "unsloth",
              repo_id: "unsloth/Qwen3-8B-GGUF",
              title: "Qwen3-8B-GGUF",
              url: "https://huggingface.co/unsloth/Qwen3-8B-GGUF",
            },
          ],
          warnings: [],
        }),
      view: installedView,
    });

    // Clicking Download on an already-installed search result falls through to guardrail card instead of auto-downloading.
    const rowBtn = await screen.findByRole("button", {
      name: "Download Qwen3-8B",
    });
    fireEvent.click(rowBtn);

    expect(
      await screen.findByText(translate(cm.statusAlreadyAdded)),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: translate(cm.actionAdded) }),
    ).toBeDisabled();
    expect(ctx.downloads).toHaveLength(0);

    // Switch to downloading variant -> disabled Downloading button.
    fireEvent.click(screen.getByRole("button", { expanded: false }));
    const options = screen.getAllByRole("option");
    fireEvent.click(options[2]!);
    expect(screen.getByText(translate(cm.statusDownloading))).toBeVisible();
    expect(
      screen.getByRole("button", {
        name: translate(cm.actionDownloadingInProgress),
      }),
    ).toBeDisabled();

    // Switch to failed variant -> Download button is enabled for retry.
    fireEvent.click(screen.getByRole("button", { expanded: false }));
    fireEvent.click(screen.getAllByRole("option")[1]!);
    expect(screen.getByRole("button", { name: "Download" })).toBeEnabled();
  });

  it("blocks concurrent downloads across search rows and rapid double-clicks on ready card", async () => {
    let finishDownload!: () => void;
    const items: CustomModelSearchResultItem[] = [
      {
        compatible: true,
        downloads: 50000,
        format: "gguf",
        gated: false,
        hub: "huggingface",
        likes: 100,
        owner: "unsloth",
        repo_id: "unsloth/First-Model-GGUF",
        title: "First-Model-GGUF",
        url: "https://huggingface.co/unsloth/First-Model-GGUF",
      },
      {
        compatible: true,
        downloads: 40000,
        format: "gguf",
        gated: false,
        hub: "huggingface",
        likes: 80,
        owner: "unsloth",
        repo_id: "unsloth/Second-Model-GGUF",
        title: "Second-Model-GGUF",
        url: "https://huggingface.co/unsloth/Second-Model-GGUF",
      },
    ];

    const ctx = setupModal({
      onDownload: () =>
        new Promise<Response>((resolve) => {
          finishDownload = () =>
            resolve(
              Response.json(
                {
                  action: "custom_download",
                  computer_id: "computer-mac",
                  model_id: "custom:hf:first",
                },
                { status: 202 },
              ),
            );
        }),
      onProbe: () =>
        Response.json(
          makeProbeReady("Unsloth/First-Model-GGUF", "First-Model-GGUF", [
            makeVariant({
              id: "Q4_K_M",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(4),
            }),
          ]),
        ),
      onSearch: () => Response.json({ results: items, warnings: [] }),
    });

    const firstBtn = await screen.findByRole("button", {
      name: "Download First-Model",
    });
    const secondBtn = screen.getByRole("button", {
      name: "Download Second-Model",
    });

    fireEvent.click(firstBtn);
    await waitFor(() => expect(ctx.downloads).toHaveLength(1));

    // Both search rows are disabled while downloadMutation is in flight.
    expect(firstBtn).toBeDisabled();
    expect(secondBtn).toBeDisabled();
    fireEvent.click(secondBtn);
    expect(ctx.downloads).toHaveLength(1);

    finishDownload();
    await waitFor(() => expect(ctx.onClose).toHaveBeenCalledOnce());

    // Rapid double-click on ProbeGuardrailCard ready Download button also fires only one request.
    cleanup();
    let finishReadyDownload!: () => void;
    const readyCtx = setupModal({
      initialInput: "https://huggingface.co/unsloth/First-Model-GGUF",
      onDownload: () =>
        new Promise<Response>((resolve) => {
          finishReadyDownload = () =>
            resolve(
              Response.json(
                {
                  action: "custom_download",
                  computer_id: "computer-mac",
                  model_id: "custom:hf:first",
                },
                { status: 202 },
              ),
            );
        }),
      onProbe: () =>
        Response.json(
          makeProbeReady("unsloth/First-Model-GGUF", "First-Model-GGUF", [
            makeVariant({
              id: "Q4_K_M",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(4),
            }),
          ]),
        ),
    });

    const readyBtn = await screen.findByRole("button", { name: "Download" });
    fireEvent.click(readyBtn);
    fireEvent.click(readyBtn);
    await waitFor(() => expect(readyCtx.downloads).toHaveLength(1));
    expect(readyBtn).toBeDisabled();

    finishReadyDownload();
    await waitFor(() => expect(readyCtx.onClose).toHaveBeenCalledOnce());
  });

  it("preserves fileName and revision when unlocking a gated file URL and trims access tokens", async () => {
    const fileUrl =
      "https://huggingface.co/meta-llama/Llama-4-GGUF/blob/rev-2/Llama-4-Q4_K_M.gguf";
    const ctx = setupModal({
      initialInput: fileUrl,
      onProbe: (req) => {
        if (!req.token) {
          return Response.json({
            access_reason: "gated",
            hub: "huggingface",
            hub_http_status: 401,
            outcome: "gated",
          });
        }
        return Response.json(
          makeProbeReady("meta-llama/Llama-4-GGUF", "Llama-4-GGUF", [
            makeVariant({
              files: [{ path: "Llama-4-Q4_K_M.gguf", size_bytes: gb(5) }],
              id: "Q4_K_M",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(5),
            }),
          ]),
        );
      },
    });

    const tokenInput = await screen.findByLabelText(translate(cm.tokenLabel));
    const continueBtn = screen.getByRole("button", {
      name: translate(cm.tokenContinue),
    });

    // Whitespace-only token keeps Continue disabled and cannot submit.
    fireEvent.change(tokenInput, { target: { value: "   " } });
    expect(continueBtn).toBeDisabled();
    fireEvent.submit(tokenInput.closest("form")!);
    expect(ctx.probes).toHaveLength(1);

    // Valid token with leading/trailing spaces is trimmed and preserves fileName + revision.
    fireEvent.change(tokenInput, { target: { value: "  hf_valid_tok  " } });
    expect(continueBtn).toBeEnabled();
    fireEvent.submit(tokenInput.closest("form")!);

    expect(
      await screen.findByText(translate(cm.fitsComputerSimple)),
    ).toBeVisible();
    expect(ctx.probes[1]).toMatchObject({
      file_name: "Llama-4-Q4_K_M.gguf",
      hub: "huggingface",
      revision: "rev-2",
      target: fileUrl,
      token: "hf_valid_tok",
    });
  });

  it("aborts in-flight probe on offline transition and clears stale downloadError on tab switch", async () => {
    let probeAborted = false;
    const ctx = setupModal({
      onDownload: () =>
        teamHubErrorResponse(409, "LOCAL_MODEL_JOB_RUNNING", "busy"),
      onProbe: (req, signal) => {
        if (req.target.includes("Slow-Repo")) {
          return new Promise<Response>((_resolve, reject) => {
            signal.addEventListener("abort", () => {
              probeAborted = true;
              reject(new DOMException("Aborted", "AbortError"));
            });
          });
        }
        return Response.json(
          makeProbeReady("openbmb/MiniCPM-o-5_5-GGUF", "MiniCPM-o-5_5-GGUF", [
            makeVariant({
              id: "Q4_K_M",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(5),
            }),
          ]),
        );
      },
      onSearch: () =>
        Response.json({
          results: [
            {
              compatible: true,
              downloads: 12000,
              format: "gguf",
              gated: false,
              hub: "huggingface",
              likes: 40,
              owner: "openbmb",
              repo_id: "openbmb/MiniCPM-o-5_5-GGUF",
              title: "MiniCPM-o-5_5-GGUF",
              url: "https://huggingface.co/openbmb/MiniCPM-o-5_5-GGUF",
            },
          ],
          warnings: [],
        }),
    });

    // Trigger download error from search-row auto-download while inspection stays idle (SegmentedTabs remains visible),
    // then switch directly to From this computer WITHOUT clicking clearInput -> stale downloadError clears.
    const rowBtn = await screen.findByRole("button", {
      name: "Download MiniCPM-o-5_5",
    });
    fireEvent.click(rowBtn);
    expect(
      await screen.findByText(translate(m.refusalJobRunning)),
    ).toBeVisible();

    fireEvent.click(
      screen.getByRole("tab", { name: translate(cm.tabFromComputer) }),
    );
    fireEvent.click(
      screen.getByRole("tab", { name: translate(cm.tabDownload) }),
    );
    expect(
      screen.queryByText(translate(m.refusalJobRunning)),
    ).not.toBeInTheDocument();

    // Start slow probe, then transition offline -> probe aborts cleanly.
    const input = screen.getByLabelText(translate(cm.inputLabel));
    fireEvent.change(input, {
      target: { value: "https://huggingface.co/org/Slow-Repo-GGUF" },
    });
    await waitFor(() =>
      expect(ctx.probes.some((p) => p.target.includes("Slow-Repo"))).toBe(true),
    );
    ctx.rerenderOffline(true);
    await waitFor(() => expect(probeAborted).toBe(true));
    expect(screen.getByText(translate(cm.offlineNotice))).toBeVisible();
  });
});

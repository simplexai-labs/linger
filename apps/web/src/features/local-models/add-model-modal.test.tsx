import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { StrictMode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";
import { teamHubErrorResponse } from "@/test/teamhub-test-server";

import { AddModelModal } from "./add-model-modal";
import type {
  CustomModelDownloadInput,
  CustomModelProbeRequest,
  CustomModelProbeResponse,
  CustomModelQuantVariant,
  CustomModelSearchRequest,
  CustomModelSearchResultItem,
} from "./custom-models-queries";
import { gb, macView, memoryPool } from "./local-models-test-support";

const tenantId = "tenant-northstar";
const searchPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/custom/search";
const probePath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/custom/probe";
const downloadPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/custom/download";

function mac24View() {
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

function probeReady(
  repoId: string,
  title: string,
  variants: CustomModelQuantVariant[],
  recommendedVariantId?: string,
  hostOverrides?: Partial<NonNullable<CustomModelProbeResponse["host"]>>,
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
      ...hostOverrides,
    },
    outcome: "ready",
    quant_variants: variants,
    recommended_variant_id: recommendedVariantId ?? variants[0]?.id,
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
  onSearch?: (body: CustomModelSearchRequest) => Response;
  strictMode?: boolean;
}) {
  const runtime = createTestTeamHubRuntime();
  const searches: CustomModelSearchRequest[] = [];
  const probes: CustomModelProbeRequest[] = [];
  const downloads: CustomModelDownloadInput[] = [];
  const onClose = vi.fn();
  const onDownloadStarted = vi.fn();

  runtime.server
    .on("POST", searchPath, ({ body }) => {
      const req = body as CustomModelSearchRequest;
      searches.push(req);
      if (options?.onSearch) return options.onSearch(req);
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
    });

  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  const modal = (
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <AddModelModal
          initialInput={options?.initialInput}
          offline={options?.offline ?? false}
          onClose={onClose}
          onDownloadStarted={onDownloadStarted}
          tenantId={tenantId}
          view={mac24View()}
        />
      </TeamHubRuntimeProvider>
    </QueryClientProvider>
  );
  const rendered = render(
    options?.strictMode ? <StrictMode>{modal}</StrictMode> : modal,
  );

  return {
    downloads,
    onClose,
    onDownloadStarted,
    probes,
    runtime,
    searches,
    unmount: rendered.unmount,
  };
}

afterEach(() => {
  cleanup();
});

describe("AddModelModal", () => {
  it("shows popularity-sorted search results without guessed sizes, probes oversized models on click, and auto-downloads on good probe", async () => {
    const items: CustomModelSearchResultItem[] = [
      {
        compatible: true,
        downloads: 900_000,
        format: "gguf",
        gated: false,
        hub: "huggingface",
        likes: 2_100,
        owner: "unsloth",
        repo_id: "unsloth/Qwen3-0.6B-GGUF",
        title: "Qwen3 0.6B GGUF",
        url: "https://huggingface.co/unsloth/Qwen3-0.6B-GGUF",
      },
      {
        compatible: true,
        downloads: 400_000,
        format: "gguf",
        gated: false,
        hub: "huggingface",
        likes: 4_800,
        owner: "unsloth",
        repo_id: "unsloth/Qwen3-14B-GGUF",
        title: "Qwen3 14B GGUF",
        url: "https://huggingface.co/unsloth/Qwen3-14B-GGUF",
      },
      {
        compatible: true,
        downloads: 500_000,
        format: "gguf",
        gated: false,
        hub: "huggingface",
        likes: 3_200,
        owner: "unsloth",
        repo_id: "unsloth/Qwen3-72B-GGUF",
        title: "Qwen3 72B GGUF",
        url: "https://huggingface.co/unsloth/Qwen3-72B-GGUF",
      },
    ];

    const ctx = setupModal({
      onProbe: ({ target }) => {
        if (target.includes("72B")) {
          return Response.json(
            probeReady("unsloth/Qwen3-72B-GGUF", "Qwen3 72B GGUF", [
              makeVariant({
                estimated_memory_bytes: gb(44),
                id: "q4_k_m",
                label: "Q4_K_M",
                memory_status: "exceeds",
                quant: "Q4_K_M",
                total_download_bytes: gb(43),
              }),
            ]),
          );
        }
        return Response.json(
          probeReady("unsloth/Qwen3-14B-GGUF", "Qwen3 14B GGUF", [
            makeVariant({
              id: "q4_k_m",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(9.0),
            }),
          ]),
        );
      },
      onSearch: () => Response.json({ results: items, warnings: [] }),
    });

    // No token input, guessed GB sizes, Best match pill, or fake Too large fold.
    expect(screen.queryByLabelText("Access token")).not.toBeInTheDocument();

    const resultsBox = await screen.findByText("Qwen3 14B");
    expect(resultsBox).toBeVisible();
    expect(screen.queryByText("Best match")).not.toBeInTheDocument();
    expect(
      screen.queryByText(/Too large for this computer \(/),
    ).not.toBeInTheDocument();
    expect(screen.getByText("unsloth · 900K downloads")).toBeVisible();

    // Clicking Download on Qwen3 72B runs Kit's live probe and shows real blocked guardrail.
    fireEvent.click(screen.getByRole("button", { name: "Download Qwen3 72B" }));
    expect(
      await screen.findByText(
        "Too large for this computer. Choose a smaller model.",
      ),
    ).toBeVisible();
    expect(screen.getByRole("button", { name: "Too large" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Back to results" }));

    // Clicking Download on Qwen3 14B runs a silent probe and starts download immediately.
    fireEvent.click(
      await screen.findByRole("button", { name: "Download Qwen3 14B" }),
    );
    await waitFor(() => expect(ctx.probes).toHaveLength(2));
    await waitFor(() => expect(ctx.downloads).toHaveLength(1));
    expect(ctx.downloads[0]).toMatchObject({
      hub: "huggingface",
      repo_id: "unsloth/Qwen3-14B-GGUF",
      variant_id: "q4_k_m",
    });
    expect(ctx.onDownloadStarted).toHaveBeenCalledTimes(1);
    expect(ctx.onClose).toHaveBeenCalledTimes(1);
  });

  it("falls through to guardrail card instead of auto-downloading when silent search probe finds tight fit", async () => {
    const ctx = setupModal({
      onProbe: () =>
        Response.json(
          probeReady("unsloth/Qwen3-32B-GGUF", "Qwen3 32B GGUF", [
            makeVariant({
              estimated_memory_bytes: gb(21.5),
              id: "q4_k_m",
              label: "Q4_K_M",
              memory_status: "tight",
              quant: "Q4_K_M",
              total_download_bytes: gb(19.8),
            }),
          ]),
        ),
      onSearch: () =>
        Response.json({
          results: [
            {
              compatible: true,
              default_quant: {
                id: "q4_k_m",
                label: "Q4_K_M",
                size_bytes: gb(19.8),
              },
              downloads: 400_000,
              format: "gguf",
              gated: false,
              hub: "huggingface",
              likes: 3_000,
              owner: "unsloth",
              repo_id: "unsloth/Qwen3-32B-GGUF",
              title: "Qwen3 32B GGUF",
              url: "https://huggingface.co/unsloth/Qwen3-32B-GGUF",
            },
          ],
          warnings: [],
        }),
    });

    fireEvent.click(
      await screen.findByRole("button", { name: "Download Qwen3 32B" }),
    );
    expect(
      await screen.findByText("May be slow on this computer"),
    ).toBeVisible();
    expect(ctx.downloads).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: "Download anyway" }));
    await waitFor(() => expect(ctx.downloads).toHaveLength(1));
    expect(ctx.downloads[0]?.force_memory).toBe(true);
  });

  it("auto-probes pasted URLs, allows optional Change size selection, and renders all 4 guardrail states", async () => {
    const q4 = makeVariant({
      id: "q4_k_m",
      label: "Q4_K_M",
      quant: "Q4_K_M",
      total_download_bytes: gb(9.0),
    });
    const q8 = makeVariant({
      estimated_memory_bytes: gb(21.5),
      id: "q8_0",
      label: "Q8_0",
      memory_status: "tight",
      quant: "Q8_0",
      total_download_bytes: gb(16.0),
    });
    const f16 = makeVariant({
      estimated_memory_bytes: gb(34.0),
      id: "f16",
      label: "F16",
      memory_status: "exceeds",
      quant: "F16",
      total_download_bytes: gb(28.0),
    });

    const ctx = setupModal({
      onProbe: ({ target }) => {
        if (target.includes("SmolLM2")) {
          return Response.json(
            probeReady("bartowski/SmolLM2-135M-Instruct-GGUF", "SmolLM2 135M", [
              makeVariant({
                id: "q4_k_m",
                label: "Q4_K_M",
                quant: "Q4_K_M",
                total_download_bytes: gb(0.1),
              }),
            ]),
          );
        }
        if (target.includes("70B")) {
          return Response.json(
            probeReady("unsloth/Llama-3.3-70B-GGUF", "Llama 3.3 70B", [
              makeVariant({
                estimated_memory_bytes: gb(42),
                id: "q4_k_m",
                label: "Q4_K_M",
                memory_status: "exceeds",
                quant: "Q4_K_M",
                total_download_bytes: gb(39),
              }),
            ]),
          );
        }
        return Response.json(
          probeReady(
            "unsloth/Qwen3-14B-GGUF",
            "Qwen3 14B",
            [q4, q8, f16],
            "q4_k_m",
          ),
        );
      },
    });

    const input = screen.getByLabelText("Search models or paste a model link");
    fireEvent.change(input, {
      target: { value: "https://huggingface.co/unsloth/Qwen3-14B-GGUF" },
    });

    // Good fit auto-selects Q4_K_M and keeps size picker collapsed.
    expect(await screen.findByText("Fits this computer")).toBeVisible();
    const changeSize = screen.getByRole("button", {
      name: /9 GB · Recommended/,
    });
    expect(changeSize).toHaveAttribute("aria-expanded", "false");

    // Expanding Size picker lets user switch to tight (16 GB) or blocked (28 GB).
    fireEvent.click(changeSize);
    expect(changeSize).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(screen.getByRole("option", { name: /16 GB/ }));
    expect(
      await screen.findByText("May be slow on this computer"),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Download anyway" }),
    ).toBeEnabled();

    fireEvent.click(screen.getByRole("button", { name: /16 GB/ }));
    fireEvent.click(screen.getByRole("option", { name: /28 GB/ }));
    expect(
      await screen.findByText(
        "Too large for this computer. Choose a smaller model.",
      ),
    ).toBeVisible();
    expect(screen.getByRole("button", { name: "Too large" })).toBeDisabled();

    // Small model on a 24 GB machine still fits cleanly.
    fireEvent.change(input, {
      target: {
        value: "https://huggingface.co/bartowski/SmolLM2-135M-Instruct-GGUF",
      },
    });
    expect(await screen.findByText("Fits this computer")).toBeVisible();
    expect(screen.getByTitle("q4_k_m.gguf")).toHaveTextContent("Q4_K_M");
    expect(screen.queryByText(/Recommended/i)).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Download" })).toBeEnabled();

    // Blocked too-large repo.
    fireEvent.change(input, {
      target: { value: "https://huggingface.co/unsloth/Llama-3.3-70B-GGUF" },
    });
    expect(await screen.findByText("Llama 3.3 70B")).toBeVisible();
    expect(screen.getByRole("button", { name: "Too large" })).toBeDisabled();
    expect(ctx.probes.length).toBeGreaterThanOrEqual(3);
  });

  it("auto-rescues pasted official raw safetensors repos to a ready-to-run GGUF version", async () => {
    const ctx = setupModal({
      onProbe: ({ target }) => {
        if (target.includes("unsloth/Qwen3-14B-GGUF")) {
          return Response.json(
            probeReady("unsloth/Qwen3-14B-GGUF", "Qwen3 14B GGUF", [
              makeVariant({
                id: "q4_k_m",
                label: "Q4_K_M",
                quant: "Q4_K_M",
                total_download_bytes: gb(9.0),
              }),
            ]),
          );
        }
        return Response.json({
          outcome: "incompatible",
          reason: "raw_safetensors",
          repo_id: "Qwen/Qwen3-14B",
          suggested_search_query: "Qwen3-14B",
        } satisfies CustomModelProbeResponse);
      },
      onSearch: ({ query }) => {
        if (query === "Qwen3-14B") {
          return Response.json({
            results: [
              {
                compatible: true,
                default_quant: {
                  id: "q4_k_m",
                  label: "Q4_K_M",
                  size_bytes: gb(9.0),
                },
                downloads: 500_000,
                format: "gguf",
                gated: false,
                hub: "huggingface",
                likes: 4_500,
                owner: "unsloth",
                repo_id: "unsloth/Qwen3-14B-GGUF",
                title: "Qwen3-14B-GGUF",
                url: "https://huggingface.co/unsloth/Qwen3-14B-GGUF",
              },
            ],
            warnings: [],
          });
        }
        return Response.json({ results: [], warnings: [] });
      },
    });

    fireEvent.change(
      screen.getByLabelText("Search models or paste a model link"),
      { target: { value: "https://huggingface.co/Qwen/Qwen3-14B" } },
    );

    expect(await screen.findByText("Qwen3 14B")).toBeVisible();
    expect(screen.getByText("GGUF build for Qwen/Qwen3-14B")).toBeVisible();
    expect(screen.getByText("Fits this computer")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    await waitFor(() => expect(ctx.downloads).toHaveLength(1));
    expect(ctx.downloads[0]?.repo_id).toBe("unsloth/Qwen3-14B-GGUF");
  });

  it("shows a calm single-sentence message when raw repo auto-rescue finds no runnable GGUF", async () => {
    setupModal({
      onProbe: () =>
        Response.json({
          outcome: "incompatible",
          reason: "raw_safetensors",
          repo_id: "Acme/PrivateWeights-9B",
        } satisfies CustomModelProbeResponse),
      onSearch: () => Response.json({ results: [], warnings: [] }),
    });

    fireEvent.change(
      screen.getByLabelText("Search models or paste a model link"),
      { target: { value: "https://huggingface.co/Acme/PrivateWeights-9B" } },
    );

    expect(
      await screen.findByText(
        "This link doesn't contain a runnable local model format. Try searching by model name instead.",
      ),
    ).toBeVisible();
  });

  it("reveals the access token input only on gated repos and unlocks on valid token", async () => {
    const ctx = setupModal({
      onProbe: ({ token }) => {
        if (!token) {
          return Response.json({
            hub: "huggingface",
            hub_http_status: 403,
            outcome: "gated",
            repo_id: "meta-llama/Llama-3.3-8B-GGUF",
          } satisfies CustomModelProbeResponse);
        }
        if (token === "hf_bad") {
          return Response.json({
            hub: "huggingface",
            hub_http_status: 401,
            outcome: "gated",
            repo_id: "meta-llama/Llama-3.3-8B-GGUF",
            token_provided: true,
          } satisfies CustomModelProbeResponse);
        }
        return Response.json(
          probeReady("meta-llama/Llama-3.3-8B-GGUF", "Llama 3.3 8B", [
            makeVariant({
              id: "q4_k_m",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(5.0),
            }),
          ]),
        );
      },
    });

    fireEvent.change(
      screen.getByLabelText("Search models or paste a model link"),
      {
        target: {
          value: "https://huggingface.co/meta-llama/Llama-3.3-8B-GGUF",
        },
      },
    );

    const tokenInput = await screen.findByLabelText("Access token");
    expect(tokenInput).toBeVisible();

    fireEvent.change(tokenInput, { target: { value: "hf_bad" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(
      await screen.findByText(/That token was rejected by Hugging Face/),
    ).toBeVisible();

    fireEvent.change(screen.getByLabelText("Access token"), {
      target: { value: "hf_valid_secret" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("Llama 3.3 8B")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    await waitFor(() => expect(ctx.downloads).toHaveLength(1));
    expect(ctx.downloads[0]?.token).toBe("hf_valid_secret");
  });

  it("never leaks a gated Hugging Face token to a ModelScope URL or another repo, and lets gated search results return to search", async () => {
    const ctx = setupModal({
      onProbe: ({ hub, target, token }) => {
        if (target.includes("Llama-3.3-8B")) {
          if (!token) {
            return Response.json({
              hub: "huggingface",
              hub_http_status: 403,
              outcome: "gated",
              repo_id: "meta-llama/Llama-3.3-8B-GGUF",
            } satisfies CustomModelProbeResponse);
          }
          return Response.json(
            probeReady("meta-llama/Llama-3.3-8B-GGUF", "Llama 3.3 8B", [
              makeVariant({
                id: "q4_k_m",
                label: "Q4_K_M",
                quant: "Q4_K_M",
                total_download_bytes: gb(5.0),
              }),
            ]),
          );
        }
        return Response.json({
          ...probeReady("Qwen/Qwen3-14B-GGUF", "Qwen3 14B", [
            makeVariant({
              id: "q4_k_m",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(9.0),
            }),
            makeVariant({
              id: "q6_k",
              label: "Q6_K",
              quant: "Q6_K",
              total_download_bytes: gb(12.2),
            }),
          ]),
          recommended_variant_id: "q4_k_m",
          repo: {
            format: "gguf",
            hub: hub === "modelscope" ? "modelscope" : "huggingface",
            owner: "Qwen",
            repo_id: "Qwen/Qwen3-14B-GGUF",
            revision: "main",
            title: "Qwen3 14B",
            url: "https://modelscope.cn/models/Qwen/Qwen3-14B-GGUF",
          },
        });
      },
      onSearch: () =>
        Response.json({
          results: [
            {
              compatible: true,
              default_quant: {
                id: "q4_k_m",
                label: "Q4_K_M",
                size_bytes: gb(5.0),
              },
              downloads: 200_000,
              format: "gguf",
              gated: true,
              hub: "huggingface",
              likes: 1_500,
              owner: "meta-llama",
              repo_id: "meta-llama/Llama-3.3-8B-GGUF",
              title: "Llama 3.3 8B GGUF",
              url: "https://huggingface.co/meta-llama/Llama-3.3-8B-GGUF",
            },
          ],
          warnings: [],
        }),
    });

    // Clicking Download on a gated search result shows Back to results on the gated card.
    fireEvent.click(
      await screen.findByRole("button", { name: "Download Llama 3.3 8B" }),
    );
    const tokenInput = await screen.findByLabelText("Access token");
    expect(
      screen.getByRole("button", { name: "Back to results" }),
    ).toBeVisible();
    fireEvent.change(tokenInput, { target: { value: "hf_do_not_leak" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("Llama 3.3 8B")).toBeVisible();

    // Abandoning the gated repo and pasting a ModelScope link clears the HF token completely.
    const input = screen.getByLabelText("Search models or paste a model link");
    fireEvent.change(input, {
      target: { value: "https://modelscope.cn/models/Qwen/Qwen3-14B-GGUF" },
    });
    expect(await screen.findByText("Qwen3 14B")).toBeVisible();

    // Honors Computer's recommended_variant_id (Q4_K_M / 9 GB) and labels only one option Recommended.
    fireEvent.click(screen.getByRole("button", { name: /9 GB · Recommended/ }));
    const options = screen.getAllByRole("option");
    const recommendedOptions = options.filter((opt) =>
      opt.textContent?.includes("Recommended"),
    );
    expect(recommendedOptions).toHaveLength(1);
    expect(recommendedOptions[0]).toHaveTextContent("9 GB");

    // Submitting and downloading the ModelScope repo never forwards the old HF token.
    fireEvent.submit(input.closest("form")!);
    await screen.findByText("Qwen3 14B");
    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    await waitFor(() => expect(ctx.downloads).toHaveLength(1));

    const msProbes = ctx.probes.filter((p) => p.target.includes("modelscope"));
    expect(msProbes.length).toBeGreaterThanOrEqual(1);
    for (const p of msProbes) {
      expect(p.token).toBeUndefined();
    }
    expect(ctx.downloads[0]?.hub).toBe("modelscope");
    expect(ctx.downloads[0]?.token).toBeUndefined();
  });

  it("pins the gated hub instead of auto when submitting a shorthand owner/repo with a token", async () => {
    const ctx = setupModal({
      onProbe: ({ token }) => {
        if (!token) {
          return Response.json({
            hub: "huggingface",
            hub_http_status: 403,
            outcome: "gated",
            repo_id: "meta-llama/Llama-3.3-8B-GGUF",
          } satisfies CustomModelProbeResponse);
        }
        return Response.json(
          probeReady("meta-llama/Llama-3.3-8B-GGUF", "Llama 3.3 8B", [
            makeVariant({
              id: "q4_k_m",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(5.0),
            }),
          ]),
        );
      },
    });

    const input = screen.getByLabelText("Search models or paste a model link");
    fireEvent.change(input, {
      target: { value: "meta-llama/Llama-3.3-8B-GGUF" },
    });
    fireEvent.submit(input.closest("form")!);
    const tokenInput = await screen.findByLabelText("Access token");
    fireEvent.change(tokenInput, { target: { value: "hf_shorthand_token" } });

    // Re-submitting the top repo input pins the resolved gated hub rather than sending hub: "auto".
    fireEvent.submit(input.closest("form")!);
    expect(await screen.findByText("Llama 3.3 8B")).toBeVisible();

    const tokenProbe = ctx.probes.find((p) => p.token === "hf_shorthand_token");
    expect(tokenProbe).toMatchObject({
      hub: "huggingface",
      target: "meta-llama/Llama-3.3-8B-GGUF",
      token: "hf_shorthand_token",
    });
  });

  it("sends the token for a shorthand ModelScope repo to ModelScope, not Hugging Face", async () => {
    const ctx = setupModal({
      onProbe: () =>
        Response.json({
          access_reason: "gated",
          hub_http_status: 403,
          outcome: "gated",
          repo: {
            hub: "modelscope",
            repo_id: "acme/private-GGUF",
            url: "https://modelscope.cn/models/acme/private-GGUF",
          },
        } satisfies CustomModelProbeResponse),
    });

    const input = screen.getByLabelText("Search models or paste a model link");
    fireEvent.change(input, { target: { value: "acme/private-GGUF" } });
    fireEvent.submit(input.closest("form")!);
    const tokenInput = await screen.findByLabelText("Access token");
    fireEvent.change(tokenInput, { target: { value: "ms-token" } });
    fireEvent.submit(tokenInput.closest("form")!);

    await waitFor(() =>
      expect(ctx.probes.find((p) => p.token === "ms-token")).toMatchObject({
        hub: "modelscope",
        target: "acme/private-GGUF",
      }),
    );
  });

  it("aborts in-flight search-row probes on unmount and never starts a silent download", async () => {
    let resolveProbe: ((res: Response) => void) | undefined;
    let probeSignal: AbortSignal | undefined;
    const ctx = setupModal({
      onProbe: (_req, signal) => {
        probeSignal = signal;
        return new Promise<Response>((resolve) => {
          resolveProbe = resolve;
        });
      },
      onSearch: () =>
        Response.json({
          results: [
            {
              compatible: true,
              default_quant: {
                id: "q4_k_m",
                label: "Q4_K_M",
                size_bytes: gb(9.0),
              },
              downloads: 400_000,
              format: "gguf",
              gated: false,
              hub: "huggingface",
              likes: 3_000,
              owner: "unsloth",
              repo_id: "unsloth/Qwen3-14B-GGUF",
              title: "Qwen3 14B GGUF",
              url: "https://huggingface.co/unsloth/Qwen3-14B-GGUF",
            },
          ],
          warnings: [],
        }),
    });

    fireEvent.click(
      await screen.findByRole("button", { name: "Download Qwen3 14B" }),
    );
    await waitFor(() => expect(ctx.probes).toHaveLength(1));
    expect(probeSignal?.aborted).toBe(false);

    // Closing / unmounting mid-probe aborts the request and prevents silent downloadMutation.
    ctx.unmount();
    expect(probeSignal?.aborted).toBe(true);
    resolveProbe?.(
      Response.json(
        probeReady("unsloth/Qwen3-14B-GGUF", "Qwen3 14B", [
          makeVariant({
            id: "q4_k_m",
            label: "Q4_K_M",
            quant: "Q4_K_M",
            total_download_bytes: gb(9.0),
          }),
        ]),
      ),
    );
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(ctx.downloads).toHaveLength(0);
    expect(ctx.onDownloadStarted).not.toHaveBeenCalled();
  });

  it("re-probes prefilled initialInput cleanly under StrictMode, survives paste+change, and keeps same-key edits from stalling probes or deadening token inputs", async () => {
    // 1. StrictMode remount with prefilled initialInput must not freeze on Checking.
    let probeCount = 0;
    setupModal({
      initialInput: "https://huggingface.co/meta-llama/Llama-3.3-8B-GGUF",
      onProbe: ({ token }) => {
        probeCount += 1;
        if (!token) {
          return Response.json({
            hub: "huggingface",
            hub_http_status: 403,
            outcome: "gated",
            repo_id: "meta-llama/Llama-3.3-8B-GGUF",
          } satisfies CustomModelProbeResponse);
        }
        return Response.json(
          probeReady("meta-llama/Llama-3.3-8B-GGUF", "Llama 3.3 8B", [
            makeVariant({
              id: "q4_k_m",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(5.0),
            }),
          ]),
        );
      },
      strictMode: true,
    });

    const tokenInput = await screen.findByLabelText("Access token");
    expect(tokenInput).toBeVisible();
    expect(probeCount).toBeGreaterThanOrEqual(2);

    // Same-key edit (trailing space) on a gated card must keep the token input alive.
    const topInput = screen.getByLabelText(
      "Search models or paste a model link",
    );
    fireEvent.change(topInput, {
      target: {
        value: "https://huggingface.co/meta-llama/Llama-3.3-8B-GGUF ",
      },
    });
    fireEvent.change(screen.getByLabelText("Access token"), {
      target: { value: "hf_alive_after_space" },
    });
    expect(screen.getByLabelText("Access token")).toHaveValue(
      "hf_alive_after_space",
    );

    cleanup();

    // 2. Paste followed by change + trailing-space edit mid-probe must resolve cleanly.
    let resolveInFlight: ((res: Response) => void) | undefined;
    const pasteCtx = setupModal({
      onProbe: () =>
        new Promise<Response>((resolve) => {
          resolveInFlight = resolve;
        }),
    });
    const pasteInput = screen.getByLabelText(
      "Search models or paste a model link",
    );
    const pastedUrl = "https://huggingface.co/unsloth/Qwen3-14B-GGUF";
    fireEvent.paste(pasteInput, {
      clipboardData: { getData: () => pastedUrl },
    });
    fireEvent.change(pasteInput, { target: { value: pastedUrl } });

    await waitFor(() => expect(pasteCtx.probes).toHaveLength(1));
    // Trailing space while probe is in flight keeps the same key and does not abort it.
    fireEvent.change(pasteInput, { target: { value: `${pastedUrl} ` } });
    resolveInFlight?.(
      Response.json(
        probeReady("unsloth/Qwen3-14B-GGUF", "Qwen3 14B", [
          makeVariant({
            id: "q4_k_m",
            label: "Q4_K_M",
            quant: "Q4_K_M",
            total_download_bytes: gb(9.0),
          }),
        ]),
      ),
    );
    expect(await screen.findByText("Qwen3 14B")).toBeVisible();
    expect(pasteCtx.probes).toHaveLength(1);

    cleanup();

    // 3. Backspacing and restoring the original URL within the 260 ms debounce
    // window must re-probe cleanly instead of stalling in search skeletons.
    const undoUrl = "https://huggingface.co/unsloth/Qwen3-14B-GGUF";
    const undoCtx = setupModal({
      initialInput: undoUrl,
      onProbe: () =>
        Response.json(
          probeReady("unsloth/Qwen3-14B-GGUF", "Qwen3 14B", [
            makeVariant({
              id: "q4_k_m",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(9.0),
            }),
          ]),
        ),
    });
    expect(await screen.findByText("Qwen3 14B")).toBeVisible();
    expect(undoCtx.probes).toHaveLength(1);

    const undoInput = screen.getByLabelText(
      "Search models or paste a model link",
    );
    fireEvent.change(undoInput, { target: { value: undoUrl.slice(0, -1) } });
    fireEvent.change(undoInput, { target: { value: undoUrl } });

    await waitFor(() => expect(undoCtx.probes).toHaveLength(2));
    expect(await screen.findByText("Qwen3 14B")).toBeVisible();
  });

  it("shows clear notices for unsupported architecture, older daemon, and offline state", async () => {
    setupModal({
      onProbe: () =>
        teamHubErrorResponse(422, "LOCAL_MODEL_UNSUPPORTED_ARCHITECTURE"),
    });
    fireEvent.change(
      screen.getByLabelText("Search models or paste a model link"),
      { target: { value: "https://huggingface.co/org/Future-7B-GGUF" } },
    );
    expect(
      await screen.findByText("This model isn't supported on this computer."),
    ).toBeVisible();

    cleanup();
    setupModal({
      onSearch: () =>
        teamHubErrorResponse(409, "LOCAL_MODELS_CUSTOM_UNSUPPORTED"),
    });
    expect(
      await screen.findByText(
        "Update Linger on this computer to add custom community models.",
      ),
    ).toBeVisible();

    cleanup();
    setupModal({ offline: true });
    expect(
      screen.getByText(
        "Reconnect this computer to search or download community models.",
      ),
    ).toBeVisible();
  });

  it("cancels an in-flight Download probe when switching to From this computer and never auto-closes", async () => {
    let resolveProbe: ((res: Response) => void) | undefined;
    let probeAborted = false;
    const ctx = setupModal({
      onProbe: (_body, signal) =>
        new Promise<Response>((resolve) => {
          signal.addEventListener("abort", () => {
            probeAborted = true;
          });
          resolveProbe = resolve;
        }),
    });
    ctx.runtime.server
      .on(
        "POST",
        "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/discover",
        () =>
          Response.json({
            mode: "auto",
            scanned_at: "2026-12-28T10:00:00Z",
            truncated: false,
            host: {
              platform: "darwin",
              arch: "arm64",
              pool_total_bytes: gb(24),
              pool_soft_budget_bytes: gb(16),
              pool_hard_ceiling_bytes: gb(20),
              gpu_supported: true,
            },
            sources: [],
            candidates: [],
            warnings: [],
          }),
      )
      .on(
        "POST",
        "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/roots",
        () => Response.json({ max_roots: 16, roots: [] }),
      );

    fireEvent.change(
      screen.getByLabelText("Search models or paste a model link"),
      { target: { value: "https://huggingface.co/bartowski/Qwen3-8B-GGUF" } },
    );
    await waitFor(() => expect(ctx.probes).toHaveLength(1));

    // Switch to "From this computer" while probe is still pending.
    fireEvent.click(screen.getByRole("tab", { name: "From this computer" }));
    await waitFor(() => expect(probeAborted).toBe(true));

    // Resolve the now-stale probe response; it must neither start a download nor close the modal.
    if (resolveProbe) {
      resolveProbe(
        Response.json(
          probeReady("bartowski/Qwen3-8B-GGUF", "Qwen3 8B", [
            makeVariant({
              id: "Q4_K_M",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(4.9),
            }),
          ]),
        ),
      );
    }
    await new Promise((r) => window.setTimeout(r, 40));

    expect(ctx.downloads).toHaveLength(0);
    expect(ctx.onClose).not.toHaveBeenCalled();
  });

  it("does not auto-probe partial owner/repo typing and shows not-found-or-private without demanding a token", async () => {
    const ctx = setupModal({
      onProbe: ({ token }) => {
        if (!token) {
          return Response.json({
            access_reason: "not_found_or_private",
            hub: "huggingface",
            hub_http_status: 401,
            outcome: "gated",
            repo_id: "microsoft/ph",
          } satisfies CustomModelProbeResponse);
        }
        return Response.json(
          probeReady("microsoft/ph", "Private Model", [
            makeVariant({
              id: "q4_k_m",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(4.0),
            }),
          ]),
        );
      },
      onSearch: () => Response.json({ results: [], warnings: [] }),
    });

    const input = screen.getByLabelText("Search models or paste a model link");
    fireEvent.change(input, { target: { value: "microsoft/ph" } });

    // Wait past debounce: typing owner/repo must NOT auto-probe.
    await new Promise((r) => window.setTimeout(r, 340));
    expect(ctx.probes).toHaveLength(0);

    // Explicit submit probes and renders the clear not-found-or-private message
    // without immediately showing a token input.
    fireEvent.submit(input.closest("form")!);
    expect(
      await screen.findByText("Repository not found or private"),
    ).toBeVisible();
    expect(screen.queryByLabelText("Access token")).not.toBeInTheDocument();

    // Private repo owners can still opt into entering a token.
    fireEvent.click(screen.getByRole("button", { name: "Enter access token" }));
    const tokenInput = screen.getByLabelText("Access token");
    fireEvent.change(tokenInput, { target: { value: "hf_private_ok" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("Private Model")).toBeVisible();
  });

  it("resets activeRef on unmount so a late download response cannot call onClose for another dialog", async () => {
    let resolveDownload: ((res: Response) => void) | undefined;
    const ctx = setupModal({
      onDownload: () =>
        new Promise<Response>((resolve) => {
          resolveDownload = resolve;
        }),
      onProbe: () =>
        Response.json(
          probeReady("unsloth/Qwen3-8B-GGUF", "Qwen3 8B", [
            makeVariant({
              id: "q4_k_m",
              label: "Q4_K_M",
              quant: "Q4_K_M",
              total_download_bytes: gb(5.0),
            }),
          ]),
        ),
    });

    fireEvent.change(
      screen.getByLabelText("Search models or paste a model link"),
      { target: { value: "https://huggingface.co/unsloth/Qwen3-8B-GGUF" } },
    );
    await screen.findByText("Qwen3 8B");

    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    await waitFor(() => expect(resolveDownload).toBeDefined());

    // User closes the dialog before the download POST resolves.
    ctx.unmount();

    resolveDownload?.(
      Response.json({ model_id: "custom.hf.unsloth--qwen3-8b-gguf:q4_k_m" }),
    );
    await new Promise((r) => window.setTimeout(r, 40));

    expect(ctx.onClose).not.toHaveBeenCalled();
  });

  it("filters auxiliary MTP variants, shows single-line versions with hover file details, and gates Recommended", async () => {
    const sh = (id: string, p1: string, g: number, tight = false) =>
      makeVariant({
        files: [{ path: p1, size_bytes: gb(g / 2) }],
        id,
        label: id,
        memory_status: tight ? "tight" : "comfortable",
        mmproj_bytes: gb(0.8),
        mmproj_file: "mmproj-BF16.gguf",
        quant: id,
        shard_count: 2,
        sharded: true,
        total_download_bytes: gb(g),
      });
    const q4 = "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf";
    const sw = "Swift-Qwen4-35B-A3B-GSQ-RCO";
    const qwen = probeReady("unsloth/Qwen4-35B-A3B-GGUF", "Qwen4-35B-A3B", [
      sh("Q4_K_M", "MTP/dflash-Qwen4-35B-A3B-Q4_K_M.gguf", 1.1),
      sh("UD-IQ1_S", "UD-IQ1_S/Qwen4-35B-A3B-00001-of-00002.gguf", 21.2, true),
      sh("UD-Q4_K_M", q4, 33.6, true),
    ]);
    const swift = probeReady(`ukisai/${sw}-GGUF`, `${sw}-GGUF`, [
      sh("IQ3_S", `${sw}-IQ3_S-00001-of-00002.gguf`, 54.5),
      sh("Q3_K", `${sw}-Q3_K-00001-of-00002.gguf`, 54.5),
    ]);
    const ctx = setupModal({
      initialInput: "https://huggingface.co/unsloth/Qwen4-35B-A3B-GGUF",
      onProbe: ({ target }) =>
        Response.json(target.includes(sw) ? swift : qwen),
    });
    const qwenBtn = await screen.findByRole("button", {
      name: /UD-Q4_K_M.*33\.6 GB/,
    });
    expect(qwenBtn).toHaveAttribute(
      "title",
      `${q4} (+1 split file, mmproj-BF16.gguf)`,
    );
    expect(ctx.downloads).toHaveLength(0);
    expect(
      screen.queryByText(/dflash|Recommended|Included files/i),
    ).not.toBeInTheDocument();
    fireEvent.click(qwenBtn);
    expect(
      screen.getByRole("option", { name: /UD-IQ1_S.*21\.2 GB · May be slow/ }),
    ).toBeVisible();
    const input = screen.getByLabelText("Search models or paste a model link");
    fireEvent.change(input, {
      target: { value: `https://huggingface.co/ukisai/${sw}-GGUF` },
    });
    fireEvent.click(
      await screen.findByRole("button", {
        name: /IQ3_S.*54\.5 GB · Recommended/,
      }),
    );
    expect(
      screen.getByRole("option", { name: /Q3_K.*54\.5 GB/ }),
    ).toBeVisible();
  });
});

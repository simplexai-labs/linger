import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { StrictMode, Suspense } from "react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { resetLanguageForTest, translate } from "@/i18n/language";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";
import { teamHubErrorResponse } from "@/test/teamhub-test-server";

import { localImportMessages as im } from "./local-import.messages";
import {
  isAuxiliaryLocalImportPath,
  localImportErrorCopy,
  localImportPickerErrorCopy,
} from "./local-import-queries";
import { ModelsPage } from "./local-models-page";
import type { LocalModelsView } from "./local-models-queries";
import {
  gb,
  localModel,
  macView,
  modelView,
} from "./local-models-test-support";

const tenantId = "tenant-northstar";
const viewPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models";
const modelSourcePath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/model-source";
const staticMetricsPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/static-metrics";
const discoverPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/discover";
const importPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/import";
const relinkPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/relink";
const rootsPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/roots";
const customSearchPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/custom/search";

const originalClipboardDescriptor = Object.getOwnPropertyDescriptor(
  navigator,
  "clipboard",
);

function clearDesktopBridge() {
  delete (window as { lingerDesktop?: unknown }).lingerDesktop;
}

function restoreClipboard() {
  if (originalClipboardDescriptor) {
    Object.defineProperty(navigator, "clipboard", originalClipboardDescriptor);
  } else {
    delete (navigator as { clipboard?: unknown }).clipboard;
  }
}

afterEach(() => {
  cleanup();
  clearDesktopBridge();
  restoreClipboard();
  resetLanguageForTest();
});

function renderModelsPage(
  view: LocalModelsView,
  setupServer?: (runtime: ReturnType<typeof createTestTeamHubRuntime>) => void,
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
  runtime.server
    .on("GET", modelSourcePath, ({ params }) =>
      Response.json({
        computer_id: params.computerId,
        online: true,
        viewer_is_owner: view.viewer_is_owner,
      }),
    )
    .on("GET", staticMetricsPath, ({ params }) =>
      Response.json({
        computer_id: params.computerId,
        viewer_is_owner: view.viewer_is_owner,
        online: true,
        available: true,
        captured_at: "2026-12-28T10:00:00Z",
        models: [],
      }),
    )
    .on("GET", viewPath, () => Response.json(view))
    .on("POST", viewPath, () =>
      Response.json({ accepted: true }, { status: 202 }),
    )
    .on("POST", customSearchPath, () =>
      Response.json({ results: [], warnings: [] }),
    );

  setupServer?.(runtime);

  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false },
    },
  });
  const router = createMemoryRouter(
    [
      {
        element: (
          <Suspense fallback={null}>
            <ModelsPage />
          </Suspense>
        ),
        path: "/t/:tenantId/settings/models",
      },
    ],
    {
      initialEntries: [
        `/t/${tenantId}/settings/models?computer=${view.computer.computer_id}`,
      ],
    },
  );
  const rendered = render(
    <StrictMode>
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <RouterProvider router={router} />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>
    </StrictMode>,
  );
  return { ...rendered, queryClient, runtime };
}

async function openFromComputerTab() {
  const addButton = await screen.findByRole("button", { name: "Add model" });
  fireEvent.click(addButton);
  const localTab = await screen.findByRole("tab", {
    name: "From this computer",
  });
  fireEvent.click(localTab);
}

describe("Local model auto-discovery, zero-copy import, and relink UI", () => {
  it("opens From this computer inside Add model and handles Tier 1 scan + one-click Add", async () => {
    const view = macView({
      local_import_supported: true,
      models: [
        modelView(
          localModel({
            id: "local-llama-3-8b:Q4_K_M",
            name: "Llama 3 8B",
            state: "idle",
            pool: "unified",
            fit: "unified",
            local_import: {
              source_tool: "ollama",
              source_label: "Ollama",
              reference_mode: "external_readonly",
              primary_path: "/Users/alex/.ollama/models/blobs/sha256-abc",
              shard_count: 1,
              standby_on_restart: true,
              missing: false,
            },
          }),
        ),
      ],
    });

    const importedPayloads: unknown[] = [];
    renderModelsPage(view, (runtime) => {
      runtime.server
        .on("POST", discoverPath, () =>
          Response.json({
            mode: "auto",
            scanned_at: "2026-12-28T10:00:00Z",
            truncated: false,
            host: {
              platform: "darwin",
              arch: "arm64",
              pool_total_bytes: gb(64),
              pool_soft_budget_bytes: gb(44),
              pool_hard_ceiling_bytes: gb(51),
              gpu_supported: true,
            },
            sources: [
              {
                kind: "lmstudio",
                label: "LM Studio",
                roots: ["/Users/alex/.lmstudio/models"],
                found: true,
                candidate_count: 1,
              },
            ],
            candidates: [
              {
                candidate_id: "cand-1",
                source_kind: "lmstudio",
                source_label: "LM Studio",
                display_name: "Qwen3 14B",
                suggested_model_id: "local-qwen3-14b:Q4_K_M",
                primary_path: "/Users/alex/.lmstudio/models/qwen3-14b.gguf",
                canonical_path: "/Users/alex/.lmstudio/models/qwen3-14b.gguf",
                alternate_paths: [],
                files: [
                  {
                    path: "/Users/alex/.lmstudio/models/qwen3-14b.gguf",
                    size_bytes: gb(8.9),
                    role: "weights",
                  },
                ],
                sharded: false,
                shard_count: 1,
                missing_shards: [],
                mmproj_bytes: 0,
                mmproj_candidates: [],
                weights_bytes: gb(8.9),
                quant: "Q4_K_M",
                gguf_meta: {
                  architecture: "qwen3",
                  n_ctx_train: 131_072,
                  n_layer: 40,
                  moe: false,
                },
                estimated_memory_bytes: gb(11.4),
                memory_estimate_basis: "gguf_header",
                memory_status: "comfortable",
                importable: true,
                already_managed: false,
              },
            ],
            warnings: [],
          }),
        )
        .on("POST", rootsPath, () =>
          Response.json({
            max_roots: 16,
            roots: [],
          }),
        )
        .on("POST", importPath, async ({ request }) => {
          const body = (await request.json()) as { primary_path?: string };
          importedPayloads.push(body);
          if (body.primary_path?.includes("CloudDocs")) {
            return teamHubErrorResponse(
              422,
              "DATALESS_CLOUD_FILE",
              "Cloud placeholder",
            );
          }
          return Response.json({
            model_id: "local-qwen3-14b:Q4_K_M",
            already_existed: false,
          });
        });
    });

    await openFromComputerTab();

    await screen.findByText("Qwen3 14B");
    const candidateRow = document.querySelector(
      '[data-import-candidate="cand-1"]',
    ) as HTMLElement;
    expect(candidateRow).not.toBeNull();
    fireEvent.click(within(candidateRow).getByRole("button", { name: "Add" }));

    await waitFor(() =>
      expect(within(candidateRow).getByText("Added")).toBeTruthy(),
    );
    expect(importedPayloads[0]).toMatchObject({
      primary_path: "/Users/alex/.lmstudio/models/qwen3-14b.gguf",
      source_tool: "lmstudio",
    });
  });

  it("shows external path with copy button (no revealPath), non-destructive remove copy, and Relink flow for missing external model", async () => {
    const revealSpy = vi.fn();
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      localModelsStorage: {
        revealPath: revealSpy,
      },
    };
    const writeText = vi.fn(async () => undefined);
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });

    const view = macView({
      local_import_supported: true,
      models: [
        modelView(
          localModel({
            id: "local-llama-3-8b:Q4_K_M",
            name: "Llama 3 8B",
            state: "idle",
            pool: "unified",
            fit: "unified",
            local_import: {
              source_tool: "ollama",
              source_label: "Ollama",
              reference_mode: "external_readonly",
              primary_path: "/Users/alex/.ollama/models/blobs/sha256-abc",
              shard_count: 1,
              standby_on_restart: true,
              missing: false,
            },
          }),
        ),
        modelView(
          localModel({
            id: "local-gemma-3-12b:Q6_K",
            name: "Gemma 3 12B",
            state: "failed",
            pool: "unified",
            fit: "unified",
            error: { code: "MODEL_FILES_MISSING" },
            local_import: {
              source_tool: "lmstudio",
              source_label: "LM Studio",
              reference_mode: "external_readonly",
              primary_path: "/Volumes/SSD/gemma-3-12b.gguf",
              shard_count: 1,
              standby_on_restart: true,
              missing: true,
              missing_reason: "not_found",
            },
          }),
        ),
      ],
    });

    const relinkPayloads: unknown[] = [];
    renderModelsPage(view, (runtime) => {
      runtime.server.on("POST", relinkPath, async ({ request }) => {
        relinkPayloads.push(await request.json());
        return Response.json({ model_id: "local-gemma-3-12b:Q6_K" });
      });
    });

    // Expand Llama 3 8B row to verify copy-only external path and non-destructive remove dialog.
    const llamaToggle = await screen.findByRole("button", {
      name: "Llama 3 8B",
    });
    fireEvent.click(llamaToggle);

    await screen.findByText("/Users/alex/.ollama/models/blobs/sha256-abc");
    const copyPathBtn = screen.getByRole("button", {
      name: "Copy file path of Llama 3 8B",
    });
    fireEvent.click(copyPathBtn);
    expect(writeText).toHaveBeenCalledWith(
      "/Users/alex/.ollama/models/blobs/sha256-abc",
    );
    expect(revealSpy).not.toHaveBeenCalled();

    const removeBtn = screen.getByRole("button", {
      name: "Remove from Linger",
    });
    expect(
      screen.queryByRole("button", { name: "Remove from computer" }),
    ).toBeNull();
    fireEvent.click(removeBtn);
    await screen.findByText(/The original file on disk will not be deleted/i);
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    // Missing imported model row issue description uses Relink guidance, never "download it again".
    const gemmaRowBtn = screen.getByRole("button", { name: "Gemma 3 12B" });
    const descId = gemmaRowBtn.getAttribute("aria-describedby");
    expect(descId).toBeTruthy();
    const issueText = document.getElementById(descId!)?.textContent ?? "";
    expect(issueText).toMatch(/File not found at the previous path/i);
    expect(issueText).not.toMatch(/download it again/i);

    // Relink missing external model.
    const relinkBtn = screen.getByRole("button", {
      name: "Relink Gemma 3 12B",
    });
    fireEvent.click(relinkBtn);

    const relinkForm = await waitFor(() => {
      const el = document.querySelector("[data-relink-dialog]");
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });
    const pathInput = within(relinkForm).getByLabelText("New GGUF file path");
    fireEvent.change(pathInput, {
      target: { value: "/Volumes/NewSSD/gemma-3-12b.gguf" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Relink model" }));

    await waitFor(() => expect(relinkPayloads).toHaveLength(1));
    expect(relinkPayloads[0]).toMatchObject({
      model_id: "local-gemma-3-12b:Q6_K",
      primary_path: "/Volumes/NewSSD/gemma-3-12b.gguf",
    });
  });

  it("hides Import local button for non-owners or when local_import_supported is false", async () => {
    const view = macView({
      local_import_supported: false,
      viewer_is_owner: true,
    });
    renderModelsPage(view);
    await screen.findByText("Models");
    expect(screen.queryByRole("button", { name: "Import local…" })).toBeNull();
  });

  it("uses native Desktop pickDirectory and pickModelFile when available and manages saved scan roots", async () => {
    const pickDirectory = vi
      .fn()
      .mockResolvedValueOnce({ ok: false as const, code: "INVALID_PATH" })
      .mockResolvedValueOnce({ ok: true as const, path: "/denied" })
      .mockResolvedValue({
        ok: true as const,
        path: "/Volumes/ModelsSSD/gguf",
      });
    const pickModelFile = vi.fn(async () => ({
      ok: true as const,
      path: "/Volumes/ModelsSSD/custom.gguf",
    }));
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      computer: {
        enroll: async () => ({ computerId: "computer-mac" }),
        getStatus: async () => ({
          activeOperations: 0,
          bridge: "connected",
          computerId: "computer-mac",
          runtime: "ready",
        }),
        onStatus: () => () => undefined,
      },
      localModelsStorage: {
        pickDirectory,
        pickModelFile,
      },
    };

    const view = macView({
      local_import_supported: true,
    });
    const rootOps: unknown[] = [];
    let currentRoots: {
      added_at: string;
      canonical_key: string;
      exists: boolean;
      path: string;
    }[] = [];
    const importCalls: unknown[] = [];
    const baseCand = {
      source_kind: "hf_cache",
      source_label: "Hugging Face Cache",
      alternate_paths: [],
      files: [],
      sharded: false,
      shard_count: 1,
      missing_shards: [],
      mmproj_bytes: 0,
      mmproj_candidates: [],
      quant: "Q4_K_M",
      memory_estimate_basis: "gguf_header",
      memory_status: "comfortable",
      importable: true,
      already_managed: false,
    };
    const cand = (
      id: string,
      display_name: string,
      p: string,
      size: number,
    ) => ({
      ...baseCand,
      candidate_id: id,
      display_name,
      suggested_model_id: `local-${id}:Q4_K_M`,
      primary_path: p,
      canonical_path: p,
      weights_bytes: gb(size),
      estimated_memory_bytes: gb(size),
    });
    let failDiscover = false;
    renderModelsPage(view, (runtime) => {
      runtime.server
        .on("POST", discoverPath, () =>
          failDiscover
            ? teamHubErrorResponse(502, "LOCAL_IMPORT_FAILED", "scan err")
            : Response.json({
                mode: "auto",
                scanned_at: "2026-12-28T10:00:00Z",
                truncated: false,
                host: {
                  platform: "darwin",
                  arch: "arm64",
                  pool_total_bytes: gb(64),
                  pool_soft_budget_bytes: gb(44),
                  pool_hard_ceiling_bytes: gb(51),
                  gpu_supported: true,
                },
                sources: [],
                candidates: [
                  cand(
                    "aux",
                    "o/r / dflash-Q8",
                    "/h/snapshots/a/MTP/dflash.gguf",
                    3.5,
                  ),
                  {
                    ...cand(
                      "aux-managed",
                      "o/r / mtp-managed",
                      "/h/snapshots/a/MTP/mtp.gguf",
                      1.2,
                    ),
                    already_managed: true,
                  },
                  cand(
                    "main",
                    "dealignai/Qwen4 / Qwen4-MTP-Q4_K_M",
                    "/h/snapshots/a/Qwen4-MTP-Q4_K_M.gguf",
                    22.1,
                  ),
                  {
                    ...cand(
                      "sharded-vl",
                      "unsloth/Qwen4-35B-A3B-GGUF / Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002",
                      "/h/snapshots/a/UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf",
                      32.8,
                    ),
                    mmproj_bytes: gb(0.8),
                    mmproj_path: "/h/snapshots/a/mmproj-BF16.gguf",
                    quant: "UD-Q4_K_M",
                    shard_count: 2,
                    sharded: true,
                  },
                  {
                    ...cand(
                      "sharded-only",
                      "Qwen4-35B-A3B-UD-IQ1_S-00001-of-00002",
                      "/m/Qwen4-35B-A3B-UD-IQ1_S-00001-of-00002.gguf",
                      21.2,
                    ),
                    quant: "UD-IQ1_S",
                    shard_count: 2,
                    sharded: true,
                  },
                  {
                    ...cand(
                      "single-vl",
                      "unsloth/Vision-4B-GGUF / Vision-4B-Q4_K_M",
                      "/h/snapshots/b/Vision-4B-Q4_K_M.gguf",
                      2.5,
                    ),
                    mmproj_bytes: gb(0.5),
                    mmproj_path: "/h/snapshots/b/mmproj-F16.gguf",
                  },
                  {
                    ...cand(
                      "no-quant",
                      "Custom Local GGUF",
                      "/m/custom-local.gguf",
                      6.4,
                    ),
                    quant: "unknown",
                  },
                  cand("user", "Real Model", "/u/drafts/real-Q4_K_M.gguf", 8),
                ],
                warnings: [],
              }),
        )
        .on("POST", rootsPath, async ({ request }) => {
          const body = (await request.json()) as { op: string; path?: string };
          if (body.op === "add" && body.path === "/denied") {
            return teamHubErrorResponse(422, "LOCAL_PATH_FORBIDDEN");
          }
          rootOps.push(body);
          if (body.op === "add" && body.path) {
            currentRoots = [
              {
                path: body.path,
                canonical_key: body.path,
                added_at: "2026-12-28T10:00:00Z",
                exists: true,
              },
            ];
          } else if (body.op === "remove" && body.path) {
            currentRoots = currentRoots.filter((r) => r.path !== body.path);
          }
          return Response.json({ max_roots: 16, roots: currentRoots });
        })
        .on("POST", importPath, async ({ request }) => {
          importCalls.push(await request.json());
          return Response.json({
            model_id: "local-custom:Q4_K_M",
            already_existed: false,
          });
        });
    });

    await openFromComputerTab();
    await screen.findByText("dealignai/Qwen4");
    expect(document.querySelector('[data-import-candidate="aux"]')).toBeNull();
    expect(
      document.querySelector('[data-import-candidate="aux-managed"]'),
    ).not.toBeNull();
    expect(
      document.querySelector('[data-import-candidate="user"]'),
    ).not.toBeNull();
    const mainRow = document.querySelector(
      '[data-import-candidate="main"]',
    ) as HTMLElement;
    expect(within(mainRow).getByText("dealignai/Qwen4")).toBeTruthy();
    expect(within(mainRow).getByText("Q4_K_M · 22.1 GB")).toBeTruthy();
    expect(mainRow.textContent).not.toContain("Qwen4-MTP-Q4_K_M.gguf");
    expect(mainRow.textContent).not.toContain("Hugging Face Cache");
    const mainHover = mainRow.querySelector("[title]")?.getAttribute("title");
    expect(mainHover).toContain("/h/snapshots/a/Qwen4-MTP-Q4_K_M.gguf");
    expect(mainHover).toContain("Hugging Face Cache");

    const shardedVlRow = document.querySelector(
      '[data-import-candidate="sharded-vl"]',
    ) as HTMLElement;
    expect(
      within(shardedVlRow).getByText("unsloth/Qwen4-35B-A3B-GGUF"),
    ).toBeTruthy();
    expect(within(shardedVlRow).getByText("UD-Q4_K_M · 33.6 GB")).toBeTruthy();
    expect(shardedVlRow.textContent).not.toContain("-00001-of-00002");
    expect(shardedVlRow.textContent).not.toContain("3 files");
    expect(shardedVlRow.textContent).not.toContain("Hugging Face");
    const shardedVlHover = shardedVlRow
      .querySelector("[title]")
      ?.getAttribute("title");
    expect(shardedVlHover).toContain(
      "/h/snapshots/a/UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf",
    );
    expect(shardedVlHover).toContain("Hugging Face Cache");
    expect(shardedVlHover).toContain("2 split weights");
    expect(shardedVlHover).toContain("Vision projector: mmproj-BF16.gguf");

    const shardedOnlyRow = document.querySelector(
      '[data-import-candidate="sharded-only"]',
    ) as HTMLElement;
    expect(shardedOnlyRow.textContent).not.toContain("-00001-of-00002");
    expect(
      within(shardedOnlyRow).getByText("Qwen4-35B-A3B-UD-IQ1_S"),
    ).toBeTruthy();
    expect(within(shardedOnlyRow).getByText("UD-IQ1_S · 21.2 GB")).toBeTruthy();
    expect(shardedOnlyRow.textContent).not.toContain("2 split files");

    const singleVlRow = document.querySelector(
      '[data-import-candidate="single-vl"]',
    ) as HTMLElement;
    expect(
      within(singleVlRow).getByText("unsloth/Vision-4B-GGUF"),
    ).toBeTruthy();
    expect(within(singleVlRow).getByText("Q4_K_M · 3 GB")).toBeTruthy();
    expect(singleVlRow.textContent).not.toContain("2 files");
    expect(
      singleVlRow.querySelector("[title]")?.getAttribute("title"),
    ).toContain("mmproj-F16.gguf");

    const noQuantRow = document.querySelector(
      '[data-import-candidate="no-quant"]',
    ) as HTMLElement;
    expect(
      within(noQuantRow).getByText("Hugging Face Cache · 6.4 GB"),
    ).toBeTruthy();

    const addFolderBtn = screen.getByRole("button", { name: "Choose folder…" });
    fireEvent.click(addFolderBtn);
    await screen.findByText(translate(im.pickerInvalidPath));
    fireEvent.click(addFolderBtn);
    await screen.findByText(translate(im.errorPathForbidden));
    fireEvent.click(screen.getByRole("button", { name: "Rescan" }));
    await waitFor(() =>
      expect(screen.queryByText(translate(im.errorPathForbidden))).toBeNull(),
    );

    failDiscover = true;
    fireEvent.click(screen.getByRole("button", { name: "Rescan" }));
    await screen.findByText(translate(im.errorFailed));
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    failDiscover = false;
    fireEvent.click(within(mainRow).getByRole("button", { name: "Add" }));
    await waitFor(() =>
      expect(screen.queryByText(translate(im.errorFailed))).toBeNull(),
    );

    fireEvent.click(addFolderBtn);

    await waitFor(() =>
      expect(rootOps).toContainEqual({
        op: "add",
        path: "/Volumes/ModelsSSD/gguf",
      }),
    );

    const chooseFileBtn = screen.getByRole("button", {
      name: "Choose file…",
    });
    fireEvent.click(chooseFileBtn);
    await waitFor(() => expect(importCalls).toHaveLength(2));
    expect(importCalls[1]).toMatchObject({
      primary_path: "/Volumes/ModelsSSD/custom.gguf",
      source_tool: "manual",
    });
  });

  it("hides native Desktop pickers when viewing a remote Computer on Desktop", async () => {
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      computer: {
        enroll: async () => ({ computerId: "computer-local-desktop" }),
        getStatus: async () => ({
          activeOperations: 0,
          bridge: "connected",
          computerId: "computer-local-desktop",
          runtime: "ready",
        }),
        onStatus: () => () => undefined,
      },
      localModelsStorage: {
        pickDirectory: vi.fn(async () => ({ ok: true, path: "/local" })),
        pickModelFile: vi.fn(async () => ({ ok: true, path: "/local/a.gguf" })),
      },
    };

    const view = macView({
      local_import_supported: true,
      models: [
        modelView(
          localModel({
            id: "local-gemma-3-12b:Q6_K",
            name: "Gemma 3 12B",
            state: "failed",
            pool: "unified",
            fit: "unified",
            error: { code: "MODEL_FILES_MISSING" },
            local_import: {
              source_tool: "lmstudio",
              source_label: "LM Studio",
              reference_mode: "external_readonly",
              primary_path: "/remote/gemma-3-12b.gguf",
              shard_count: 1,
              standby_on_restart: true,
              missing: true,
              missing_reason: "size_changed",
            },
          }),
        ),
      ],
    });
    renderModelsPage(view, (runtime) => {
      runtime.server
        .on("POST", discoverPath, () =>
          Response.json({
            mode: "auto",
            scanned_at: "2026-12-28T10:00:00Z",
            truncated: false,
            host: {
              platform: "darwin",
              arch: "arm64",
              pool_total_bytes: gb(64),
              pool_soft_budget_bytes: gb(44),
              pool_hard_ceiling_bytes: gb(51),
              gpu_supported: true,
            },
            sources: [],
            candidates: [],
            warnings: [],
          }),
        )
        .on("POST", rootsPath, () =>
          Response.json({ max_roots: 16, roots: [] }),
        );
    });

    await openFromComputerTab();
    await screen.findByText("No models found yet");
    expect(screen.queryByRole("button", { name: "Choose folder…" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Choose file…" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Close" }));

    fireEvent.click(screen.getByRole("button", { name: "Relink Gemma 3 12B" }));
    const relinkForm = await waitFor(() => {
      const el = document.querySelector("[data-relink-dialog]");
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });
    expect(
      within(relinkForm).queryByRole("button", { name: "Choose .gguf file…" }),
    ).toBeNull();
    expect(within(relinkForm).getByText(/changed size on disk/i)).toBeTruthy();
  });

  it("renders actionable labels for all 7 real UnimportableReason wire values", async () => {
    const reasons = [
      ["cloud_placeholder", /Cloud placeholder/i],
      ["invalid_gguf", /Not a valid GGUF file/i],
      ["extensionless_split_unsupported", /Extensionless split GGUF/i],
      ["lora_adapter", /LoRA adapter/i],
      ["mmproj_only", /Vision projector/i],
      ["permission_denied", /Permission denied/i],
      ["incomplete_shards", /Incomplete split shards/i],
    ] as const;

    const view = macView({ local_import_supported: true });
    renderModelsPage(view, (runtime) => {
      runtime.server
        .on("POST", discoverPath, () =>
          Response.json({
            mode: "auto",
            scanned_at: "2026-12-28T10:00:00Z",
            truncated: false,
            host: {
              platform: "darwin",
              arch: "arm64",
              pool_total_bytes: gb(64),
              pool_soft_budget_bytes: gb(44),
              pool_hard_ceiling_bytes: gb(51),
              gpu_supported: true,
            },
            sources: [],
            candidates: reasons.map(([reason], index) => ({
              candidate_id: `cand-unimp-${index}`,
              source_kind: "manual",
              source_label: "Folder",
              display_name: `Unimportable ${index}`,
              suggested_model_id: `local-u-${index}:Q4_K_M`,
              primary_path: `/models/u-${index}.gguf`,
              canonical_path: `/models/u-${index}.gguf`,
              alternate_paths: [],
              files: [
                {
                  path: `/models/u-${index}.gguf`,
                  size_bytes: gb(1),
                  role: "weights",
                },
              ],
              sharded: false,
              shard_count: 1,
              missing_shards: [],
              mmproj_bytes: 0,
              mmproj_candidates: [],
              weights_bytes: gb(1),
              quant: "Q4_K_M",
              gguf_meta: {
                architecture: "llama",
                n_ctx_train: 8192,
                n_layer: 32,
                moe: false,
              },
              estimated_memory_bytes: gb(2),
              memory_estimate_basis: "gguf_header",
              memory_status: "comfortable",
              importable: false,
              unimportable_reason: reason,
              already_managed: false,
            })),
            warnings: [],
          }),
        )
        .on("POST", rootsPath, () =>
          Response.json({ max_roots: 16, roots: [] }),
        );
    });

    await openFromComputerTab();
    for (const [, pattern] of reasons) {
      await screen.findByText(pattern);
    }
  });

  it("renders My Models empty state with Add model when no models are installed yet", async () => {
    const view = macView({
      local_import_supported: true,
      models: [
        modelView(
          localModel({
            id: "qwen3-8b:Q4_K_M",
            name: "Qwen3 8B",
            state: "absent",
          }),
        ),
      ],
    });
    renderModelsPage(view);
    await screen.findByText("My Models");
    expect(screen.getByRole("button", { name: "Add model" })).toBeTruthy();
    expect(
      screen.getByText(
        /Download one, or add one that's already on this computer/i,
      ),
    ).toBeTruthy();
  });

  it("submits clear_mmproj: true from RelinkLocalModelDialog when requested", async () => {
    const view = macView({
      local_import_supported: true,
      models: [
        modelView(
          localModel({
            id: "local-gemma-3-12b:Q6_K",
            name: "Gemma 3 12B",
            state: "failed",
            pool: "unified",
            fit: "unified",
            error: { code: "MODEL_FILES_MISSING" },
            local_import: {
              source_tool: "lmstudio",
              source_label: "LM Studio",
              reference_mode: "external_readonly",
              primary_path: "/Volumes/SSD/gemma-3-12b.gguf",
              mmproj_path: "/Volumes/SSD/mmproj.gguf",
              shard_count: 1,
              standby_on_restart: true,
              missing: true,
              missing_reason: "fingerprint_changed",
            },
          }),
        ),
      ],
    });
    const relinkPayloads: unknown[] = [];
    renderModelsPage(view, (runtime) => {
      runtime.server.on("POST", relinkPath, async ({ request }) => {
        relinkPayloads.push(await request.json());
        return Response.json({ model_id: "local-gemma-3-12b:Q6_K" });
      });
    });

    fireEvent.click(
      await screen.findByRole("button", { name: "Relink Gemma 3 12B" }),
    );
    const relinkForm = await waitFor(() => {
      const el = document.querySelector("[data-relink-dialog]");
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });
    const checkbox = within(relinkForm).getByRole("checkbox");
    fireEvent.click(checkbox);
    fireEvent.click(screen.getByRole("button", { name: "Relink model" }));

    await waitFor(() => expect(relinkPayloads).toHaveLength(1));
    expect(relinkPayloads[0]).toEqual({
      clear_mmproj: true,
      model_id: "local-gemma-3-12b:Q6_K",
      primary_path: "/Volumes/SSD/gemma-3-12b.gguf",
    });
  });

  it("omits stale mmproj_path when relinking a moved vision model so Kit auto-discovers next to the new file", async () => {
    const view = macView({
      local_import_supported: true,
      models: [
        modelView(
          localModel({
            id: "local-qwen-vl:Q4_K_M",
            name: "Qwen VL",
            state: "failed",
            pool: "unified",
            fit: "unified",
            error: { code: "MODEL_FILES_MISSING" },
            local_import: {
              source_tool: "lmstudio",
              source_label: "LM Studio",
              reference_mode: "external_readonly",
              primary_path: "/OldDir/qwen-vl.gguf",
              mmproj_path: "/OldDir/mmproj-qwen-vl.gguf",
              shard_count: 1,
              standby_on_restart: true,
              missing: true,
              missing_reason: "not_found",
            },
          }),
        ),
      ],
    });
    const relinkPayloads: unknown[] = [];
    renderModelsPage(view, (runtime) => {
      runtime.server.on("POST", relinkPath, async ({ request }) => {
        relinkPayloads.push(await request.json());
        return Response.json({ model_id: "local-qwen-vl:Q4_K_M" });
      });
    });

    fireEvent.click(
      await screen.findByRole("button", { name: "Relink Qwen VL" }),
    );
    const relinkForm = await waitFor(() => {
      const el = document.querySelector("[data-relink-dialog]");
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });
    const primaryInput =
      within(relinkForm).getByLabelText("New GGUF file path");
    const mmprojInput = within(relinkForm).getByLabelText(
      "Vision projector path (optional)",
    );
    fireEvent.change(primaryInput, {
      target: { value: "/NewDir/qwen-vl.gguf" },
    });
    expect(mmprojInput).toHaveValue("");
    fireEvent.change(primaryInput, {
      target: { value: "/OldDir/qwen-vl.gguf" },
    });
    expect(mmprojInput).toHaveValue("/OldDir/mmproj-qwen-vl.gguf");
    fireEvent.change(primaryInput, {
      target: { value: "/NewDir/qwen-vl.gguf" },
    });
    // Typing a projector and erasing it again must not strip vision support.
    fireEvent.change(mmprojInput, { target: { value: "/NewDir/x.gguf" } });
    fireEvent.change(mmprojInput, { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: "Relink model" }));

    await waitFor(() => expect(relinkPayloads).toHaveLength(1));
    expect(relinkPayloads[0]).toEqual({
      model_id: "local-qwen-vl:Q4_K_M",
      primary_path: "/NewDir/qwen-vl.gguf",
    });
  });

  it("matches official brand icons for discovered local candidates via suggested_model_id and display_name", async () => {
    const view = macView({ local_import_supported: true, models: [] });
    const makeCandidate = (
      candidateId: string,
      displayName: string,
      suggestedModelId: string,
      fileName: string,
    ) => ({
      candidate_id: candidateId,
      source_kind: "linger",
      source_label: "Linger",
      display_name: displayName,
      suggested_model_id: suggestedModelId,
      primary_path: `/models/${fileName}`,
      canonical_path: `/models/${fileName}`,
      alternate_paths: [],
      files: [
        { path: `/models/${fileName}`, size_bytes: gb(4), role: "weights" },
      ],
      sharded: false,
      shard_count: 1,
      missing_shards: [],
      mmproj_candidates: [],
      weights_bytes: gb(4),
      quant: "Q4_K_M",
      estimated_memory_bytes: gb(5.5),
      memory_estimate_basis: "rough_1.2x_plus_0.8gb",
      memory_status: "comfortable",
      importable: true,
      already_managed: false,
    });
    renderModelsPage(view, (runtime) => {
      runtime.server
        .on("POST", discoverPath, () =>
          Response.json({
            mode: "auto",
            scanned_at: "2026-12-28T10:00:00Z",
            host: {
              platform: "darwin",
              arch: "arm64",
              pool_total_bytes: gb(64),
              pool_soft_budget_bytes: gb(24),
              pool_hard_ceiling_bytes: gb(32),
              gpu_supported: true,
            },
            sources: [
              {
                kind: "linger",
                label: "Linger",
                roots: ["/Users/demo/.simplexai/runtime/localmodels/models"],
                found: true,
                candidate_count: 3,
              },
            ],
            candidates: [
              makeCandidate(
                "cand-llama",
                "Llama 3.1 8B",
                "local-llama-3-1-8b-aaa111",
                "llama.gguf",
              ),
              makeCandidate(
                "cand-deepseek",
                "DeepSeek R1 8B",
                "local-deepseek-r1-8b-bbb222",
                "deepseek.gguf",
              ),
              makeCandidate(
                "cand-spark",
                "Spark X2.6 4B",
                "local-spark-x2-6-4b-ccc333",
                "spark.gguf",
              ),
            ],
            truncated: false,
            warnings: [],
          }),
        )
        .on("POST", rootsPath, () =>
          Response.json({ max_roots: 16, roots: [] }),
        );
    });

    await openFromComputerTab();
    await screen.findByText("Llama 3.1 8B");

    const brandFor = (candidateId: string) =>
      document
        .querySelector(`[data-import-candidate="${candidateId}"] [data-brand]`)
        ?.getAttribute("data-brand");
    expect(brandFor("cand-llama")).toBe("meta");
    expect(brandFor("cand-deepseek")).toBe("deepseek");
    expect(brandFor("cand-spark")).toBe("xhtoken");
  });

  it("maps structured error codes, picker errors, and narrow auxiliary GGUF paths", () => {
    expect([
      localImportErrorCopy("LOCAL_PATH_FORBIDDEN", translate),
      localImportErrorCopy("LOCAL_IMPORT_UNSUPPORTED", translate),
      localImportErrorCopy("LOCAL_IMPORT_FAILED", translate),
      localImportErrorCopy("UNKNOWN_CODE", translate),
      localImportPickerErrorCopy("INVALID_PATH", translate),
      localImportPickerErrorCopy("FAILED", translate),
    ]).toEqual([
      translate(im.errorPathForbidden),
      translate(im.errorUnsupported),
      translate(im.errorFailed),
      translate(im.errorFailed),
      translate(im.pickerInvalidPath),
      translate(im.pickerFailed),
    ]);
    expect([
      isAuxiliaryLocalImportPath("/m/dflash.gguf"),
      isAuxiliaryLocalImportPath("/m/dflash2-Qwen4-Q4_K_M.gguf"),
      isAuxiliaryLocalImportPath("/h/snapshots/a/dflash2/Qwen4-Q4_K_M.gguf"),
      isAuxiliaryLocalImportPath("/m/dspark-DeepSeek-Q4_K_M.gguf"),
      isAuxiliaryLocalImportPath("/m/lora-adapter.gguf"),
      isAuxiliaryLocalImportPath("/h/snapshots/a/lora/adapter-q4.gguf"),
      isAuxiliaryLocalImportPath("/m/mtp.gguf"),
      isAuxiliaryLocalImportPath("/m/mtp_head.gguf"),
      isAuxiliaryLocalImportPath("/m/drafter-qwen.gguf"),
      isAuxiliaryLocalImportPath("/m/imatrix-qwen.gguf"),
      isAuxiliaryLocalImportPath("/m/ggml-vocab-qwen.gguf"),
      isAuxiliaryLocalImportPath("/h/snapshots/a/MTP/dflash.gguf"),
      isAuxiliaryLocalImportPath("C:\\x\\snapshots\\a\\drafts\\m.gguf"),
      isAuxiliaryLocalImportPath("/h/snapshots/a/MTP/dflash.bin"),
      isAuxiliaryLocalImportPath("/m/Eagle-7B-Q4_K_M.gguf"),
      isAuxiliaryLocalImportPath("/m/Eagle-1-Mini.Q4_K_M.gguf"),
      isAuxiliaryLocalImportPath("/m/Eagle-X5-7B-Q4_K_M.gguf"),
      isAuxiliaryLocalImportPath("/m/Medusa-13B-Q4_K_M.gguf"),
      isAuxiliaryLocalImportPath("/m/Qwen4-35B-A3B-MTP-Q4_K_M.gguf"),
      isAuxiliaryLocalImportPath(
        "/m/Llama-3.1-8B-Instruct-LoRA-merged-Q4_K_M.gguf",
      ),
      isAuxiliaryLocalImportPath("/m/Qwen2.5-7B-LoRA-Q4_K_M.gguf"),
      isAuxiliaryLocalImportPath("/m/Flora-7B-Q4_K_M.gguf"),
      isAuxiliaryLocalImportPath("/u/drafts/real-model-Q4_K_M.gguf"),
    ]).toEqual([
      true,
      true,
      true,
      true,
      true,
      true,
      true,
      true,
      true,
      true,
      true,
      true,
      true,
      false,
      false,
      false,
      false,
      false,
      false,
      false,
      false,
      false,
      false,
    ]);
  });
});

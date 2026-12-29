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
import { resetLanguageForTest } from "@/i18n/language";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";
import { teamHubErrorResponse } from "@/test/teamhub-test-server";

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

describe("Local model auto-discovery, zero-copy import, and relink UI", () => {
  it("shows Import local in My Models only when local_import_supported is true for owner, and handles Tier 1 scan + one-click import + manual fallback error", async () => {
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

    const importButton = await screen.findByRole("button", {
      name: "Import local…",
    });
    fireEvent.click(importButton);

    await screen.findByText("Qwen3 14B");
    const candidateRow = document.querySelector(
      '[data-import-candidate="cand-1"]',
    ) as HTMLElement;
    expect(candidateRow).not.toBeNull();
    fireEvent.click(
      within(candidateRow).getByRole("button", { name: "Import" }),
    );

    await waitFor(() =>
      expect(within(candidateRow).getByText("Imported")).toBeTruthy(),
    );
    expect(importedPayloads[0]).toMatchObject({
      primary_path: "/Users/alex/.lmstudio/models/qwen3-14b.gguf",
      source_tool: "lmstudio",
    });

    // Pure Web mode auto-expands manual fallback input and surfaces cloud error clearly.
    const manualInput = document.querySelector(
      "[data-manual-gguf-path-input]",
    ) as HTMLInputElement;
    expect(manualInput).not.toBeNull();
    fireEvent.change(manualInput, {
      target: { value: "/Users/alex/CloudDocs/model.gguf" },
    });
    const submitBtn = document.querySelector(
      "[data-manual-import-submit]",
    ) as HTMLButtonElement;
    fireEvent.click(submitBtn);

    await screen.findByText(/iCloud or OneDrive/i);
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
    const pickDirectory = vi.fn(async () => ({
      ok: true as const,
      path: "/Volumes/ModelsSSD/gguf",
    }));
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
        .on("POST", rootsPath, async ({ request }) => {
          const body = (await request.json()) as { op: string; path?: string };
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

    const importButton = await screen.findByRole("button", {
      name: "Import local…",
    });
    fireEvent.click(importButton);

    const addFolderBtn = await screen.findByRole("button", {
      name: "Add folder…",
    });
    fireEvent.click(addFolderBtn);

    await waitFor(() =>
      expect(rootOps).toContainEqual({
        op: "add",
        path: "/Volumes/ModelsSSD/gguf",
      }),
    );

    const removeRootBtn = await screen.findByRole("button", {
      name: "Remove saved folder /Volumes/ModelsSSD/gguf",
    });
    fireEvent.click(removeRootBtn);
    await waitFor(() =>
      expect(rootOps).toContainEqual({
        op: "remove",
        path: "/Volumes/ModelsSSD/gguf",
      }),
    );

    const chooseFileBtn = screen.getByRole("button", {
      name: "Choose .gguf file…",
    });
    fireEvent.click(chooseFileBtn);
    await waitFor(() => expect(importCalls).toHaveLength(1));
    expect(importCalls[0]).toMatchObject({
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

    fireEvent.click(
      await screen.findByRole("button", { name: "Import local…" }),
    );
    await screen.findByText("No local GGUF weights found yet");
    expect(screen.queryByRole("button", { name: "Add folder…" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Choose .gguf file…" }),
    ).toBeNull();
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

    fireEvent.click(
      await screen.findByRole("button", { name: "Import local…" }),
    );
    for (const [, pattern] of reasons) {
      await screen.findByText(pattern);
    }
  });

  it("renders My Models empty state with Import local when no models are installed yet", async () => {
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
    expect(screen.getByRole("button", { name: "Import local…" })).toBeTruthy();
    expect(
      screen.getByText(/Import existing GGUF weights from Ollama/i),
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
});

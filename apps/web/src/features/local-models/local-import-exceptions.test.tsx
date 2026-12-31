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
import { localImportMessages as im } from "./local-import.messages";
import { localImportErrorCopy } from "./local-import-queries";
import { gb, localModel, macView } from "./local-models-test-support";
import { RelinkLocalModelDialog } from "./relink-local-model-dialog";

const tenantId = "tenant-northstar";
const computerId = "computer-mac";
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

function clearDesktopBridge() {
  delete (window as { lingerDesktop?: unknown }).lingerDesktop;
}

afterEach(() => {
  cleanup();
  clearDesktopBridge();
});

function emptyDiscoverJson() {
  return Response.json({
    candidates: [],
    host: {
      arch: "arm64",
      gpu_supported: true,
      platform: "darwin",
      pool_hard_ceiling_bytes: gb(51),
      pool_soft_budget_bytes: gb(44),
      pool_total_bytes: gb(64),
    },
    mode: "auto",
    scanned_at: "2026-12-30T10:00:00Z",
    sources: [],
    truncated: false,
    warnings: [],
  });
}

describe("Local model import & Relink exception scenarios", () => {
  it("does not mutate scan roots or import when native picker resolves after unmount", async () => {
    let resolveDir!: (val: { ok: true; path: string }) => void;
    let resolveFile!: (val: { ok: true; path: string }) => void;
    const pickDirectory = vi.fn(
      () =>
        new Promise<{ ok: true; path: string }>((resolve) => {
          resolveDir = resolve;
        }),
    );
    const pickModelFile = vi.fn(
      () =>
        new Promise<{ ok: true; path: string }>((resolve) => {
          resolveFile = resolve;
        }),
    );
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      localModelsStorage: { pickDirectory, pickModelFile },
    };

    const runtime = createTestTeamHubRuntime();
    const mutations: string[] = [];
    runtime.server
      .on("POST", customSearchPath, () =>
        Response.json({ results: [], warnings: [] }),
      )
      .on("POST", discoverPath, () => emptyDiscoverJson())
      .on("POST", rootsPath, ({ body }) => {
        const req = body as { op: string };
        if (req.op !== "list") mutations.push(`roots:${req.op}`);
        return Response.json({ max_roots: 16, roots: [] });
      })
      .on("POST", importPath, () => {
        mutations.push("import");
        return Response.json({ already_existed: false, model_id: "m1" });
      });

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const rendered = render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <AddModelModal
            canImportLocal
            initialTab="local"
            isLocalDesktop
            offline={false}
            onClose={vi.fn()}
            tenantId={tenantId}
            view={macView()}
          />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    const chooseFolderBtn = await screen.findByRole("button", {
      name: translate(im.chooseFolderAction),
    });
    fireEvent.click(chooseFolderBtn);
    await waitFor(() => expect(pickDirectory).toHaveBeenCalledOnce());

    // Picker busy disables both picker buttons until settled.
    expect(chooseFolderBtn).toBeDisabled();
    expect(
      screen.getByRole("button", {
        name: translate(im.chooseFileSimpleAction),
      }),
    ).toBeDisabled();

    // Unmount modal while native picker is still open.
    rendered.unmount();
    resolveDir({ ok: true, path: "/Volumes/Models/late" });
    await Promise.resolve();
    await Promise.resolve();
    expect(mutations).toEqual([]);

    // Same guard for pickModelFile resolving after switching away from local tab.
    const rendered2 = render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <AddModelModal
            canImportLocal
            initialTab="local"
            isLocalDesktop
            offline={false}
            onClose={vi.fn()}
            tenantId={tenantId}
            view={macView()}
          />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    const chooseFileBtn = await screen.findByRole("button", {
      name: translate(im.chooseFileSimpleAction),
    });
    fireEvent.click(chooseFileBtn);
    await waitFor(() => expect(pickModelFile).toHaveBeenCalledOnce());
    fireEvent.click(screen.getByRole("tab", { name: "Download" }));
    resolveFile({ ok: true, path: "/Volumes/Models/late.gguf" });
    await Promise.resolve();
    await Promise.resolve();
    expect(mutations).toEqual([]);
    rendered2.unmount();
  });

  it("shows remote-accurate empty state without picker prompts, hides empty box on scan error, and marks missing scan roots", async () => {
    const runtime = createTestTeamHubRuntime();
    let failScan = false;
    runtime.server
      .on("POST", discoverPath, () =>
        failScan
          ? teamHubErrorResponse(504, "LOCAL_IMPORT_TIMEOUT", "timed out")
          : emptyDiscoverJson(),
      )
      .on("POST", rootsPath, () =>
        Response.json({
          max_roots: 16,
          roots: [
            {
              added_at: "2026-12-20T00:00:00Z",
              canonical_key: "missing-root",
              exists: false,
              path: "/Volumes/Unplugged/Models",
            },
          ],
        }),
      );

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <AddModelModal
            canImportLocal
            initialTab="local"
            isLocalDesktop={false}
            offline={false}
            onClose={vi.fn()}
            tenantId={tenantId}
            view={macView()}
          />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    expect(
      await screen.findByText(translate(im.noDiscoveredRemoteBody)),
    ).toBeVisible();
    expect(
      screen.queryByText(translate(im.noDiscoveredBody)),
    ).not.toBeInTheDocument();
    expect(
      screen.getByTitle(
        translate(im.folderMissingSuffix, {
          path: "/Volumes/Unplugged/Models",
        }),
      ),
    ).toBeVisible();

    // Scan failure with null discovery hides the empty-state box and shows timeout error copy.
    cleanup();
    failScan = true;
    render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <AddModelModal
            canImportLocal
            initialTab="local"
            isLocalDesktop={false}
            offline={false}
            onClose={vi.fn()}
            tenantId={tenantId}
            view={macView()}
          />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    expect(await screen.findByText(translate(im.errorTimeout))).toBeVisible();
    expect(
      screen.queryByText(translate(im.noDiscoveredTitle)),
    ).not.toBeInTheDocument();
    expect(localImportErrorCopy("LOCAL_IMPORT_TIMEOUT", translate)).toBe(
      translate(im.errorTimeout),
    );
  });

  it("uses local-import offline copy on the From this computer tab and surfaces picker NOT_AVAILABLE cleanly", async () => {
    const runtime = createTestTeamHubRuntime();
    runtime.server
      .on("POST", discoverPath, () => emptyDiscoverJson())
      .on("POST", rootsPath, () => Response.json({ max_roots: 16, roots: [] }));
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <AddModelModal
            canImportLocal
            initialTab="local"
            isLocalDesktop
            offline
            onClose={vi.fn()}
            tenantId={tenantId}
            view={macView()}
          />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    expect(screen.getByText(translate(im.errorOffline))).toBeVisible();

    cleanup();
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      localModelsStorage: {
        pickDirectory: vi.fn(async () => ({
          code: "NOT_AVAILABLE" as const,
          ok: false as const,
        })),
        pickModelFile: vi.fn(async () => ({
          code: "NOT_AVAILABLE" as const,
          ok: false as const,
        })),
      },
    };
    render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <AddModelModal
            canImportLocal
            initialTab="local"
            isLocalDesktop
            offline={false}
            onClose={vi.fn()}
            tenantId={tenantId}
            view={macView()}
          />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    const chooseDir = await screen.findByRole("button", {
      name: translate(im.chooseFolderAction),
    });
    fireEvent.click(chooseDir);
    expect(await screen.findByText(translate(im.pickerFailed))).toBeVisible();
  });

  it("guards RelinkLocalModelDialog against late onClose after unmount, IME Enter submit, stale errors, and Cancel while pending", async () => {
    let resolveRelink!: (res: Response) => void;
    let relinkCalls = 0;
    const runtime = createTestTeamHubRuntime();
    runtime.server.on("POST", relinkPath, () => {
      relinkCalls += 1;
      if (relinkCalls === 1) {
        return teamHubErrorResponse(422, "NOT_A_GGUF_FILE", "bad gguf");
      }
      return new Promise<Response>((resolve) => {
        resolveRelink = resolve;
      });
    });

    const onClose = vi.fn();
    const model = localModel({
      id: "local-qwen:Q4_K_M",
      name: "Qwen Local",
      local_import: {
        missing: true,
        missing_reason: "not_found",
        mmproj_path: "/models/mmproj.gguf",
        primary_path: "/models/old.gguf",
        reference_mode: "external_readonly",
        shard_count: 1,
        source_label: "LM Studio",
        source_tool: "lmstudio",
        standby_on_restart: true,
      },
      state: "failed",
    });

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const rendered = render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <RelinkLocalModelDialog
            computerId={computerId}
            isLocalDesktop={false}
            model={model}
            onClose={onClose}
            tenantId={tenantId}
          />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    const pathInput = screen.getByLabelText(translate(im.relinkNewPathLabel));
    // IME composition Enter is ignored.
    const imeEnter = new KeyboardEvent("keydown", {
      bubbles: true,
      cancelable: true,
      key: "Enter",
    });
    Object.defineProperty(imeEnter, "isComposing", { value: true });
    pathInput.dispatchEvent(imeEnter);
    expect(imeEnter.defaultPrevented).toBe(true);
    expect(relinkCalls).toBe(0);

    // First submit returns error; editing path clears stale errorText.
    const submitBtn = screen.getByRole("button", {
      name: translate(im.relinkConfirm),
    });
    fireEvent.click(submitBtn);
    expect(await screen.findByText(translate(im.errorNotGguf))).toBeVisible();

    fireEvent.change(pathInput, { target: { value: "/models/moved.gguf" } });
    expect(
      screen.queryByText(translate(im.errorNotGguf)),
    ).not.toBeInTheDocument();

    // Second submit stays pending: Cancel is disabled, and unmounting before resolution prevents late onClose.
    fireEvent.click(submitBtn);
    await waitFor(() => expect(relinkCalls).toBe(2));
    expect(screen.getByRole("button", { name: "Cancel" })).toBeDisabled();

    rendered.unmount();
    resolveRelink(Response.json({ model_id: "local-qwen:Q4_K_M" }));
    await Promise.resolve();
    await Promise.resolve();
    expect(onClose).not.toHaveBeenCalled();
  });
});

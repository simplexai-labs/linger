import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { resetLanguageForTest, setLanguage } from "@/i18n/language";
import zhCN from "@/i18n/locales/zh-CN.json";

import { ModelRow } from "./local-model-row";
import type { LocalModel, LocalModelsView } from "./local-models-queries";
import { modelStatus } from "./local-models-rules";

afterEach(() => {
  resetLanguageForTest();
});

const MB = 1024 * 1024;
const TOTAL = 1000 * MB;

function makeModel(overrides: Partial<LocalModel> = {}): LocalModel {
  return {
    availability: { downloadable: true },
    context_tokens: 32768,
    description: "Test local model.",
    download_bytes: TOTAL,
    fit: "gpu",
    id: "qwen3-8b:Q4_K_M",
    memory_bytes: 4 * 1024 * MB,
    name: "Qwen3 8B",
    pool: "gpu:0",
    quant: "Q4_K_M",
    recommended: false,
    state: "downloading",
    vision: false,
    ...overrides,
  };
}

function makeView(model: LocalModel): LocalModelsView {
  return {
    available: true,
    computer: {
      computer_id: "comp-1",
      display_name: "Studio Mac",
      status: "online",
    },
    models: [{ model, used_by: [] }],
    observed_at: "2026-12-08T10:00:00Z",
    pools: [],
    viewer_is_owner: true,
  };
}

function renderRow(
  model: LocalModel,
  options: {
    expanded?: boolean;
    onCancelWeightUpdate?: () => void;
    onUpdateWeights?: () => void;
    onUpgradeEngine?: () => void;
    onUseForAgents?: () => void;
    requested?:
      | "cancel"
      | "download"
      | "load"
      | "remove"
      | "unload"
      | "update_weights"
      | "upgrade_engine";
    view?: LocalModelsView;
  } = {},
) {
  const entry = {
    model,
    status: modelStatus(model),
    used_by: [],
  };
  return (
    <ModelRow
      disabled={false}
      entry={entry}
      expanded={options.expanded ?? false}
      onCancel={vi.fn()}
      onCancelWeightUpdate={options.onCancelWeightUpdate}
      onDownload={vi.fn()}
      onLoad={vi.fn()}
      onRemove={vi.fn()}
      onToggle={vi.fn()}
      onUnload={vi.fn()}
      onUpdateWeights={options.onUpdateWeights}
      onUpgradeEngine={options.onUpgradeEngine}
      onUseForAgents={options.onUseForAgents}
      requested={options.requested}
      view={options.view ?? makeView(model)}
    />
  );
}

describe("ModelRow download progress", () => {
  it("holds progress monotonic across multi-file verify drops and preserves source", () => {
    const initial = makeModel({
      download: {
        bytes_per_second: 20 * MB,
        done_bytes: 320 * MB,
        source: "modelscope",
        step: "download",
        total_bytes: TOTAL,
      },
    });
    const { rerender } = render(renderRow(initial));

    expect(
      screen.getByRole("progressbar", { name: "Qwen3 8B download progress" }),
    ).toHaveAttribute("aria-valuenow", "32");
    expect(screen.getByText(/Downloading · 32%/u)).toBeVisible();

    // Mid-download verify drops done_bytes to 8 MiB and flashes default huggingface.
    rerender(
      renderRow(
        makeModel({
          download: {
            bytes_per_second: 0,
            done_bytes: 8 * MB,
            source: "huggingface",
            step: "verify",
            total_bytes: TOTAL,
          },
        }),
      ),
    );
    expect(
      screen.getByRole("progressbar", { name: "Qwen3 8B download progress" }),
    ).toHaveAttribute("aria-valuenow", "32");
    expect(screen.getByText("Downloading")).toBeVisible();

    // Next file resumes downloading below high-water mark, then advances past it.
    rerender(
      renderRow(
        makeModel({
          download: {
            bytes_per_second: 25 * MB,
            done_bytes: 100 * MB,
            source: "modelscope",
            step: "download",
            total_bytes: TOTAL,
          },
        }),
      ),
    );
    expect(
      screen.getByRole("progressbar", { name: "Qwen3 8B download progress" }),
    ).toHaveAttribute("aria-valuenow", "32");

    rerender(
      renderRow(
        makeModel({
          download: {
            bytes_per_second: 25 * MB,
            done_bytes: 640 * MB,
            source: "modelscope",
            step: "download",
            total_bytes: TOTAL,
          },
        }),
      ),
    );
    expect(
      screen.getByRole("progressbar", { name: "Qwen3 8B download progress" }),
    ).toHaveAttribute("aria-valuenow", "64");

    // Final verify at 100% completes smoothly.
    rerender(
      renderRow(
        makeModel({
          download: {
            bytes_per_second: 0,
            done_bytes: TOTAL,
            source: "modelscope",
            step: "verify",
            total_bytes: TOTAL,
          },
        }),
      ),
    );
    expect(
      screen.getByRole("progressbar", { name: "Qwen3 8B download progress" }),
    ).toHaveAttribute("aria-valuenow", "100");
  });

  it("shows 100% for unknown-total verify and resets high-water state when switching model IDs", () => {
    const first = makeModel({
      download: {
        bytes_per_second: 0,
        done_bytes: 0,
        step: "verify",
        total_bytes: 0,
      },
      id: "model-a",
      name: "Model A",
    });
    const { rerender } = render(renderRow(first));
    expect(
      screen.getByRole("progressbar", { name: "Model A download progress" }),
    ).toHaveAttribute("aria-valuenow", "100");

    // Switching to another variant ID starts cleanly from its own progress.
    rerender(
      renderRow(
        makeModel({
          download: {
            bytes_per_second: 10 * MB,
            done_bytes: 100 * MB,
            source: "modelscope",
            step: "download",
            total_bytes: TOTAL,
          },
          id: "model-b",
          name: "Model B",
        }),
      ),
    );
    expect(
      screen.getByRole("progressbar", { name: "Model B download progress" }),
    ).toHaveAttribute("aria-valuenow", "10");
  });
});

describe("ModelRow unavailable VRAM and reclaimable RAM copy", () => {
  const win64Usable = 68_090_331_136; // 63.41 GiB usable on a 64 GB Windows PC
  const gib = (n: number) => Math.round(n * 1024 ** 3);

  it("shows GPU VRAM status wording instead of computer-memory wording for VRAM-blocked spotlight rows", async () => {
    const vramBlocked = makeModel({
      availability: {
        downloadable: false,
        reason: {
          code: "MEMORY_INSUFFICIENT",
          have_bytes: gib(4),
          memory_kind: "vram",
          need_bytes: gib(7.5),
        },
      },
      fit: "none",
      group_id: "inkling-2-mini",
      id: "inkling-2-mini-q4-poly:ud-q4_k_xl",
      memory_bytes: gib(7.5),
      name: "Inkling 2 Mini",
      pool: undefined,
      state: "absent",
    });
    const view: LocalModelsView = {
      ...makeView(vramBlocked),
      computer: {
        computer_id: "comp-win",
        display_name: "WIN-PC",
        host: {
          arch: "x86_64",
          disk_free_bytes: gib(200),
          engine_label: "PolyStrata · CUDA",
          gpus: [
            {
              free_bytes: gib(4),
              index: 0,
              name: "NVIDIA GeForce RTX 4050",
              total_bytes: gib(6),
            },
          ],
          os_label: "Windows 11",
          platform: "windows",
          ram_total_bytes: win64Usable,
        },
        status: "online",
      },
      pools: [
        {
          external_holders: [],
          gpu_index: 0,
          holders: [],
          id: "gpu:0",
          kind: "gpu",
          total_bytes: gib(6),
          used_bytes: gib(2),
        },
        {
          external_holders: [],
          holders: [],
          id: "system",
          kind: "system",
          total_bytes: win64Usable,
          used_bytes: gib(12),
        },
      ],
    };

    const { container, rerender } = render(
      renderRow(vramBlocked, { expanded: true, view }),
    );
    const expandedIssue = container.querySelector("[data-expanded-issue]");
    expect(expandedIssue).toBeVisible();
    expect(expandedIssue).toHaveAttribute("data-expanded-issue", "danger");
    expect(expandedIssue).toHaveTextContent(/GPU memory|VRAM/u);

    await setLanguage("zh-CN");
    rerender(renderRow(vramBlocked, { expanded: true, view }));
    const zhExpandedIssue = container.querySelector("[data-expanded-issue]");
    expect(zhExpandedIssue).toBeVisible();
    expect(zhExpandedIssue).toHaveTextContent(
      zhCN.localModels.unavailableVramSizes
        .split("{need}")[1]!
        .split("{have}")[0]!
        .trim(),
    );
    expect(
      screen.queryByText(zhCN.localModels.blockedTooLarge),
    ).not.toBeInTheDocument();
  });

  it("shows reclaimable status and tooltip guidance on a 63.41 GiB Windows PC against a 64 GiB RAM floor", async () => {
    await setLanguage("zh-CN");
    const ramBlocked = makeModel({
      availability: {
        downloadable: false,
        reason: {
          code: "MEMORY_INSUFFICIENT",
          have_bytes: gib(18),
          memory_kind: "ram",
          need_bytes: gib(64),
        },
      },
      fit: "none",
      group_id: "inkling-2-mini",
      id: "inkling-2-mini-q4-poly:ud-q4_k_xl",
      memory_bytes: gib(64),
      name: "Inkling 2 Mini",
      pool: undefined,
      state: "absent",
    });
    const view: LocalModelsView = {
      ...makeView(ramBlocked),
      computer: {
        computer_id: "comp-win",
        display_name: "WIN-PC",
        host: {
          arch: "x86_64",
          disk_free_bytes: gib(200),
          engine_label: "PolyStrata · CUDA",
          gpus: [
            {
              free_bytes: gib(7),
              index: 0,
              name: "NVIDIA GeForce RTX 4070",
              total_bytes: gib(8),
            },
          ],
          os_label: "Windows 11",
          platform: "windows",
          ram_total_bytes: win64Usable,
        },
        status: "online",
      },
      pools: [
        {
          external_holders: [{ bytes: gib(40), name: "Chrome" }],
          holders: [],
          id: "system",
          kind: "system",
          total_bytes: win64Usable,
          used_bytes: win64Usable - gib(18),
        },
      ],
    };

    const { container } = render(
      renderRow(ramBlocked, { expanded: true, view }),
    );
    expect(
      screen.getByText(zhCN.localModels.statusNotEnoughMemory),
    ).toBeVisible();
    expect(
      screen.queryByText(zhCN.localModels.blockedTooLarge),
    ).not.toBeInTheDocument();
    const expectedIssue =
      zhCN.localModels.unavailableSystemMemorySizesReclaimable
        .replace("{need}", "64 GB")
        .replace("{have}", "18 GB");
    expect(container.querySelector("[data-expanded-issue]")).toHaveTextContent(
      expectedIssue,
    );
    expect(
      screen.getByRole("button", { name: "Inkling 2 Mini" }),
    ).toHaveAccessibleDescription(expectedIssue);
  });

  it("renders manual weight update button, progress cancel, and failure state", () => {
    const rev = "a".repeat(64);
    const onUpdateWeights = vi.fn();
    const onCancelWeightUpdate = vi.fn();
    const installed = makeModel({
      id: "qwen3-8b:Q4_K_M",
      name: "Qwen 3 8B (Q4_K_M)",
      state: "idle",
      weight_update: {
        download_bytes: Math.round(1.2 * gib(1)),
        target_revision: rev,
      },
    });
    const { rerender } = render(
      renderRow(installed, {
        onCancelWeightUpdate,
        onUpdateWeights,
      }),
    );
    const updateBtn = screen.getByRole("button", {
      name: "Update Qwen 3 8B (Q4_K_M)",
    });
    expect(updateBtn).toHaveTextContent("Update (1.2 GB)");
    updateBtn.click();
    expect(onUpdateWeights).toHaveBeenCalledTimes(1);

    const updating = makeModel({
      ...installed,
      weight_update: {
        download_bytes: Math.round(1.2 * gib(1)),
        in_progress: true,
        progress: { done_bytes: 50, step: "download", total_bytes: 100 },
        target_revision: rev,
      },
    });
    rerender(
      renderRow(updating, {
        onCancelWeightUpdate,
        onUpdateWeights,
      }),
    );
    expect(screen.getByRole("progressbar")).toHaveAttribute(
      "aria-valuenow",
      "50",
    );
    screen
      .getByRole("button", {
        name: "Cancel update of Qwen 3 8B (Q4_K_M)",
      })
      .click();
    expect(onCancelWeightUpdate).toHaveBeenCalledTimes(1);

    const failed = makeModel({
      ...installed,
      weight_update: {
        download_bytes: Math.round(1.2 * gib(1)),
        error: { code: "CHECKSUM_MISMATCH" },
        target_revision: rev,
      },
    });
    rerender(
      renderRow(failed, {
        onCancelWeightUpdate,
        onUpdateWeights,
      }),
    );
    expect(
      screen.getByText("Weight update failed — current weights are intact."),
    ).toBeVisible();
  });

  it("disables conflicting buttons, deduplicates Cancelling, and renders 0% for unknown-total downloads during weight updates", () => {
    const rev = "b".repeat(64);
    const updatingZeroTotal = makeModel({
      engine: "llama.cpp",
      engine_update: {
        available: true,
        target_version: "1.1",
        upgradeable: true,
      },
      id: "qwen3-8b:Q4_K_M",
      name: "Qwen 3 8B (Q4_K_M)",
      state: "idle",
      weight_update: {
        download_bytes: Math.round(1.2 * gib(1)),
        in_progress: true,
        progress: { done_bytes: 0, step: "download", total_bytes: 0 },
        target_revision: rev,
      },
    });
    const { rerender } = render(
      renderRow(updatingZeroTotal, {
        expanded: true,
        onCancelWeightUpdate: vi.fn(),
        onUpdateWeights: vi.fn(),
        onUpgradeEngine: vi.fn(),
        onUseForAgents: vi.fn(),
      }),
    );

    // Conflicting controls are disabled while Cancel stays enabled.
    expect(
      screen.getByRole("button", { name: "Use Qwen 3 8B (Q4_K_M)" }),
    ).toBeDisabled();
    expect(
      screen.getByRole("button", { name: "Start Qwen 3 8B (Q4_K_M)" }),
    ).toBeDisabled();
    expect(
      screen.getByRole("button", { name: "Upgrade to 1.1" }),
    ).toBeDisabled();
    expect(
      screen.getByRole("button", { name: "Remove from computer" }),
    ).toBeDisabled();
    expect(
      screen.getByRole("button", {
        name: "Cancel update of Qwen 3 8B (Q4_K_M)",
      }),
    ).toBeEnabled();

    // step="download" with total_bytes=0 renders 0% (not 100%) without indeterminate pulse.
    const downloadBar = screen.getByRole("progressbar");
    expect(downloadBar).toHaveAttribute("aria-valuenow", "0");
    expect(downloadBar.firstElementChild).not.toHaveClass("animate-pulse");

    // Missing progress and step="verify" keep the pulsing indeterminate 100% bar.
    rerender(
      renderRow(
        makeModel({
          ...updatingZeroTotal,
          weight_update: {
            download_bytes: Math.round(1.2 * gib(1)),
            in_progress: true,
            target_revision: rev,
          },
        }),
        {
          expanded: true,
          onCancelWeightUpdate: vi.fn(),
          onUpdateWeights: vi.fn(),
        },
      ),
    );
    const missingProgressBar = screen.getByRole("progressbar");
    expect(missingProgressBar).toHaveAttribute("aria-valuenow", "100");
    expect(missingProgressBar.firstElementChild).toHaveClass("animate-pulse");

    rerender(
      renderRow(
        makeModel({
          ...updatingZeroTotal,
          weight_update: {
            download_bytes: Math.round(1.2 * gib(1)),
            in_progress: true,
            progress: { done_bytes: 0, step: "verify", total_bytes: 0 },
            target_revision: rev,
          },
        }),
        {
          expanded: true,
          onCancelWeightUpdate: vi.fn(),
          onUpdateWeights: vi.fn(),
        },
      ),
    );
    const verifyBar = screen.getByRole("progressbar");
    expect(verifyBar).toHaveAttribute("aria-valuenow", "100");
    expect(verifyBar.firstElementChild).toHaveClass("animate-pulse");

    // requested="cancel" during weight update renders exactly one Cancelling indicator (idle and loaded).
    for (const state of ["idle", "loaded"] as const) {
      rerender(
        renderRow(
          makeModel({
            ...updatingZeroTotal,
            state,
          }),
          {
            onCancelWeightUpdate: vi.fn(),
            onUpdateWeights: vi.fn(),
            requested: "cancel",
          },
        ),
      );
      expect(screen.getAllByText(/Cancelling/u)).toHaveLength(1);
    }
  });
});

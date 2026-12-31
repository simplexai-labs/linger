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
  options: { expanded?: boolean; view?: LocalModelsView } = {},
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
      onDownload={vi.fn()}
      onLoad={vi.fn()}
      onRemove={vi.fn()}
      onToggle={vi.fn()}
      onUnload={vi.fn()}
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

  it("renders a gentle non-blocking elastic hint for fits_now Tier 2 rows without low-memory warnings", async () => {
    const winElastic = makeModel({
      engine: "polystrata",
      engine_display_name: "PolyStrata",
      fit: "gpu",
      fits_now: true,
      id: "inkling-2-mini-q3-poly:UD-Q3_K_XL",
      memory_bytes: gib(8.05),
      minimum_memory_bytes: gib(5.25),
      name: "Inkling 2 Mini",
      note: { code: "NO_ROOM_TO_LOAD" },
      pool: "gpu:0",
      state: "idle",
    });
    const view: LocalModelsView = {
      ...makeView(winElastic),
      pools: [
        {
          external_holders: [],
          gpu_index: 0,
          holders: [],
          id: "gpu:0",
          kind: "gpu",
          total_bytes: gib(8),
          used_bytes: gib(2),
        },
      ],
    };

    const { container, rerender } = render(renderRow(winElastic, { view }));
    const article = container.querySelector("article")!;
    expect(article).toHaveAttribute("data-admission-tier", "elastic");
    expect(article).toHaveAttribute("data-availability", "active");
    expect(screen.queryByText("Not enough memory")).not.toBeInTheDocument();
    expect(container.querySelector("[data-elastic-hint]")).toHaveTextContent(
      /elastic memory/i,
    );

    // Expanding hides the duplicate inline row hint while keeping the info notice in details.
    rerender(renderRow(winElastic, { expanded: true, view }));
    expect(container.querySelector("[data-elastic-hint]")).toBeNull();
    expect(container.querySelector("[data-expanded-issue]")).toHaveAttribute(
      "data-expanded-issue",
      "info",
    );
    expect(container.querySelector("[data-expanded-issue]")).toHaveTextContent(
      /elastic memory/i,
    );

    await setLanguage("zh-CN");
    rerender(renderRow(winElastic, { view }));
    expect(container.querySelector("[data-elastic-hint]")).toHaveTextContent(
      zhCN.localModels.elasticMemoryHint,
    );
    expect(
      screen.queryByText(zhCN.localModels.statusNotEnoughMemory),
    ).not.toBeInTheDocument();
  });

  it("reconciles standby shortfall basis against primary pool and omits contradictory have_bytes when need <= free", () => {
    const basisMismatchStandby = makeModel({
      availability: {
        downloadable: true,
        reason: {
          code: "MEMORY_INSUFFICIENT",
          have_bytes: gib(15.1),
          memory_kind: "unified",
          need_bytes: gib(34.6),
        },
      },
      fit: "unified",
      fits_now: false,
      id: "standby-basis:Q4",
      memory_bytes: gib(34.6),
      name: "Standby Basis",
      pool: "unified",
      state: "idle",
    });
    const unifiedView: LocalModelsView = {
      ...makeView(basisMismatchStandby),
      pools: [
        {
          external_holders: [],
          holders: [],
          id: "unified",
          kind: "unified",
          total_bytes: gib(18),
          used_bytes: gib(8.6),
        },
      ],
    };
    const { container, rerender } = render(
      renderRow(basisMismatchStandby, { expanded: true, view: unifiedView }),
    );
    expect(container.querySelector("[data-expanded-issue]")).toHaveTextContent(
      "Downloaded and not running — needs 34.6 GB of memory (15.1 GB available at check, 9.4 GB model budget free). Free memory, then click Start.",
    );

    // Blocked idle model (`fits_now: false`) with needBytes <= freeBytes never renders "needs 8 GB, 9.4 GB available".
    const noDeficitStandby = makeModel({
      availability: { downloadable: true },
      fit: "unified",
      fits_now: false,
      id: "standby-no-deficit:Q4",
      memory_bytes: gib(8),
      minimum_memory_bytes: gib(6),
      name: "Standby No Deficit",
      pool: "unified",
      state: "idle",
    });
    rerender(
      renderRow(noDeficitStandby, {
        expanded: true,
        view: {
          ...unifiedView,
          models: [{ model: noDeficitStandby, used_by: [] }],
        },
      }),
    );
    const noDeficitText =
      container.querySelector("[data-expanded-issue]")?.textContent ?? "";
    expect(noDeficitText).toContain("needs 6 GB of memory to start");
    expect(noDeficitText).not.toContain("9.4 GB available");
  });

  it("shows PolyStrata engine badge and separates disk size from minimum runtime memory on locally imported rows", () => {
    const importedPoly = makeModel({
      download_bytes: gib(18.1),
      engine: "polystrata",
      engine_display_name: "PolyStrata",
      engine_label: "PolyStrata 0.2.20 · Metal",
      fit: "unified",
      fits_now: true,
      id: "local-qwen-35b:Q4_K_M",
      local_import: {
        missing: false,
        primary_path: "/Users/alex/models/qwen-35b.gguf",
        reference_mode: "external_readonly",
        shard_count: 1,
        source_label: "Local folder",
        source_tool: "manual",
        standby_on_restart: true,
      },
      memory_bytes: gib(13.1),
      minimum_memory_bytes: gib(8.2),
      name: "Qwen 35B",
      pool: "unified",
      state: "idle",
      storage: {
        dedicated_dir: false,
        dir: "/Users/alex/models",
        disk_bytes: gib(18.1),
        files: [
          {
            path: "/Users/alex/models/qwen-35b.gguf",
            present: true,
            role: "weights",
            shared: false,
            size_bytes: gib(18.1),
          },
        ],
        files_present: true,
        primary_path: "/Users/alex/models/qwen-35b.gguf",
      },
    });
    const view: LocalModelsView = {
      ...makeView(importedPoly),
      pools: [
        {
          external_holders: [],
          holders: [],
          id: "unified",
          kind: "unified",
          total_bytes: gib(18),
          used_bytes: gib(8.6),
        },
      ],
    };

    const { container } = render(
      renderRow(importedPoly, { expanded: true, view }),
    );
    const engineBadge = container.querySelector("[data-engine-badge]");
    expect(engineBadge).toBeVisible();
    expect(engineBadge).toHaveTextContent("PolyStrata");
    expect(engineBadge).toHaveAttribute("title", "PolyStrata 0.2.20 · Metal");

    const details = screen.getByRole("region", { name: "Qwen 35B details" });
    expect(details).toHaveTextContent("8.2 GBMin. runtime memory");
    expect(details).toHaveTextContent("Full speed 13.1 GB");
    expect(details).toHaveTextContent("18.1 GBOn disk");
    expect(
      container.querySelector("[data-local-import-engine]"),
    ).toHaveTextContent("PolyStrata 0.2.20 · Metal");
  });
});

import { fireEvent, render, renderHook, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { LocalComputer } from "@/features/rooms/members/agent-move-target";
import {
  dedupeLocalSlotModelOptions,
  localPiModelMap,
} from "@/features/rooms/members/runtime-setting-rows";
import { useAgentMoveTarget } from "@/features/rooms/members/use-agent-move-target";
import type { TeamHubTenantAgent } from "@/features/teamhub/teamhub-types";

import { SpaceSaverVariantUpgradeDialog } from "./local-model-dialogs";
import { matchStaticMetricsForModel } from "./local-model-performance";
import { ModelRow } from "./local-model-row";
import { LocalModelVariantUpgradeStrip } from "./local-model-variant-upgrade";
import type { LocalModel, LocalModelsView } from "./local-models-queries";
import {
  buildModelGroups,
  modelEntries,
  parseLocalModelRefusalDetails,
} from "./local-models-rules";

const RAW_QUANT_JARGON = /\b(Q4_K_M|IQ3_S|GSQ-RCO|UD-Q4|Q8_0|FP16)\b/i;

function makeModel(overrides: Partial<LocalModel> = {}): LocalModel {
  return {
    availability: { downloadable: true },
    catalog_status: "deprecated",
    context_tokens: 65_536,
    description: "Fast general-purpose local model.",
    display_name: "Qwen4 35B-A3B",
    download_bytes: 19_000_000_000,
    fit: "gpu",
    group_id: "qwen4-35b-a3b",
    id: "qwen4-35b-a3b:q4_k_m",
    legacy_pi_models: ["localmodels-lib-qwen4-q4/Qwen4-Q4_K_M"],
    memory_bytes: 21_000_000_000,
    name: "Qwen4 35B-A3B (Q4_K_M)",
    pi_model: "localmodels-lib-qwen4-q4/Qwen4-Q4_K_M",
    pool: "gpu:0",
    quant: "Q4_K_M",
    recommended: false,
    slot_id: "qwen4-35b-a3b",
    slot_pi_model: "localmodels-lib-slot-qwen4-35b-a3b/qwen4-35b-a3b",
    state: "loaded",
    vision: false,
    ...overrides,
  };
}

function makeView(models: LocalModel[]): LocalModelsView {
  return {
    available: true,
    computer: {
      computer_id: "comp_1",
      display_name: "Studio Mac",
      host: {
        arch: "arm64",
        disk_free_bytes: 42_000_000_000,
        engine_label: "PolyStrata",
        gpus: [],
        os_label: "macOS 15",
        platform: "darwin",
        ram_total_bytes: 68_719_476_736,
      },
      status: "online",
    },
    models: models.map((model) => ({ model, used_by: [] })),
    observed_at: "2026-12-24T12:00:00Z",
    pools: [
      {
        holders: [],
        id: "gpu:0",
        kind: "unified",
        total_bytes: 48_000_000_000,
        used_bytes: 22_000_000_000,
      },
    ],
    viewer_is_owner: true,
  };
}

describe("slot/variant single-row aggregation", () => {
  it("keeps one single card in My Models when a newer recommended variant is absent or downloading", () => {
    const installedLegacy = makeModel({
      id: "qwen4-35b-a3b:q4_k_m",
      source_url: "https://huggingface.co/example/qwen4-q4",
      state: "loaded",
      variant_update: {
        available: true,
        benefit_codes: ["smaller_footprint", "faster_speed"],
        disk_fits_coexist: true,
        disk_fits_replace: true,
        download_bytes: 14_000_000_000,
        policy: "optional",
        reason_code: "recommended_variant_changed",
        target_model_id: "qwen4-35b-a3b:gsq-iq3s",
        upgrade_state: "downloading",
      },
    });
    const recommendedDownloading = makeModel({
      catalog_status: "active",
      id: "qwen4-35b-a3b:gsq-iq3s",
      name: "Qwen4 35B-A3B (GSQ-RCO IQ3_S)",
      quant: "GSQ-RCO-IQ3_S",
      recommended: true,
      source_url: "https://huggingface.co/example/qwen4-gsq-iq3s",
      state: "downloading",
    });

    const sections = buildModelGroups(
      modelEntries(makeView([installedLegacy, recommendedDownloading])),
    );
    expect(sections.myModels).toHaveLength(1);
    expect(sections.myModels[0]?.defaultEntry.model.id).toBe(
      "qwen4-35b-a3b:q4_k_m",
    );
    expect(sections.market).toHaveLength(0);
    expect(sections.blocked).toHaveLength(0);
  });

  it("keeps a required-update installed slot single-row in My Models instead of Market", () => {
    const incompatibleLegacy = makeModel({
      catalog_status: "retired",
      id: "gemma4-27b:legacy-q4",
      slot_id: "gemma4-27b",
      group_id: "gemma4-27b",
      display_name: "Gemma 4 27B",
      state: "idle",
      variant_update: {
        available: true,
        policy: "required",
        required_reason: "format_incompatible",
        target_model_id: "gemma4-27b:gsq-iq3s",
      },
    });
    const recommendedAbsent = makeModel({
      catalog_status: "active",
      id: "gemma4-27b:gsq-iq3s",
      slot_id: "gemma4-27b",
      group_id: "gemma4-27b",
      display_name: "Gemma 4 27B",
      recommended: true,
      state: "absent",
    });

    const sections = buildModelGroups(
      modelEntries(makeView([incompatibleLegacy, recommendedAbsent])),
    );
    expect(sections.myModels).toHaveLength(1);
    expect(sections.market).toHaveLength(0);
  });

  it("keeps one single card in My Models for idle + staged_ready(idle) and idle + failed(CHECKSUM_MISMATCH)", () => {
    const idleLegacy = makeModel({
      id: "qwen4-35b-a3b:q4_k_m",
      state: "idle",
      variant_update: {
        available: true,
        policy: "optional",
        staged_ready: true,
        target_model_id: "qwen4-35b-a3b:gsq-iq3s",
      },
    });
    const stagedReadyTarget = makeModel({
      catalog_status: "active",
      id: "qwen4-35b-a3b:gsq-iq3s",
      recommended: true,
      state: "idle",
    });
    const stagedSections = buildModelGroups(
      modelEntries(makeView([idleLegacy, stagedReadyTarget])),
    );
    expect(stagedSections.myModels).toHaveLength(1);
    expect(stagedSections.myModels[0]?.defaultEntry.model.id).toBe(
      "qwen4-35b-a3b:q4_k_m",
    );
    expect(stagedSections.market).toHaveLength(0);

    const failedTarget = makeModel({
      catalog_status: "active",
      error: { code: "CHECKSUM_MISMATCH" },
      id: "qwen4-35b-a3b:gsq-iq3s",
      recommended: true,
      state: "failed",
    });
    const failedSections = buildModelGroups(
      modelEntries(makeView([idleLegacy, failedTarget])),
    );
    expect(failedSections.myModels).toHaveLength(1);
    expect(failedSections.myModels[0]?.defaultEntry.model.id).toBe(
      "qwen4-35b-a3b:q4_k_m",
    );
    expect(failedSections.market).toHaveLength(0);
  });

  it("parses space-saver refusal details from TeamHub error payload", () => {
    const parsed = parseLocalModelRefusalDetails([
      { field: "need_bytes", reason: "15000000000" },
      { field: "free_bytes", reason: "10000000000" },
      { field: "space_saver_possible", reason: "true" },
      { field: "space_saver_need_bytes", reason: "15000000000" },
      { field: "reclaimable_old_bytes", reason: "20000000000" },
    ]);
    expect(parsed).toEqual({
      freeBytes: 10_000_000_000,
      needBytes: 15_000_000_000,
      reclaimableOldBytes: 20_000_000_000,
      spaceSaverNeedBytes: 15_000_000_000,
      spaceSaverPossible: true,
    });
  });
});

describe("LocalModelVariantUpgradeStrip & ModelRow", () => {
  it("shows plain-user optional optimize strip with zero quant jargon and triggers upgrade", () => {
    const onUpgrade = vi.fn();
    const model = makeModel({
      variant_update: {
        available: true,
        benefit_codes: ["smaller_footprint", "faster_speed"],
        download_bytes: 14_000_000_000,
        policy: "optional",
        reason_code: "recommended_variant_changed",
        target_model_id: "qwen4-35b-a3b:gsq-iq3s",
      },
    });
    const view = makeView([model]);
    const entry = modelEntries(view)[0]!;

    const { container } = render(
      <ModelRow
        disabled={false}
        entry={entry}
        expanded={false}
        onCancel={vi.fn()}
        onDownload={vi.fn()}
        onLoad={vi.fn()}
        onRemove={vi.fn()}
        onToggle={vi.fn()}
        onUnload={vi.fn()}
        onUpgradeVariant={onUpgrade}
        view={view}
      />,
    );

    expect(container.textContent).not.toMatch(RAW_QUANT_JARGON);
    expect(screen.getByText(/Optimization available/i)).toBeTruthy();
    expect(screen.getByText(/Smaller size, faster responses/i)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Optimize/i }));
    expect(onUpgrade).toHaveBeenCalledTimes(1);
  });

  it("keeps old model running while downloading and supports Pause, Resume, WaitingForIdle, and Cancel", () => {
    const onPause = vi.fn();
    const onCancel = vi.fn();
    const onUpgrade = vi.fn();

    const downloadingModel = makeModel({
      state: "loaded",
      variant_update: {
        available: true,
        policy: "optional",
        progress: {
          done_bytes: 7_000_000_000,
          step: "download",
          total_bytes: 14_000_000_000,
        },
        target_model_id: "qwen4-35b-a3b:gsq-iq3s",
        upgrade_state: "downloading",
      },
    });
    const view = makeView([downloadingModel]);
    const entry = modelEntries(view)[0]!;

    const { rerender } = render(
      <ModelRow
        disabled={false}
        entry={entry}
        expanded={false}
        onCancel={vi.fn()}
        onCancelVariantUpgrade={onCancel}
        onDownload={vi.fn()}
        onLoad={vi.fn()}
        onPauseVariantUpgrade={onPause}
        onRemove={vi.fn()}
        onToggle={vi.fn()}
        onUnload={vi.fn()}
        onUpgradeVariant={onUpgrade}
        view={view}
      />,
    );

    expect(screen.getByText(/Running/i)).toBeTruthy();
    expect(screen.getByRole("progressbar")).toBeTruthy();
    expect(
      screen
        .getByRole("button", { name: /Cancel/i })
        .getAttribute("data-voice-risk"),
    ).toBe("never");
    fireEvent.click(screen.getByRole("button", { name: /Pause/i }));
    expect(onPause).toHaveBeenCalledTimes(1);

    const verifyingModel = makeModel({
      state: "loaded",
      variant_update: {
        available: true,
        policy: "optional",
        target_model_id: "qwen4-35b-a3b:gsq-iq3s",
        upgrade_state: "verifying",
      },
    });
    rerender(
      <LocalModelVariantUpgradeStrip
        disabled={false}
        model={verifyingModel}
        onCancel={onCancel}
        onUpgrade={onUpgrade}
      />,
    );
    expect(
      screen
        .getByRole("button", { name: /Cancel/i })
        .getAttribute("data-voice-risk"),
    ).toBe("never");

    const pausedModel = makeModel({
      variant_update: {
        available: true,
        // Contract §2.1: download_bytes is remaining bytes; 7 GB saved + 7 GB remaining = 50%.
        download_bytes: 7_000_000_000,
        paused: true,
        policy: "optional",
        resumable_bytes: 7_000_000_000,
        target_model_id: "qwen4-35b-a3b:gsq-iq3s",
        upgrade_state: "paused",
      },
    });
    const pausedView = rerender(
      <LocalModelVariantUpgradeStrip
        disabled={false}
        model={pausedModel}
        onCancel={onCancel}
        onUpgrade={onUpgrade}
      />,
    );
    void pausedView;
    const pausedStrip = document.querySelector(
      '[data-variant-upgrade="paused"]',
    );
    expect(pausedStrip?.innerHTML).toContain("scaleX(0.5)");
    expect(
      screen
        .getByRole("button", { name: /Cancel/i })
        .getAttribute("data-voice-risk"),
    ).toBe("never");
    fireEvent.click(screen.getByRole("button", { name: /Resume/i }));
    expect(onUpgrade).toHaveBeenCalledTimes(1);

    const waitingModel = makeModel({
      variant_update: {
        available: true,
        policy: "optional",
        staged_ready: true,
        target_model_id: "qwen4-35b-a3b:gsq-iq3s",
        upgrade_state: "waiting_for_idle",
      },
    });
    rerender(
      <LocalModelVariantUpgradeStrip
        disabled={false}
        model={waitingModel}
        onCancel={onCancel}
        onUpgrade={onUpgrade}
      />,
    );
    expect(
      screen.getByText(/will switch automatically after current reply/i),
    ).toBeTruthy();
    const waitingCancelBtn = screen.getByRole("button", { name: /Cancel/i });
    expect(waitingCancelBtn.getAttribute("data-voice-risk")).toBe("never");
    fireEvent.click(waitingCancelBtn);
    expect(onCancel).toHaveBeenCalledTimes(1);

    for (const terminalState of ["failed", "rolled_back"] as const) {
      const terminalModel = makeModel({
        variant_update: {
          available: true,
          policy: "optional",
          target_model_id: "qwen4-35b-a3b:gsq-iq3s",
          upgrade_state: terminalState,
        },
      });
      rerender(
        <LocalModelVariantUpgradeStrip
          disabled={false}
          model={terminalModel}
          onCancel={onCancel}
          onUpgrade={onUpgrade}
        />,
      );
      expect(
        screen
          .getByRole("button", { name: /Cancel/i })
          .getAttribute("data-voice-risk"),
      ).toBe("never");
    }
  });

  it("keeps Start and Use clickable on runnable compatibility updates and only blocks genuinely retired models", () => {
    const onLoad = vi.fn();
    const onUseForAgents = vi.fn();
    const onUpgradeVariant = vi.fn();
    const runnableCompatibilityModel = makeModel({
      catalog_status: "deprecated",
      state: "idle",
      variant_update: {
        available: true,
        download_bytes: 14_000_000_000,
        policy: "required",
        required_reason: "format_incompatible",
        target_model_id: "qwen4-35b-a3b:gsq-iq3s",
      },
    });
    const runnableView = makeView([runnableCompatibilityModel]);
    const runnableEntry = modelEntries(runnableView)[0]!;

    const { rerender } = render(
      <ModelRow
        disabled={false}
        entry={runnableEntry}
        expanded={false}
        onCancel={vi.fn()}
        onDownload={vi.fn()}
        onLoad={onLoad}
        onRemove={vi.fn()}
        onToggle={vi.fn()}
        onUnload={vi.fn()}
        onUpgradeVariant={onUpgradeVariant}
        onUseForAgents={onUseForAgents}
        view={runnableView}
      />,
    );

    // Runnable compatibility update: shows Stopped + Compatibility update hint, warm banner,
    // AND keeps Start & Use enabled so the user can continue using the installed old version.
    expect(screen.getByText(/Compatibility update/i)).toBeTruthy();
    expect(screen.getByText(/You can continue using it/i)).toBeTruthy();
    expect(screen.queryByText(/Update required/i)).toBeNull();
    const startBtn = screen.getByRole("button", { name: /^Start /i });
    const useBtn = screen.getByRole("button", { name: /^Use /i });
    fireEvent.click(startBtn);
    fireEvent.click(useBtn);
    expect(onLoad).toHaveBeenCalledTimes(1);
    expect(onUseForAgents).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("button", { name: /Update/i })).toBeTruthy();

    // Truly retired on-disk model (`catalog_status === "retired"`): blocks Start/Use and shows Update required.
    const retiredModel = makeModel({
      catalog_status: "retired",
      state: "idle",
      variant_update: {
        available: true,
        download_bytes: 14_000_000_000,
        policy: "required",
        required_reason: "variant_retired",
        target_model_id: "qwen4-35b-a3b:gsq-iq3s",
      },
    });
    const retiredView = makeView([retiredModel]);
    const retiredEntry = modelEntries(retiredView)[0]!;
    rerender(
      <ModelRow
        disabled={false}
        entry={retiredEntry}
        expanded={false}
        onCancel={vi.fn()}
        onDownload={vi.fn()}
        onLoad={vi.fn()}
        onRemove={vi.fn()}
        onToggle={vi.fn()}
        onUnload={vi.fn()}
        onUpgradeVariant={vi.fn()}
        onUseForAgents={vi.fn()}
        view={retiredView}
      />,
    );
    expect(screen.getByText(/Update required/i)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Start /i })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Use /i })).toBeNull();
    expect(screen.getByRole("button", { name: /Update/i })).toBeTruthy();

    // Contract §2.1/§2.2: retired + blocked_reason="no_fitting_replacement" with available: false offers Remove.
    const blockedRetired = makeModel({
      catalog_status: "retired",
      state: "idle",
      variant_update: {
        available: false,
        blocked_reason: "no_fitting_replacement",
        policy: "required",
        required_reason: "variant_retired",
      },
    });
    const blockedView = makeView([blockedRetired]);
    const blockedEntry = modelEntries(blockedView)[0]!;
    rerender(
      <ModelRow
        disabled={false}
        entry={blockedEntry}
        expanded={false}
        onCancel={vi.fn()}
        onDownload={vi.fn()}
        onLoad={vi.fn()}
        onRemove={vi.fn()}
        onToggle={vi.fn()}
        onUnload={vi.fn()}
        onUpgradeVariant={vi.fn()}
        onUseForAgents={vi.fn()}
        view={blockedView}
      />,
    );
    expect(screen.getByText(/Update required/i)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Start /i })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Use /i })).toBeNull();
    expect(
      screen.getByRole("button", { name: /Remove Qwen4 35B-A3B/i }),
    ).toBeTruthy();
  });

  it("suppresses agentAccessIssue warning when Pi catalog exposes canonical slot_pi_model", () => {
    const loadedSlot = makeModel({ state: "loaded" });
    const view = makeView([loadedSlot]);
    const entry = modelEntries(view)[0]!;
    const computer = {
      computer_id: "comp_1",
      display_name: "Studio Mac",
      runtimes: [
        {
          models: [
            {
              allowed_reasoning_effort: [],
              id: "localmodels-lib-slot-qwen4-35b-a3b/qwen4-35b-a3b",
              label: "Qwen4 35B-A3B",
            },
          ],
          status: "ready" as const,
          type: "pi" as const,
        },
      ],
      status: "online" as const,
    };

    render(
      <ModelRow
        computer={computer as never}
        disabled={false}
        entry={entry}
        expanded={true}
        onCancel={vi.fn()}
        onDownload={vi.fn()}
        onLoad={vi.fn()}
        onRemove={vi.fn()}
        onToggle={vi.fn()}
        onUnload={vi.fn()}
        view={view}
      />,
    );
    expect(
      screen.queryByText(/Getting this model ready for Agents/i),
    ).toBeNull();
  });

  it("renders Space-Saver confirmation modal and blocks when disk is insufficient even after removing old", () => {
    const onConfirmSpaceSaver = vi.fn();
    const model = makeModel();
    const view = makeView([model]);
    const entry = modelEntries(view)[0]!;

    const { container, rerender } = render(
      <SpaceSaverVariantUpgradeDialog
        disabled={false}
        entry={entry}
        freeBytes={10_000_000_000}
        needBytes={15_000_000_000}
        onClose={vi.fn()}
        onConfirmForceSpaceSaver={vi.fn()}
        onConfirmSpaceSaver={onConfirmSpaceSaver}
        reclaimableOldBytes={20_000_000_000}
        spaceSaverNeedBytes={15_000_000_000}
        spaceSaverPossible={true}
      />,
    );

    expect(container.textContent).not.toMatch(RAW_QUANT_JARGON);
    expect(screen.getByText(/temporarily unavailable/i)).toBeTruthy();
    fireEvent.click(
      screen.getByRole("button", {
        name: /Delete current version first & update/i,
      }),
    );
    expect(onConfirmSpaceSaver).toHaveBeenCalledTimes(1);

    // Contract §2.2: freeBytes=2 GB, reclaimable=10 GB => 12 GB available after reclaim;
    // needBytes (coexist)=16 GB, spaceSaverNeedBytes (replace_disk_need)=6 GB => needs 16 GB, has 12 GB.
    rerender(
      <SpaceSaverVariantUpgradeDialog
        disabled={false}
        entry={entry}
        freeBytes={2 * 1024 ** 3}
        needBytes={16 * 1024 ** 3}
        onClose={vi.fn()}
        onConfirmForceSpaceSaver={vi.fn()}
        onConfirmSpaceSaver={onConfirmSpaceSaver}
        reclaimableOldBytes={10 * 1024 ** 3}
        spaceSaverNeedBytes={6 * 1024 ** 3}
        spaceSaverPossible={false}
      />,
    );
    expect(screen.getByText(/Not enough free disk space/i)).toBeTruthy();
    expect(screen.getByText(/16 GB/)).toBeTruthy();
    expect(screen.getByText(/12 GB/)).toBeTruthy();
    expect(
      screen.queryByRole("button", {
        name: /Delete current version first & update/i,
      }),
    ).toBeNull();
  });

  it("matches static performance metrics via slot_pi_model and legacy_pi_models", () => {
    const model = makeModel({
      id: "qwen4-35b-a3b:gsq-iq3s",
      pi_model: "localmodels-lib-qwen4-gsq/Qwen4-GSQ",
      slot_pi_model: "localmodels-lib-slot-qwen4-35b-a3b/qwen4-35b-a3b",
      legacy_pi_models: ["localmodels-lib-qwen4-q4/Qwen4-Q4_K_M"],
    });
    const metricsView = {
      available: true,
      captured_at: "2026-12-24T12:00:00Z",
      models: [
        {
          avg_generation_tps: 54.2,
          avg_prefill_tps: 410.0,
          avg_ttft_ms: 180,
          catalog_id: "other-id",
          display_name: "Other",
          id: "other-id",
          pi_model: "localmodels-lib-slot-qwen4-35b-a3b/qwen4-35b-a3b",
          points: [],
          sample_count: 3,
        },
      ],
    };
    expect(matchStaticMetricsForModel(model, metricsView as never)?.id).toBe(
      "other-id",
    );
  });
});

describe("Room picker slot deduplication", () => {
  it("deduplicates sibling physical and canonical slot entries in the same slot_id", () => {
    const model = makeModel();
    const map = localPiModelMap(makeView([model]));
    const deduped = dedupeLocalSlotModelOptions(
      [
        { id: "localmodels-lib-qwen4-q4/Qwen4-Q4_K_M", label: "Qwen4 Q4" },
        {
          id: "localmodels-lib-slot-qwen4-35b-a3b/qwen4-35b-a3b",
          label: "Qwen4 35B-A3B",
        },
        { id: "anthropic/claude-sonnet-4", label: "Claude Sonnet 4" },
      ],
      map,
    );
    expect(deduped.map((o) => o.id)).toEqual([
      "localmodels-lib-slot-qwen4-35b-a3b/qwen4-35b-a3b",
      "anthropic/claude-sonnet-4",
    ]);
  });

  it("useAgentMoveTarget recognizes a persisted physical-selector Agent against a slot-rewritten Pi catalog", () => {
    const slotPi = "localmodels-lib-slot-qwen4-35b-a3b/qwen4-35b-a3b";
    const activePi = "localmodels-lib-qwen4-gsq/Qwen4-GSQ";
    const retiredPi = "localmodels-lib-qwen4-q4/Qwen4-Q4";
    const localModels = makeView([
      makeModel({
        id: "qwen4-35b-a3b:gsq-iq3s",
        pi_model: activePi,
        slot_id: "qwen4-35b-a3b",
        slot_pi_model: slotPi,
        legacy_pi_models: [retiredPi],
      }),
    ]);
    const agent = {
      runtime: {
        model: retiredPi,
        reasoning_effort: "high",
        placement: {
          computer_id: "computer-1",
          runtime_type: "pi",
          type: "local",
          workspace_grant_id: "grant-workspace",
        },
      },
    } as unknown as TeamHubTenantAgent;
    const computer = {
      computer_id: "computer-1",
      display_name: "Studio",
      status: "online",
      upgrade_required: false,
      workspace_grants: [
        { grant_id: "grant-workspace", mode: "workspace-write" },
      ],
      runtimes: [
        {
          type: "pi",
          status: "ready",
          models: [
            {
              id: slotPi,
              label: "Qwen4 35B-A3B",
              allowed_reasoning_effort: ["low", "high"],
              default_reasoning_effort: "low",
              is_default: true,
            },
          ],
        },
      ],
    } as unknown as LocalComputer;

    const { result } = renderHook(() =>
      useAgentMoveTarget(agent, [computer], localModels),
    );
    expect(result.current.selectedModel?.id).toBe(slotPi);
    expect(result.current.model).toBe(slotPi);
    expect(result.current.reasoningEffort).toBe("high");
    expect(result.current.target?.model).toBe(slotPi);
  });
});

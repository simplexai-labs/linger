import { describe, expect, it } from "vitest";

import { TeamHubError } from "@/features/teamhub/teamhub-error";

import {
  cleanRepoDisplayName,
  classifySearchItem,
  deriveHostMemoryProfile,
  deriveRescueSearchQuery,
  estimateQ4DownloadBytes,
  evaluateProbedVariant,
  formatCompactCount,
  isCustomUnsupportedError,
  memoryTierForGigabytes,
  parseAddModelInput,
  parseModelParamSize,
  pickGgufRescueCandidate,
  rankSearchResults,
  selectBestQuantVariant,
  sortVariantsSmallestFirst,
} from "./custom-model-fit";
import type {
  CustomModelProbeHost,
  CustomModelProbeResponse,
  CustomModelQuantVariant,
  CustomModelSearchResultItem,
} from "./custom-models-queries";
import {
  gb,
  gpuPool,
  labView,
  macView,
  memoryPool,
} from "./local-models-test-support";

function makeSearchItem(
  overrides: Partial<CustomModelSearchResultItem> &
    Pick<CustomModelSearchResultItem, "repo_id" | "title">,
): CustomModelSearchResultItem {
  const owner = overrides.owner ?? overrides.repo_id.split("/")[0] ?? "unsloth";
  return {
    compatible: true,
    downloads: 100_000,
    format: "gguf",
    gated: false,
    hub: "huggingface",
    likes: 1_000,
    owner,
    url: `https://huggingface.co/${overrides.repo_id}`,
    ...overrides,
  };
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

describe("parseAddModelInput", () => {
  it("classifies empty input, Hugging Face URLs, ModelScope URLs, owner/repo shorthand, and searches", () => {
    expect(parseAddModelInput("   ")).toEqual({ mode: "empty", query: "" });

    expect(
      parseAddModelInput("https://huggingface.co/unsloth/Qwen3-14B-GGUF"),
    ).toEqual({
      fileName: undefined,
      fromUrl: true,
      hub: "huggingface",
      mode: "repo",
      query: "https://huggingface.co/unsloth/Qwen3-14B-GGUF",
      repoId: "unsloth/Qwen3-14B-GGUF",
      revision: undefined,
    });

    expect(
      parseAddModelInput(
        "https://hf.co/bartowski/Qwen3-8B-GGUF/resolve/main/Qwen3-8B-Q6_K.gguf",
      ),
    ).toEqual({
      fileName: "Qwen3-8B-Q6_K.gguf",
      fromUrl: true,
      hub: "huggingface",
      mode: "repo",
      query:
        "https://hf.co/bartowski/Qwen3-8B-GGUF/resolve/main/Qwen3-8B-Q6_K.gguf",
      repoId: "bartowski/Qwen3-8B-GGUF",
      revision: "main",
    });

    expect(
      parseAddModelInput(
        "https://modelscope.cn/models/Qwen/Qwen3-14B-GGUF/resolve/master/qwen3-14b-q4_k_m.gguf",
      ),
    ).toEqual({
      fileName: "qwen3-14b-q4_k_m.gguf",
      fromUrl: true,
      hub: "modelscope",
      mode: "repo",
      query:
        "https://modelscope.cn/models/Qwen/Qwen3-14B-GGUF/resolve/master/qwen3-14b-q4_k_m.gguf",
      repoId: "Qwen/Qwen3-14B-GGUF",
      revision: "master",
    });

    expect(parseAddModelInput("bartowski/SmolLM2-135M-Instruct-GGUF")).toEqual({
      fromUrl: false,
      mode: "repo",
      query: "bartowski/SmolLM2-135M-Instruct-GGUF",
      repoId: "bartowski/SmolLM2-135M-Instruct-GGUF",
    });

    expect(parseAddModelInput("Qwen3 14B")).toEqual({
      mode: "search",
      query: "Qwen3 14B",
    });
  });
});

describe("memoryTierForGigabytes and deriveHostMemoryProfile", () => {
  it("maps 8/16/24/32/64 GB hosts to sensible sweet-spot ranges", () => {
    expect(memoryTierForGigabytes(0)).toBeNull();
    expect(memoryTierForGigabytes(8)?.rangeLabel).toBe("3B–9B");
    expect(memoryTierForGigabytes(16)?.rangeLabel).toBe("4B–14B");
    expect(memoryTierForGigabytes(24)?.rangeLabel).toBe("14B–32B");
    expect(memoryTierForGigabytes(32)?.rangeLabel).toBe("14B–32B");
    expect(memoryTierForGigabytes(64)?.rangeLabel).toBe("27B–70B+");
  });

  it("derives usable memory from GPU/unified pools and prefers probeHost when available", () => {
    const mac24 = macView({
      pools: [memoryPool("unified", 24)],
    });
    const base = deriveHostMemoryProfile(mac24);
    expect(base.memoryGb).toBe(24);
    expect(base.tier?.rangeLabel).toBe("14B–32B");

    const probeHost: CustomModelProbeHost = {
      arch: "arm64",
      disk_free_bytes: gb(120),
      engine_download_bytes: gb(0.4),
      platform: "darwin",
      pool_hard_ceiling_bytes: gb(16),
      pool_soft_budget_bytes: gb(12.5),
      pool_total_bytes: gb(16),
      supported_formats: ["gguf"],
    };
    const fromProbe = deriveHostMemoryProfile(mac24, probeHost);
    expect(fromProbe.memoryGb).toBe(16);
    expect(fromProbe.tier?.rangeLabel).toBe("4B–14B");
    expect(fromProbe.diskFreeBytes).toBe(gb(120));
    expect(fromProbe.engineDownloadBytes).toBe(gb(0.4));

    // Multi-GPU hosts match local-models-rules.maxHardwareCapacity (Math.max,
    // never summing separate pools).
    const dualGpu8 = deriveHostMemoryProfile(
      labView({ pools: [gpuPool(0, 8), gpuPool(1, 8)] }),
    );
    expect(dualGpu8.memoryGb).toBe(8);
  });
});

describe("parseModelParamSize and estimateQ4DownloadBytes", () => {
  it("parses dense, sub-billion, and MoE parameter counts while leaving active-per-expert tags unguessed", () => {
    expect(parseModelParamSize("Qwen3-14B-GGUF")).toEqual({
      isMoe: false,
      totalBillions: 14,
    });
    expect(parseModelParamSize("Qwen3-0.6B-GGUF")).toEqual({
      isMoe: false,
      totalBillions: 0.6,
    });
    expect(parseModelParamSize("SmolLM2-135M-Instruct-GGUF")).toEqual({
      isMoe: false,
      totalBillions: 0.135,
    });
    expect(parseModelParamSize("Qwen3-30B-A3B-GGUF")).toEqual({
      activeBillions: 3,
      isMoe: true,
      totalBillions: 30,
    });
    expect(parseModelParamSize("Mixtral-8x7B-Instruct-v0.1-GGUF")).toEqual({
      activeBillions: 14,
      isMoe: true,
      totalBillions: 56,
    });
    expect(
      parseModelParamSize("unsloth/Llama-4-Scout-17B-16E-Instruct-GGUF"),
    ).toBeNull();
    expect(parseModelParamSize("bartowski/DeepSeek-V3-GGUF")).toBeNull();
    expect(parseModelParamSize("Custom Model", 8)).toEqual({
      isMoe: false,
      totalBillions: 8,
    });
    expect(estimateQ4DownloadBytes(14)).toBeGreaterThan(gb(8));
  });
});

describe("rankSearchResults", () => {
  it("sorts Best match first, demotes very small models, and collapses oversized models on a 24 GB host", () => {
    const host24 = deriveHostMemoryProfile(
      macView({ pools: [memoryPool("unified", 24)] }),
    );
    const results: CustomModelSearchResultItem[] = [
      makeSearchItem({
        default_quant: { id: "q4_k_m", label: "Q4_K_M", size_bytes: gb(43) },
        downloads: 500_000,
        repo_id: "unsloth/Qwen3-72B-GGUF",
        title: "Qwen3 72B GGUF",
      }),
      makeSearchItem({
        default_quant: { id: "q4_k_m", label: "Q4_K_M", size_bytes: gb(0.5) },
        downloads: 900_000,
        repo_id: "unsloth/Qwen3-0.6B-GGUF",
        title: "Qwen3 0.6B GGUF",
      }),
      makeSearchItem({
        default_quant: { id: "q4_k_m", label: "Q4_K_M", size_bytes: gb(9.0) },
        downloads: 400_000,
        repo_id: "unsloth/Qwen3-14B-GGUF",
        title: "Qwen3 14B GGUF",
      }),
      makeSearchItem({
        default_quant: { id: "q4_k_m", label: "Q4_K_M", size_bytes: gb(5.2) },
        downloads: 300_000,
        repo_id: "unsloth/Qwen3-8B-GGUF",
        title: "Qwen3 8B GGUF",
      }),
      makeSearchItem({
        default_quant: { id: "q4_k_m", label: "Q4_K_M", size_bytes: gb(18.5) },
        downloads: 350_000,
        repo_id: "unsloth/Qwen3-30B-A3B-GGUF",
        title: "Qwen3 30B-A3B GGUF",
      }),
      makeSearchItem({
        default_quant: { id: "q4_k_m", label: "Q4_K_M", size_bytes: gb(130) },
        downloads: 600_000,
        repo_id: "unsloth/Qwen3-235B-A22B-GGUF",
        title: "Qwen3 235B-A22B GGUF",
      }),
      makeSearchItem({
        compatible: false,
        incompatibility_code: "NO_GGUF",
        repo_id: "Qwen/Qwen3-14B",
        title: "Qwen3 14B",
      }),
    ];

    const ranked = rankSearchResults(results, host24);
    expect(
      ranked.visible.map((entry) => [entry.displayName, entry.verdict]),
    ).toEqual([
      ["Qwen3 14B", "best"],
      ["Qwen3 8B", "good"],
      ["Qwen3 30B-A3B", "tight"],
      ["Qwen3 0.6B", "too_small"],
    ]);
    expect(ranked.tooLarge.map((entry) => entry.displayName)).toEqual([
      "Qwen3 235B-A22B",
      "Qwen3 72B",
    ]);
    // Incompatible non-GGUF items are hidden from community search rows.
    expect(
      [...ranked.visible, ...ranked.tooLarge].some(
        (entry) => entry.item.repo_id === "Qwen/Qwen3-14B",
      ),
    ).toBe(false);
  });

  it("classifies 4B models as best match on an 8 GB GPU laptop", () => {
    const host8 = deriveHostMemoryProfile(labView({ pools: [gpuPool(0, 8)] }));
    const entry = classifySearchItem(
      makeSearchItem({
        default_quant: { id: "q4_k_m", label: "Q4_K_M", size_bytes: gb(2.6) },
        repo_id: "unsloth/Qwen3-4B-GGUF",
        title: "Qwen3 4B",
      }),
      host8,
    );
    expect(entry.verdict).toBe("best");
  });

  it("keeps unmeasured repos like Llama-4-Scout-17B-16E and DeepSeek-V3 below confirmed fits without guessing sizes", () => {
    const host24 = deriveHostMemoryProfile(
      macView({ pools: [memoryPool("unified", 24)] }),
    );
    const ranked = rankSearchResults(
      [
        makeSearchItem({
          downloads: 900_000,
          repo_id: "unsloth/Llama-4-Scout-17B-16E-Instruct-GGUF",
          title: "Llama 4 Scout 17B-16E Instruct GGUF",
        }),
        makeSearchItem({
          downloads: 800_000,
          repo_id: "bartowski/DeepSeek-V3-GGUF",
          title: "DeepSeek V3 GGUF",
        }),
        makeSearchItem({
          default_quant: { id: "q4_k_m", label: "Q4_K_M", size_bytes: gb(5.2) },
          downloads: 100_000,
          repo_id: "unsloth/Qwen3-8B-GGUF",
          title: "Qwen3 8B GGUF",
        }),
        makeSearchItem({
          default_quant: {
            id: "q4_k_m",
            label: "Q4_K_M",
            size_bytes: gb(18.5),
          },
          downloads: 90_000,
          repo_id: "unsloth/Qwen3-30B-A3B-GGUF",
          title: "Qwen3 30B-A3B GGUF",
        }),
      ],
      host24,
    );
    expect(ranked.visible.map((entry) => entry.displayName)).toEqual([
      "Qwen3 8B",
      "Qwen3 30B-A3B",
      "Llama 4 Scout 17B-16E Instruct",
      "DeepSeek V3",
    ]);
    expect(ranked.visible[2]?.estimatedBytes).toBeUndefined();
    expect(ranked.visible[2]?.verdict).toBe("good");
    expect(ranked.visible[3]?.estimatedBytes).toBeUndefined();
  });

  it("reports estimatedMemoryBytes (not download bytes) on folded too-large search rows", () => {
    const host16 = deriveHostMemoryProfile(
      macView({ pools: [memoryPool("unified", 16)] }),
    );
    const entry = classifySearchItem(
      makeSearchItem({
        repo_id: "unsloth/Mistral-Small-24B-Instruct-GGUF",
        title: "Mistral Small 24B Instruct GGUF",
      }),
      host16,
    );
    expect(entry.verdict).toBe("blocked");
    expect(entry.blockReason).toBe("too_large");
    expect(entry.estimatedBytes).toBeLessThan(gb(16));
    expect(entry.estimatedMemoryBytes).toBeGreaterThan(gb(17.6));
  });

  it("does not hard-block 235B MoE models on 256 GB workstations when estimated memory fits", () => {
    const host256 = deriveHostMemoryProfile(
      macView({ pools: [memoryPool("unified", 256)] }),
    );
    const entry = classifySearchItem(
      makeSearchItem({
        repo_id: "unsloth/Qwen3-235B-A22B-GGUF",
        title: "Qwen3 235B-A22B GGUF",
      }),
      host256,
    );
    expect(entry.verdict).toBe("best");
    expect(entry.blockReason).toBeUndefined();
  });
});

describe("selectBestQuantVariant and evaluateProbedVariant", () => {
  const variants: CustomModelQuantVariant[] = [
    makeVariant({
      id: "q2_k",
      label: "Q2_K",
      quant: "Q2_K",
      total_download_bytes: gb(5.5),
    }),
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
    makeVariant({
      id: "q8_0",
      label: "Q8_0",
      quant: "Q8_0",
      total_download_bytes: gb(15.2),
    }),
    makeVariant({
      id: "f16",
      label: "F16",
      quant: "F16",
      total_download_bytes: gb(28.0),
    }),
  ];

  it("honors Computer recommended_variant_id and memory_status directly without overriding comfortable variants", () => {
    const host16 = deriveHostMemoryProfile(
      macView({ pools: [memoryPool("unified", 16)] }),
    );
    const variantsFor16 = variants.map((variant) => ({
      ...variant,
      memory_status:
        variant.id === "q2_k" || variant.id === "q4_k_m"
          ? ("comfortable" as const)
          : variant.id === "q6_k"
            ? ("tight" as const)
            : ("exceeds" as const),
    }));
    expect(selectBestQuantVariant(variantsFor16, host16)?.id).toBe("q4_k_m");

    const host32 = deriveHostMemoryProfile(
      macView({ pools: [memoryPool("unified", 32)] }),
    );
    expect(selectBestQuantVariant(variants, host32)?.id).toBe("q8_0");
    expect(
      selectBestQuantVariant(variants, host32, {
        recommendedVariantId: "q4_k_m",
      })?.id,
    ).toBe("q4_k_m");

    // Never override Computer-reported memory_status: "comfortable" (e.g.
    // 8 GB GPU + 32 GB RAM offload where probe.host omits pool_total_bytes).
    const host8Gpu = deriveHostMemoryProfile(
      labView({ pools: [gpuPool(0, 8)] }),
    );
    const offloadedComfortable = makeVariant({
      estimated_memory_bytes: gb(10),
      id: "offload-q4",
      label: "Q4_K_M",
      memory_status: "comfortable",
      quant: "Q4_K_M",
      total_download_bytes: gb(8),
    });
    expect(
      selectBestQuantVariant([offloadedComfortable], host8Gpu, {
        recommendedVariantId: "offload-q4",
      })?.id,
    ).toBe("offload-q4");
    expect(
      evaluateProbedVariant({
        host: host8Gpu,
        variant: offloadedComfortable,
      }),
    ).toMatchObject({
      acceptedRisk: false,
      canDownload: true,
      verdict: "good",
    });

    expect(
      selectBestQuantVariant(variants, host32, {
        matchedFileName: "q6_k.gguf",
      })?.id,
    ).toBe("q6_k");

    expect(sortVariantsSmallestFirst(variants).map((v) => v.id)).toEqual([
      "q2_k",
      "q4_k_m",
      "q6_k",
      "q8_0",
      "f16",
    ]);
  });

  it("falls back to tight and then smallest variant when Computer reports tight or exceeds", () => {
    const host8 = deriveHostMemoryProfile(labView({ pools: [gpuPool(0, 8)] }));
    const tightOnly = variants.map((variant) => ({
      ...variant,
      memory_status:
        variant.id === "q2_k" ? ("tight" as const) : ("exceeds" as const),
    }));
    expect(selectBestQuantVariant(tightOnly, host8)?.id).toBe("q2_k");

    const host4 = deriveHostMemoryProfile(labView({ pools: [gpuPool(0, 4)] }));
    const allExceed = variants.map((variant) => ({
      ...variant,
      memory_status: "exceeds" as const,
    }));
    expect(selectBestQuantVariant(allExceed, host4)?.id).toBe("q2_k");
  });

  it("evaluates all four guardrail states accurately", () => {
    const host24 = deriveHostMemoryProfile(
      macView({
        computer: {
          ...macView().computer,
          host: { ...macView().computer.host!, disk_free_bytes: gb(100) },
        },
        pools: [memoryPool("unified", 24)],
      }),
    );

    const good = evaluateProbedVariant({
      host: host24,
      variant: variants[1]!, // 9 GB @ 4.5 bpw -> ~17B weights, ~11.6 GB mem
    });
    expect(good).toMatchObject({
      acceptedRisk: false,
      canDownload: true,
      verdict: "best",
    });

    const tooSmall = evaluateProbedVariant({
      host: host24,
      variant: makeVariant({
        id: "smol-q4",
        label: "Q4_K_M",
        quant: "Q4_K_M",
        total_download_bytes: gb(0.1),
      }),
    });
    expect(tooSmall).toMatchObject({
      acceptedRisk: false,
      canDownload: true,
      sweetSpotRange: "14B–32B",
      verdict: "too_small",
    });

    const tight = evaluateProbedVariant({
      host: host24,
      variant: makeVariant({
        estimated_memory_bytes: gb(21.5),
        id: "q32-q4",
        label: "Q4_K_M",
        memory_status: "tight",
        quant: "Q4_K_M",
        total_download_bytes: gb(19.8),
      }),
    });
    expect(tight).toMatchObject({
      acceptedRisk: true,
      canDownload: true,
      verdict: "tight",
    });

    const tooLarge = evaluateProbedVariant({
      host: host24,
      variant: makeVariant({
        estimated_memory_bytes: gb(42),
        id: "l70-q4",
        label: "Q4_K_M",
        memory_status: "exceeds",
        quant: "Q4_K_M",
        total_download_bytes: gb(39),
      }),
    });
    expect(tooLarge).toMatchObject({
      blockReason: "too_large",
      canDownload: false,
      sweetSpotRange: "14B–32B",
      verdict: "blocked",
    });

    const lowDiskHost = deriveHostMemoryProfile(
      macView({
        computer: {
          ...macView().computer,
          host: { ...macView().computer.host!, disk_free_bytes: gb(5) },
        },
        pools: [memoryPool("unified", 24)],
      }),
    );
    const noDisk = evaluateProbedVariant({
      host: lowDiskHost,
      variant: variants[1]!,
    });
    expect(noDisk).toMatchObject({
      blockReason: "disk",
      canDownload: false,
      verdict: "blocked",
    });

    // Never override a Computer-side disk_ok: false refusal even if host disk_free_bytes looks high.
    const daemonRefusedDisk = evaluateProbedVariant({
      host: host24,
      variant: makeVariant({
        disk_ok: false,
        id: "refused-disk",
        label: "Q4_K_M",
        quant: "Q4_K_M",
        total_download_bytes: gb(9.0),
      }),
    });
    expect(daemonRefusedDisk).toMatchObject({
      blockReason: "disk",
      canDownload: false,
      verdict: "blocked",
    });

    const unsupported = evaluateProbedVariant({
      architectureSupported: false,
      host: host24,
      variant: variants[1]!,
    });
    expect(unsupported).toMatchObject({
      blockReason: "unsupported",
      canDownload: false,
      verdict: "blocked",
    });
  });
});

describe("raw-repo auto-rescue helpers", () => {
  it("derives clean rescue search query and picks reputable exact-stem GGUF candidate", () => {
    const probe: CustomModelProbeResponse = {
      outcome: "incompatible",
      reason: "raw_safetensors",
      repo_id: "Qwen/Qwen3-14B",
    };
    expect(deriveRescueSearchQuery(probe)).toBe("Qwen3-14B");

    const picked = pickGgufRescueCandidate(
      [
        makeSearchItem({
          downloads: 800_000,
          owner: "random-user",
          repo_id: "random-user/Qwen3-14B-Coder-GGUF",
          title: "Qwen3-14B-Coder-GGUF",
        }),
        makeSearchItem({
          downloads: 400_000,
          owner: "bartowski",
          repo_id: "bartowski/Qwen3-14B-GGUF",
          title: "Qwen3-14B-GGUF",
        }),
        makeSearchItem({
          downloads: 500_000,
          owner: "unsloth",
          repo_id: "unsloth/Qwen3-14B-GGUF",
          title: "Qwen3-14B-GGUF",
        }),
      ],
      "Qwen/Qwen3-14B",
      "Qwen3-14B",
    );
    expect(picked?.repo_id).toBe("unsloth/Qwen3-14B-GGUF");

    expect(
      pickGgufRescueCandidate(
        [
          makeSearchItem({
            owner: "unsloth",
            repo_id: "unsloth/Completely-Unrelated-8B-GGUF",
            title: "Completely-Unrelated-8B-GGUF",
          }),
        ],
        "Qwen/Qwen3-14B",
        "Qwen3-14B",
      ),
    ).toBeNull();
  });

  it("cleans repo suffixes, compacts counts, and detects custom unsupported errors", () => {
    expect(cleanRepoDisplayName("Qwen3-14B-GGUF")).toBe("Qwen3-14B");
    expect(cleanRepoDisplayName("Gemma-3-4B-MLX-4bit")).toBe("Gemma-3-4B");
    expect(formatCompactCount(12_100_000)).toBe("12.1M");
    expect(formatCompactCount(184_000)).toBe("184K");
    expect(formatCompactCount(2_500)).toBe("2.5K");
    expect(
      isCustomUnsupportedError(
        new TeamHubError({
          code: "LOCAL_MODELS_CUSTOM_UNSUPPORTED",
          message: "upgrade",
          status: 409,
        }),
      ),
    ).toBe(true);
    expect(isCustomUnsupportedError(new Error("other"))).toBe(false);
  });
});

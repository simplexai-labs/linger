import { describe, expect, it } from "vitest";

import { TeamHubError } from "@/features/teamhub/teamhub-error";

import {
  cleanRepoDisplayName,
  deriveHostMemoryProfile,
  deriveRescueSearchQuery,
  evaluateProbedVariant,
  filterRunnableQuantVariants,
  formatCompactCount,
  isAuxiliaryGgufPath,
  isCustomUnsupportedError,
  parseAddModelInput,
  pickGgufRescueCandidate,
  rankSearchResults,
  selectBestQuantVariant,
  sortVariantsSmallestFirst,
  variantDisplayInfo,
} from "./custom-model-fit";
import type {
  CustomModelProbeHost,
  CustomModelProbeResponse,
  CustomModelQuantVariant,
  CustomModelSearchResultItem,
} from "./custom-models-queries";
import { gb, macView } from "./local-models-test-support";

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
        "https://hf.co/bartowski/Qwen3-8B-GGUF/blob/main/Qwen3-8B-Q4_K_M.gguf",
      ),
    ).toEqual({
      fileName: "Qwen3-8B-Q4_K_M.gguf",
      fromUrl: true,
      hub: "huggingface",
      mode: "repo",
      query:
        "https://hf.co/bartowski/Qwen3-8B-GGUF/blob/main/Qwen3-8B-Q4_K_M.gguf",
      repoId: "bartowski/Qwen3-8B-GGUF",
      revision: "main",
    });

    expect(
      parseAddModelInput(
        "https://modelscope.cn/models/Qwen/Qwen3-8B-GGUF/resolve/master/qwen3-8b-q4_k_m.gguf",
      ),
    ).toEqual({
      fileName: "qwen3-8b-q4_k_m.gguf",
      fromUrl: true,
      hub: "modelscope",
      mode: "repo",
      query:
        "https://modelscope.cn/models/Qwen/Qwen3-8B-GGUF/resolve/master/qwen3-8b-q4_k_m.gguf",
      repoId: "Qwen/Qwen3-8B-GGUF",
      revision: "master",
    });

    expect(parseAddModelInput("unsloth/Qwen3-14B-GGUF")).toEqual({
      fromUrl: false,
      mode: "repo",
      query: "unsloth/Qwen3-14B-GGUF",
      repoId: "unsloth/Qwen3-14B-GGUF",
    });

    expect(parseAddModelInput("qwen coder 14b")).toEqual({
      mode: "search",
      query: "qwen coder 14b",
    });
  });
});

describe("deriveHostMemoryProfile", () => {
  it("derives disk headroom and supported formats, preferring probeHost when available", () => {
    const view = macView();
    const fallback = deriveHostMemoryProfile(view);
    expect(fallback.diskFreeBytes).toBe(view.computer.host!.disk_free_bytes);
    expect(fallback.supportedFormats).toEqual(["gguf"]);

    const probeHost: CustomModelProbeHost = {
      arch: "arm64",
      disk_free_bytes: gb(120),
      engine_download_bytes: gb(0.2),
      platform: "darwin",
      supported_formats: ["mlx", "gguf"],
    };
    const fromProbe = deriveHostMemoryProfile(view, probeHost);
    expect(fromProbe.diskFreeBytes).toBe(gb(120));
    expect(fromProbe.engineDownloadBytes).toBe(gb(0.2));
    expect(fromProbe.supportedFormats).toEqual(["mlx", "gguf"]);
  });
});

describe("rankSearchResults", () => {
  it("filters incompatible repos and ranks by real downloads and quantizer reputation without guessing sizes", () => {
    const results = rankSearchResults([
      makeSearchItem({
        compatible: false,
        downloads: 9_000_000,
        incompatibility_code: "mlx_unsupported",
        repo_id: "mlx-community/Qwen3-14B-4bit",
        title: "Qwen3 14B MLX",
      }),
      makeSearchItem({
        downloads: 120_000,
        owner: "random-user",
        repo_id: "random-user/Qwen3-14B-GGUF",
        title: "Qwen3-14B-GGUF",
      }),
      makeSearchItem({
        downloads: 120_000,
        owner: "unsloth",
        repo_id: "unsloth/Qwen3-14B-GGUF",
        title: "Qwen3-14B-GGUF",
      }),
      makeSearchItem({
        downloads: 800_000,
        owner: "bartowski",
        repo_id: "bartowski/Qwen3-72B-GGUF",
        title: "Qwen3-72B-GGUF",
      }),
    ]);

    expect(results.map((entry) => entry.item.repo_id)).toEqual([
      "bartowski/Qwen3-72B-GGUF",
      "unsloth/Qwen3-14B-GGUF",
      "random-user/Qwen3-14B-GGUF",
    ]);
    expect(results.map((entry) => entry.displayName)).toEqual([
      "Qwen3-72B",
      "Qwen3-14B",
      "Qwen3-14B",
    ]);
  });
});

describe("selectBestQuantVariant & evaluateProbedVariant", () => {
  const host = deriveHostMemoryProfile(macView());

  it("honors Computer recommended_variant_id and memory_status directly without overriding comfortable variants", () => {
    const q4 = makeVariant({
      id: "q4_k_m",
      label: "Q4_K_M",
      memory_status: "comfortable",
      quant: "Q4_K_M",
      total_download_bytes: gb(9.0),
    });
    const q8 = makeVariant({
      id: "q8_0",
      label: "Q8_0",
      memory_status: "comfortable",
      quant: "Q8_0",
      total_download_bytes: gb(15.2),
    });
    const fp16 = makeVariant({
      id: "fp16",
      label: "FP16",
      memory_status: "comfortable",
      quant: "FP16",
      total_download_bytes: gb(28.0),
    });

    expect(
      selectBestQuantVariant([q4, q8, fp16], host, {
        recommendedVariantId: "q4_k_m",
      })?.id,
    ).toBe("q4_k_m");
    expect(selectBestQuantVariant([q4, q8, fp16], host)?.id).toBe("q8_0");
    expect(
      selectBestQuantVariant([q4, q8, fp16], host, {
        matchedFileName: "q4_k_m.gguf",
      })?.id,
    ).toBe("q4_k_m");
    expect(sortVariantsSmallestFirst([fp16, q8, q4]).map((v) => v.id)).toEqual([
      "q4_k_m",
      "q8_0",
      "fp16",
    ]);
  });

  it("falls back to tight and then smallest variant when Computer reports tight or exceeds", () => {
    const smallExceeds = makeVariant({
      id: "q2_k",
      label: "Q2_K",
      memory_status: "exceeds",
      quant: "Q2_K",
      total_download_bytes: gb(28),
    });
    const hugeExceeds = makeVariant({
      id: "q8_0",
      label: "Q8_0",
      memory_status: "exceeds",
      quant: "Q8_0",
      total_download_bytes: gb(75),
    });
    const tight = makeVariant({
      id: "q4_k_m",
      label: "Q4_K_M",
      memory_status: "tight",
      quant: "Q4_K_M",
      total_download_bytes: gb(19.5),
    });

    expect(selectBestQuantVariant([hugeExceeds, tight], host)?.id).toBe(
      "q4_k_m",
    );
    expect(selectBestQuantVariant([hugeExceeds, smallExceeds], host)?.id).toBe(
      "q2_k",
    );
  });

  it("evaluates good, tight, and blocked guardrail states directly from Kit verdicts", () => {
    const good = evaluateProbedVariant({
      host,
      variant: makeVariant({
        id: "q4_k_m",
        label: "Q4_K_M",
        memory_status: "comfortable",
        quant: "Q4_K_M",
        total_download_bytes: gb(9.0),
      }),
    });
    expect(good).toMatchObject({
      acceptedRisk: false,
      canDownload: true,
      verdict: "good",
    });

    const tight = evaluateProbedVariant({
      host,
      variant: makeVariant({
        id: "q6_k",
        label: "Q6_K",
        memory_status: "tight",
        quant: "Q6_K",
        total_download_bytes: gb(18.0),
      }),
    });
    expect(tight).toMatchObject({
      acceptedRisk: true,
      canDownload: true,
      verdict: "tight",
    });

    const tooLarge = evaluateProbedVariant({
      host,
      variant: makeVariant({
        id: "q4_k_m",
        label: "Q4_K_M",
        memory_status: "exceeds",
        quant: "Q4_K_M",
        total_download_bytes: gb(42),
      }),
    });
    expect(tooLarge).toMatchObject({
      blockReason: "too_large",
      canDownload: false,
      verdict: "blocked",
    });

    const noDisk = evaluateProbedVariant({
      host,
      variant: makeVariant({
        disk_ok: false,
        id: "q4_k_m",
        label: "Q4_K_M",
        memory_status: "comfortable",
        quant: "Q4_K_M",
        total_download_bytes: gb(9.0),
      }),
    });
    expect(noDisk).toMatchObject({
      blockReason: "disk",
      canDownload: false,
      verdict: "blocked",
    });

    const unsupported = evaluateProbedVariant({
      architectureSupported: false,
      host,
      variant: makeVariant({
        id: "q4_k_m",
        label: "Q4_K_M",
        memory_status: "comfortable",
        quant: "Q4_K_M",
        total_download_bytes: gb(9.0),
      }),
    });
    expect(unsupported).toMatchObject({
      blockReason: "unsupported",
      canDownload: false,
      verdict: "blocked",
    });
  });
  it("filters auxiliary GGUFs without catching -MTP/-iMatrix/Eagle base weights and builds hover tooltips", () => {
    const aux =
      "MTP/dflash-Qwen4-35B-A3B-Q4_K_M.gguf dflash2/Qwen4-Q4_K_M.gguf dspark-DeepSeek-Q4_K_M.gguf AtomicChat/Qwen4-LoRA.gguf SC117/Qwen4-P3-LoRA-r2-F16.gguf mtp-Qwen4-Q4_K.gguf imatrix-qwen.gguf lora/adapter-q4.gguf eagle/head-q4.gguf eagle3-draft-q4.gguf ggml-vocab-qwen.gguf ngram/Qwen4-ngram-q4.gguf".split(
        " ",
      );
    const main =
      "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf Qwen3.5-9B-NEO-MAX-MTP-Q4_K_M.gguf Qwen3.8-27B-iMatrix-NVFP4-MTP.gguf Eagle-1-Mini.Q4_K_M.gguf Eagle-7B-Q4_K_M.gguf eagle-3b-preview.Q4_K_M.gguf Llama-3.1-8B-Instruct-LoRA-merged-Q4_K_M.gguf Qwen2.5-7B-LoRA-Q4_K_M.gguf vocab.json adapter_config.json lora/adapter_config.json".split(
        " ",
      );
    expect(aux.every(isAuxiliaryGgufPath)).toBe(true);
    expect(main.some(isAuxiliaryGgufPath)).toBe(false);
    const mk = (
      id: string,
      path: string,
      g: number,
      extra?: Partial<CustomModelQuantVariant>,
    ) =>
      makeVariant({
        files: [{ path, size_bytes: gb(g) }],
        id,
        label: id,
        quant: id,
        total_download_bytes: gb(g),
        ...extra,
      });
    const a = mk("Q4_K_M", aux[0]!, 1.1);
    const b = mk("UD-Q4_K_M", main[0]!, 33.6, {
      mmproj_bytes: gb(0.8),
      mmproj_file: "mmproj-BF16.gguf",
      shard_count: 2,
      sharded: true,
    });
    const noFiles = {
      ...b,
      files: undefined as never,
      mmproj_file: undefined,
      shard_count: 1,
    };
    expect(filterRunnableQuantVariants([a, b, noFiles])).toEqual([b, noFiles]);
    const opt = { matchedFileName: "x", recommendedVariantId: "Q4_K_M" };
    expect(selectBestQuantVariant([a, b, noFiles], host, opt)).toBe(b);
    expect(variantDisplayInfo(b, [b])).toEqual({
      extraShards: 1,
      mmprojName: "mmproj-BF16.gguf",
      primaryPath: main[0],
      title: "UD-Q4_K_M",
    });
    expect(variantDisplayInfo(noFiles)).toEqual({
      extraShards: 0,
      mmprojName: undefined,
      primaryPath: "UD-Q4_K_M",
      title: "UD-Q4_K_M",
    });
    const d1 = mk("v1", "a/m.gguf", 4, {
      label: "Q4_K_M (a)",
      quant: "Q4_K_M",
    });
    const d2 = mk("v2", "b/m.gguf", 4, { label: "Q4_K_M", quant: "Q4_K_M" });
    expect(variantDisplayInfo(d1, [d1, d2]).title).toBe("Q4_K_M (a)");
    expect(variantDisplayInfo(d2, [d1, d2]).title).toBe("Q4_K_M · b");
  });
});

describe("raw repo rescue", () => {
  it("picks reputable exact-stem GGUF candidate and refuses partial-match model swaps", () => {
    const probe = {
      outcome: "incompatible",
      reason: "raw_safetensors",
      repo_id: "Qwen/Qwen3.5-9B",
    } satisfies CustomModelProbeResponse;
    expect(deriveRescueSearchQuery(probe)).toBe("Qwen3.5-9B");

    // Partial match (`Qwen3.5-9B-Coder`) MUST be rejected so we never silently
    // swap a pasted base repo to a different model.
    expect(
      pickGgufRescueCandidate(
        [
          makeSearchItem({
            downloads: 500_000,
            owner: "unsloth",
            repo_id: "unsloth/Qwen3.5-9B-Coder-GGUF",
            title: "Qwen3.5-9B-Coder-GGUF",
          }),
          makeSearchItem({
            downloads: 400_000,
            owner: "bartowski",
            repo_id: "bartowski/Qwen3.5-9B-Instruct-GGUF",
            title: "Qwen3.5-9B-Instruct-GGUF",
          }),
        ],
        "Qwen/Qwen3.5-9B",
        "Qwen3.5-9B",
      ),
    ).toBeNull();

    // Exact stem match from a reputable quantizer succeeds.
    const exact = pickGgufRescueCandidate(
      [
        makeSearchItem({
          downloads: 900_000,
          owner: "unsloth",
          repo_id: "unsloth/Qwen3.5-9B-Coder-GGUF",
          title: "Qwen3.5-9B-Coder-GGUF",
        }),
        makeSearchItem({
          downloads: 300_000,
          owner: "random-user",
          repo_id: "random-user/Qwen3.5-9B-GGUF",
          title: "Qwen3.5-9B-GGUF",
        }),
        makeSearchItem({
          downloads: 200_000,
          owner: "unsloth",
          repo_id: "unsloth/Qwen3.5-9B-GGUF",
          title: "Qwen3.5-9B-GGUF",
        }),
      ],
      "Qwen/Qwen3.5-9B",
      "Qwen3.5-9B",
    );
    expect(exact?.repo_id).toBe("unsloth/Qwen3.5-9B-GGUF");
  });
});

describe("formatting & error helpers", () => {
  it("cleans repo suffixes, compacts counts, and detects custom unsupported errors", () => {
    expect(cleanRepoDisplayName("Qwen3-14B-GGUF")).toBe("Qwen3-14B");
    expect(cleanRepoDisplayName("Llama-3-8B-MLX-4bit")).toBe("Llama-3-8B");
    expect(formatCompactCount(12_340_000)).toBe("12.3M");
    expect(formatCompactCount(184_000)).toBe("184K");
    expect(formatCompactCount(3_400)).toBe("3.4K");
    expect(formatCompactCount(42)).toBe("42");
    expect(
      isCustomUnsupportedError(
        new TeamHubError({
          code: "LOCAL_MODELS_CUSTOM_UNSUPPORTED",
          message: "upgrade",
          status: 409,
        }),
      ),
    ).toBe(true);
    expect(
      isCustomUnsupportedError(
        new TeamHubError({
          code: "INTERNAL_ERROR",
          message: "boom",
          status: 500,
        }),
      ),
    ).toBe(false);
  });
});

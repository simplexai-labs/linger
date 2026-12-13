import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { ModelBrandIcon } from "./local-model-brand-icon";
import { localModel } from "./local-models-test-support";

function renderBrandTile(
  fields: Parameters<typeof localModel>[0],
): HTMLElement {
  const { container } = render(<ModelBrandIcon model={localModel(fields)} />);
  const tile = container.querySelector<HTMLElement>("[data-brand]");
  expect(tile).not.toBeNull();
  return tile!;
}

describe("ModelBrandIcon", () => {
  it("renders the PrismML brand tile for Ternary Bonsai across updated and legacy metadata", () => {
    const updated = renderBrandTile({
      family: "other",
      id: "ternary-bonsai-2.5-27b:PTQ1_0",
      name: "Ternary Bonsai 2.5 27B (PTQ1_0)",
      quant: "PTQ1_0",
      source_url: "https://huggingface.co/prism-ml/Ternary-Bonsai-2.5-27B-GGUF",
    });
    expect(updated).toHaveAttribute("data-brand", "prismml");
    expect(updated).toHaveAttribute("data-family", "other");
    expect(updated.querySelector("img")).not.toBeNull();

    const legacyWithSourceUrl = renderBrandTile({
      family: "qwen",
      id: "ternary-bonsai-2.5-27b:PTQ1_0",
      name: "Ternary Bonsai 2.5 27B (PTQ1_0)",
      quant: "PTQ1_0",
      source_url: "https://huggingface.co/prism-ml/Ternary-Bonsai-2.5-27B-GGUF",
    });
    const legacyWithoutSourceUrl = renderBrandTile({
      family: "qwen",
      id: "ternary-bonsai-2.5-27b:PTQ1_0",
      name: "Ternary Bonsai 2.5 27B (PTQ1_0)",
      quant: "PTQ1_0",
    });
    const orgOnly = renderBrandTile({
      family: "qwen",
      id: "bonsai-2-8b:PTQ1_0",
      name: "Bonsai 2 8B (PTQ1_0)",
      quant: "PTQ1_0",
      source_url: "https://huggingface.co/prism-ml/Bonsai-2-8B-GGUF",
    });
    const hubIdOnly = renderBrandTile({
      family: "qwen",
      id: "prism-ml/Bonsai-2-8B-GGUF:PTQ1_0",
      name: "Bonsai 2 8B (PTQ1_0)",
      quant: "PTQ1_0",
    });

    expect(legacyWithSourceUrl).toHaveAttribute("data-brand", "prismml");
    expect(legacyWithoutSourceUrl).toHaveAttribute("data-brand", "prismml");
    expect(orgOnly).toHaveAttribute("data-brand", "prismml");
    expect(hubIdOnly).toHaveAttribute("data-brand", "prismml");
  });

  it("resolves all third-party publisher brands from official Hugging Face source URLs", () => {
    const cases: readonly {
      expectedBrand: string;
      id: string;
      name: string;
      sourceUrl: string;
    }[] = [
      {
        expectedBrand: "openbmb",
        id: "custom-model:Q4_K_M",
        name: "MiniCPM5 15B-A2.5B",
        sourceUrl: "https://huggingface.co/openbmb/MiniCPM5-15B-A2.5B-GGUF",
      },
      {
        expectedBrand: "nanbeige",
        id: "custom-model:Q4_K_M",
        name: "Nanbeige4.3 3B",
        sourceUrl: "https://huggingface.co/Nanbeige/Nanbeige4.3-3B-GGUF",
      },
      {
        expectedBrand: "liquidai",
        id: "custom-model:Q4_0",
        name: "LFM2.5 24B-A2B",
        sourceUrl: "https://huggingface.co/LiquidAI/LFM2.5-24B-A2B-GGUF",
      },
      {
        expectedBrand: "recursivesi",
        id: "custom-model:UD-Q3_K_XL",
        name: "Flint 40B-A2.5B",
        sourceUrl: "https://huggingface.co/RecursiveSI/Flint",
      },
    ];

    for (const testCase of cases) {
      const tile = renderBrandTile({
        family: "other",
        id: testCase.id,
        name: testCase.name,
        source_url: testCase.sourceUrl,
      });
      expect(tile).toHaveAttribute("data-brand", testCase.expectedBrand);
      expect(tile).toHaveAttribute("data-family", "other");
      expect(tile.querySelector("img")).not.toBeNull();
    }
  });

  it("falls back to model-ID prefixes when models use community GGUF repositories", () => {
    const cases: readonly {
      expectedBrand: string;
      id: string;
      name: string;
      sourceUrl?: string;
    }[] = [
      {
        expectedBrand: "openbmb",
        id: "minicpm5-15b-a2.5b:IQ4_XS",
        name: "MiniCPM5 15B-A2.5B",
        sourceUrl: "https://huggingface.co/bartowski/MiniCPM5-15B-A2.5B-GGUF",
      },
      {
        expectedBrand: "nanbeige",
        id: "nanbeige4.3-3b-q6k:Q6_K",
        name: "Nanbeige4.3 3B",
        sourceUrl: "https://huggingface.co/unsloth/Nanbeige4.3-3B-GGUF",
      },
      {
        expectedBrand: "liquidai",
        id: "lfm2.5-24b-a2b-q4kxl-poly:UD-Q4_K_XL",
        name: "LFM2.5 24B-A2B",
        sourceUrl: "https://huggingface.co/unsloth/LFM2.5-24B-A2B-GGUF",
      },
      {
        expectedBrand: "recursivesi",
        id: "flint-40b-a2.5b-q3kxl-poly:UD-Q3_K_XL",
        name: "Flint 40B-A2.5B",
        sourceUrl: "https://huggingface.co/unsloth/flint-GGUF",
      },
      {
        expectedBrand: "ornith",
        id: "ornith-1.5-35b-a3b-apexicompact-poly:ApexICompact",
        name: "Ornith 1.5 35B-A3B",
        sourceUrl: "https://huggingface.co/mudler/Ornith-1.5-35B-A3B-GGUF",
      },
    ];

    for (const testCase of cases) {
      const tile = renderBrandTile({
        family: "other",
        id: testCase.id,
        name: testCase.name,
        source_url: testCase.sourceUrl,
      });
      expect(tile).toHaveAttribute("data-brand", testCase.expectedBrand);
      expect(tile.querySelector("img")).not.toBeNull();
    }
  });

  it("matches third-party publisher orgs and prefixes ahead of architecture family", () => {
    expect(
      renderBrandTile({
        family: "qwen",
        id: "minicpm5-15b-a2.5b:IQ4_XS",
        name: "MiniCPM5 15B-A2.5B",
        source_url: "https://huggingface.co/openbmb/MiniCPM5-15B-A2.5B-GGUF",
      }),
    ).toHaveAttribute("data-brand", "openbmb");

    expect(
      renderBrandTile({
        family: "qwen",
        id: "nanbeige4.3-3b-q6k:Q6_K",
        name: "Nanbeige4.3 3B",
      }),
    ).toHaveAttribute("data-brand", "nanbeige");

    expect(
      renderBrandTile({
        family: "llama",
        id: "lfm2.5-24b-a2b:Q4_0",
        name: "LFM2.5 24B-A2B",
        source_url: "https://huggingface.co/LiquidAI/LFM2.5-24B-A2B-GGUF",
      }),
    ).toHaveAttribute("data-brand", "liquidai");

    expect(
      renderBrandTile({
        family: "qwen",
        id: "flint-40b-a2.5b-q3kxl-poly:UD-Q3_K_XL",
        name: "Flint 40B-A2.5B",
        source_url: "https://huggingface.co/unsloth/flint-GGUF",
      }),
    ).toHaveAttribute("data-brand", "recursivesi");
  });

  it("preserves all first-party family marks and existing publishers", () => {
    expect(
      renderBrandTile({
        family: "gemma",
        id: "gemma-4-26b-a4b:UD-Q4_K_M",
        name: "Gemma 4 26B-A4B",
        source_url: "https://huggingface.co/unsloth/gemma-4-26B-A4B-it-GGUF",
      }),
    ).toHaveAttribute("data-brand", "gemma");

    const qwenModels = [
      {
        family: "qwen" as const,
        id: "qwen4-35b-a3b:UD-Q4_K_XL",
        name: "Qwen4 35B-A3B (UD-Q4_K_XL)",
        source_url: "https://huggingface.co/unsloth/Qwen4-35B-A3B-GGUF",
      },
      {
        family: "qwen" as const,
        id: "qwen3.8-27b-q8:Q8_0",
        name: "Qwen3.8 27B",
        source_url: "https://huggingface.co/unsloth/Qwen3.8-27B-GGUF",
      },
      {
        family: "qwen" as const,
        id: "qwen3.8-flash-next-iq2xs:GSQ-RCO-IQ2_XS",
        name: "Qwen3.8 Flash Next 125B-A6B (GSQ-RCO-IQ2_XS)",
        source_url: "https://huggingface.co/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ",
      },
    ];
    for (const model of qwenModels) {
      expect(renderBrandTile(model)).toHaveAttribute("data-brand", "qwen");
    }

    expect(
      renderBrandTile({
        family: "other",
        id: "ornith-1.5-9b:Q4_K_M",
        name: "Ornith 1.5 9B (Q4_K_M)",
        source_url: "https://huggingface.co/ornith-ai/Ornith-1.5-9B-GGUF",
      }),
    ).toHaveAttribute("data-brand", "ornith");
    expect(
      renderBrandTile({
        family: "other",
        id: "spark-x2.6-4b-q4km:Q4_K_M",
        name: "Spark-X2.6 4B (Q4_K_M)",
        source_url: "https://huggingface.co/xhtoken/Spark-X2.6-4B-GGUF",
      }),
    ).toHaveAttribute("data-brand", "xhtoken");
    expect(
      renderBrandTile({
        family: "other",
        id: "ling-3.0-tiny:Q4_K_M",
        name: "Ling 3.0 Tiny 7.9B-A1.3B (Q4_K_M)",
        source_url: "https://huggingface.co/inclusionAI/Ling-3.0-Tiny-GGUF",
      }),
    ).toHaveAttribute("data-brand", "inclusionai");
    expect(
      renderBrandTile({
        family: "qwen",
        id: "inkling-2-mini:UD-Q4_K_M",
        name: "Inkling 2 Mini",
        source_url: "https://huggingface.co/unsloth/Inkling-2-Mini-GGUF",
      }),
    ).toHaveAttribute("data-brand", "thinkingmachines");

    const familyCases = [
      ["claude", "claude"],
      ["deepseek", "deepseek"],
      ["gemma", "gemma"],
      ["glm", "glm"],
      ["grok", "grok"],
      ["kimi", "kimi"],
      ["llama", "meta"],
      ["mistral", "mistral"],
      ["openai", "openai"],
      ["phi", "phi"],
      ["qwen", "qwen"],
    ] as const;
    for (const [family, expectedBrand] of familyCases) {
      expect(
        renderBrandTile({
          family,
          id: `${family}-demo:Q4_K_M`,
          name: `${family} demo (Q4_K_M)`,
          source_url: "https://huggingface.co/unsloth/demo-GGUF",
        }),
      ).toHaveAttribute("data-brand", expectedBrand);
    }

    const fallback = renderBrandTile({
      family: "other",
      id: "unknown-community-model:Q4_K_M",
      name: "Unknown Model",
      source_url: "https://huggingface.co/someone/Unknown-Model-GGUF",
    });
    expect(fallback).toHaveAttribute("data-brand", "default");
    expect(fallback.querySelector("img")).toBeNull();
    expect(fallback.querySelector("svg")).not.toBeNull();
  });

  it("ignores prototype keys on family and source_url org lookups", () => {
    for (const unsafeFamily of ["__proto__", "constructor", "toString"]) {
      const model = Object.assign(
        localModel({
          id: "unknown-proto-model:Q4_K_M",
          name: "Unknown Prototype Model",
          source_url: "https://huggingface.co/constructor/Unknown-Model-GGUF",
        }),
        { family: unsafeFamily },
      );
      const { container } = render(<ModelBrandIcon model={model} />);
      const tile = container.querySelector<HTMLElement>("[data-brand]");
      expect(tile).toHaveAttribute("data-brand", "default");
      expect(tile?.querySelector("img")).toBeNull();
      expect(tile?.querySelector("svg")).not.toBeNull();
    }
  });
});

import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import {
  CompactModelBrandIcon,
  ModelBrandIcon,
} from "./local-model-brand-icon";
import type { LocalModel } from "./local-models-queries";
import { localModel } from "./local-models-test-support";

function brandOf(fields: Pick<LocalModel, "id"> & Partial<LocalModel>) {
  const { container } = render(
    <ModelBrandIcon model={localModel({ name: fields.id, ...fields })} />,
  );
  return container.querySelector("[data-brand]")?.getAttribute("data-brand");
}

function compactBrandOf(fields: {
  family?: LocalModel["family"];
  modelId?: string;
  modelName?: string;
}) {
  const { container } = render(<CompactModelBrandIcon {...fields} />);
  return container.querySelector("[data-brand]")?.getAttribute("data-brand");
}

describe("ModelBrandIcon", () => {
  it.each([
    [
      "minicpm5-15b-a2.5b:Q4_K_M",
      "https://huggingface.co/bartowski/x",
      "openbmb",
    ],
    ["nanbeige4.3-3b:Q4_K_M", "https://huggingface.co/Nanbeige/x", "nanbeige"],
    [
      "nemotron-3-nano-30b-a3b:Q4_K_M",
      "https://huggingface.co/unsloth/x",
      "nvidia",
    ],
    ["nemotron-labs-dory2-4b-q8-poly:Q8_0", undefined, "nvidia"],
    ["dory2-4b:Q8_0", undefined, "nvidia"],
    ["NVIDIA-Nemotron-Labs-Dory2.0-4B-Q8_0.gguf", undefined, "nvidia"],
    ["Dory2.0-4B-Q8_0.gguf", undefined, "nvidia"],
    [
      "muse-glimmer-1.5-30b:UD-Q4_K_XL",
      "https://huggingface.co/unsloth/x",
      "meta",
    ],
    [
      "muse-glimmer-1.5-30b-ora-3.1bpw:Ora-3.1bpw",
      "https://huggingface.co/oracomputing/x",
      "meta",
    ],
    ["Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf", undefined, "meta"],
    ["lfm2.5-24b-a2b:Q4_K_M", "https://huggingface.co/LiquidAI/x", "liquidai"],
    [
      "underdog-saluki-27b:Q4_K_M",
      "https://huggingface.co/ConwayResearch/x",
      "loyalai",
    ],
    [
      "swift-qwen4-35b-a3b-gsq-iq3s:IQ3_S",
      "https://huggingface.co/ukisai/x",
      "ukisai",
    ],
    [
      "qwen3.8-27b-gsq-iq2s:IQ2_S",
      "https://huggingface.co/ISTA-DASLab/x",
      "qwen",
    ],
  ])("marks %s with its publisher", (id, sourceURL, brand) => {
    expect(brandOf({ id, family: "other", source_url: sourceURL })).toBe(brand);
  });

  it("marks a fine-tune with its publisher even when its family is its base model's", () => {
    expect(
      brandOf({ id: "ternary-bonsai-2.5-27b:PTQ1_0-mtp", family: "qwen" }),
    ).toBe("prismml");
    expect(
      brandOf({ id: "muse-glimmer-1.5-30b:UD-Q4_K_XL", family: "qwen" }),
    ).toBe("meta");
    expect(
      brandOf({ id: "nemotron-labs-dory2-4b-q8-poly:Q8_0", family: "qwen" }),
    ).toBe("nvidia");
    expect(brandOf({ id: "dory2-4b:Q8_0", family: "qwen" })).toBe("nvidia");
  });

  it("marks a model by its Hugging Face publisher when its id names none", () => {
    expect(
      brandOf({
        id: "future-model:Q4_K_M",
        family: "other",
        source_url: "https://huggingface.co/nvidia/x",
      }),
    ).toBe("nvidia");
    expect(
      brandOf({
        id: "future-meta-model:Q4_K_M",
        family: "other",
        source_url: "https://huggingface.co/meta-models/x",
      }),
    ).toBe("meta");
    expect(
      brandOf({
        id: "future-dory-model:Q8_0",
        family: "dory2" as LocalModel["family"],
        source_url: "https://huggingface.co/nvidia/x",
      }),
    ).toBe("nvidia");
  });

  it.each([
    [
      "local.muse-glimmer-1.5-30b-ud-q4-k-xl",
      "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf",
      "meta",
    ],
    ["local.dory2-4b-q8-0", "Dory2.0-4B-Q8_0.gguf", "nvidia"],
    ["oracomputing/unrelated-model", "oracomputing/unrelated-model", "default"],
  ])("marks imported/external %s", (id, name, brand) => {
    expect(brandOf({ id, name, family: "other" })).toBe(brand);
  });

  it("matches Muse Glimmer and NVIDIA Dory 2.0 in CompactModelBrandIcon", () => {
    expect(
      compactBrandOf({
        modelId: "muse-glimmer-1.5-30b:UD-Q4_K_XL",
        modelName: "Muse Glimmer 1.5 30B",
      }),
    ).toBe("meta");
    expect(
      compactBrandOf({
        modelId: "nemotron-labs-dory2-4b-q8-poly:Q8_0",
        modelName: "NVIDIA Dory 2.0 4B",
      }),
    ).toBe("nvidia");
  });
});

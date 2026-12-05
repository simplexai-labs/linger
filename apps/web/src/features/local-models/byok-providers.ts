import type { Translate } from "@/i18n/language";
import type { Message } from "@/i18n/messages";

import { byokMessages } from "./byok.messages";

export type ByokProviderId =
  | "openai"
  | "anthropic"
  | "openrouter"
  | "deepseek"
  | "gemini"
  | "zhipu"
  | "volcengine"
  | "ollama"
  | "lmstudio"
  | "custom";

export interface ByokProviderPreset {
  readonly id: ByokProviderId;
  readonly label?: string;
  readonly labelMessage?: Message<string>;
  readonly url: string;
  readonly modelPlaceholder: string;
  readonly optionalKey?: boolean;
  readonly matchOrigins?: readonly string[];
}

/** Standard BYOK provider presets for quick-fill endpoint setup in Web Settings. */
export const BYOK_PROVIDER_PRESETS: readonly ByokProviderPreset[] = [
  {
    id: "openai",
    label: "OpenAI",
    url: "https://api.openai.com/v1/chat/completions",
    modelPlaceholder: "gpt-5.4",
    matchOrigins: ["https://api.openai.com"],
  },
  {
    id: "anthropic",
    label: "Anthropic",
    url: "https://api.anthropic.com/v1/messages",
    modelPlaceholder: "claude-sonnet-4-6",
    matchOrigins: ["https://api.anthropic.com"],
  },
  {
    id: "openrouter",
    label: "OpenRouter",
    url: "https://openrouter.ai/api/v1/chat/completions",
    modelPlaceholder: "deepseek/deepseek-chat",
    matchOrigins: ["https://openrouter.ai"],
  },
  {
    id: "deepseek",
    label: "DeepSeek",
    url: "https://api.deepseek.com/v1/chat/completions",
    modelPlaceholder: "deepseek-chat",
    matchOrigins: ["https://api.deepseek.com"],
  },
  {
    id: "gemini",
    label: "Gemini",
    url: "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions",
    modelPlaceholder: "gemini-2.5-pro",
    matchOrigins: ["https://generativelanguage.googleapis.com"],
  },
  {
    id: "zhipu",
    labelMessage: byokMessages.providerZhipu,
    url: "https://open.bigmodel.cn/api/paas/v4/chat/completions",
    modelPlaceholder: "glm-4.6",
    matchOrigins: ["https://open.bigmodel.cn"],
  },
  {
    id: "volcengine",
    labelMessage: byokMessages.providerVolcengine,
    url: "https://ark.cn-beijing.volces.com/api/v3/chat/completions",
    modelPlaceholder: "doubao-seed-1-6",
    matchOrigins: ["https://ark.cn-beijing.volces.com"],
  },
  {
    id: "ollama",
    labelMessage: byokMessages.providerOllama,
    url: "http://127.0.0.1:11434/v1/chat/completions",
    modelPlaceholder: "qwen3:8b",
    optionalKey: true,
    matchOrigins: ["http://127.0.0.1:11434", "http://localhost:11434"],
  },
  {
    id: "lmstudio",
    labelMessage: byokMessages.providerLmStudio,
    url: "http://127.0.0.1:1234/v1/chat/completions",
    modelPlaceholder: "qwen3-8b",
    optionalKey: true,
    matchOrigins: ["http://127.0.0.1:1234", "http://localhost:1234"],
  },
  {
    id: "custom",
    labelMessage: byokMessages.providerCustom,
    url: "",
    modelPlaceholder: "provider/model-name",
  },
];

/** Localized display label for a BYOK provider preset chip. */
export function byokProviderLabel(
  preset: ByokProviderPreset,
  t: Translate,
): string {
  return preset.labelMessage ? t(preset.labelMessage) : (preset.label ?? "");
}

/**
 * Matches a typed BYOK URL to its corresponding provider preset, returning the
 * Custom preset for valid non-empty URLs that do not belong to a known preset.
 */
export function matchByokProviderPreset(
  rawUrl: string,
): ByokProviderPreset | undefined {
  const trimmed = rawUrl.trim();
  if (!trimmed) return undefined;
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return undefined;
  }
  const origin = parsed.origin.toLowerCase();
  const named = BYOK_PROVIDER_PRESETS.find((preset) =>
    preset.matchOrigins?.includes(origin),
  );
  if (named) return named;
  return BYOK_PROVIDER_PRESETS.find((preset) => preset.id === "custom");
}

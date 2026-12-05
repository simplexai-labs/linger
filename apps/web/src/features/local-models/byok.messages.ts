import { defineMessages } from "@/i18n/messages";

/** Web BYOK provider presets and inline controls. */
export const byokMessages = defineMessages("byok", {
  provider: "Provider",
  providerZhipu: "Zhipu",
  providerVolcengine: "Volcengine",
  providerOllama: "Ollama (local)",
  providerLmStudio: "LM Studio (local)",
  providerCustom: "Custom",
  fetchModels: "Fetch",
  emptyModelsHint: "Enter your API endpoint and key, then click Fetch.",
  localKeyOptionalHint: "Optional for local endpoints",
});

import { defineMessages } from "@/i18n/messages";

export const settingsMessages = defineMessages("settings", {
  navigation: "Settings navigation",
  title: "Settings",
  sections: "Settings sections",
  groupDevices: "Devices",
  groupAiAndVoice: "AI & Voice",
  general: "General",
  computers: "Computers",
  models: "Models & Keys",
  phones: "Phones",
  voice: "Voice",
  preferences: "Preferences",
  preventSleepSyncedHint:
    "Keeps this computer awake for overnight Memory and Wiki tasks (synced with popover & tray).",
  loadingComputers: "Loading Computers",
  loadingContent: "Loading content",
  interfaceLanguage: "Interface language",
  interfaceLanguageHint: "Saved on this device.",
  languageUnavailable:
    "That language could not be loaded. Check your connection and try again.",
  saveDiagnostics: "Save diagnostics…",
  saveDiagnosticsFailed: "Diagnostics could not be saved. Try again.",
});

import { defineMessages } from "@/i18n/messages";

/** Settings › Models › Add model modal and custom model cues. */
export const customModelsMessages = defineMessages("customModels", {
  // Quiet cues on My Models and Agent pickers.
  customCue: "Custom",
  addModelButton: "Add model",
  addModelTitle: "Add model",

  // Universal search / URL input.
  inputLabel: "Search models or paste a model link",
  inputPlaceholder: "Search models, or paste a Hugging Face / ModelScope link…",
  clearInput: "Clear search",

  // Search list headers and metadata.
  popularFromCommunity: "Popular from community",
  sortedForComputer: "Sorted for your computer",
  bestSizeAutomatic: "Best size picked automatically",
  bestVersionAutomatic: "Best version picked automatically",
  hostMemoryLabel: "{size} GB memory",
  bestMatchPill: "Best match",
  downloadsMeta: "{owner} · {count} downloads",
  idealBalanceMeta: "~{size} · Ideal balance of speed and quality",
  fitsComputerMeta: "~{size} · Fits this computer",
  fitsComputerSimple: "Fits this computer",
  verySmallMeta: "~{size} · Very small — your computer can run stronger models",
  verySmallMetaNoSize: "Very small — your computer can run stronger models",
  mayBeSlowMeta: "~{size} · Close to memory limit",
  needsMemoryMeta: "Needs ~{size} memory",
  tooLargeSectionLabel: "Too large for this computer ({count})",
  tooLargeSectionWithNames: "Too large for this computer ({count}) — {names}",
  showMore: "Show",
  hideMore: "Hide",
  noSearchResults:
    "No matching models found. Try another name or paste a link.",
  searchFailed: "Couldn't search community models right now. Try again.",

  // Probe & rescue loading / navigation.
  checkingModel: "Checking model compatibility…",
  lookingForRunnable: "Looking for a ready-to-run version…",
  backToSearch: "Back to results",

  // 4 bidirectional guardrail states.
  goodFitSubtitle: "Fits this computer · ~{size}",
  veryLightSubtitle: "~{size} · Very fast, basic quality",
  veryLightHint:
    "Your computer can easily run much stronger models (like {range}).",
  tightSubtitle: "~{size} · Close to memory limit",
  tightHint: "Uses most of your available memory. Replies may be slow.",
  blockedTooLargeButton: "Too large",
  blockedTooLargeHintWithRange:
    "Too large for this computer. Try a smaller {range} model instead.",
  blockedTooLargeHint:
    "Too large for this computer. Try a smaller model instead.",
  blockedDiskButton: "Not enough disk",
  blockedDiskHint: "Not enough free disk space. Needs ~{need}; {free} is free.",
  blockedDiskHintSimple:
    "Not enough free disk space on this computer for this model.",
  blockedUnsupportedButton: "Not supported",
  blockedUnsupportedHint: "Not supported by the current local engine.",

  // Raw non-GGUF official repo auto-rescue.
  rescueFoundHeading: "Ready-to-run version found",
  rescueSubtitle: "{repo} · ~{size} · {fit}",
  rescueNotFound:
    "This link doesn't contain a runnable local model format. Try searching by model name instead.",
  repoNotFound:
    "Couldn't find that model link. Check the URL or search by name instead.",

  // Actions & size disclosure.
  actionCheck: "Check",
  actionDownload: "Download",
  actionDownloadAnyway: "Download anyway",
  actionDownloading: "Starting…",
  recommendedVersion: "Recommended version",
  smallestVersion: "Smallest version",
  selectedVersion: "Selected: {label}",
  changeSize: "Change size",
  sizeOptionRecommended: "Recommended",
  sizeOptionTooLarge: "Too large",
  sizeOptionNotEnoughDisk: "Not enough disk",
  sizeOptionMayBeSlow: "May be slow",

  // On-demand access token for gated/private repos (hidden by default).
  gatedTitle: "Access token required",
  gatedBody:
    "This repository requires access on {hub}. Paste a read-only token to check and download it.",
  gatedInvalidToken:
    "That token was rejected by {hub}. Check your access and try again.",
  tokenLabel: "Access token",
  tokenPlaceholderHf: "hf_…",
  tokenPlaceholderMs: "ms_…",
  tokenContinue: "Continue",
  showToken: "Show token",
  hideToken: "Hide token",

  // Availability / upgrade notices.
  upgradeRequired:
    "Update Linger on this computer to add custom community models.",
  offlineNotice:
    "Reconnect this computer to search or download community models.",
  probeFailed: "Couldn't check this model right now. Try again.",
  downloadFailed: "Couldn't start this download. Try again.",
  hubHuggingFace: "Hugging Face",
  hubModelScope: "ModelScope",
});

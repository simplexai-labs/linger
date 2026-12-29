import { defineMessages } from "@/i18n/messages";

/** Settings › Models › Add model modal and custom model cues. */
export const customModelsMessages = defineMessages("customModels", {
  // Quiet cues on My Models and Agent pickers.
  customCue: "Custom",
  addModelButton: "Add model",
  addModelTitle: "Add model",
  addTabsLabel: "Add model source",
  tabDownload: "Download",
  tabFromComputer: "From this computer",
  doneAction: "Done",

  // Universal search / URL input.
  inputLabel: "Search models or paste a model link",
  inputPlaceholder: "Search or paste a Hugging Face or ModelScope link",
  clearInput: "Clear search",

  // Search list headers and metadata.
  popularFromCommunity: "Popular · sorted for this computer",
  resultsSortedForComputer: "Results · sorted for this computer",
  sortedForComputer: "Sorted for this computer",
  bestSizeAutomatic: "Best size picked automatically",
  bestVersionAutomatic: "Best version picked automatically",
  hostMemoryLabel: "{size} GB memory",
  bestMatchPill: "Best match",
  sizeLabel: "Size",
  ownerSizeMeta: "{owner} · {size}",
  ownerNeedsMemoryMeta: "{owner} · Needs ~{size} memory",
  downloadsMeta: "{owner} · {count} downloads",
  idealBalanceMeta: "~{size} · Fits this computer",
  fitsComputerMeta: "~{size} · Fits this computer",
  fitsComputerSimple: "Fits this computer",
  verySmallMeta: "~{size}",
  verySmallMetaNoSize: "Fits this computer",
  mayBeSlowMeta: "~{size} · May be slow",
  needsMemoryMeta: "Needs ~{size} memory",
  tooLargeSectionLabel: "Too large for this computer ({count})",
  tooLargeSectionWithNames: "Too large for this computer ({count})",
  showMore: "Show",
  hideMore: "Hide",
  noSearchResults: "No models found. Try another name or paste a link.",
  searchFailed: "Couldn't search right now. Check your connection.",

  // Probe & rescue loading / navigation.
  checkingModel: "Checking model compatibility…",
  lookingForRunnable: "Looking for a ready-to-run version…",
  backToSearch: "Back to results",

  // 4 bidirectional guardrail states.
  goodFitSubtitle: "Fits this computer",
  veryLightSubtitle: "Fits this computer",
  veryLightHint: "Fits this computer",
  tightSubtitle: "May be slow on this computer",
  tightHint: "May be slow on this computer.",
  blockedTooLargeButton: "Too large",
  blockedTooLargeHintWithRange:
    "Too large for this computer. Choose a smaller model.",
  blockedTooLargeHint: "Too large for this computer. Choose a smaller model.",
  blockedDiskButton: "Not enough disk",
  blockedDiskHint: "Not enough disk space. Needs ~{need}; {free} is free.",
  blockedDiskHintSimple: "Not enough disk space on this computer.",
  blockedUnsupportedButton: "Not supported",
  blockedUnsupportedHint: "This model isn't supported on this computer.",

  // Raw non-GGUF official repo auto-rescue.
  rescueFoundHeading: "Ready-to-run version found",
  rescueSubtitle: "{repo} · ~{size} · {fit}",
  rescueNotFound:
    "This link doesn't contain a runnable local model format. Try searching by model name instead.",
  repoNotFound:
    "Couldn't find that model link. Check the URL or search by name instead.",

  // Actions & size disclosure.
  actionCancel: "Cancel",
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

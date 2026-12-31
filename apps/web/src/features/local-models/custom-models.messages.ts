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
  popularFromCommunity: "Popular from community",
  resultsLabel: "Results",
  sizeLabel: "Size",
  downloadsMeta: "{owner} · {count} downloads",
  fitsComputerSimple: "Fits this computer",
  noSearchResults: "No models found. Try another name or paste a link.",
  searchFailed: "Couldn't search right now. Check your connection.",
  searchRateLimited:
    "Search is temporarily rate-limited. Wait a moment and try again, or paste a model link.",

  // Probe & rescue loading / navigation.
  checkingModel: "Checking model compatibility…",
  lookingForRunnable: "Looking for a ready-to-run version…",
  backToSearch: "Back to results",
  rescuedFromNote: "GGUF build for {original}",

  // Fit guardrail states.
  tightSubtitle: "May be slow on this computer",
  blockedTooLargeButton: "Too large",
  blockedTooLargeHint: "Too large for this computer. Choose a smaller model.",
  blockedDiskButton: "Not enough disk",
  blockedDiskHintSimple: "Not enough disk space on this computer.",
  blockedUnsupportedButton: "Not supported",
  blockedUnsupportedHint: "This model isn't supported on this computer.",

  // Raw non-GGUF official repo auto-rescue.
  rescueNotFound:
    "This link doesn't contain a runnable local model format. Try searching by model name instead.",
  repoNotFound:
    "Couldn't find that model link. Check the URL or search by name instead.",

  // Actions & size disclosure.
  actionCancel: "Cancel",
  actionDownload: "Download",
  actionDownloadAnyway: "Download anyway",
  actionDownloading: "Starting…",
  actionAdded: "Added",
  actionDownloadingInProgress: "Downloading",
  statusAlreadyAdded: "Already on this computer",
  statusDownloading: "Downloading on this computer",
  sizeOptionRecommended: "Recommended",
  sizeOptionTooLarge: "Too large",
  sizeOptionNotEnoughDisk: "Not enough disk",
  sizeOptionMayBeSlow: "May be slow",

  // On-demand access token for gated/private repos (hidden by default).
  gatedTitle: "Access token required",
  gatedBody:
    "This repository requires access on {hub}. Paste a read-only token to check and download it.",
  notFoundOrPrivateTitle: "Repository not found or private",
  notFoundOrPrivateBody:
    "Check the link or repository name. If this is a private repository on {hub}, enter a read-only access token.",
  useAccessToken: "Enter access token",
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

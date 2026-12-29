import { defineMessages } from "@/i18n/messages";

/** Local GGUF discovery, zero-copy import, scan roots, and relink copy. */
export const localImportMessages = defineMessages("localModelImport", {
  // Entry and empty states in My Models.
  importLocalButton: "Import local…",
  emptyMyModelsHint:
    "Import existing GGUF weights from Ollama, LM Studio, Hugging Face, or any local folder.",

  // Row status and details for imported external models.
  sourceLocalPrefix: "Local · {source}",
  sourceImportedFallback: "Imported",
  statusFileMissing: "File missing",
  actionRelink: "Relink…",
  relinkModelAria: "Relink {name}",
  externalFileLabel: "Local file",
  externalMmprojLabel: "Vision projector",
  copyPathLabel: "Copy path",
  copyPathOfAria: "Copy file path of {name}",
  copiedPathOfAria: "Copied file path of {name}",
  removeFromLinger: "Remove from Linger",
  removeImportedDescription:
    "Removes this model from Linger. The original file on disk will not be deleted.",

  // Import modal header and general chrome.
  modalTitle: "Import local model",
  modalDescription:
    "Connect existing GGUF weights on this computer without copying them.",
  rescan: "Rescan",
  scanning: "Scanning local model folders…",
  lookingForModels: "Looking for models…",
  lookingForModelsHint: "Linger, Ollama, LM Studio, and your saved folders",
  foundOnThisComputer: "Found on this computer",
  notListed: "Not listed?",
  chooseFileSimpleAction: "Choose file…",
  chooseFolderAction: "Choose folder…",
  actionAdd: "Add",
  actionAdding: "Adding",
  badgeAdded: "Added",
  filesStayNote:
    "Files stay where they are. Linger never copies or deletes them.",
  missingFilesOfTotal: "Missing {missing} of {total} files",
  zeroCopyFootnote:
    "Zero-copy import — original files stay in place and are never modified or deleted.",

  // Scanned sources and truncation/warnings.
  sourcesLabel: "Scanned sources",
  sourceCount: "{label} ({count})",
  truncatedWarning:
    "Scan stopped early after reaching the discovery limit. Add a narrower folder or enter a file path directly.",
  warningsHeading: "Scan notes",

  // Candidate list.
  discoveredHeading: "Found on this computer",
  noDiscoveredTitle: "No models found yet",
  noDiscoveredBody: "Choose a model file or folder below.",
  actionImport: "Import",
  actionImporting: "Importing…",
  badgeImported: "Imported",
  badgeMoe: "MoE",
  shardCount: { one: "{count} shard", other: "{count} shards" },
  missingShardsSummary: {
    one: "Missing {count} shard",
    other: "Missing {count} shards",
  },
  contextK: "{thousands}K ctx",
  fitComfortable: "Fits",
  fitTight: "Tight fit",
  fitExceeds: "Too large",
  fitUnknown: "Unknown fit",
  mmprojSelectLabel: "Vision projector (mmproj)",
  mmprojNoneOption: "None (text only)",
  mmprojRecommendedOption: "{name} (Recommended)",

  // Unimportable reasons.
  unimportableIncompleteShards: "Incomplete split shards",
  unimportableExtensionlessSplit: "Extensionless split GGUF is unsupported",
  unimportableLoraAdapter: "LoRA adapter cannot be imported as a base model",
  unimportableMmprojOnly: "Vision projector cannot be imported standalone",
  unimportableInvalidGguf: "Not a valid GGUF file",
  unimportableCloudPlaceholder: "Cloud placeholder — download locally first",
  unimportablePermissionDenied: "Permission denied while reading file",
  unimportableGeneric: "Cannot import this file",

  // Tier 2 manual pickers & saved custom roots.
  savedFoldersLabel: "Saved folders",
  savedFolderMissing: "Missing",
  removeFolderAria: "Remove saved folder {path}",
  addFolderAction: "Add folder…",
  chooseFileAction: "Choose .gguf file…",
  manualToggleLabel: "Enter path manually",
  manualFileTab: "GGUF file",
  manualFolderTab: "Folder to scan",
  manualFileLabel: "GGUF file path",
  manualFilePlaceholder: "/path/to/model.gguf",
  manualFileSubmit: "Import file",
  manualFolderLabel: "Folder path",
  manualFolderPlaceholder: "/path/to/models",
  manualFolderSubmit: "Add & scan",
  pickerFailed: "Couldn't open the native file picker. Enter the path instead.",

  // Relink dialog.
  relinkTitle: "Relink {name}",
  relinkDescription:
    "Point this model to its moved GGUF file. Agent assignments stay intact.",
  relinkCurrentPathLabel: "Previous path",
  relinkNewPathLabel: "New GGUF file path",
  relinkNewPathPlaceholder: "/path/to/moved-model.gguf",
  relinkMmprojLabel: "Vision projector path (optional)",
  relinkMmprojPlaceholder: "/path/to/mmproj.gguf",
  relinkClearMmproj: "Remove vision projector (mmproj)",
  relinkConfirm: "Relink model",
  relinkReasonNotFound: "File not found at the previous path.",
  relinkReasonDatalessCloud:
    "File is an unloaded cloud placeholder (iCloud / OneDrive). Download it locally first.",
  relinkReasonSizeChanged:
    "The file at the previous path changed size on disk. Relink it to update the fingerprint.",
  relinkReasonFingerprintChanged:
    "The file at the previous path changed on disk. Relink it to update the fingerprint.",
  relinkReasonNotGguf: "The file at the previous path is not a valid GGUF.",
  relinkReasonGeneric: "The external model file is currently unavailable.",

  // Structured error codes.
  errorPathInvalid: "That path is not valid. Enter a full file or folder path.",
  errorPathForbidden:
    "For safety, system directories and Linger's managed models directory cannot be imported.",
  errorPathNotFound: "No file or folder was found at that path.",
  errorDatalessCloud:
    "This file is stored in iCloud or OneDrive and has not been downloaded locally. Download it first before importing.",
  errorNotGguf: "This file is not a valid GGUF weight file.",
  errorShardsIncomplete:
    "Split GGUF model is missing one or more shard files in the same folder.",
  errorUnsupported:
    "This computer does not support local model import yet. Update Linger on that computer and try again.",
  errorModelUnknown: "That model is no longer registered on this computer.",
  errorInvalidState:
    "This model cannot be updated in its current state. Stop it first and try again.",
  errorJobRunning:
    "Another model operation is already running on this computer. Wait for it to finish and try again.",
  errorCancelled: "The operation was cancelled.",
  errorOffline: "This computer is offline. Reconnect it and try again.",
  errorForbidden: "Only the owner of this computer can import local models.",
  errorTimeout: "The computer took too long to respond. Try again.",
  errorServiceUnavailable:
    "Local model import is temporarily unavailable. Try again shortly.",
  errorFailed: "Couldn't complete the local model import. Try again.",
});

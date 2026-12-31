import { defineMessages } from "@/i18n/messages";

/** Local GGUF discovery, zero-copy import, scan roots, and relink copy. */
export const localImportMessages = defineMessages("localModelImport", {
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

  // From this computer panel inside Add model.
  rescan: "Rescan",
  lookingForModels: "Looking for models…",
  lookingForModelsHint:
    "Ollama, LM Studio, Hugging Face, ModelScope, and your saved folders",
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

  // Empty state.
  noDiscoveredTitle: "No models found yet",
  noDiscoveredBody: "Choose a model file or folder below.",
  noDiscoveredRemoteBody:
    "No models were detected in Ollama, LM Studio, Hugging Face, or ModelScope folders on this computer. Open Linger Desktop on that computer to browse other folders.",

  // Unimportable reasons.
  unimportableIncompleteShards: "Incomplete split shards",
  unimportableExtensionlessSplit: "Extensionless split GGUF is unsupported",
  unimportableLoraAdapter: "LoRA adapter cannot be imported as a base model",
  unimportableMmprojOnly: "Vision projector cannot be imported standalone",
  unimportableInvalidGguf: "Not a valid GGUF file",
  unimportableCloudPlaceholder: "Cloud placeholder — download locally first",
  unimportablePermissionDenied: "Permission denied while reading file",
  unimportableGeneric: "Cannot import this file",

  // Saved custom roots & pickers.
  removeFolderAria: "Remove saved folder {path}",
  folderMissingSuffix: "{path} (not found)",
  chooseFileAction: "Choose .gguf file…",
  pickerFailed:
    "Couldn't open the native file picker. Check desktop permissions and try again.",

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

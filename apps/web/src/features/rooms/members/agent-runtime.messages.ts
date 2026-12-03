import { defineMessages } from "@/i18n/messages";

/** An Agent's Runtime settings, and what moving it to another Computer does. */
export const agentRuntimeMessages = defineMessages("agentRuntime", {
  title: "Runtime settings",
  moveAgent: "Move Agent",
  saveRuntime: "Save Runtime",
  loadAndSwitch: "Load & switch",
  unloadAndSwitch: "Unload & switch",
  localModelLoadingNotice:
    "{name} is loading on {computer}. Saving reuses the in-flight load.",
  localModelStandbyNotice:
    "{name} is on standby. Saving starts loading it on {computer}.",
  localModelFailedNotice:
    "{name} couldn't load last time. Saving retries loading it on {computer}.",
  localModelFailedWithReason:
    "{name} couldn't load last time: {reason} Saving retries loading it on {computer}.",
  localModelOfflineNotice:
    "{computer} is offline. {name} will stay on standby until it reconnects.",
  localModelReadOnlyNotice:
    "{name} isn't loaded on {computer} yet. Only the person who connected {computer} can load or unload its models.",
  computer: "Computer",
  computerLabel: "Agent computer",
  chooseComputer: "Choose a computer",
  online: "Online",
  offline: "Offline",
  onlineUpgrade: "Online · Upgrade required",
  offlineUpgrade: "Offline · Upgrade required",
  runtime: "Runtime",
  runtimeLabel: "Agent runtime",
  chooseRuntime: "Choose a runtime",
  model: "Model",
  modelLabel: "Agent model",
  noModels: "No models available",
  unavailableOption: "{name} · Unavailable",
  reasoning: "Reasoning",
  reasoningLabel: "Agent reasoning effort",
  waitForAgent: "Wait for this Agent to finish before saving changes.",
  moveHint: "Local files stay on the old computer.",
  workspaceRebindHint:
    "The saved workspace is unavailable. Saving will use {workspace}.",
  noWritableWorkspace:
    "This computer has no writable workspace. Choose another computer.",
  noWritableWorkspaceLocked:
    "This computer has no writable workspace. Add a writable folder in <link>Settings › Computers</link>.",
  currentModelUnavailable:
    "The current model is unavailable. Choose another model.",
  noRuntimeModels: "No models are available for this runtime.",
  optionsUnavailable: "Runtime options are unavailable.",
  installAndSignIn:
    "Install and sign in to this runtime on the computer, then wait for it to become ready.",
  missingDefault:
    "{runtime} isn't ready on {computer}. Choose another Runtime.",
  missingDefaultAnywhere:
    "{runtime} isn't ready on any other computer. Choose another Runtime.",
  targetKeeps: "Keeps {summary}.",
  targetUses: "Uses {summary}.",
  targetUsesModelMissing: "Uses {summary}. {model} isn't available there.",
  targetUsesReasoningWas: "Uses {summary}. Reasoning was {effort}.",
});

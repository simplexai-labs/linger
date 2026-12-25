import { defineMessages } from "@/i18n/messages";

export const skydiveSettingsMessages = defineMessages("skydiveSettings", {
  title: "Skydive",
  desktopOnly:
    "Skydive desktop control is only available inside the Linger Desktop app.",
  bundleUnavailable:
    "Prebuilt Skydive runtime bundle is not installed in this build.",
  versionBadge: "v{version}",
  versionBadgeHotUpdated: "v{version} · hot-updated",
  enable: "Enable",
  disable: "Disable",
  launch: "Launch",
  stop: "Stop",
  refresh: "Refresh",
  statusReady: "Ready",
  runtimeStatusError: "Runtime status: {error}",

  launcherGroupLabel: "Skydive",
  launcherOpen: "Open Skydive",
  launcherHide: "Hide Skydive",
  launcherStop: "Stop Skydive",

  visionSectionTitle: "Vision Model Source",
  visionSectionDescription:
    "Reuses Linger's configured BYOK or downloaded local vision model.",
  modelConnected: "Connected",
  modelNotConfigured: "Not configured",
  modelSourceRowLabel: "Model Priority",
  modelSourceRowDescription: "Choose how Skydive selects its vision model.",
  sourceAutoByokFirst: "Auto (BYOK → Local)",
  sourceAutoLocalFirst: "Auto (Local → BYOK)",
  sourceByok: "Linger BYOK",
  sourceLocalDownloaded: "Local Downloaded",
  activeModelLabel: "Active Model",
  activeModelSourceByok: "BYOK",
  activeModelSourceLocal: "Local",
  noVisionModelConfigured:
    "No BYOK or local vision model is configured in Linger yet.",
  configureModels: "Configure Models",

  speechSectionTitle: "Local Speech",
  speechSectionDescription:
    "Uses Linger's local SenseVoice STT and Silero VAD with no external voice keys.",
  voiceInputLabel: "Voice Input",
  voiceOn: "Voice On",
  voiceOff: "Voice Off",
  sttStatusLabel: "SenseVoice STT: {status}",
  sttRunning: "Running",
  sttInstalledStopped: "Installed (stopped)",
  sttNotInstalled: "Not installed",
  vadStatusLabel: "Silero VAD: {status}",
  vadReady: "Ready",
  vadEnergyFallback: "Energy fallback",
  aec3Badge: "WebRTC AEC3",
  speechStartHint:
    "Start SenseVoice in Linger Models to enable live voice input. Text and shortcut triggers still work.",
  openModels: "Open Models",

  controlSectionTitle: "Control Mode & Shortcut",
  controlSectionDescription:
    "Drive executes clicks and typing; Guide draws visual overlays without touching input.",
  controlModeLabel: "Control Mode",
  controlModeDescription:
    "Switch between hands-free execution and visual-only guidance.",
  modeDrive: "Drive",
  modeGuide: "Guide",
  launcherShortcutLabel: "Launcher Shortcut",
  launcherShortcutDescription:
    "Global shortcut to summon or dismiss Skydive from any desktop window.",
  recordShortcut: "Record Shortcut",
  recordingShortcutPrompt: "Press keys… (Esc to cancel)",
  resetShortcut: "Reset",
  shortcutNeedsModifier: "Include Command, Ctrl, or Alt (or use F1–F12).",
  shortcutUnsupportedKey:
    "Unsupported key. Use A–Z, 0–9, Space, F1–F12, or standard punctuation.",
  shortcutConflictBadge: "Shortcut conflict",
  shortcutConflictHint:
    "Another app registered this shortcut on Windows. Record a different combination.",

  macPermissionsTitle: "System Permissions",
  macPermissionsDescription:
    "Screen Recording and Accessibility are required before Skydive can inspect or act on desktop windows. On macOS, relaunch Linger after enabling Screen Recording.",
  relaunchLinger: "Relaunch Linger",
  permScreenRecording: "Screen Recording",
  permAccessibility: "Accessibility",
  permMicrophone: "Microphone",
  permGranted: "Granted",
  permRequired: "Required",
  permNotDetermined: "Not determined",
  requestPermission: "Request",
  openSettings: "Open Settings",

  winRuntimeTitle: "Desktop Runtime",
  winRuntimeDescription:
    "Native Windows screen capture, desktop UI automation, and microphone readiness.",
  winScreenCaptureLabel: "Screen Capture (WGC)",
  winScreenCaptureDescription:
    "Built-in Windows Graphics Capture with WDA_EXCLUDEFROMCAPTURE self-hidden HUD; no screen-recording permission or restart needed.",
  winDesktopInputLabel: "Desktop Input (Win32 / UIA)",
  winDesktopInputDescription:
    "Supports standard desktop windows; Administrator / UAC-elevated windows and Windows Security pause input automatically and mask password fields.",
  winMicrophoneLabel: "Microphone (WASAPI 24kHz)",
  winMicrophoneDescription:
    "Low-latency 24kHz voice capture for SenseVoice dictation.",
  winMicCheckPrivacy: "Check privacy or device",
  winMicrophonePrivacy: "Microphone Privacy",
  winSoundSettings: "Sound Settings",
});

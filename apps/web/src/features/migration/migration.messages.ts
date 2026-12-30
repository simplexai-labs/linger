import { defineMessages } from "@/i18n/messages";
export const migrationMessages = defineMessages("migration", {
  title: "Migration & local mirror",
  included: "What moves",
  scope:
    "Agent definitions, model preferences, voice and search settings, and automation rules.",
  excluded: "What stays here",
  exclusions:
    "Chats, Wiki, memory, work items, attachments, run history, secrets, devices and sign-in sessions. Sign in again on the new computer.",
  export: "Export bundle",
  mirror: "Local mirror",
  oneWay: "One-way YAML + Markdown",
  note: "Refresh replaces the host copy. To import edits, update the manifest checksums, zip the files, then preview and confirm.",
  empty: "No local copy yet",
  refresh: "Refresh",
  last: "Last synced {time}",
  counts: "Agents {agents} · Automations {rules} · Format v{version}",
  location: "Under the TeamHub storage folder",
  import: "Import",
  zip: "Configuration bundle (.zip)",
  preview: "Preview import",
  importNote:
    "Choose a ZIP bundle to review changes. Imported automations stay paused until you connect and enable each one.",
  confirm: "Confirm import",
  review: "Import preview",
  done: "Import complete",
  summary:
    "New Agents {agents} · Locked automations {rules} · Unchanged {same}",
  pending:
    "Pending Agents {countPending}. Set up Another Me, then import the bundle again.",
  overwrite: "Settings to replace",
  conflicts: "Skipped conflicts",
  auth: "Sign in or reconnect",
  models: "Downloads needed",
  none: "None",
  cancel: "Close",
  error: "Could not complete this operation. Check the bundle and try again.",
  sensitive:
    "Remove credentials and local paths from names, descriptions and instructions.",
  owner: "Only the installation owner can migrate settings.",
  changed:
    "Check your Room, connection and schedule or preview the latest configuration again.",
  locked: "Paused automations",
  rebind:
    "Stop the old automation first. Choose a Room that includes the target Agent. For an app listener, grant access and choose the Another Me chat.",
  room: "Choose a Room",
  connection: "Choose a connection",
  enable: "Bind and enable",
  dismiss: "Discard draft",
  dismissNote:
    "This removes the paused draft. You can import it again from the bundle.",
  dismissListener:
    "Removing the last draft for this app allows automatic reminders to resume on connected accounts.",
  confirmDismiss: "Confirm discard",
  keep: "Keep draft",
  target: "Target Agent · {agent}",
  language: "Generation language",
  search: "Web search",
  voice: "Voice",
  login: "Account",
});

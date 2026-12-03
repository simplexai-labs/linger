import { defineMessages } from "@/i18n/messages";

/**
 * Status labels shared between the Local Models settings view and lightweight
 * Room readiness indicators without pulling the full Local Models catalog.
 */
export const localModelStatusMessages = defineMessages("localModels", {
  statusFailed: "Couldn't load",
  statusIdle: "Standby",
  statusLoaded: "Loaded",
  statusLoading: "Loading",
  statusProbingConcurrency: "Probing max concurrency",
});

import {
  actionErrorCopy,
  loadNoRoomRefusalCopy,
} from "@/features/local-models/local-models-copy";
import type { LocalModelsView } from "@/features/local-models/local-models-queries";
import {
  loadCheck,
  parseLocalModelRefusalDetails,
  type LoadCheck,
  type ModelEntry,
} from "@/features/local-models/local-models-rules";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import type { Translate } from "@/i18n/language";

export {
  findLocalModelByPiModel,
  indexLocalModelsByPiModel,
  isLocalLibraryPiModelId,
  localModelReadinessRank,
  sortPiModelOptions,
} from "./pi-local-model-index";

export type PiLocalModelActionState =
  | { kind: "none" }
  | { entry: ModelEntry; kind: "loading" }
  | {
      check: LoadCheck | null;
      entry: ModelEntry;
      kind: "readonly";
      reason: "offline" | "not_owner";
    }
  | { entry: ModelEntry; kind: "load" }
  | { check: LoadCheck; entry: ModelEntry; kind: "make_room" };

export interface ResolvePiLocalModelActionInput {
  computerOnline: boolean;
  entry: ModelEntry | undefined;
  view: LocalModelsView | undefined;
}

/**
 * Resolves how saving or creating an Agent on a Pi local model should behave
 * given the latest library snapshot, Computer connectivity, and ownership.
 */
export function resolvePiLocalModelActionState({
  computerOnline,
  entry,
  view,
}: ResolvePiLocalModelActionInput): PiLocalModelActionState {
  if (!entry || !view?.available || entry.status === "loaded") {
    return { kind: "none" };
  }
  if (
    entry.status !== "loading" &&
    entry.status !== "idle" &&
    entry.status !== "failed"
  ) {
    return { kind: "none" };
  }
  const check = loadCheck(view, entry.model);
  if (!computerOnline || view.computer.status === "offline") {
    return { check, entry, kind: "readonly", reason: "offline" };
  }
  if (entry.status === "loading") {
    return { entry, kind: "loading" };
  }
  if (!view.viewer_is_owner) {
    return { check, entry, kind: "readonly", reason: "not_owner" };
  }
  if (check) {
    return { check, entry, kind: "make_room" };
  }
  return { entry, kind: "load" };
}

/** Formats a refused local-model load or memory-recheck error for display. */
export function formatLocalModelActionError(
  error: unknown,
  t: Translate,
): string {
  if (error instanceof TeamHubError) {
    if (error.code === "LOCAL_MODEL_NO_ROOM") {
      return loadNoRoomRefusalCopy(
        parseLocalModelRefusalDetails(error.details),
        t,
      );
    }
    return actionErrorCopy(error.code, t);
  }
  if (error instanceof Error && error.message.trim()) {
    return error.message;
  }
  return actionErrorCopy(undefined, t);
}

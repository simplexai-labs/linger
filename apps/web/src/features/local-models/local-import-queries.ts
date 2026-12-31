import type { components } from "@linger/wire-contracts/teamhub-public/types";

import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import type { Translate } from "@/i18n/language";
import type { Message } from "@/i18n/messages";

import { localImportMessages as im } from "./local-import.messages";

type Schemas = components["schemas"];

export type LocalModelLocalImport = Schemas["LocalModelLocalImport"];
export type LocalModelLocalImportMissingReason =
  Schemas["LocalModelLocalImportMissingReason"];
export type LocalModelImportDiscoverRequest =
  Schemas["LocalModelImportDiscoverRequest"];
export type LocalModelImportDiscoverResponse =
  Schemas["LocalModelImportDiscoverResponse"];
export type LocalModelImportCandidate =
  LocalModelImportDiscoverResponse["candidates"][number];
export type LocalModelImportSourceSummary =
  LocalModelImportDiscoverResponse["sources"][number];
export type LocalModelImportRequest = Schemas["LocalModelImportRequest"];
export type LocalModelImportResponse = Schemas["LocalModelImportResponse"];
export type LocalModelRelinkRequest = Schemas["LocalModelRelinkRequest"];
export type LocalModelRelinkResponse = Schemas["LocalModelRelinkResponse"];
export type LocalModelScanRootsRequest = Schemas["LocalModelScanRootsRequest"];
export type LocalModelScanRootsResponse =
  Schemas["LocalModelScanRootsResponse"];
export type LocalModelScanRoot = LocalModelScanRootsResponse["roots"][number];
export type LocalModelImportErrorCode = Schemas["LocalModelImportErrorCode"];

const discoverPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/discover";
const importPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/import";
const relinkPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/relink";
const rootsPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/local-import/roots";

export function discoverLocalImportModels(
  client: TeamHubClient,
  tenantId: string,
  computerId: string,
  body: LocalModelImportDiscoverRequest,
  signal?: AbortSignal,
): Promise<LocalModelImportDiscoverResponse> {
  return teamHubData(
    client.api.POST(discoverPath, {
      body,
      params: { path: { computerId, tenantId } },
      signal,
    }),
  );
}

export function importLocalModel(
  client: TeamHubClient,
  tenantId: string,
  computerId: string,
  body: LocalModelImportRequest,
): Promise<LocalModelImportResponse> {
  return teamHubData(
    client.api.POST(importPath, {
      body,
      params: { path: { computerId, tenantId } },
    }),
  );
}

export function relinkLocalModel(
  client: TeamHubClient,
  tenantId: string,
  computerId: string,
  body: LocalModelRelinkRequest,
): Promise<LocalModelRelinkResponse> {
  return teamHubData(
    client.api.POST(relinkPath, {
      body,
      params: { path: { computerId, tenantId } },
    }),
  );
}

export function manageLocalScanRoots(
  client: TeamHubClient,
  tenantId: string,
  computerId: string,
  body: LocalModelScanRootsRequest,
  signal?: AbortSignal,
): Promise<LocalModelScanRootsResponse> {
  return teamHubData(
    client.api.POST(rootsPath, {
      body,
      params: { path: { computerId, tenantId } },
      signal,
    }),
  );
}

const errorCopyMap: Record<LocalModelImportErrorCode, Message<string>> = {
  CANCELLED: im.errorCancelled,
  DATALESS_CLOUD_FILE: im.errorDatalessCloud,
  INVALID_STATE: im.errorInvalidState,
  JOB_RUNNING: im.errorJobRunning,
  LOCAL_COMPUTER_OFFLINE: im.errorOffline,
  LOCAL_IMPORT_FAILED: im.errorFailed,
  LOCAL_IMPORT_TIMEOUT: im.errorTimeout,
  LOCAL_IMPORT_UNSUPPORTED: im.errorUnsupported,
  LOCAL_MODEL_ACTION_FORBIDDEN: im.errorForbidden,
  LOCAL_MODELS_SERVICE_UNAVAILABLE: im.errorServiceUnavailable,
  LOCAL_MODELS_UNAVAILABLE: im.errorServiceUnavailable,
  LOCAL_PATH_FORBIDDEN: im.errorPathForbidden,
  LOCAL_PATH_INVALID: im.errorPathInvalid,
  LOCAL_PATH_NOT_FOUND: im.errorPathNotFound,
  MODEL_UNKNOWN: im.errorModelUnknown,
  NOT_A_GGUF_FILE: im.errorNotGguf,
  SHARDS_INCOMPLETE: im.errorShardsIncomplete,
};

const AUXILIARY_GGUF_BASENAME =
  /^(?:dflash2?|dspark|lora|mtp|drafter|imatrix|ggml-vocab)(?:[-_.]|\.gguf$)/iu;
const HF_SNAPSHOT_AUXILIARY_DIR =
  /(?:^|[\\/])snapshots[\\/][^\\/]+[\\/](?:mtp|dflash2?|dspark|draft|drafter|drafts|eagle|medusa|imatrix|vocab|engram|ngram|lora|loras|adapter|adapters)[\\/]/iu;

export function localImportErrorCopy(
  code: string | undefined,
  t: Translate,
): string {
  if (code && Object.hasOwn(errorCopyMap, code)) {
    return t(errorCopyMap[code as LocalModelImportErrorCode]);
  }
  return t(im.errorFailed);
}

export function localImportPickerErrorCopy(
  code: string | undefined,
  t: Translate,
): string {
  return code === "INVALID_PATH" ? t(im.pickerInvalidPath) : t(im.pickerFailed);
}

/**
 * Defense-in-depth client filter for unambiguous non-standalone auxiliary GGUF
 * files returned by older localmodels Kits that do not filter them upstream.
 */
export function isAuxiliaryLocalImportPath(filePath: string): boolean {
  const base = basenameOfPath(filePath);
  if (!/\.gguf$/iu.test(base)) {
    return false;
  }
  return (
    HF_SNAPSHOT_AUXILIARY_DIR.test(filePath) ||
    AUXILIARY_GGUF_BASENAME.test(base)
  );
}

const missingReasonCopyMap: Record<
  LocalModelLocalImportMissingReason,
  Message<string>
> = {
  cloud_placeholder: im.relinkReasonDatalessCloud,
  fingerprint_changed: im.relinkReasonFingerprintChanged,
  invalid_gguf: im.relinkReasonNotGguf,
  not_found: im.relinkReasonNotFound,
  size_changed: im.relinkReasonSizeChanged,
};

export function missingReasonCopy(
  reason: LocalModelLocalImportMissingReason | undefined,
  t: Translate,
): string {
  if (reason && Object.hasOwn(missingReasonCopyMap, reason)) {
    return t(missingReasonCopyMap[reason]);
  }
  return t(im.relinkReasonGeneric);
}

export function basenameOfPath(filePath: string): string {
  const normalized = filePath.replace(/[\\/]+$/u, "");
  const index = Math.max(
    normalized.lastIndexOf("/"),
    normalized.lastIndexOf("\\"),
  );
  return index >= 0 ? normalized.slice(index + 1) : normalized;
}

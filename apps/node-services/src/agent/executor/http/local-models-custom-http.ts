import type { Context } from "hono";
import type {
  LocalModelCustomDownloadInput,
  LocalModelCustomProbeInput,
  LocalModelCustomSearchInput,
} from "@linger/wire-contracts/runner-gateway/types";
import { isRecord } from "@linger/service-kit";
import type { LocalComputerManagement } from "../../runner-gateway/local-computer-management.js";

export type LocalModelsHttpErrorFactory = (
  status: 400 | 403 | 404 | 405 | 409 | 410 | 422 | 501 | 502 | 503 | 504,
  errorCode: string,
  message: string,
) => Error;

export interface CustomLocalModelHttpDeps {
  localComputerManagement?: LocalComputerManagement;
  readJsonBody: (context: Context) => Promise<unknown>;
  pathId: (context: Context, name: string) => string;
  requireManagement: (
    management: LocalComputerManagement | undefined,
  ) => LocalComputerManagement;
  writeJson: (context: Context, status: 200 | 201, value: unknown) => Response;
  createHttpError: LocalModelsHttpErrorFactory;
  toLocalModelsRequestError: (error: unknown) => Error;
  isProtocolId: (value: unknown) => value is string;
  isTimestamp: (value: unknown) => value is string;
}

const CUSTOM_REPO_SEGMENT_RE = /^[A-Za-z0-9._-]+$/;

const isCustomHub = (value: unknown): value is "huggingface" | "modelscope" =>
  value === "huggingface" || value === "modelscope";

/** Shared ASCII control-character validator for local model HTTP inputs. */
export const hasAsciiControl = (value: string): boolean => {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) return true;
  }
  return false;
};

const hasWindowsDrivePrefix = (value: string): boolean =>
  value.length >= 2 &&
  value[1] === ":" &&
  ((value[0]! >= "A" && value[0]! <= "Z") ||
    (value[0]! >= "a" && value[0]! <= "z"));

const isValidCustomFilePath = (value: string): boolean => {
  if (
    value.length === 0 ||
    value.length > 512 ||
    value.includes("\\") ||
    hasAsciiControl(value) ||
    hasWindowsDrivePrefix(value)
  ) {
    return false;
  }
  const segments = value.split("/");
  return segments.every(
    (seg) =>
      seg.length > 0 &&
      seg !== "." &&
      seg !== ".." &&
      !hasWindowsDrivePrefix(seg),
  );
};

const isValidCustomRepoId = (value: string): boolean => {
  if (value.length === 0 || value.length > 256 || hasAsciiControl(value)) {
    return false;
  }
  const parts = value.split("/");
  if (parts.length !== 2) return false;
  return parts.every(
    (seg) =>
      seg.length > 0 &&
      seg !== "." &&
      seg !== ".." &&
      CUSTOM_REPO_SEGMENT_RE.test(seg),
  );
};

const isValidCustomRevision = (value: string): boolean => {
  if (
    value.length === 0 ||
    value.length > 128 ||
    hasAsciiControl(value) ||
    value.includes("\\") ||
    /\s/.test(value) ||
    value.includes("..")
  ) {
    return false;
  }
  return value
    .split("/")
    .every((seg) => seg.length > 0 && seg !== "." && seg !== "..");
};

// Never include the request body in validation errors; custom payloads may carry a hub token.
const parseCustomDownloadInput = (
  value: unknown,
  createHttpError: LocalModelsHttpErrorFactory,
): LocalModelCustomDownloadInput => {
  if (
    !isRecord(value) ||
    Object.keys(value).some(
      (key) =>
        ![
          "hub",
          "repo_id",
          "revision",
          "variant_id",
          "files",
          "mmproj",
          "force_memory",
          "replace",
          "token",
        ].includes(key),
    ) ||
    !isCustomHub(value.hub) ||
    typeof value.repo_id !== "string" ||
    !isValidCustomRepoId(value.repo_id.trim()) ||
    typeof value.variant_id !== "string" ||
    value.variant_id.trim().length === 0 ||
    value.variant_id.length > 128 ||
    hasAsciiControl(value.variant_id) ||
    (value.revision !== undefined &&
      (typeof value.revision !== "string" ||
        !isValidCustomRevision(value.revision.trim()))) ||
    (value.files !== undefined &&
      (!Array.isArray(value.files) ||
        value.files.length > 256 ||
        !value.files.every(
          (item) => typeof item === "string" && isValidCustomFilePath(item),
        ))) ||
    (value.mmproj !== undefined &&
      (typeof value.mmproj !== "string" ||
        !isValidCustomFilePath(value.mmproj.trim()))) ||
    (value.force_memory !== undefined &&
      typeof value.force_memory !== "boolean") ||
    (value.replace !== undefined && typeof value.replace !== "boolean") ||
    (value.token !== undefined &&
      (typeof value.token !== "string" || value.token.length > 4096))
  ) {
    throw createHttpError(
      400,
      "INVALID_LOCAL_MODEL_ACTION",
      "Custom model download input is invalid",
    );
  }
  return {
    hub: value.hub,
    repo_id: value.repo_id.trim(),
    variant_id: value.variant_id.trim(),
    ...(value.revision !== undefined
      ? { revision: value.revision.trim() }
      : {}),
    ...(value.files !== undefined ? { files: value.files as string[] } : {}),
    ...(value.mmproj !== undefined ? { mmproj: value.mmproj.trim() } : {}),
    ...(value.force_memory !== undefined
      ? { force_memory: value.force_memory }
      : {}),
    ...(value.replace !== undefined ? { replace: value.replace } : {}),
    ...(value.token !== undefined ? { token: value.token } : {}),
  };
};

// Never include the request body in validation errors; it may carry a hub token.
export const parseCustomSearchRequest = (
  value: unknown,
  createHttpError: LocalModelsHttpErrorFactory,
): LocalModelCustomSearchInput => {
  if (
    !isRecord(value) ||
    Object.keys(value).some(
      (key) => !["hub", "query", "format", "limit", "token"].includes(key),
    ) ||
    (value.hub !== undefined &&
      value.hub !== "all" &&
      value.hub !== "huggingface" &&
      value.hub !== "modelscope") ||
    (value.query !== undefined &&
      (typeof value.query !== "string" ||
        Array.from(value.query).length > 256)) ||
    (value.format !== undefined &&
      value.format !== "compatible" &&
      value.format !== "gguf" &&
      value.format !== "mlx" &&
      value.format !== "all") ||
    (value.limit !== undefined &&
      (!Number.isSafeInteger(value.limit) ||
        Number(value.limit) < 1 ||
        Number(value.limit) > 50)) ||
    (value.token !== undefined &&
      (typeof value.token !== "string" || value.token.length > 4096))
  ) {
    throw createHttpError(
      400,
      "INVALID_REPO_SPEC",
      "Custom model search request is invalid",
    );
  }
  return {
    ...(value.hub !== undefined ? { hub: value.hub } : {}),
    ...(value.query !== undefined ? { query: value.query } : {}),
    ...(value.format !== undefined ? { format: value.format } : {}),
    ...(value.limit !== undefined ? { limit: Number(value.limit) } : {}),
    ...(value.token !== undefined ? { token: value.token } : {}),
  };
};

// Never include the request body in validation errors; it may carry a hub token.
export const parseCustomProbeRequest = (
  value: unknown,
  createHttpError: LocalModelsHttpErrorFactory,
): LocalModelCustomProbeInput => {
  if (
    !isRecord(value) ||
    Object.keys(value).some(
      (key) =>
        !["target", "hub", "revision", "file_name", "token"].includes(key),
    ) ||
    typeof value.target !== "string" ||
    value.target.trim().length === 0 ||
    value.target.length > 2048 ||
    hasAsciiControl(value.target) ||
    (value.hub !== undefined &&
      value.hub !== "auto" &&
      value.hub !== "huggingface" &&
      value.hub !== "modelscope") ||
    (value.revision !== undefined &&
      (typeof value.revision !== "string" ||
        !isValidCustomRevision(value.revision.trim()))) ||
    (value.file_name !== undefined &&
      (typeof value.file_name !== "string" ||
        !isValidCustomFilePath(value.file_name.trim()))) ||
    (value.token !== undefined &&
      (typeof value.token !== "string" || value.token.length > 4096))
  ) {
    throw createHttpError(
      400,
      "INVALID_REPO_SPEC",
      "Custom model probe request is invalid",
    );
  }
  return {
    target: value.target.trim(),
    ...(value.hub !== undefined ? { hub: value.hub } : {}),
    ...(value.revision !== undefined
      ? { revision: value.revision.trim() }
      : {}),
    ...(value.file_name !== undefined
      ? { file_name: value.file_name.trim() }
      : {}),
    ...(value.token !== undefined ? { token: value.token } : {}),
  };
};

export const parseCustomDownloadCommand = (
  value: unknown,
  deps: Pick<
    CustomLocalModelHttpDeps,
    "createHttpError" | "isProtocolId" | "isTimestamp"
  >,
) => {
  if (
    !isRecord(value) ||
    Object.keys(value).some(
      (key) => !["request_id", "expires_at", "custom_download"].includes(key),
    ) ||
    !deps.isProtocolId(value.request_id) ||
    !deps.isTimestamp(value.expires_at)
  ) {
    throw deps.createHttpError(
      400,
      "INVALID_LOCAL_MODEL_ACTION",
      "Custom model download command is invalid",
    );
  }
  return {
    request_id: value.request_id,
    expires_at: value.expires_at,
    custom_download: parseCustomDownloadInput(
      value.custom_download,
      deps.createHttpError,
    ),
  };
};

export const createCustomLocalModelHttpHandlers = (
  deps: CustomLocalModelHttpDeps,
) => ({
  searchLocalComputerCustomModels: async (context: Context) => {
    const management = deps.requireManagement(deps.localComputerManagement);
    if (!management.searchCustomLocalModels) {
      throw deps.createHttpError(
        503,
        "LOCAL_MODELS_UNAVAILABLE",
        "Custom local models are unavailable",
      );
    }
    const input = parseCustomSearchRequest(
      await deps.readJsonBody(context),
      deps.createHttpError,
    );
    try {
      const result = await management.searchCustomLocalModels({
        tenantId: deps.pathId(context, "tenantId"),
        ownerActorId: deps.pathId(context, "ownerActorId"),
        computerId: deps.pathId(context, "computerId"),
        input,
        signal: context.req.raw.signal,
      });
      return deps.writeJson(context, 200, result);
    } catch (error) {
      throw deps.toLocalModelsRequestError(error);
    }
  },
  probeLocalComputerCustomModel: async (context: Context) => {
    const management = deps.requireManagement(deps.localComputerManagement);
    if (!management.probeCustomLocalModel) {
      throw deps.createHttpError(
        503,
        "LOCAL_MODELS_UNAVAILABLE",
        "Custom local models are unavailable",
      );
    }
    const input = parseCustomProbeRequest(
      await deps.readJsonBody(context),
      deps.createHttpError,
    );
    try {
      const result = await management.probeCustomLocalModel({
        tenantId: deps.pathId(context, "tenantId"),
        ownerActorId: deps.pathId(context, "ownerActorId"),
        computerId: deps.pathId(context, "computerId"),
        input,
        signal: context.req.raw.signal,
      });
      return deps.writeJson(context, 200, result);
    } catch (error) {
      throw deps.toLocalModelsRequestError(error);
    }
  },
  downloadLocalComputerCustomModel: async (context: Context) => {
    const management = deps.requireManagement(deps.localComputerManagement);
    if (!management.downloadCustomLocalModel) {
      throw deps.createHttpError(
        503,
        "LOCAL_MODELS_UNAVAILABLE",
        "Custom local models are unavailable",
      );
    }
    const body = parseCustomDownloadCommand(
      await deps.readJsonBody(context),
      deps,
    );
    try {
      const ack = await management.downloadCustomLocalModel({
        tenantId: deps.pathId(context, "tenantId"),
        ownerActorId: deps.pathId(context, "ownerActorId"),
        computerId: deps.pathId(context, "computerId"),
        customDownload: body.custom_download,
        expiresAt: body.expires_at,
        signal: context.req.raw.signal,
      });
      return deps.writeJson(context, 200, {
        request_id: body.request_id,
        outcome: ack.outcome,
        ...(ack.outcome === "accepted" && ack.modelId !== undefined
          ? { model_id: ack.modelId }
          : {}),
        ...(ack.outcome === "refused" ? { refusal: ack.refusal } : {}),
      });
    } catch (error) {
      throw deps.toLocalModelsRequestError(error);
    }
  },
});

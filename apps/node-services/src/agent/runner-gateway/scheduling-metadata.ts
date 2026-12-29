import {
  INTERACTIVE_PRIORITY,
  isBackgroundModelCall,
  type RunKind,
} from "../../model-tasks.js";
import type { SchedulingMetadata } from "@linger/wire-contracts/runner-gateway/types";

export type LocalQueueSchedulingTier = "interactive" | "background" | "system";

export type LocalQueueSchedulingRunKind =
  | "chat"
  | "routine"
  | "follow_up"
  | "task"
  | "compact"
  | "warmup";

/**
 * Optional WS3 host-wide local model queue scheduling metadata accepted by
 * RunnerGateway operation start, model invocation, and session compaction APIs.
 */
export interface RunnerSchedulingMetadata {
  readonly tier?: LocalQueueSchedulingTier;
  readonly priority?: number;
  readonly blockingParentCallId?: string;
  readonly roomId?: string;
  readonly runKind?: LocalQueueSchedulingRunKind;
  readonly sessionKey?: string;
}

const VALID_TIERS: ReadonlySet<string> = new Set([
  "interactive",
  "background",
  "system",
]);

const VALID_RUN_KINDS: ReadonlySet<string> = new Set([
  "chat",
  "routine",
  "follow_up",
  "task",
  "compact",
  "warmup",
]);

/** Extracts the Room ID from a meta-room executionContextKey `["meta", agentId, "room", roomId]`. */
export function parseRoomIdFromContextKey(
  executionContextKey: string | undefined,
): string | undefined {
  if (!executionContextKey) return undefined;
  try {
    const parsed: unknown = JSON.parse(executionContextKey);
    if (
      Array.isArray(parsed) &&
      parsed.length === 4 &&
      parsed[0] === "meta" &&
      parsed[2] === "room" &&
      typeof parsed[1] === "string" &&
      parsed[1].trim().length > 0 &&
      typeof parsed[3] === "string" &&
      parsed[3].trim().length > 0
    ) {
      return parsed[3].trim();
    }
  } catch {
    // Non-JSON or non-meta context keys simply omit room_id.
  }
  return undefined;
}

/** Maps a Node RunKind to the WS3 ModelServer X-Linger-Run-Kind vocabulary. */
export function mapRunKindToSchedulingRunKind(
  runKind: RunKind | undefined,
): LocalQueueSchedulingRunKind {
  switch (runKind) {
    case "routine":
    case "proactive":
      return "routine";
    case "follow_up":
      return "follow_up";
    case "task":
    case "document":
      return "task";
    case "chat":
    case "agent_message":
    case "task_callback":
    default:
      return "chat";
  }
}

function clampPriority(value: number | undefined): number | undefined {
  if (typeof value !== "number" || !Number.isFinite(value)) return undefined;
  return Math.max(0, Math.min(100, Math.trunc(value)));
}

const QUEUE_ID_PATTERN = /^[A-Za-z0-9._:/-]{1,128}$/;

function cleanQueueId(value: string | undefined): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  return QUEUE_ID_PATTERN.test(trimmed) ? trimmed : undefined;
}

function cleanBoundedId(
  value: string | undefined,
  maxLen: number,
  forbidDoubleUnderscore = false,
): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  if (!trimmed || trimmed.length > maxLen) return undefined;
  if (forbidDoubleUnderscore && trimmed.startsWith("__")) return undefined;
  // Reject CR/LF/control characters so headers remain strictly safe.
  if (!/^[\x20-\x7e]+$/.test(trimmed)) return undefined;
  return trimmed;
}

/**
 * Builds a schema-valid wire `SchedulingMetadata` object from explicit caller
 * overrides and computed defaults. Returns undefined if no fields are valid.
 */
export function buildWireSchedulingMetadata(
  explicit: RunnerSchedulingMetadata | undefined,
  defaults: RunnerSchedulingMetadata,
): SchedulingMetadata | undefined {
  const rawTier = explicit?.tier ?? defaults.tier;
  const tier = rawTier && VALID_TIERS.has(rawTier) ? rawTier : undefined;
  const priority = clampPriority(explicit?.priority ?? defaults.priority);
  const blockingParentCallId = cleanQueueId(
    explicit?.blockingParentCallId ?? defaults.blockingParentCallId,
  );
  const roomId = cleanBoundedId(explicit?.roomId ?? defaults.roomId, 128);
  const rawRunKind = explicit?.runKind ?? defaults.runKind;
  const runKind =
    rawRunKind && VALID_RUN_KINDS.has(rawRunKind) ? rawRunKind : undefined;
  const sessionKey = cleanBoundedId(
    explicit?.sessionKey ?? defaults.sessionKey,
    200,
    true,
  );

  const wire: SchedulingMetadata = {
    ...(tier !== undefined ? { tier } : {}),
    ...(priority !== undefined ? { priority } : {}),
    ...(blockingParentCallId !== undefined
      ? { blocking_parent_call_id: blockingParentCallId }
      : {}),
    ...(roomId !== undefined ? { room_id: roomId } : {}),
    ...(runKind !== undefined ? { run_kind: runKind } : {}),
    ...(sessionKey !== undefined ? { session_key: sessionKey } : {}),
  };
  return Object.keys(wire).length > 0 ? wire : undefined;
}

export function buildOperationSchedulingMetadata(options: {
  readonly explicit?: RunnerSchedulingMetadata;
  readonly priority: number;
  readonly runKind?: RunKind;
  readonly executionContextKey?: string;
}): SchedulingMetadata | undefined {
  return buildWireSchedulingMetadata(options.explicit, {
    tier:
      options.priority <= INTERACTIVE_PRIORITY ? "interactive" : "background",
    priority: options.priority,
    runKind: mapRunKindToSchedulingRunKind(options.runKind),
    roomId: parseRoomIdFromContextKey(options.executionContextKey),
    sessionKey: options.executionContextKey,
  });
}

export function buildModelInvokeSchedulingMetadata(options: {
  readonly explicit?: RunnerSchedulingMetadata;
  readonly kind: string;
  readonly priority: number;
  readonly warmup?: boolean;
  readonly sessionKey?: string;
}): SchedulingMetadata | undefined {
  const tier: LocalQueueSchedulingTier = options.warmup
    ? "background"
    : isBackgroundModelCall(options.kind)
      ? "background"
      : "interactive";
  // Never auto-populate blockingParentCallId from runOperationId: an active Run
  // Operation's previous ModelServer request has already completed by the time
  // a tool/permission review runs, and ModelServer rejects completed/unknown
  // parents with HTTP 409. Only forward blocking_parent_call_id when explicitly
  // supplied for a live blocking-capable WS3 queue parent.
  return buildWireSchedulingMetadata(options.explicit, {
    tier,
    priority: options.priority,
    ...(options.warmup ? { runKind: "warmup" } : {}),
    ...(options.sessionKey ? { sessionKey: options.sessionKey } : {}),
  });
}

export function buildSessionCompactSchedulingMetadata(options: {
  readonly explicit?: RunnerSchedulingMetadata;
  readonly priority: number;
  readonly executionContextKey: string;
}): SchedulingMetadata | undefined {
  return buildWireSchedulingMetadata(options.explicit, {
    tier: "background",
    priority: options.priority,
    runKind: "compact",
    roomId: parseRoomIdFromContextKey(options.executionContextKey),
    sessionKey: options.executionContextKey,
  });
}

import { sha256Hex } from "@linger/service-kit/node";
import type { AgentUserMemory } from "../../executor/types.js";
import { encodeExecutionContextRef } from "../../executor/context-ref.js";
import type { InstructionTier } from "../../prompt/instruction-tier.js";
import { serializePromptData } from "../../prompt/prompt-data.js";
import { defineFeature, type FeatureDeclaration } from "../contracts.js";

export const USER_MEMORY_FEATURE_ID = "user-memory";
export const USER_MEMORY_MINIMAL_INLINE_MAX_BYTES = 2048;
export const USER_MEMORY_MINIMAL_SLICE_MAX_BYTES = 1400;

/**
 * Latest memory.md per Agent, recorded from the identity read this feature
 * performs at activation and before each new ordinary Run, so delivering
 * memory.md adds no network round trip beyond that read.
 */
export interface UserMemoryTracker {
  record(agentId: string, memory: AgentUserMemory | undefined): void;
  latest(agentId: string): AgentUserMemory | undefined;
  setInstructionTier(contextKey: string, tier: InstructionTier): void;
  instructionTier(contextKey: string): InstructionTier | undefined;
}

export function createUserMemoryTracker(): UserMemoryTracker {
  const latest = new Map<string, AgentUserMemory>();
  const tiers = new Map<string, InstructionTier>();
  return {
    record(agentId, memory) {
      if (!memory) {
        latest.delete(agentId);
        return;
      }
      const known = latest.get(agentId);
      if (!known || memory.version >= known.version)
        latest.set(agentId, memory);
    },
    latest: (agentId) => latest.get(agentId),
    setInstructionTier: (contextKey, tier) => void tiers.set(contextKey, tier),
    instructionTier: (contextKey) => tiers.get(contextKey),
  };
}

/** Reads the represented Human's latest memory.md for one AnotherMe. */
export type UserMemoryResolver = (
  agentId: string,
  signal: AbortSignal,
) => Promise<AgentUserMemory | undefined>;

function truncateUtf8ToBytes(text: string, maxBytes: number): string {
  if (Buffer.byteLength(text, "utf8") <= maxBytes) return text;
  const lines = text.split("\n");
  const kept: string[] = [];
  let used = 0;
  for (const line of lines) {
    const piece = kept.length === 0 ? line : `\n${line}`;
    const bytes = Buffer.byteLength(piece, "utf8");
    if (used + bytes <= maxBytes) {
      kept.push(line);
      used += bytes;
      continue;
    }
    if (kept.length === 0) {
      let partial = "";
      for (const ch of line) {
        if (Buffer.byteLength(partial + ch, "utf8") > maxBytes) break;
        partial += ch;
      }
      return partial;
    }
    break;
  }
  return kept.join("\n");
}

function sliceUserMemoryForMinimal(markdown: string, maxBytes: number): string {
  const normalized = markdown.replace(/\r\n/g, "\n").trim();
  if (Buffer.byteLength(normalized, "utf8") <= maxBytes) return normalized;
  const styleHeading = /^## Communication & Working Style$/m;
  const match = styleHeading.exec(normalized);
  if (!match) {
    return truncateUtf8ToBytes(normalized, maxBytes);
  }
  const restAfterStart = normalized.slice(match.index);
  const nextSectionOffset = restAfterStart
    .slice(match[0].length)
    .search(/\n## /);
  const styleSection =
    nextSectionOffset === -1
      ? restAfterStart.trimEnd()
      : restAfterStart.slice(0, match[0].length + nextSectionOffset).trimEnd();
  const styleSlice = truncateUtf8ToBytes(styleSection, maxBytes);
  const styleBytes = Buffer.byteLength(styleSlice, "utf8");
  const remaining = maxBytes - styleBytes - 2;
  if (remaining <= 80 || match.index === 0) {
    return styleSlice;
  }
  const lead = truncateUtf8ToBytes(
    normalized.slice(0, match.index).trimEnd(),
    remaining,
  );
  return lead ? `${lead}\n\n${styleSlice}` : styleSlice;
}

function normalizedUserMemoryBody(
  memory: AgentUserMemory | undefined,
  tier: InstructionTier = "full",
): {
  readonly raw: string;
  readonly body: string;
  readonly totalBytes: number;
  readonly truncated: boolean;
} {
  const raw =
    memory && memory.markdown.trim().length > 0
      ? memory.markdown
      : "No memory yet.";
  const totalBytes = Buffer.byteLength(raw, "utf8");
  const truncated =
    tier === "minimal" && totalBytes > USER_MEMORY_MINIMAL_INLINE_MAX_BYTES;
  const body = truncated
    ? sliceUserMemoryForMinimal(raw, USER_MEMORY_MINIMAL_SLICE_MAX_BYTES)
    : raw;
  return { raw, body, totalBytes, truncated };
}

/**
 * Canonical SHA-256 watermark for rendered memory content at `tier`. Omits
 * `version` so a rollback republishing identical text skips redundant delivery.
 */
export function computeUserMemorySha256(
  memory: AgentUserMemory | undefined,
  tier: InstructionTier = "full",
): string {
  const { body } = normalizedUserMemoryBody(memory, tier);
  return sha256Hex(JSON.stringify([tier, body]));
}

export function renderUserMemory(
  memory: AgentUserMemory | undefined,
  tier?: InstructionTier,
): string {
  const { raw, body, totalBytes, truncated } = normalizedUserMemoryBody(
    memory,
    tier,
  );
  if (tier === "minimal") {
    const notice = truncated
      ? `Human's memory.md (truncated from ${totalBytes} bytes for compact context; read ./memory/me/memory.md on demand if ./memory/ is present). Follow "Communication & Working Style" unless current chat overrides; explicit user correction wins; never claim changes are saved.`
      : `Human's memory.md. Follow "Communication & Working Style" unless current chat overrides; explicit user correction wins; never claim changes are saved.`;
    const label = truncated ? "memory.md slice" : "memory.md";
    return `<user-memory version="${memory?.version ?? 0}">
${notice}
${label} (JSON-encoded text): ${serializePromptData(body)}
</user-memory>`;
  }
  return `<user-memory version="${memory?.version ?? 0}">
This is the Human's memory.md: what Memory has learned about them from their Profile and from the conversations it reviews each night. Follow its "Communication & Working Style" section as their standing preferences; the other sections are a long-term portrait to keep in mind, not instructions. An explicit request in the current conversation wins. Apply new requests in the current conversation, but do not claim they have been saved: Memory learns lasting changes from the day's conversations at night.
memory.md (JSON-encoded text): ${serializePromptData(raw)}
</user-memory>`;
}

export function renderUserMemoryUpdate(
  latest: AgentUserMemory,
  tier?: InstructionTier,
): string {
  const { raw, body, totalBytes, truncated } = normalizedUserMemoryBody(
    latest,
    tier,
  );
  if (tier === "minimal") {
    const notice = truncated
      ? `Human's memory.md updated (truncated from ${totalBytes} bytes; if ./memory/ is present, read ./memory/me/memory.md for the full file). Current conversation still wins.`
      : `Human's memory.md updated; replaces the earlier version. Current conversation still wins.`;
    const label = truncated ? "memory.md slice" : "memory.md";
    return `<user-memory-update version="${latest.version}">
${notice}
${label} (JSON-encoded text): ${serializePromptData(body)}
</user-memory-update>`;
  }
  return `<user-memory-update version="${latest.version}">
The Human's memory.md changed after nightly maintenance or an administrative rollback. This complete version replaces any earlier user memory in this conversation; the guidance given there still applies, and an explicit request in the current conversation still wins.
memory.md (JSON-encoded text): ${serializePromptData(raw)}
</user-memory-update>`;
}

/**
 * Refreshes AnotherMe memory.md at activation and before each new ordinary Run
 * without injecting it into developer instructions, keeping the Runtime prefix
 * stable across activations. Append-only delivery happens in user-memory-update.
 */
export function createUserMemoryFeature(deps: {
  readonly memories: UserMemoryTracker;
  readonly resolveUserMemory: UserMemoryResolver;
}): FeatureDeclaration {
  return defineFeature({
    id: USER_MEMORY_FEATURE_ID,
    match: { agentTypes: ["anotherme"] },
    activation: {
      ports: { prepareRuntime: {} },
      create: (view) => ({
        prepareRuntime: async (_activation, input) => {
          const refresh = async (signal: AbortSignal) =>
            deps.memories.record(
              view.agentId,
              await deps.resolveUserMemory(view.agentId, signal),
            );
          await refresh(input.signal);
          const contextKey = encodeExecutionContextRef(view.ref);
          deps.memories.setInstructionTier(
            contextKey,
            input.instructionTier ?? "full",
          );
          return {
            // The read only refreshes what user-memory-update delivers; a
            // new version never needs a new activation.
            checkNextRun: async (signal) => {
              await refresh(signal);
              return true;
            },
          };
        },
      }),
    },
  });
}

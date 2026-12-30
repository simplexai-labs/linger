// Hot prefix-preserving (Group C) local Pi compaction helpers: foreground KV
// prefix tracking, transcript eligibility checks, handoff instruction building,
// language-agnostic structural summary validation, and Group C execution
// (staged alongside extensions/pi-mcp.mjs).

import {
  formatReplayedSystemPrompt,
  isPlainRecord,
  positiveInt,
} from "./pi-ui-obs-meta.mjs";
import {
  MIN_LOCAL_COMPACTION_SUMMARY_CHARS,
  MIN_SUBSTANTIVE_SECTION_UTF8_BYTES,
  extractAssistantText,
  extractNormalizedMarkdownSections,
  formatCompactionFileOperations,
  modelIdentityKey,
} from "./pi-local-compaction.mjs";

export const LOCAL_COMPACTION_HOT_KV_TTL_MS = 180_000;
export const LOCAL_PREFIX_COMPACTION_PROMPT_OVERHEAD_TOKENS = 400;
export const LOCAL_PREFIX_COMPACTION_SAFETY_MARGIN_TOKENS = 512;

const PREFIX_COMPACTION_SECTIONS = [
  { heading: "Goal" },
  { heading: "Constraints & Preferences" },
  {
    heading: "Progress",
    subsections: ["Done", "In Progress", "Blocked"],
  },
  { heading: "Key Decisions" },
  { heading: "Next Steps" },
  { heading: "Critical Context" },
];

/**
 * Reports whether `branchEntries` contains a `context_edit` appended after the
 * most recent assistant message (which invalidates the live KV prefix).
 */
export function hasPostAssistantContextEdit(branchEntries) {
  if (!Array.isArray(branchEntries) || branchEntries.length === 0) {
    return false;
  }
  for (let i = branchEntries.length - 1; i >= 0; i -= 1) {
    const entry = branchEntries[i];
    if (entry?.type === "context_edit") {
      return true;
    }
    if (entry?.type === "message" && entry.message?.role === "assistant") {
      return false;
    }
  }
  return false;
}

/**
 * Reports whether the projected non-system conversation ends cleanly on an
 * assistant or toolResult turn that `openai-completions` will not drop or
 * follow with a synthetic `role: "user"` image wrapper before our compaction
 * user prompt.
 */
export function hasEligiblePrefixTail(liveMessages, model) {
  if (!Array.isArray(liveMessages) || liveMessages.length === 0) {
    return false;
  }
  const lastLiveMsg = liveMessages[liveMessages.length - 1];
  if (!isPlainRecord(lastLiveMsg)) {
    return false;
  }
  if (lastLiveMsg.role === "assistant") {
    if (
      lastLiveMsg.stopReason === "error" ||
      lastLiveMsg.stopReason === "aborted"
    ) {
      return false;
    }
    if (typeof lastLiveMsg.content === "string") {
      return lastLiveMsg.content.trim().length > 0;
    }
    if (!Array.isArray(lastLiveMsg.content)) {
      return false;
    }
    const keepThinkingAsText = model?.compat?.requiresThinkingAsText === true;
    return lastLiveMsg.content.some((block) => {
      if (!isPlainRecord(block)) {
        return false;
      }
      if (block.type === "toolCall") {
        return true;
      }
      if (block.type === "text" && typeof block.text === "string") {
        return block.text.trim().length > 0;
      }
      if (
        keepThinkingAsText &&
        block.type === "thinking" &&
        typeof block.thinking === "string"
      ) {
        return block.thinking.trim().length > 0;
      }
      return false;
    });
  }
  if (lastLiveMsg.role === "toolResult") {
    const supportsImages =
      Array.isArray(model?.input) && model.input.includes("image");
    if (!supportsImages) {
      return true;
    }
    for (let i = liveMessages.length - 1; i >= 0; i -= 1) {
      const msg = liveMessages[i];
      if (msg?.role !== "toolResult") {
        break;
      }
      if (
        Array.isArray(msg.content) &&
        msg.content.some((block) => block?.type === "image")
      ) {
        return false;
      }
    }
    return true;
  }
  return false;
}

/**
 * Builds the in-context prefix-preserving compaction prompt appended as a final
 * user message when the local model's KV cache is hot.
 */
export function buildPrefixCompactionInstruction(customInstructions) {
  const custom =
    typeof customInstructions === "string" ? customInstructions.trim() : "";
  const sectionLines = PREFIX_COMPACTION_SECTIONS.flatMap((section) => [
    `## ${section.heading}`,
    ...(Array.isArray(section.subsections)
      ? section.subsections.map((sub) => `### ${sub}`)
      : []),
  ]);
  const lines = [
    "[SYSTEM COMPACTION — DO NOT CALL TOOLS]",
    "Pause all work immediately. Do NOT call any tools, do NOT send messages, and do NOT reply to the user.",
    "Write a concise (~500-800 token) plain-text Markdown handoff summary of this conversation so another assistant can continue seamlessly using these exact sections:",
    "",
    ...sectionLines,
    "",
    'Include concise content under every section (write "None" if a section does not apply).',
  ];
  if (custom) {
    lines.push("", `Additional focus:\n${custom}`);
  }
  lines.push(
    "",
    "Preserve exact dates, times, names, confirmation codes, constraints, file paths, and IDs. Output plain Markdown text only. No tool calls.",
  );
  return lines.join("\n");
}

/**
 * Validates that a Group C prefix-compaction summary meets the minimum length
 * and contains at least four nonempty headed Markdown sections with distinct
 * normalized content (language-agnostic structural check).
 */
export function isValidPrefixCompactionSummary(summaryText) {
  if (typeof summaryText !== "string") {
    return false;
  }
  if (
    Buffer.byteLength(summaryText.trim(), "utf8") <
    MIN_LOCAL_COMPACTION_SUMMARY_CHARS
  ) {
    return false;
  }
  const { headedBodies } = extractNormalizedMarkdownSections(summaryText);
  return (
    headedBodies.length >= 4 &&
    new Set(headedBodies).size > 1 &&
    headedBodies.some(
      (body) =>
        Buffer.byteLength(body, "utf8") >= MIN_SUBSTANTIVE_SECTION_UTF8_BYTES,
    )
  );
}

function resolveActiveToolDefinitions(pi) {
  if (
    typeof pi?.getActiveTools !== "function" ||
    typeof pi?.getAllTools !== "function"
  ) {
    return undefined;
  }
  const activeNames = pi.getActiveTools();
  const allTools = pi.getAllTools();
  if (!Array.isArray(activeNames) || !Array.isArray(allTools)) {
    return undefined;
  }
  const byName = new Map();
  for (const tool of allTools) {
    const def = isPlainRecord(tool?.definition) ? tool.definition : tool;
    if (isPlainRecord(def) && typeof def.name === "string" && def.name) {
      byName.set(def.name, def);
    }
  }
  const resolved = [];
  for (const name of activeNames) {
    const def = byName.get(name);
    if (def) {
      resolved.push(def);
    }
  }
  return resolved.length > 0 ? resolved : undefined;
}

/**
 * Tracks the most recent foreground turn's tools, system prompt, thinking
 * level, model key, and completion timestamp so hot threshold compactions can
 * reuse the live KV prefix. Does not reset on `agent_end` or `agent_settled`
 * because automatic compaction runs right after turn completion while the KV
 * cache is warm.
 */
export function createLocalCompactionPrefixTracker(
  pi,
  guard,
  { nowFn = Date.now, onReset } = {},
) {
  let tools;
  let systemPrompt;
  let thinkingLevel;
  let modelKey = "";
  let completedAt = 0;

  const reset = () => {
    tools = undefined;
    systemPrompt = undefined;
    thinkingLevel = undefined;
    modelKey = "";
    completedAt = 0;
    onReset?.();
  };

  guard.onForegroundRequest((event, ctx) => {
    tools = Array.isArray(event?.payload?.tools)
      ? event.payload.tools
      : undefined;
    const prompt =
      typeof ctx?.getSystemPrompt === "function"
        ? ctx.getSystemPrompt()
        : undefined;
    systemPrompt = typeof prompt === "string" && prompt ? prompt : undefined;
    thinkingLevel =
      typeof ctx?.thinkingLevel === "string" && ctx.thinkingLevel.trim()
        ? ctx.thinkingLevel.trim()
        : undefined;
    modelKey = modelIdentityKey(ctx?.model);
  });

  pi.on("message_end", (event, ctx) => {
    if (
      !guard.state.inCompaction &&
      event?.message?.role === "assistant" &&
      (event.message.stopReason === "stop" ||
        event.message.stopReason === "toolUse")
    ) {
      completedAt = nowFn();
      if (!modelKey) {
        modelKey = modelIdentityKey(ctx?.model);
      }
    }
    return undefined;
  });

  pi.on("session_compact", () => {
    reset();
    return undefined;
  });

  pi.on("session_tree", () => {
    reset();
    return undefined;
  });

  pi.on("model_select", () => {
    reset();
    return undefined;
  });

  return {
    reset,
    snapshot: () => ({
      tools,
      systemPrompt,
      thinkingLevel,
      modelKey,
      completedAt,
    }),
  };
}

/**
 * Attempts hot prefix-preserving in-context compaction for a managed local
 * model when the foreground KV prefix is warm, intact, and has enough headroom.
 */
export async function tryLocalPrefixCompaction(
  {
    pi,
    event,
    ctx,
    effectivePreparation,
    contextWindow,
    customInstructions,
    localMaxTokens,
    prefixSnapshot,
    makeWrappedStreamFn,
    getLastResponse,
    nowFn = Date.now,
  },
  {
    buildSessionProjection,
    convertToLlm,
    estimateUtf8Tokens,
    serializeConversation,
  },
) {
  if (event.signal?.aborted) {
    return { status: "aborted" };
  }
  const currentModelKey = modelIdentityKey(ctx.model);
  const isHotThreshold =
    event.reason === "threshold" &&
    prefixSnapshot.completedAt > 0 &&
    nowFn() - prefixSnapshot.completedAt <= LOCAL_COMPACTION_HOT_KV_TTL_MS &&
    prefixSnapshot.modelKey !== "" &&
    prefixSnapshot.modelKey === currentModelKey &&
    Array.isArray(event.branchEntries) &&
    event.branchEntries.length > 0 &&
    !hasPostAssistantContextEdit(event.branchEntries);

  if (!isHotThreshold) {
    return { status: "skipped" };
  }

  let projectedLlmMessages;
  try {
    projectedLlmMessages = convertToLlm(
      buildSessionProjection(event.branchEntries).messages,
    );
  } catch {
    return { status: "skipped" };
  }

  const ctxSystemPrompt =
    typeof ctx.getSystemPrompt === "function" ? ctx.getSystemPrompt() : "";
  const systemPrompt =
    (typeof ctxSystemPrompt === "string" && ctxSystemPrompt) ||
    prefixSnapshot.systemPrompt ||
    formatReplayedSystemPrompt(projectedLlmMessages);
  // Strip projected role:"system" messages so normalizeContext does not
  // prepend a second system message and break KV prefix reuse.
  const liveMessages = Array.isArray(projectedLlmMessages)
    ? projectedLlmMessages.filter((msg) => msg?.role !== "system")
    : [];
  if (!systemPrompt || !hasEligiblePrefixTail(liveMessages, ctx.model)) {
    return { status: "skipped" };
  }

  const estimatedLiveTokens =
    positiveInt(effectivePreparation.tokensBefore) ??
    estimateUtf8Tokens(systemPrompt) +
      estimateUtf8Tokens(serializeConversation(liveMessages));
  const availableOutputHeadroom =
    contextWindow -
    estimatedLiveTokens -
    LOCAL_PREFIX_COMPACTION_PROMPT_OVERHEAD_TOKENS -
    LOCAL_PREFIX_COMPACTION_SAFETY_MARGIN_TOKENS;
  if (availableOutputHeadroom < localMaxTokens) {
    return { status: "skipped" };
  }

  const activeTools = resolveActiveToolDefinitions(pi);
  const groupCContext = {
    systemPrompt,
    messages: [
      ...liveMessages,
      {
        role: "user",
        content: [
          {
            type: "text",
            text: buildPrefixCompactionInstruction(customInstructions),
          },
        ],
        timestamp: nowFn(),
      },
    ],
    ...(activeTools ? { tools: activeTools } : {}),
  };
  // Preserve the foreground turn's thinking level so models that inject effort
  // or thinking mode headers at Turn 0 retain their warm KV prefix.
  const prefixThinkingLevel =
    prefixSnapshot.thinkingLevel ??
    (typeof ctx.thinkingLevel === "string" && ctx.thinkingLevel.trim()
      ? ctx.thinkingLevel.trim()
      : undefined);
  const groupCOptions = {
    signal: event.signal,
    maxTokens: localMaxTokens,
    cacheRetention: "none",
    ...(ctx.model.reasoning &&
    prefixThinkingLevel &&
    prefixThinkingLevel !== "off"
      ? { reasoning: prefixThinkingLevel }
      : {}),
  };
  const groupCStreamFn = makeWrappedStreamFn({
    maxTokens: localMaxTokens,
    preserveTools: prefixSnapshot.tools,
    restoreExactMaxTokens: true,
  });

  try {
    const stream = await groupCStreamFn(
      ctx.model,
      groupCContext,
      groupCOptions,
    );
    const response = await stream.result();
    if (event.signal?.aborted || response?.stopReason === "aborted") {
      return { status: "aborted" };
    }
    if (
      response?.stopReason === "stop" &&
      Array.isArray(response.content) &&
      !response.content.some((block) => block?.type === "toolCall")
    ) {
      const summaryText = extractAssistantText(response);
      if (
        isValidPrefixCompactionSummary(summaryText) &&
        effectivePreparation.firstKeptEntryId
      ) {
        const { readFiles, modifiedFiles, suffix } =
          formatCompactionFileOperations(effectivePreparation.fileOps);
        return {
          status: "compacted",
          compaction: {
            summary: `${summaryText}${suffix}`,
            firstKeptEntryId: effectivePreparation.firstKeptEntryId,
            tokensBefore: effectivePreparation.tokensBefore,
            usage: response.usage,
            details: {
              readFiles,
              modifiedFiles,
            },
          },
        };
      }
    }
  } catch {
    if (
      event.signal?.aborted ||
      getLastResponse?.()?.stopReason === "aborted"
    ) {
      return { status: "aborted" };
    }
  }
  return { status: "skipped" };
}

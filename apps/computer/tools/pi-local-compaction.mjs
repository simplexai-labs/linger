// Local Pi compaction helpers: managed local-model detection, split-turn
// consolidation, Group C payload overrides, Group B preparation selection, and
// language-agnostic Markdown/text/file-op helpers (staged alongside
// extensions/pi-mcp.mjs).

import {
  isLocalManagedModel,
  isPlainRecord,
  positiveInt,
  serializeCompactionFileOps,
} from "./pi-ui-obs-meta.mjs";

export const LOCAL_COMPACTION_MAX_TOKENS = 2048;
export const MIN_LOCAL_COMPACTION_SUMMARY_CHARS = 40;
export const MIN_SUBSTANTIVE_SECTION_UTF8_BYTES = 8;

const ENCLOSING_TEXT_FENCE_LANGS = new Set([
  "",
  "md",
  "markdown",
  "text",
  "txt",
  "plaintext",
]);

const EXISTING_MAX_TOKENS_FIELDS = [
  "max_output_tokens",
  "max_completion_tokens",
  "max_tokens",
];

const LOCAL_THINKING_LEVEL_ORDER = [
  "minimal",
  "low",
  "medium",
  "high",
  "xhigh",
  "max",
];

/**
 * Reports whether `model` uses the managed local Pi compaction path. Cloud,
 * `localmodels-byok`, and self-hosted `localmodels-byok-*` endpoints remain on
 * the standard path.
 */
export function isLocalCompactionModel(model) {
  return isLocalManagedModel(model);
}

/**
 * Collapses a 2-pass split-turn compaction preparation into a single
 * summarization pass without mutating the caller's preparation object. Leaves
 * single-turn splits (`messagesToSummarize.length === 0`) untouched because Pi
 * already executes them as a single turn-prefix pass.
 */
export function consolidateLocalCompactionPreparation(preparation) {
  if (
    !isPlainRecord(preparation) ||
    !preparation.isSplitTurn ||
    !Array.isArray(preparation.messagesToSummarize) ||
    preparation.messagesToSummarize.length === 0 ||
    !Array.isArray(preparation.turnPrefixMessages) ||
    preparation.turnPrefixMessages.length === 0
  ) {
    return preparation;
  }
  return {
    ...preparation,
    messagesToSummarize: [
      ...preparation.messagesToSummarize,
      ...preparation.turnPrefixMessages,
    ],
    turnPrefixMessages: [],
    isSplitTurn: false,
  };
}

/**
 * Resolves the thinking level for local compaction: disables thinking unless
 * the model profile explicitly forbids `"off"` (`thinkingLevelMap.off === null`),
 * in which case it steps down to the lowest enabled non-null level.
 */
export function resolveLocalCompactionThinkingLevel(model) {
  if (model?.thinkingLevelMap?.off === null) {
    for (const level of LOCAL_THINKING_LEVEL_ORDER) {
      const mapped = model.thinkingLevelMap[level];
      if (typeof mapped === "string" && mapped.trim() !== "") {
        return level;
      }
    }
    return "low";
  }
  return "off";
}

/**
 * Resolves the bounded output-token ceiling for Group C prefix compaction
 * requests.
 */
export function resolveLocalCompactionMaxTokens(model) {
  const modelMax = positiveInt(model?.maxTokens);
  return modelMax !== undefined
    ? Math.min(LOCAL_COMPACTION_MAX_TOKENS, modelMax)
    : LOCAL_COMPACTION_MAX_TOKENS;
}

/**
 * Applies Group C local compaction request overrides (capping or restoring
 * exact output tokens and optionally preserving an exact OpenAI `tools[]`
 * array for KV prefix reuse) without mutating `payload`.
 */
export function applyLocalCompactionPayloadOverrides(
  payload,
  model,
  { maxTokens, preserveTools, restoreExactMaxTokens = false } = {},
) {
  if (!isPlainRecord(payload)) {
    return payload;
  }
  let clone;
  const ensureClone = () => {
    if (!clone) {
      clone = { ...payload };
    }
    return clone;
  };

  const effectiveMaxTokens = positiveInt(maxTokens);
  if (effectiveMaxTokens !== undefined) {
    const existingField = EXISTING_MAX_TOKENS_FIELDS.find((field) =>
      Object.hasOwn(payload, field),
    );
    if (existingField) {
      const next = restoreExactMaxTokens
        ? effectiveMaxTokens
        : Math.min(
            positiveInt(payload[existingField]) ?? effectiveMaxTokens,
            effectiveMaxTokens,
          );
      if (payload[existingField] !== next) {
        ensureClone()[existingField] = next;
      }
    } else if (model?.api === "openai-responses") {
      ensureClone().max_output_tokens = effectiveMaxTokens;
    } else if (model?.compat?.maxTokensField === "max_completion_tokens") {
      ensureClone().max_completion_tokens = effectiveMaxTokens;
    } else {
      ensureClone().max_tokens = effectiveMaxTokens;
    }
  }

  if (Array.isArray(preserveTools) && preserveTools.length > 0) {
    ensureClone().tools = preserveTools;
  }

  return clone ?? payload;
}

function matchFenceOpen(line) {
  const openMatch = line.match(/^(`{3,}|~{3,})(.*)$/);
  if (!openMatch) {
    return null;
  }
  const fenceChar = openMatch[1][0];
  const infoString = openMatch[2];
  // CommonMark backtick fences cannot contain backticks in the info string
  // (which avoids mistaking inline triple-backtick code spans for fences).
  if (fenceChar !== "~" && infoString.includes("`")) {
    return null;
  }
  return {
    fenceChar,
    fenceLen: openMatch[1].length,
    infoString: infoString.trim(),
  };
}

function isFenceClose(line, fenceChar, fenceLen) {
  const closeMatch = line.match(/^(`{3,}|~{3,})\s*$/);
  return Boolean(
    closeMatch &&
    closeMatch[1][0] === fenceChar &&
    closeMatch[1].length >= fenceLen,
  );
}

function unwrapSingleEnclosingMarkdownFence(trimmed) {
  const lines = trimmed.split(/\r?\n/u);
  if (lines.length < 2) {
    return trimmed;
  }
  const open = matchFenceOpen(lines[0].trim());
  if (!open) {
    return trimmed;
  }
  const lang = open.infoString.split(/\s+/u)[0]?.toLowerCase() ?? "";
  if (!ENCLOSING_TEXT_FENCE_LANGS.has(lang)) {
    return trimmed;
  }
  if (
    !isFenceClose(lines[lines.length - 1].trim(), open.fenceChar, open.fenceLen)
  ) {
    return trimmed;
  }
  for (let i = 1; i < lines.length - 1; i += 1) {
    if (isFenceClose(lines[i].trim(), open.fenceChar, open.fenceLen)) {
      return trimmed;
    }
  }
  return lines.slice(1, -1).join("\n");
}

function normalizeSectionBucket(lines) {
  return lines
    .map((line) =>
      line
        .replace(/^(?:>\s*)+/u, "")
        .replace(/^(?:[-*+]|\d+\.)(?:\s+|$)/u, "")
        .replace(/\[[ xX]\]/gu, ""),
    )
    .join(" ")
    .replace(/[^\p{L}\p{N}]+/gu, " ")
    .trim()
    .toLowerCase();
}

/**
 * Splits Markdown text into language-agnostic normalized section bodies while
 * tracking CommonMark code fences so `#` comments inside code blocks never
 * create headings.
 */
export function extractNormalizedMarkdownSections(text) {
  if (typeof text !== "string") {
    return { headedBodies: [], allBodies: [] };
  }
  const trimmed = text.trim();
  if (trimmed.length === 0) {
    return { headedBodies: [], allBodies: [] };
  }

  const body = unwrapSingleEnclosingMarkdownFence(trimmed);
  const leadLines = [];
  const headedBuckets = [];
  let currentLines = leadLines;
  let fenceChar = "";
  let fenceLen = 0;

  for (const rawLine of body.split(/\r?\n/u)) {
    const line = rawLine.trim();
    if (fenceChar) {
      if (isFenceClose(line, fenceChar, fenceLen)) {
        fenceChar = "";
        fenceLen = 0;
      } else if (line.length > 0) {
        currentLines.push(line);
      }
      continue;
    }
    const openedFence = matchFenceOpen(line);
    if (openedFence) {
      fenceChar = openedFence.fenceChar;
      fenceLen = openedFence.fenceLen;
      continue;
    }
    if (line.length === 0 || /^(?:[-*_]\s*){3,}$/.test(line)) {
      continue;
    }
    if (/^#{1,6}(?:\s|$)/.test(line)) {
      currentLines = [];
      headedBuckets.push(currentLines);
      continue;
    }
    currentLines.push(line);
  }

  const headedBodies = headedBuckets
    .map(normalizeSectionBucket)
    .filter(Boolean);
  const leadBody = normalizeSectionBucket(leadLines);
  const allBodies = leadBody ? [leadBody, ...headedBodies] : headedBodies;
  return { headedBodies, allBodies };
}

/**
 * Extracts and trims plain text blocks from an assistant model response.
 */
export function extractAssistantText(response) {
  const content = response?.content;
  if (typeof content === "string") {
    return content.trim();
  }
  if (!Array.isArray(content)) {
    return "";
  }
  const parts = [];
  for (const block of content) {
    if (block?.type === "text" && typeof block.text === "string") {
      parts.push(block.text);
    }
  }
  return parts.join("").trim();
}

/**
 * Reports whether compaction summary text contains substantive non-heading
 * content in any language rather than an empty shell, single-token placeholder
 * stub, or repeated identical placeholder template.
 */
export function hasSubstantiveCompactionText(text) {
  const { allBodies } = extractNormalizedMarkdownSections(text);
  if (allBodies.length === 0) {
    return false;
  }
  if (allBodies.length >= 2 && new Set(allBodies).size === 1) {
    return false;
  }
  return allBodies.some(
    (body) =>
      Buffer.byteLength(body, "utf8") >= MIN_SUBSTANTIVE_SECTION_UTF8_BYTES,
  );
}

/**
 * Formats read-only and modified file lists into the XML blocks appended to
 * Pi compaction summaries.
 */
export function formatCompactionFileOperations(fileOps) {
  const { readFiles, modifiedFiles } = serializeCompactionFileOps(fileOps);
  const sections = [];
  if (readFiles.length > 0) {
    sections.push(`<read-files>\n${readFiles.join("\n")}\n</read-files>`);
  }
  if (modifiedFiles.length > 0) {
    sections.push(
      `<modified-files>\n${modifiedFiles.join("\n")}\n</modified-files>`,
    );
  }
  const suffix = sections.length === 0 ? "" : `\n\n${sections.join("\n\n")}`;
  return { readFiles, modifiedFiles, suffix };
}

/**
 * Builds a canonical `provider/id` identity string for a model object.
 */
export function modelIdentityKey(model) {
  if (!isPlainRecord(model)) {
    return "";
  }
  const provider =
    typeof model.provider === "string" ? model.provider.trim() : "";
  const id = typeof model.id === "string" ? model.id.trim() : "";
  return provider || id ? `${provider}/${id}` : "";
}

// The clipped history and the new request must survive both admission and retry.
// If they cannot share one budget, let Pi summarize the two parts separately.
export function clipLocalCompactionPreparation(
  preparation,
  originalSplit,
  targetTokens,
  customInstructions,
  clipCompactionPreparation,
) {
  const clip = (input, historyLength = 0) =>
    clipCompactionPreparation(input, 1, targetTokens, customInstructions, {
      preserveUsers: true,
      historyLength,
    });
  if (!originalSplit) {
    return clip(preparation);
  }
  return (
    clip(preparation, originalSplit.messagesToSummarize.length) ??
    clip(originalSplit)
  );
}

// Prefer intact inputs over soft clipping, and either over dropping messages.
export function resolveLocalGroupBPreparation(
  { preparation, effectivePreparation, contextWindow, customInstructions },
  { evaluateCompactionAdmission, clipCompactionPreparation },
) {
  const merged = effectivePreparation !== preparation;
  const consolidatedAdmission = evaluateCompactionAdmission(
    effectivePreparation,
    contextWindow,
    customInstructions,
  );
  if (consolidatedAdmission.executable && consolidatedAdmission.tier === 3) {
    return { preparation: effectivePreparation, alreadyClipped: false };
  }
  const originalAdmission = !merged
    ? consolidatedAdmission
    : evaluateCompactionAdmission(
        preparation,
        contextWindow,
        customInstructions,
      );
  if (originalAdmission.executable && originalAdmission.tier === 3) {
    return { preparation, alreadyClipped: false };
  }
  if (consolidatedAdmission.executable) {
    return { preparation: effectivePreparation, alreadyClipped: false };
  }
  if (originalAdmission.executable) {
    return { preparation, alreadyClipped: false };
  }
  const clipped = clipLocalCompactionPreparation(
    effectivePreparation,
    merged ? preparation : undefined,
    consolidatedAdmission.safeLimit,
    customInstructions,
    clipCompactionPreparation,
  );
  if (clipped) {
    return { preparation: clipped, alreadyClipped: true };
  }
  return { preparation, alreadyClipped: false };
}

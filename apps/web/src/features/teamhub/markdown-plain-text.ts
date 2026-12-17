const fenceMarker = /^\s{0,3}(`{3,}|~{3,})/;
const tableDelimiter = /^\s*\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)*\|?\s*$/;
const thematicBreak = /^\s{0,3}([-*_=])(?:\s*\1){2,}\s*$/;
// Web-search citation markers an Agent leaves in its text; the timeline shows
// them as an unavailable source, and previews/speech have no room for them.
const citationMarker = /\uE200cite\uE202[^\uE200\uE201]*\uE201/gu;

interface ExtractPlainTextOptions {
  readonly keepCodeFences: boolean;
  readonly preprocess?: (markdown: string) => string;
  readonly skipStrayTableDelimiters?: boolean;
  readonly tableSeparator: string;
  readonly terminateTableRow?: boolean;
  readonly transformInline?: (segment: string) => string;
}

/**
 * Plain text for message previews such as the sidebar, reply quotes and
 * search results, so Agent Markdown does not show `##`, `**` or table pipes.
 * Previews sit on the initial bundle, which cannot afford a Markdown parser,
 * so this is a line-based approximation rather than a CommonMark renderer.
 */
export function markdownPlainText(markdown: string): string {
  return extractPlainText(markdown, {
    keepCodeFences: true,
    tableSeparator: " · ",
  })
    .join("\n")
    .replace(/\n{3,}/g, "\n\n")
    .trim();
}

/**
 * Strips Markdown, fenced code blocks, citation markers, HTML tags, table
 * chrome, and long bare URLs so Agent replies read cleanly via TTS without
 * mangling `snake_case` identifiers.
 */
export function stripMarkdownForTts(markdown: string): string {
  return extractPlainText(markdown, {
    keepCodeFences: false,
    preprocess: stripHtmlComments,
    skipStrayTableDelimiters: true,
    tableSeparator: ", ",
    terminateTableRow: true,
    transformInline: sanitizeSpeechInline,
  })
    .join(" ")
    .replace(/\s+/gu, " ")
    .trim();
}

function stripHtmlComments(text: string): string {
  return text.replace(/<!--[\s\S]*?-->/g, " ");
}

function sanitizeSpeechInline(text: string): string {
  return text
    .replace(/<\/?[a-zA-Z][a-zA-Z0-9-]*(?:\s+[^<>]*)?\/?>/g, " ")
    .replace(/https?:\/\/[^\s<>)\]]+/gi, collapseBareUrl);
}

function collapseBareUrl(raw: string): string {
  const trailing = /[.,!?;:'")\]}]+$/.exec(raw)?.[0] ?? "";
  const candidate = trailing ? raw.slice(0, -trailing.length) : raw;
  try {
    const host = new URL(candidate).hostname.replace(/^www\./i, "");
    return host ? `${host}${trailing}` : trailing;
  } catch {
    return trailing;
  }
}

function extractPlainText(
  markdown: string,
  options: ExtractPlainTextOptions,
): string[] {
  const cleaned = (
    options.preprocess ? options.preprocess(markdown) : markdown
  ).replace(citationMarker, "");
  const source = cleaned.split(/\r?\n/);
  const lines: string[] = [];
  let fence = "";
  let table = false;
  for (let index = 0; index < source.length; index++) {
    const line = source[index]!;
    const marker = fenceMarker.exec(line)?.[1];
    if (fence) {
      if (marker?.startsWith(fence[0]!) && marker.length >= fence.length)
        fence = "";
      else if (options.keepCodeFences) lines.push(line);
      continue;
    }
    if (marker) {
      fence = marker;
      continue;
    }
    if (
      !table &&
      line.includes("|") &&
      tableDelimiter.test(source[index + 1] ?? "")
    ) {
      table = true;
      index++;
      lines.push(tableRow(line, options));
      continue;
    }
    if (table && line.includes("|")) {
      if (!tableDelimiter.test(line)) {
        lines.push(tableRow(line, options));
      }
      continue;
    }
    table = false;
    if (
      options.skipStrayTableDelimiters &&
      line.includes("|") &&
      tableDelimiter.test(line)
    ) {
      continue;
    }
    if (thematicBreak.test(line)) continue;
    lines.push(
      inlinePlainText(
        line
          .replace(/^(?:\s{0,3}>\s?)+/, "")
          .replace(/^\s{0,3}(?:#{1,6}(?:\s+|$)|#{2,6}(?=[^\s#]))/, "")
          .replace(/\s+#+\s*$/, "")
          .replace(/^(\s*)[-*+]\s+/, "$1")
          .replace(/^(\s*(?:\d+[.)]\s+)?)\[[ xX]\](?:\s+|$)/, "$1"),
        options.transformInline,
      ),
    );
  }
  return lines;
}

function tableRow(line: string, options: ExtractPlainTextOptions) {
  const joined = line
    .trim()
    .replace(/^\||(?<!\\)\|$/g, "")
    .split(/(?<!\\)\|/)
    .map((cell) => inlinePlainText(cell.trim(), options.transformInline))
    .filter(Boolean)
    .join(options.tableSeparator);
  if (!options.terminateTableRow || !joined) return joined;
  return /[.!?\u3002\uff01\uff1f;:,]$/u.test(joined) ? joined : `${joined}.`;
}

function inlinePlainText(
  text: string,
  transformInline?: (segment: string) => string,
) {
  return splitCode(text)
    .map((part, index) => {
      if (index % 2) return part;
      const escaped: string[] = [];
      let next = part
        .replace(
          /\\([!-/:-@[-`{-~])/g,
          (_, char: string) => `\uE000${escaped.push(char) - 1}\uE001`,
        )
        .replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1")
        .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
        .replace(/\[([^\]]+)\]\[[^\]]*\]/g, "$1")
        .replace(/<((?:https?|mailto):[^>\s]+)>/g, "$1");
      if (transformInline) {
        next = transformInline(next);
      }
      return next
        .replace(/(\*\*\*|\*\*|~~)(\S(?:.*?\S)?)\1/g, "$2")
        .replace(/\*(\S(?:.*?\S)?)\*/g, "$1")
        .replace(
          /(^|[^\p{L}\p{N}_])(___|__|_)(\S(?:.*?\S)?)\2(?![\p{L}\p{N}_])/gu,
          "$1$3",
        )
        .replace(/\uE000(\d+)\uE001/g, (_, at: string) => escaped[Number(at)]!);
    })
    .join("");
}

// Even entries are prose. Odd entries are literal code between equal runs.
function splitCode(text: string): string[] {
  const parts: string[] = [];
  if (!text.includes("`")) return [text];
  const runs = Array.from(text.matchAll(/`+/g));
  const next = new Map<number, number>();
  const closing = new Map<number, number>();
  const afterEscape = new Map<number, number>();
  for (let i = runs.length - 1; i >= 0; i--) {
    const width = runs[i]![0].length;
    const match = next.get(width);
    if (match !== undefined) closing.set(i, match);
    const shorter = next.get(width - 1);
    if (shorter !== undefined) afterEscape.set(i, shorter);
    next.set(width, i);
  }
  let start = 0;
  for (let index = 0; index < runs.length; index++) {
    const open = runs[index]!;
    let back = open.index;
    while (back > start && text[back - 1] === "\\") back--;
    const escaped = (open.index - back) % 2;
    const width = open[0].length - escaped;
    if (!width) continue;
    const end = (escaped ? afterEscape : closing).get(index);
    if (end === undefined) continue;
    const close = runs[end]!;
    parts.push(text.slice(start, open.index + escaped));
    const code = text.slice(open.index + open[0].length, close.index);
    parts.push(
      code.startsWith(" ") && code.endsWith(" ") && /[^ ]/.test(code)
        ? code.slice(1, -1)
        : code,
    );
    start = close.index + close[0].length;
    index = end;
  }
  parts.push(text.slice(start));
  return parts;
}

import {
  DOMParser as ProseMirrorDOMParser,
  Fragment,
  Schema,
  Slice,
  type Node as ProseMirrorNode,
  type NodeSpec,
} from "@tiptap/pm/model";
import DOMPurify from "dompurify";
import MarkdownIt from "markdown-it";

import { findTeamHubMessageTokenMatches } from "@/features/teamhub/teamhub-message-content";
import {
  defaultMarkdownParser,
  defaultMarkdownSerializer,
  MarkdownParser,
  MarkdownSerializer,
  schema as commonMarkSchema,
  type MarkdownSerializerState,
  type ParseSpec,
} from "prosemirror-markdown";

import { findComposerBareLinks } from "./composer-bare-links";
import { looksLikeComposerMarkdown } from "./composer-markdown-clipboard";

function alignment(style: string | null) {
  const match = /(?:^|;)\s*text-align:\s*(left|center|right)\s*(?:;|$)/i.exec(
    style ?? "",
  );
  return match?.[1]?.toLowerCase() ?? null;
}

function tableCell(tag: "td" | "th"): NodeSpec {
  return {
    attrs: { align: { default: null } },
    content: "inline*",
    isolating: true,
    parseDOM: [
      {
        tag,
        getAttrs: (element) => ({
          align: alignment(element.getAttribute("style")),
        }),
      },
    ],
    toDOM: (node) => [
      tag,
      node.attrs.align ? { style: "text-align: " + node.attrs.align } : {},
      0,
    ],
  };
}

export const composerMarkdownSchema = new Schema({
  nodes: commonMarkSchema.spec.nodes
    .update("heading", {
      ...commonMarkSchema.nodes.heading.spec,
      content: "inline*",
    })
    .update("image", {
      ...commonMarkSchema.nodes.image.spec,
      // Chat uploads media through its attachment workflow.
      toDOM: (node) => ["span", node.attrs.alt || node.attrs.src],
    })
    .append({
      footnote_reference: {
        group: "inline",
        inline: true,
        atom: true,
        attrs: { label: {} },
        parseDOM: [
          {
            tag: "sup[data-composer-footnote-ref]",
            getAttrs: (element) => ({
              label: element.getAttribute("data-composer-footnote-ref"),
            }),
          },
        ],
        toDOM: (node) => [
          "sup",
          { "data-composer-footnote-ref": node.attrs.label },
          node.attrs.label,
        ],
      },
      footnote_definition: {
        group: "block",
        content: "text*",
        marks: "",
        code: true,
        attrs: { label: {} },
        parseDOM: [
          {
            tag: "[data-composer-footnote-definition]",
            contentElement: (element) =>
              element.querySelector("[data-composer-footnote-content]") ??
              element,
            getAttrs: (element) => ({
              label: element.getAttribute("data-composer-footnote-definition"),
            }),
          },
        ],
        toDOM: (node) => [
          "div",
          { "data-composer-footnote-definition": node.attrs.label },
          ["span", { contenteditable: "false" }, node.attrs.label + ". "],
          ["span", { "data-composer-footnote-content": "" }, 0],
        ],
      },
      table: {
        group: "block",
        content: "table_row+",
        isolating: true,
        parseDOM: [{ tag: "table" }],
        toDOM: () => ["table", ["tbody", 0]],
      },
      table_row: {
        content: "(table_header | table_cell)+",
        parseDOM: [{ tag: "tr" }],
        toDOM: () => ["tr", 0],
      },
      table_header: tableCell("th"),
      table_cell: tableCell("td"),
    }),
  marks: commonMarkSchema.spec.marks
    .update("link", {
      ...commonMarkSchema.marks.link.spec,
      // Links nested in a contenteditable need an explicit tab stop.
      toDOM: (mark) => ["a", { ...mark.attrs, tabindex: 0 }],
    })
    .append({
      strike: {
        parseDOM: [{ tag: "del" }, { tag: "s" }, { tag: "strike" }],
        toDOM: () => ["del", 0],
      },
    }),
});

const tokenizer = new MarkdownIt("commonmark", { html: false }).enable([
  "table",
  "strikethrough",
]);

// Record definitions during block parsing so unmatched markers remain literal.
tokenizer.block.ruler.before(
  "reference",
  "composer_footnote_definition",
  (state, line, end, silent) => {
    const first = state.getLines(line, line + 1, state.blkIndent, false);
    const match = /^\[\^([^\s\]\\]+)\]:[ \t]*(.*)$/.exec(first);
    if (!match) return false;
    if (silent) return true;

    const label = match[1]!;
    const lines = [match[2] ?? ""];
    const indent = state.blkIndent + 4;
    let next = line + 1;
    while (next < end) {
      if (state.isEmpty(next) && (state.sCount[next + 1] ?? 0) >= indent) {
        lines.push("");
      } else if ((state.sCount[next] ?? 0) >= indent) {
        lines.push(state.getLines(next, next + 1, indent, false));
      } else {
        break;
      }
      next++;
    }

    const labels = (state.env.composerFootnotes ??= new Set<string>());
    labels.add(label.toLowerCase());
    const token = state.push("composer_footnote_definition", "", 0);
    token.meta = { label };
    token.content = lines.join("\n");
    token.map = [line, next];
    state.line = next;
    return true;
  },
);

tokenizer.inline.ruler.before(
  "link",
  "composer_footnote_reference",
  (state, silent) => {
    if (state.src[state.pos] !== "[" || state.src[state.pos + 1] !== "^")
      return false;
    const match = /^\[\^([^\s\]\\]+)\]/.exec(
      state.src.slice(state.pos, state.posMax),
    );
    if (!match) return false;
    const label = match[1]!;
    if (!state.env.composerFootnotes?.has(label.toLowerCase())) return false;

    if (!silent) {
      const token = state.push("composer_footnote_reference", "", 0);
      token.meta = { label };
    }
    state.pos += match[0].length;
    return true;
  },
);

// Markdown normally collapses consecutive separators. Keep extra draft lines
// as empty paragraphs so their spacing survives editing and serialization.
tokenizer.core.ruler.after("block", "composer_blank_paragraphs", (state) => {
  const lines = state.src.split("\n");
  const blank = (line: number) => /^[ \t]*$/.test(lines[line] ?? "");
  const tokens: typeof state.tokens = [];
  let previousEnd: number | undefined;

  for (const token of state.tokens) {
    if (token.level === 0 && token.map) {
      const [start, end] = token.map;
      if (previousEnd === undefined) {
        for (let line = 0; line < start && blank(line); line++) {
          tokens.push(new state.Token("composer_blank_paragraph", "", 0));
        }
      } else {
        for (let line = start - 1; line > previousEnd && blank(line); line--) {
          tokens.push(new state.Token("composer_blank_paragraph", "", 0));
        }
      }
      previousEnd = end;
      while (previousEnd > start && blank(previousEnd - 1)) previousEnd--;
    }
    tokens.push(token);
  }

  state.tokens = tokens;
});

function cellSpec(block: "table_cell" | "table_header"): ParseSpec {
  return {
    block,
    getAttrs: (token) => ({ align: alignment(token.attrGet("style")) }),
  };
}

const markdownParser = new MarkdownParser(composerMarkdownSchema, tokenizer, {
  ...defaultMarkdownParser.tokens,
  softbreak: { node: "hard_break" },
  composer_blank_paragraph: { block: "paragraph", noCloseToken: true },
  s: { mark: "strike" },
  table: { block: "table" },
  thead: { ignore: true },
  tbody: { ignore: true },
  tr: { block: "table_row" },
  th: cellSpec("table_header"),
  td: cellSpec("table_cell"),
  composer_footnote_reference: {
    node: "footnote_reference",
    getAttrs: (token) => token.meta,
  },
  composer_footnote_definition: {
    block: "footnote_definition",
    noCloseToken: true,
    getAttrs: (token) => token.meta,
  },
});
const clipboardParser = ProseMirrorDOMParser.fromSchema(composerMarkdownSchema);
const columnSeparators: Record<string, string> = {
  left: ":---",
  center: ":---:",
  right: "---:",
};

interface ComposerSerializationOptions {
  tightLists: boolean;
  referenceTokens?: readonly string[];
  probeMarker?: string;
}

function escapeProbedText(
  text: string,
  marker: string | undefined,
  escape: (value: string) => string,
) {
  const markerIndex = marker ? text.indexOf(marker) : -1;
  if (markerIndex < 0 || !marker) return escape(text);

  const source =
    text.slice(0, markerIndex) + text.slice(markerIndex + marker.length);
  const escaped = escape(source);
  let offset = 0;
  // Escaping can insert backslashes before the probe's original position.
  for (let index = 0; index < markerIndex; index++, offset++) {
    if (escaped[offset] === "\\" && escaped[offset + 1] === source[index])
      offset++;
  }
  return escaped.slice(0, offset) + marker + escaped.slice(offset);
}

function writeComposerText(
  state: MarkdownSerializerState,
  text: string,
  afterHardBreak: boolean,
) {
  const { referenceTokens, probeMarker } =
    state.options as ComposerSerializationOptions;

  function writeLeadingText(value: string) {
    if (afterHardBreak) {
      // renderInline only treats the first child as a line start.
      state.write(
        escapeProbedText(value, probeMarker, (source) =>
          source.replace(
            /^( {0,3})(.*)$/,
            (_, indent: string, rest: string) =>
              indent +
              state
                .esc(rest, true)
                .replace(/^(=+[ \t]*)$/, "\\$1")
                .replace(/^(\d{1,9})\)(?=[ \t])/, "$1\\)"),
          ),
        ),
      );
    } else if (probeMarker && value.includes(probeMarker)) {
      // The serializer already accounts for the opening syntax of active marks.
      const { atBlockStart } = state as MarkdownSerializerState & {
        atBlockStart: boolean;
      };
      state.write(
        escapeProbedText(value, probeMarker, (source) =>
          state.esc(source, atBlockStart),
        ),
      );
    } else state.text(value);
  }

  function writeRemainingText(value: string) {
    state.write(
      escapeProbedText(value, probeMarker, (source) => state.esc(source)),
    );
  }

  const markerIndex = probeMarker ? text.indexOf(probeMarker) : -1;
  const markerLength = probeMarker?.length ?? 0;
  // Recognize literals before projecting their ranges into the probed text.
  // Treat a marker on the boundary as outside the literal.
  const source =
    markerIndex < 0
      ? text
      : text.slice(0, markerIndex) + text.slice(markerIndex + markerLength);
  const literalRanges = [
    ...findComposerBareLinks(source),
    ...findTeamHubMessageTokenMatches(source, referenceTokens ?? []).map(
      ({ index, token }) => ({ start: index, end: index + token.length }),
    ),
    ...Array.from(
      source.matchAll(/(?<=[\p{L}\p{N}])_+(?=[\p{L}\p{N}])/gu),
      ({ 0: underscores, index }) => ({
        start: index,
        end: index + underscores.length,
      }),
    ),
  ].sort((left, right) => left.start - right.start);

  if (markerIndex >= 0) {
    for (const range of literalRanges) {
      if (range.start >= markerIndex) range.start += markerLength;
      if (range.end > markerIndex) range.end += markerLength;
    }
  }

  // URLs and structured references must round-trip as their original source.
  let offset = 0;
  for (const { start, end } of literalRanges) {
    if (end <= offset) continue;
    if (offset === 0) writeLeadingText(text.slice(0, start));
    else if (start > offset) writeRemainingText(text.slice(offset, start));
    state.text(text.slice(Math.max(offset, start), end), false);
    offset = end;
  }
  if (offset === 0) writeLeadingText(text);
  else if (offset < text.length) writeRemainingText(text.slice(offset));
}

function isEmptyComposerParagraph(node: ProseMirrorNode) {
  const { paragraph, hard_break: hardBreak } = composerMarkdownSchema.nodes;
  return (
    node.type === paragraph &&
    (node.childCount === 0 ||
      (node.childCount === 1 && node.firstChild?.type === hardBreak))
  );
}

const markdownSerializer = new MarkdownSerializer(
  {
    ...defaultMarkdownSerializer.nodes,
    text(state, node, parent, index) {
      if (
        node.marks.some(
          (mark) => mark.type === composerMarkdownSchema.marks.link,
        )
      ) {
        // The editor probes before an autolink, but inside an editable link label.
        const { probeMarker } = state.options as ComposerSerializationOptions;
        const text = node.text ?? "";
        if (!probeMarker || !text.includes(probeMarker)) {
          defaultMarkdownSerializer.nodes.text!(state, node, parent, index);
          return;
        }
        state.text(
          escapeProbedText(text, probeMarker, (source) => state.esc(source)),
          false,
        );
      } else
        writeComposerText(
          state,
          node.text ?? "",
          index > 0 &&
            parent.child(index - 1).type ===
              composerMarkdownSchema.nodes.hard_break,
        );
    },
    heading(state, node, parent, index) {
      // Setext syntax keeps heading text that spans more than one line.
      if (
        node.attrs.level <= 2 &&
        node.content.content.some((child) => child.type.name === "hard_break")
      ) {
        state.renderInline(node);
        state.ensureNewLine();
        state.write(node.attrs.level === 1 ? "===" : "---");
        state.closeBlock(node);
      } else {
        defaultMarkdownSerializer.nodes.heading!(state, node, parent, index);
      }
    },
    paragraph(state, node, parent, index) {
      if (
        isEmptyComposerParagraph(node) &&
        parent.type === composerMarkdownSchema.topNodeType &&
        parent.childCount > 1
      ) {
        // Open the normal block separator, then append the explicit blank line.
        state.write("\n");
        return;
      }
      defaultMarkdownSerializer.nodes.paragraph!(state, node, parent, index);
    },
    // MessageMarkdown treats single line breaks as visible breaks.
    hard_break: (state) => state.write("\n"),
    footnote_reference(state, node) {
      state.write("[^" + node.attrs.label + "]");
    },
    footnote_definition(state, node) {
      const [first, ...continuation] = node.textContent.split("\n");
      state.write("[^" + node.attrs.label + "]: " + (first ?? ""));
      for (const line of continuation) {
        state.ensureNewLine();
        state.write("    " + line);
      }
      state.closeBlock(node);
    },
    table(state, table) {
      const { paragraph } = composerMarkdownSchema.nodes;
      const { referenceTokens, probeMarker } =
        state.options as ComposerSerializationOptions;
      table.forEach((row, _offset, index) => {
        const cells: string[] = [];
        const separators: string[] = [];
        row.forEach((cell) => {
          const content = serializeComposerMarkdown(
            composerMarkdownSchema.topNodeType.create(
              null,
              paragraph!.create(null, cell.content),
            ),
            referenceTokens,
            probeMarker,
          );
          cells.push(content.replace(/\n/g, " ").replace(/(?<!\\)\|/g, "\\|"));
          separators.push(columnSeparators[cell.attrs.align] ?? "---");
        });
        // Reuse the last editable space as the separator's padding.
        const padded = cells.map((cell) =>
          cell.endsWith(" ") ? cell : cell + " ",
        );
        state.write("| " + padded.join("| ") + "|");
        if (index === 0) {
          state.ensureNewLine();
          state.write("| " + separators.join(" | ") + " |");
        }
        if (index < table.childCount - 1) state.ensureNewLine();
      });
      state.closeBlock(table);
    },
  },
  {
    ...defaultMarkdownSerializer.marks,
    strike: {
      open: "~~",
      close: "~~",
      mixable: true,
      expelEnclosingWhitespace: true,
    },
  },
);

function appendDraftWhitespace(
  block: ProseMirrorNode,
  trailing: string,
  allowLineBreaks = false,
): ProseMirrorNode {
  const {
    heading,
    paragraph,
    hard_break: hardBreak,
  } = composerMarkdownSchema.nodes;
  if (block.type === heading || block.type === paragraph) {
    // Newlines after a heading or nested block must not become part of it.
    const suffixText =
      allowLineBreaks && block.type === paragraph
        ? trailing
        : trailing.split("\n", 1)[0]!;
    const suffix = [...suffixText.matchAll(/\n|[ \t]+/g)].map(([part]) =>
      part === "\n" ? hardBreak!.create() : composerMarkdownSchema.text(part),
    );
    return block.copy(block.content.append(Fragment.fromArray(suffix)));
  }
  const last = block.lastChild;
  if (!last || block.type === composerMarkdownSchema.nodes.table) return block;
  const updated = appendDraftWhitespace(
    last,
    trailing,
    block.type === composerMarkdownSchema.topNodeType,
  );
  return block.copy(block.content.replaceChild(block.childCount - 1, updated));
}

export function parseComposerMarkdown(value: string) {
  const normalized = value.replace(/\r\n?/g, "\n");
  const doc = markdownParser.parse(normalized);
  // Scan from the end so pasted whitespace cannot trigger regex backtracking.
  let end = normalized.length;
  while (end && " \t\n".includes(normalized[end - 1]!)) end--;
  if (end === normalized.length) return doc;

  const trailing = normalized.slice(end);
  const withInlineWhitespace = appendDraftWhitespace(doc, trailing);
  if (doc.lastChild?.type === composerMarkdownSchema.nodes.paragraph)
    return withInlineWhitespace;

  const { paragraph } = composerMarkdownSchema.nodes;
  const blankLines = Array.from(trailing.matchAll(/\n/g), () =>
    paragraph!.create(),
  );
  return withInlineWhitespace.copy(
    withInlineWhitespace.content.append(Fragment.fromArray(blankLines)),
  );
}

export function serializeComposerMarkdown(
  doc: ProseMirrorNode,
  referenceTokens: readonly string[] = [],
  probeMarker?: string,
) {
  const options: ComposerSerializationOptions = {
    tightLists: true,
    referenceTokens,
    probeMarker,
  };
  return serializeWithBoundaryLines(doc, options);
}

function serializeWithBoundaryLines(
  doc: ProseMirrorNode,
  options: ComposerSerializationOptions,
) {
  const blocks = doc.content.content;
  if (blocks.length <= 1) return markdownSerializer.serialize(doc, options);
  const first = blocks.findIndex((node) => !isEmptyComposerParagraph(node));
  if (first < 0) return "\n".repeat(blocks.length - 1);

  let end = blocks.length;
  while (end > first && isEmptyComposerParagraph(blocks[end - 1]!)) end--;
  const body = doc.copy(Fragment.fromArray(blocks.slice(first, end)));
  // The separators between real blocks add two newlines. At the edges,
  // empty editor paragraphs contribute only their own line.
  return (
    "\n".repeat(first) +
    markdownSerializer.serialize(body, options) +
    "\n".repeat(blocks.length - end)
  );
}

function restoreClipboardFootnotes(fragment: DocumentFragment) {
  const links = [...fragment.querySelectorAll<HTMLAnchorElement>("a[href]")];
  const notesByBacklink = new Map<string, HTMLLIElement>();
  for (const link of links) {
    if (!link.hash.startsWith("#user-content-fnref-")) continue;
    const note = link.closest("li");
    if (note) notesByBacklink.set(link.href, note);
  }

  // The existing message renderer leaves paired fragment links in the selection.
  const labelsByNote = new Map<HTMLLIElement, string>();
  for (const link of links) {
    const match = /^#user-content-fn-(.+)$/.exec(link.hash);
    if (!match) continue;
    const backlink =
      link.href.slice(0, -link.hash.length) + "#user-content-fnref-" + match[1];
    const note = notesByBacklink.get(backlink);
    if (!note) continue;

    let label: string;
    try {
      label = decodeURIComponent(match[1]!);
    } catch {
      continue;
    }
    if (!/^[^\s\]\\]+$/.test(label)) continue;

    const marker = document.createElement("sup");
    marker.setAttribute("data-composer-footnote-ref", label);
    marker.textContent = label;
    (link.closest("sup") ?? link).replaceWith(marker);
    labelsByNote.set(note, label);
  }

  const footerHeadings = new Map<Element, Element | null>();
  for (const [note, label] of labelsByNote) {
    for (const link of note.querySelectorAll<HTMLAnchorElement>("a[href]")) {
      if (notesByBacklink.get(link.href) === note) link.remove();
    }
    const definition = document.createElement("div");
    definition.setAttribute("data-composer-footnote-definition", label);
    definition.textContent = serializeComposerMarkdown(
      clipboardParser.parse(note),
    ).trimEnd();
    const footer =
      note.closest("section[data-footnotes]") ?? note.parentElement;
    if (footer && !footerHeadings.has(footer)) {
      // The chat renderer unwraps the footer and leaves its heading before the list.
      footerHeadings.set(footer, footer.previousElementSibling);
    }
    footer?.before(definition);
    note.remove();
  }
  for (const [footer, heading] of footerHeadings) {
    if (footer.querySelector("li")) continue;
    if (footer.matches("ol") && heading?.matches("h2")) heading.remove();
    footer.remove();
  }
}
export function safeComposerClipboardHtml(html: string) {
  const safeHtml = DOMPurify.sanitize(html, {
    ALLOWED_TAGS: [
      "a",
      "b",
      "blockquote",
      "br",
      "code",
      "del",
      "div",
      "em",
      "h1",
      "h2",
      "h3",
      "h4",
      "h5",
      "h6",
      "hr",
      "i",
      "li",
      "ol",
      "p",
      "pre",
      "s",
      "section",
      "span",
      "strike",
      "strong",
      "sup",
      "table",
      "tbody",
      "td",
      "th",
      "thead",
      "tr",
      "ul",
    ],
    ALLOWED_ATTR: [
      "href",
      "start",
      "style",
      "title",
      "data-footnotes",
      "data-composer-footnote-ref",
      "data-composer-footnote-definition",
      "data-composer-footnote-content",
    ],
    ALLOW_DATA_ATTR: false,
  });

  const template = document.createElement("template");
  template.innerHTML = safeHtml;
  restoreClipboardFootnotes(template.content);
  return template.innerHTML;
}

function plainClipboardWithBlankLines(text: string) {
  const parts = text.replace(/\r\n?/g, "\n").split(/(\n(?:[ \t]*\n)+)/);
  if (parts.length === 1) return null;

  const { paragraph, hard_break } = composerMarkdownSchema.nodes;
  const blocks = parts.flatMap((part, index) => {
    if (index % 2) {
      // Two line feeds already separate adjacent Markdown paragraphs.
      const extraLines = part.split("\n").length - 3;
      return Array.from({ length: extraLines }, () => paragraph!.create());
    }
    const inline: ProseMirrorNode[] = [];
    part.split("\n").forEach((line, lineIndex) => {
      if (lineIndex) inline.push(hard_break!.create());
      if (line) inline.push(composerMarkdownSchema.text(line));
    });
    return paragraph!.create(null, inline);
  });
  return new Slice(Fragment.fromArray(blocks), 1, 1);
}

/** Only editable formatting requires switching from the native textarea. */
export function hasComposerFormatting(content: Fragment): boolean {
  const { paragraph, hard_break: hardBreak } = composerMarkdownSchema.nodes;
  return content.content.some((node) => {
    if (node.type === paragraph) return hasComposerFormatting(node.content);
    return node.isText ? node.marks.length > 0 : node.type !== hardBreak;
  });
}

export function composerClipboardSlice(
  html: string,
  text: string,
  formattedOnly = false,
) {
  if (html) {
    const container = document.createElement("template");
    container.innerHTML = safeComposerClipboardHtml(html);
    const slice = clipboardParser.parseSlice(container.content);
    if (!formattedOnly || hasComposerFormatting(slice.content)) return slice;
  }

  if (looksLikeComposerMarkdown(text)) {
    const doc = parseComposerMarkdown(text);
    if (hasComposerFormatting(doc.content)) {
      const first = doc.firstChild;
      // Inline fragments can replace a range without splitting its paragraph.
      return doc.childCount === 1 &&
        first &&
        first.type === composerMarkdownSchema.nodes.paragraph
        ? new Slice(first.content, 0, 0)
        : new Slice(doc.content, 0, 0);
    }
  }
  return formattedOnly ? null : plainClipboardWithBlankLines(text);
}

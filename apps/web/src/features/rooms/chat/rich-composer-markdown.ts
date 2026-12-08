import {
  DOMParser as ProseMirrorDOMParser,
  Fragment,
  Schema,
  Slice,
  type Node as ProseMirrorNode,
  type NodeSpec,
} from "@tiptap/pm/model";
import DOMPurify from "dompurify";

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

const tokenizer = defaultMarkdownParser.tokenizer.enable([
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
      if (previousEnd !== undefined) {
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
}

function writeComposerText(state: MarkdownSerializerState, text: string) {
  const options: ComposerSerializationOptions = {
    tightLists: true,
    ...state.options,
  };
  const literalRanges = [
    ...findComposerBareLinks(text),
    ...findTeamHubMessageTokenMatches(text, options.referenceTokens ?? []).map(
      ({ index, token }) => ({ start: index, end: index + token.length }),
    ),
    ...Array.from(
      text.matchAll(/(?<=[\p{L}\p{N}])_(?=[\p{L}\p{N}])/gu),
      ({ index }) => ({ start: index, end: index + 1 }),
    ),
  ].sort((left, right) => left.start - right.start);

  // URLs and structured references must round-trip as their original source.
  let offset = 0;
  for (const { start, end } of literalRanges) {
    if (end <= offset) continue;
    state.text(text.slice(offset, start));
    state.text(text.slice(Math.max(offset, start), end), false);
    offset = end;
  }
  state.text(text.slice(offset));
}

const markdownSerializer = new MarkdownSerializer(
  {
    ...defaultMarkdownSerializer.nodes,
    text: (state, node) => writeComposerText(state, node.text ?? ""),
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
      const emptyLine =
        node.childCount === 0 ||
        (node.childCount === 1 && node.firstChild?.type.name === "hard_break");
      if (emptyLine && parent.type.name === "doc" && parent.childCount > 1) {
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
      table.forEach((row, _offset, index) => {
        const cells: string[] = [];
        const separators: string[] = [];
        row.forEach((cell) => {
          const content = serializeComposerMarkdown(
            composerMarkdownSchema.topNodeType.create(
              null,
              paragraph!.create(null, cell.content),
            ),
          );
          cells.push(content.replace(/\n/g, " ").replace(/(?<!\\)\|/g, "\\|"));
          separators.push(columnSeparators[cell.attrs.align] ?? "---");
        });
        state.write("| " + cells.join(" | ") + " |");
        state.ensureNewLine();
        if (index === 0) {
          state.write("| " + separators.join(" | ") + " |");
          state.ensureNewLine();
        }
      });
      state.closeBlock(table);
    },
  },
  {
    ...defaultMarkdownSerializer.marks,
    strike: { open: "~~", close: "~~", mixable: true },
  },
);

export function parseComposerMarkdown(value: string) {
  const normalized = value.replace(/\r\n?/g, "\n");
  const doc = markdownParser.parse(normalized);
  const trailing = normalized.match(/[ \t\n]+$/)?.[0];
  const last = doc.lastChild;
  const { paragraph, hard_break: hardBreak } = composerMarkdownSchema.nodes;
  if (!trailing || !last || last.type !== paragraph) return doc;

  // The Markdown parser trims whitespace the Human can still edit in a draft.
  const suffix = [...trailing.matchAll(/\n|[ \t]+/g)].map(([part]) =>
    part === "\n" ? hardBreak!.create() : composerMarkdownSchema.text(part),
  );
  return doc.copy(
    doc.content.replaceChild(
      doc.childCount - 1,
      last.copy(last.content.append(Fragment.fromArray(suffix))),
    ),
  );
}

export function serializeComposerMarkdown(
  doc: ProseMirrorNode,
  referenceTokens: readonly string[] = [],
) {
  const options: ComposerSerializationOptions = {
    tightLists: true,
    referenceTokens,
  };
  return markdownSerializer.serialize(doc, options);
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
    footer?.before(definition);
    note.remove();
    if (footer && !footer.querySelector("li")) {
      // The chat renderer unwraps the footer and leaves its heading before the list.
      if (
        footer.matches("ol") &&
        footer.previousElementSibling === definition
      ) {
        const heading = definition.previousElementSibling;
        if (heading?.matches("h2")) heading.remove();
      }
      footer.remove();
    }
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

export function composerClipboardSlice(html: string, text: string) {
  if (html) {
    const container = document.createElement("template");
    container.innerHTML = safeComposerClipboardHtml(html);
    return clipboardParser.parseSlice(container.content);
  }

  if (!looksLikeComposerMarkdown(text))
    return plainClipboardWithBlankLines(text);
  const doc = parseComposerMarkdown(text);
  const first = doc.firstChild;
  if (
    doc.childCount === 1 &&
    first &&
    first.type === composerMarkdownSchema.nodes.paragraph
  ) {
    // Inline fragments can replace a range without splitting its paragraph.
    if (
      !first.content.content.some(
        (node) =>
          node.marks.length > 0 ||
          node.type === composerMarkdownSchema.nodes.footnote_reference,
      )
    )
      return null;
    return new Slice(first.content, 0, 0);
  }
  return new Slice(doc.content, 0, 0);
}

import { baseKeymap, chainCommands } from "@tiptap/pm/commands";
import { history, redo, undo } from "@tiptap/pm/history";
import { keymap } from "@tiptap/pm/keymap";
import {
  Fragment,
  Slice,
  type Node as ProseMirrorNode,
  type ResolvedPos,
} from "@tiptap/pm/model";
import { splitListItem } from "@tiptap/pm/schema-list";
import {
  AllSelection,
  EditorState,
  Plugin,
  Selection,
  TextSelection,
} from "@tiptap/pm/state";
import { Decoration, DecorationSet, EditorView } from "@tiptap/pm/view";
import {
  useCallback,
  useEffectEvent,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  type Ref,
} from "react";

import { cn } from "@/lib/cn";
import { isImeComposition } from "@/lib/ime";

import { findComposerBareLinks } from "./composer-bare-links";
import type { ComposerTextInput } from "./composer-text-input";
import {
  composerClipboardSlice,
  composerMarkdownSchema,
  hasComposerFormatting,
  parseComposerMarkdown as documentFromMarkdown,
  safeComposerClipboardHtml,
  serializeComposerMarkdown as serialize,
} from "./rich-composer-markdown";
import { TEAMHUB_MESSAGE_MAX_LENGTH } from "./use-composer-draft";

const {
  hard_break: hardBreak,
  list_item: listItem,
  paragraph,
} = composerMarkdownSchema.nodes;

const insertComposerLineBreak = chainCommands(
  splitListItem(listItem!),
  (state, dispatch) => {
    const { $from, $to } = state.selection;
    if (
      $from.depth !== 1 ||
      $from.parent.type !== paragraph ||
      !$from.sameParent($to)
    ) {
      return false;
    }
    // An inline break contributes one newline and ends any link at the caret.
    dispatch?.(
      state.tr
        .replaceSelectionWith(hardBreak!.create(), false)
        .scrollIntoView(),
    );
    return true;
  },
  baseKeymap.Enter!,
);

function editorState(doc: ProseMirrorNode, selection = Selection.atEnd(doc)) {
  return EditorState.create({
    doc,
    selection,
    plugins: [
      keymap({
        "Mod-z": undo,
        "Mod-Shift-z": redo,
        "Mod-y": redo,
        "Shift-Enter": insertComposerLineBreak,
        ...baseKeymap,
      }),
      history(),
      new Plugin({
        props: {
          decorations({ doc }) {
            const links: Decoration[] = [];
            doc.descendants((node, position) => {
              if (node.type.spec.code) return false;
              if (
                !node.text ||
                node.marks.some(
                  (mark) => mark.type.name === "link" || mark.type.spec.code,
                )
              )
                return;

              // Decorations preserve the exact Markdown and make bare links editable text.
              for (const { start, end } of findComposerBareLinks(node.text)) {
                links.push(
                  Decoration.inline(position + start, position + end, {
                    class: "message-composer-bare-link",
                  }),
                );
              }
            });
            return DecorationSet.create(doc, links);
          },
        },
      }),
    ],
  });
}

type SerializeDraft = (
  doc: ProseMirrorNode,
  options?: { referenceToken?: string; probeMarker?: string },
) => string;

function draftMarker(source: string) {
  let length = 1;
  for (const [run] of source.matchAll(/\uE001+/g)) {
    length = Math.max(length, run.length + 1);
  }
  // Distinct delimiters keep the probe identifiable beside user text.
  return "\uE000" + "\uE001".repeat(length) + "\uE002";
}

function markdownOffset(
  doc: ProseMirrorNode,
  position: number,
  markdown: string,
  serializeDraft: SerializeDraft,
) {
  const $position = doc.resolve(position);
  if (!$position.parent.inlineContent) {
    return Math.min(
      markdown.length,
      serializeDraft(doc.cut(0, position)).length,
    );
  }
  // A probe inserted with the surrounding marks stays inside the syntax that
  // encloses the caret, including closing table pipes and emphasis delimiters.
  const marker = draftMarker(markdown);
  const probe = insertOffsetMarker($position, marker);
  const serialized = serializeDraft(probe.doc, { probeMarker: marker });
  const end = serialized.indexOf(marker);
  let offset = 0;
  while (offset < end && serialized[offset] === markdown[offset]) offset++;
  return offset + probe.insideAutolink;
}

function insertOffsetMarker(position: ResolvedPos, marker: string) {
  const { doc, parent, pos, textOffset } = position;
  const marks = position.marks();
  const link = marks.find(
    (mark) => mark.type === composerMarkdownSchema.marks.link,
  );
  const index =
    position.index() -
    Number(!textOffset && !!link?.isInSet(position.nodeBefore?.marks ?? []));
  const text = parent.maybeChild(index);
  if (
    link &&
    text?.text &&
    text.text === link.attrs.href &&
    !link.attrs.title &&
    /^\w+:/.test(text.text) &&
    link === text.marks.at(-1) &&
    !link.isInSet(parent.maybeChild(index - 1)?.marks ?? []) &&
    !link.isInSet(parent.maybeChild(index + 1)?.marks ?? [])
  ) {
    // Probe before <url> so the link text and href still match.
    const offset =
      textOffset || (index < position.index() ? text.text.length : 0);
    const beforeLink = doc.type.schema.text(marker, link.removeFromSet(marks));
    const slice = new Slice(Fragment.from(beforeLink), 0, 0);
    return {
      doc: doc.replace(pos - offset, pos - offset, slice),
      insideAutolink: 1 + offset,
    };
  }
  const slice = new Slice(
    Fragment.from(doc.type.schema.text(marker, marks)),
    0,
    0,
  );
  return { doc: doc.replace(pos, pos, slice), insideAutolink: 0 };
}

function positionInSource(
  doc: ProseMirrorNode,
  source: string,
  offset: number,
  marker: string,
): number | undefined {
  if (offset === 0) return Selection.atStart(doc).from;
  if (offset === source.length) return Selection.atEnd(doc).to;
  const marked = documentFromMarkdown(
    source.slice(0, offset) + marker + source.slice(offset),
  );
  let position: number | undefined;
  marked.descendants((node, start) => {
    const index = node.text?.indexOf(marker) ?? -1;
    if (index >= 0) position = start + index;
  });
  if (position === undefined) return undefined;
  // If adding a probe to the raw source changes its Markdown structure, keep
  // the native paste path rather than guessing which text to replace.
  return marked.replace(position, position + marker.length, Slice.empty).eq(doc)
    ? position
    : undefined;
}

function positionAtOffset(
  doc: ProseMirrorNode,
  offset: number,
  markdown: string,
  serializeDraft: SerializeDraft,
) {
  if (offset >= markdown.length) return Selection.atEnd(doc).head;
  const ranges: { start: number; end: number }[] = [];
  doc.descendants((node, position) => {
    if (!node.inlineContent) return;
    ranges.push({ start: position + 1, end: position + 1 + node.content.size });
    return false;
  });

  // Serialization of a partial structural node can close an entire table.
  // Search the ordered text blocks, then only actual caret positions in one.
  let low = 0;
  let high = ranges.length;
  while (low < high) {
    const middle = Math.floor((low + high) / 2);
    if (
      markdownOffset(doc, ranges[middle]!.end, markdown, serializeDraft) <
      offset
    )
      low = middle + 1;
    else high = middle;
  }
  const range = ranges[low];
  if (!range) return Selection.atEnd(doc).head;
  let { start, end } = range;
  while (start < end) {
    const middle = Math.floor((start + end) / 2);
    if (markdownOffset(doc, middle, markdown, serializeDraft) < offset)
      start = middle + 1;
    else end = middle;
  }
  const character =
    start > range.start ? doc.textBetween(start - 1, start) : "";
  const rightOffset = markdownOffset(doc, start, markdown, serializeDraft);
  // Syntax before this character belongs to its left edge, not after the text.
  if (
    character &&
    offset < rightOffset &&
    markdown.slice(rightOffset - character.length, rightOffset) === character
  ) {
    start--;
  }
  return Selection.near(doc.resolve(start), 1).head;
}

function sourceSelection(
  doc: ProseMirrorNode,
  from: number,
  to: number,
  value: string,
  serializeDraft: SerializeDraft,
) {
  return TextSelection.between(
    doc.resolve(positionAtOffset(doc, from, value, serializeDraft)),
    doc.resolve(positionAtOffset(doc, to, value, serializeDraft)),
  );
}

/** A draft with only plain text can keep using the native textarea. */
export function hasFormattedComposerDraft(value: string) {
  return hasComposerFormatting(documentFromMarkdown(value).content);
}

/** Imports one clipboard slice at the selected Markdown offsets. */
export function insertFormattedPaste(
  value: string,
  from: number,
  to: number,
  html: string,
  text: string,
  referenceTokens: readonly string[] = [],
) {
  const serializeDraft: SerializeDraft = (doc, options) =>
    serialize(doc, referenceTokens, options?.probeMarker);
  const slice = composerClipboardSlice(html, text, true);
  if (!slice?.size) return null;
  const doc = documentFromMarkdown(value);
  let selection: Selection;
  if (from === 0 && to === value.length) {
    selection = new AllSelection(doc);
  } else {
    const marker = draftMarker(value);
    const start = positionInSource(doc, value, from, marker);
    const end = from === to ? start : positionInSource(doc, value, to, marker);
    if (start === undefined || end === undefined) return null;
    selection = TextSelection.between(doc.resolve(start), doc.resolve(end));
  }
  const state = editorState(doc, selection);
  const transaction = state.tr.replaceSelection(slice);
  const body = serializeDraft(transaction.doc);
  return {
    body,
    caret: markdownOffset(
      transaction.doc,
      transaction.selection.head,
      body,
      serializeDraft,
    ),
    state: state.apply(transaction),
  };
}

interface RichComposerEditorProps {
  attributes: Record<string, string>;
  initialState?: EditorState;
  onChange: (value: string, caret: number) => void;
  onClick: () => void;
  onFocus?: boolean;
  onKeyDown: (event: KeyboardEvent, input: ComposerTextInput) => void;
  onPaste: (event: ClipboardEvent, input: ComposerTextInput) => void;
  readOnly: boolean;
  referenceTokens: readonly string[];
  ref: Ref<ComposerTextInput>;
  value: string;
}

function editorInput(
  editor: EditorView,
  serializeDraft: SerializeDraft,
): ComposerTextInput {
  return {
    get readOnly() {
      return !editor.editable;
    },
    get value() {
      return serializeDraft(editor.state.doc);
    },
    get selectionStart() {
      const { doc, selection } = editor.state;
      return markdownOffset(
        doc,
        selection.from,
        serializeDraft(doc),
        serializeDraft,
      );
    },
    get selectionEnd() {
      const { doc, selection } = editor.state;
      return markdownOffset(
        doc,
        selection.to,
        serializeDraft(doc),
        serializeDraft,
      );
    },
    focus: () => editor.focus(),
    replaceReference(start, end, text, token) {
      const { doc, tr } = editor.state;
      const selection = sourceSelection(
        doc,
        start,
        end,
        serializeDraft(doc),
        serializeDraft,
      );
      const needsSpace = text.endsWith(" ");
      const inserted = tr
        .setSelection(selection)
        .insertText(needsSpace ? text.slice(0, -1) : text);
      const { $head } = inserted.selection;
      const cell =
        $head.parent.type === composerMarkdownSchema.nodes.table_cell ||
        $head.parent.type === composerMarkdownSchema.nodes.table_header;
      if (needsSpace || (cell && !$head.nodeAfter)) {
        const marks = $head
          .marks()
          .filter(
            (mark) =>
              !["strong", "em", "strike"].includes(mark.type.name) ||
              !!mark.isInSet($head.nodeAfter?.marks ?? []),
          );
        // Keep the separator editable outside closing emphasis markup.
        if ($head.nodeAfter?.text?.startsWith(" ")) {
          inserted.setSelection(
            TextSelection.create(inserted.doc, $head.pos + 1),
          );
        } else {
          inserted.replaceSelectionWith(
            doc.type.schema.text(" ", marks),
            false,
          );
        }
      }
      // Include the new token before React has committed its reference metadata.
      const serializeWithToken: SerializeDraft = (value, options) =>
        serializeDraft(value, { ...options, referenceToken: token });
      const body = serializeWithToken(inserted.doc);
      // Keep the live selection and text rather than re-parsing cell padding.
      editor.dispatch(inserted.setMeta("composerValue", true));
      return {
        body,
        cursor: markdownOffset(
          inserted.doc,
          inserted.selection.head,
          body,
          serializeWithToken,
        ),
      };
    },
    setSelectionRange(start, end) {
      const { doc, tr } = editor.state;
      editor.dispatch(
        tr.setSelection(
          sourceSelection(doc, start, end, serializeDraft(doc), serializeDraft),
        ),
      );
    },
  };
}

/** Edits formatted drafts while the composer continues to store Markdown. */
export function RichComposerEditor({
  attributes,
  initialState,
  onChange,
  onClick,
  onFocus,
  onKeyDown,
  onPaste,
  readOnly,
  referenceTokens,
  ref,
  value,
}: RichComposerEditorProps) {
  const host = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const initial = useRef({ value, state: initialState });
  const changed = useEffectEvent(onChange);
  const clicked = useEffectEvent(onClick);
  const keyDown = useEffectEvent(onKeyDown);
  const paste = useEffectEvent(onPaste);
  const getAttributes = useEffectEvent(() => attributes);
  const isEditable = useEffectEvent(() => !readOnly);
  const focusOnMount = useEffectEvent(() => onFocus);
  // Imperative editor reads use the reference metadata from the latest commit.
  const referenceTokensRef = useRef(referenceTokens);
  useLayoutEffect(() => {
    referenceTokensRef.current = referenceTokens;
  }, [referenceTokens]);
  const serializeDraft = useCallback<SerializeDraft>(
    (doc, options) =>
      serialize(
        doc,
        options?.referenceToken
          ? [...referenceTokensRef.current, options.referenceToken]
          : referenceTokensRef.current,
        options?.probeMarker,
      ),
    [],
  );

  useLayoutEffect(() => {
    const { state, value } = initial.current;
    const editor = new EditorView(host.current, {
      state: state ?? editorState(documentFromMarkdown(value)),
      attributes: getAttributes(),
      editable: () => isEditable(),
      transformPastedHTML: safeComposerClipboardHtml,
      handlePaste(editor, event) {
        const transfer = event.clipboardData;
        if (
          !transfer ||
          transfer.getData("text/html") ||
          editor.state.selection.$from.parent.type.spec.code
        )
          return false;
        const slice = composerClipboardSlice(
          "",
          transfer.getData("text/plain"),
        );
        if (!slice?.size) return false;
        editor.dispatch(
          editor.state.tr.replaceSelection(slice).setMeta("paste", true),
        );
        return true;
      },
      handleDOMEvents: {
        keydown(editor, event) {
          if (editor.composing || isImeComposition(event)) return false;
          if (
            event.key === "Enter" &&
            event.target instanceof HTMLAnchorElement
          ) {
            event.preventDefault();
            if (event.shiftKey && editor.editable) {
              // Tab focuses the link without moving the text caret.
              const link = event.target;
              const end = editor.posAtDOM(link, link.childNodes.length);
              const { doc, tr } = editor.state;
              editor.dispatch(
                tr.setSelection(TextSelection.near(doc.resolve(end))),
              );
              editor.focus();
              insertComposerLineBreak(editor.state, editor.dispatch, editor);
            }
            return true;
          }
          keyDown(event, editorInput(editor, serializeDraft));
          return event.defaultPrevented;
        },
        paste(editor, event) {
          paste(event, editorInput(editor, serializeDraft));
          return event.defaultPrevented;
        },
        click(_editor, event) {
          clicked();
          // A link is editable text inside a draft.
          if (event.target instanceof Element && event.target.closest("a")) {
            event.preventDefault();
            return true;
          }
          return false;
        },
      },
      dispatchTransaction(transaction) {
        const next = editor.state.apply(transaction);
        const body = serializeDraft(next.doc);
        if (
          transaction.docChanged &&
          body.length > TEAMHUB_MESSAGE_MAX_LENGTH &&
          body.length > serializeDraft(editor.state.doc).length
        )
          return;
        editor.updateState(next);
        if (transaction.docChanged && !transaction.getMeta("composerValue")) {
          changed(
            body,
            markdownOffset(next.doc, next.selection.head, body, serializeDraft),
          );
        }
      },
    });
    view.current = editor;
    if (focusOnMount()) editor.focus();
    return () => {
      view.current = null;
      editor.destroy();
    };
  }, [serializeDraft]);

  useImperativeHandle(ref, () => editorInput(view.current!, serializeDraft), [
    serializeDraft,
  ]);

  useLayoutEffect(() => {
    const editor = view.current;
    if (!editor || serializeDraft(editor.state.doc) === value) return;
    const doc = documentFromMarkdown(value);
    if (doc.eq(editor.state.doc)) return;
    editor.dispatch(
      editor.state.tr
        .replaceWith(0, editor.state.doc.content.size, doc.content)
        .setMeta("addToHistory", false)
        .setMeta("composerValue", true),
    );
  }, [serializeDraft, value]);

  useLayoutEffect(() => {
    view.current?.setProps({ attributes, editable: () => !readOnly });
  }, [attributes, readOnly]);

  return (
    <div
      className={cn(
        "message-composer-rich max-h-[400px] overflow-y-auto [&_.ProseMirror]:min-h-10 [&_.ProseMirror]:px-2 [&_.ProseMirror]:py-1.5",
        "[&_.ProseMirror]:whitespace-pre-wrap [&_.ProseMirror]:[overflow-wrap:anywhere] [&_.ProseMirror]:outline-none",
        "[&_.ProseMirror>*+*]:mt-2",
        "[&_ol]:list-decimal [&_ol]:ps-6 [&_ul]:list-disc [&_ul]:ps-6",
        "[&_h1]:text-xl [&_h2]:text-lg [&_h3]:text-base [&_:is(h1,h2,h3,h4,h5,h6)]:font-semibold",
        "[&_blockquote]:border-s-2 [&_blockquote]:border-border [&_blockquote]:ps-3 [&_blockquote]:text-muted-foreground",
        "[&_pre]:overflow-x-auto [&_pre]:rounded-md [&_pre]:bg-muted [&_pre]:p-2 [&_:not(pre)>code]:rounded-sm [&_:not(pre)>code]:bg-muted",
        "[&_table]:border-collapse [&_:is(td,th)]:border [&_:is(td,th)]:border-border [&_:is(td,th)]:px-2",
        "[&_hr]:my-2 [&_hr]:border-border",
        "[&_[data-composer-footnote-ref]]:text-app-link [&_[data-composer-footnote-definition]]:border-t [&_[data-composer-footnote-definition]]:border-border [&_[data-composer-footnote-definition]]:pt-1 [&_[data-composer-footnote-definition]]:text-sm",
        "[&_[data-placeholder]:has(>p:only-child>br:only-child)]:before:pointer-events-none",
        "[&_[data-placeholder]:has(>p:only-child>br:only-child)]:before:float-left",
        "[&_[data-placeholder]:has(>p:only-child>br:only-child)]:before:h-0",
        "[&_[data-placeholder]:has(>p:only-child>br:only-child)]:before:text-app-placeholder",
        "[&_[data-placeholder]:has(>p:only-child>br:only-child)]:before:content-[attr(data-placeholder)]",
      )}
      ref={host}
    />
  );
}

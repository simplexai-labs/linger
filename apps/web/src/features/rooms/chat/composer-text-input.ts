/** The input operations that are shared by the plain and formatted drafts. */
export interface ComposerTextInput extends Pick<
  HTMLTextAreaElement,
  "focus" | "readOnly" | "selectionEnd" | "selectionStart" | "value"
> {
  setSelectionRange(start: number, end: number): void;
  replaceReference?(
    start: number,
    end: number,
    text: string,
    token: string,
  ): { body: string; cursor: number };
}

/** Format a structured insertion in the active editor's own coordinate space. */
export function composerReferenceReplacement(
  input: ComposerTextInput | null,
  body: string,
  range: { start: number; end: number },
  replacement: { body: string; cursor: number },
  token: string,
) {
  if (!input?.replaceReference || input.value !== body) return replacement;
  return input.replaceReference(
    range.start,
    range.end,
    replacement.body.slice(range.start, replacement.cursor),
    token,
  );
}

/** The input operations that are shared by the plain and formatted drafts. */
export interface ComposerTextInput extends Pick<
  HTMLTextAreaElement,
  "focus" | "readOnly" | "selectionEnd" | "selectionStart" | "value"
> {
  setSelectionRange(start: number, end: number): void;
}

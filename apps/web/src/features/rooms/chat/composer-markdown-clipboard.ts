const blockMarkdown =
  /^ {0,3}(?:#{1,6}[ \t]+\S|>[ \t]*\S|[-*+][ \t]+\S|\d+[.)][ \t]+\S|[\x60~]{3,}|-{3,}[ \t]*$|\|.+\|)/m;
const linkOrFootnote = /\[[^[\]\r\n]+\]\(|\[\^[^[\]\r\n]+\]/;
const wordCharacter = /[\p{L}\p{N}_]/u;

function hasInlineDelimiters(line: string) {
  const open = new Set<string>();
  // This is just a linear precheck. The parser validates matching marks.
  for (const { 0: delimiter, index } of line.matchAll(/\*+|_+|~{2,}|\x60+/g)) {
    const before = line[index - 1] ?? " ";
    const after = line[index + delimiter.length] ?? " ";
    const kind = delimiter[0]!;
    if (
      open.has(kind) &&
      /\S/.test(before) &&
      (kind !== "_" || !wordCharacter.test(after))
    )
      return true;
    if (/\S/.test(after) && (kind !== "_" || !wordCharacter.test(before))) {
      open.add(kind);
    }
  }
  return false;
}

/** Plain clipboard text may be the Markdown source copied from a message. */
export function looksLikeComposerMarkdown(text: string) {
  return (
    blockMarkdown.test(text) ||
    linkOrFootnote.test(text) ||
    text.split(/\r?\n/).some(hasInlineDelimiters)
  );
}

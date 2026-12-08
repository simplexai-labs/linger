/** Plain clipboard text may be the Markdown source copied from a message. */
export function looksLikeComposerMarkdown(text: string) {
  return (
    /^ {0,3}(?:#{1,6}[ \t]+\S|>[ \t]*\S|[-*+][ \t]+\S|\d+[.)][ \t]+\S|[\x60~]{3,}|-{3,}[ \t]*$|\|.+\|)/m.test(
      text,
    ) ||
    /(\*{1,3}|~~|\x60)\S[^\r\n]*?\1|\[[^[\]\r\n]+\]\(|\[\^[^\]\r\n]+\]/u.test(
      text,
    ) ||
    /(?<![\p{L}\p{N}_])(_{1,3})(?!_)\S[^\r\n]*?(?<!\s)\1(?![\p{L}\p{N}_])/u.test(
      text,
    )
  );
}

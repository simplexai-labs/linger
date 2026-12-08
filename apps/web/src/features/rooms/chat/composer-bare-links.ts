import { isNonAsciiBoundary } from "./micromark-autolink-cjk-boundary";

const urlStart = /(?<![a-z\d_@])(?:https?:\/\/|www\.)/gi;
const urlEnd = /[\s<>"\x60]/;
const trailingPunctuation = /[.,!?;:]+$/;

/** Find visible URL ranges without changing the editable draft. */
export function findComposerBareLinks(text: string) {
  const starts = new RegExp(urlStart);
  const links: { start: number; end: number }[] = [];
  for (let match = starts.exec(text); match; match = starts.exec(text)) {
    const prefix = match[0];
    const start = match.index;
    let end = starts.lastIndex;
    let openParens = 0;
    let openBrackets = 0;
    for (; end < text.length; end++) {
      const character = text[end]!;
      if (urlEnd.test(character) || isNonAsciiBoundary(text.charCodeAt(end)))
        break;
      if (character === "(") openParens++;
      if (character === ")") {
        if (!openParens) break;
        openParens--;
      }
      if (character === "[") openBrackets++;
      if (character === "]") {
        if (!openBrackets) break;
        openBrackets--;
      }
    }
    starts.lastIndex = end;

    const url = text.slice(start, end).replace(trailingPunctuation, "");
    if (url.length <= prefix.length) continue;
    const www = prefix.endsWith(".");
    // A www-looking user name before @ does not make an email address a URL.
    if (www && url.split(/[/?#]/, 1)[0]?.includes("@")) continue;
    if (URL.canParse(www ? "http://" + url : url)) {
      links.push({ start, end: start + url.length });
    }
  }
  return links;
}

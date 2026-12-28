import { Converter } from "opencc-js/t2cn";

// Keep structured references and verbatim spans intact before Markdown rendering.
const verbatim =
  /(\[\[[^\]\n]+\]\]|`+[^`\n]+`+|\[[^\]\n]*\]\([^)\n]*\)|\b[a-z][a-z0-9+.-]*:\/\/[^\s<>]+|\p{Quotation_Mark}[^\p{Quotation_Mark}\n]+\p{Quotation_Mark})/iu;
let toSimplified: ((text: string) => string) | undefined;

function simplifyLine(text: string): string {
  const convert = (toSimplified ??= Converter({ from: "t", to: "cn" }));
  return text
    .split(verbatim)
    .map((part, i) => (i % 2 === 0 ? convert(part) : part))
    .join("");
}

/** A Wiki rewrite can carry old paragraphs alongside newly authored prose. */
export function proseForLanguage(language?: string) {
  return (text: string, previous?: unknown) => {
    if (language !== "zh-CN" || text === previous) return text;
    if (!text.includes("\n")) return simplifyLine(text);
    const kept = new Set(
      typeof previous === "string" ? previous.split("\n") : [],
    );
    return text
      .split(/(```[\s\S]*?```|~~~[\s\S]*?~~~|\n)/u)
      .map((line, i) => (i % 2 || kept.has(line) ? line : simplifyLine(line)))
      .join("");
  };
}

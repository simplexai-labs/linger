import { JSDOM, VirtualConsole } from "jsdom";

import { DocumentNormalizationError } from "./document-normalizer.js";

let parser: ReturnType<typeof createParser> | undefined;

function createParser() {
  const host = new JSDOM("", { virtualConsole: new VirtualConsole() });
  return new host.window.DOMParser();
}

export function svgToMarkdown(xml: string, filename?: string): string {
  let document: Document;
  try {
    // A window per archive entry stays retained until Node drains nextTick.
    // DOMParser creates lightweight documents without a window for each SVG.
    parser ??= createParser();
    document = parser.parseFromString(xml, "image/svg+xml");
  } catch {
    throw new DocumentNormalizationError("DOCUMENT_SOURCE_INVALID");
  }
  const root = document.documentElement;
  if (
    root.localName !== "svg" ||
    (root.namespaceURI !== null &&
      root.namespaceURI !== "http://www.w3.org/2000/svg")
  ) {
    throw new DocumentNormalizationError("DOCUMENT_SOURCE_INVALID");
  }
  for (const tag of ["script", "style"]) {
    for (const element of [...root.getElementsByTagNameNS("*", tag)]) {
      element.remove();
    }
  }
  // Explicit vertical positioning starts another text run. Keep a separator
  // without adding spaces around ordinary inline spans and punctuation.
  for (const span of root.getElementsByTagNameNS(root.namespaceURI, "tspan")) {
    const dy = Number.parseFloat(span.getAttribute("dy") ?? "0");
    if (span.hasAttribute("y") || (Number.isFinite(dy) && dy !== 0)) {
      span.prepend(" ");
    }
  }
  const heading = imageHeading(filename, "SVG");
  const pieces: string[] = [];
  for (const tag of ["title", "desc", "text"] as const) {
    for (const element of [
      ...root.getElementsByTagNameNS(root.namespaceURI, tag),
    ]) {
      const text = (element.textContent ?? "")
        .replace(/[ \t]+\n/gu, "\n")
        .replace(/[ \t]{2,}/gu, " ")
        .replace(/\n{3,}/gu, "\n\n")
        .trim();
      if (text) pieces.push(text);
      if (tag !== "text") element.remove();
    }
  }
  if (pieces.length > 0) {
    return `# ${heading}\n\n${pieces.join("\n\n")}`;
  }
  return `# ${heading}\n\n- Format: SVG`;
}

function imageHeading(filename: string | undefined, fallback: string): string {
  const base = filename?.split(/[/\\]/u).at(-1)?.trim();
  return (base && base.length > 0 ? base : fallback).replaceAll("\n", " ");
}

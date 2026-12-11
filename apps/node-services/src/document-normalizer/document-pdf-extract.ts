import { fileURLToPath } from "node:url";

import { getDocument } from "pdfjs-dist/legacy/build/pdf.mjs";
import type { TextItem } from "pdfjs-dist/types/src/display/api.js";

import {
  DocumentNormalizationError,
  MAX_DOCUMENT_PAGES,
} from "./document-normalizer.js";

const PDFJS_MODULE_URL = import.meta.resolve("pdfjs-dist/legacy/build/pdf.mjs");

// pdfjs-dist rejects factory base paths unless they end with a forward slash,
// while its Node loader passes `${baseUrl}${filename}` directly to fs.readFile.
export function pdfjsFactoryDirectoryUrl(directoryPath: string): string {
  const normalized = directoryPath.replaceAll("\\", "/");
  return normalized.endsWith("/") ? normalized : `${normalized}/`;
}

function resolvePdfjsAssetDirectory(relativeDirectory: string): string {
  return pdfjsFactoryDirectoryUrl(
    fileURLToPath(new URL(relativeDirectory, PDFJS_MODULE_URL)),
  );
}

function pdfTextSeparator(previous: TextItem, current: TextItem): string {
  if (
    previous.hasEOL ||
    /\s$/u.test(previous.str) ||
    /^\s/u.test(current.str) ||
    previous.dir === "ttb" ||
    current.dir === "ttb"
  ) {
    return "";
  }

  const [a, b, , , x, y] = previous.transform;
  const scale = Math.hypot(a, b);
  if (!Number.isFinite(scale) || scale === 0) return "";
  const dx = current.transform[4] - x;
  const dy = current.transform[5] - y;
  const along = (dx * a + dy * b) / scale;
  const across = Math.abs((dy * a - dx * b) / scale);

  // PDF.js uses these tolerances for tracking spaces and backward movement.
  const endGap = along - previous.width;
  const startGap = -(along + current.width);
  const trackingSpace = 0.102 * scale;
  if (across > Math.max(previous.height, current.height)) return "\n";
  // Touching runs within a line can change text rise or font, including RTL.
  if (Math.min(Math.abs(endGap), Math.abs(startGap)) <= trackingSpace) {
    return "";
  }
  const backwards = endGap < -0.2 * scale;
  if (backwards && across > 0.5 * Math.min(previous.height, current.height)) {
    return "\n";
  }
  return Math.max(endGap, startGap) > trackingSpace ? " " : "";
}

export async function extractPdfMarkdown(source: Uint8Array): Promise<string> {
  if (!Buffer.from(source.subarray(0, 1024)).includes(Buffer.from("%PDF-"))) {
    throw new DocumentNormalizationError("DOCUMENT_SOURCE_INVALID");
  }
  const loading = getDocument({
    data: Uint8Array.from(source),
    cMapPacked: true,
    cMapUrl: resolvePdfjsAssetDirectory("../../cmaps/"),
    standardFontDataUrl: resolvePdfjsAssetDirectory("../../standard_fonts/"),
    wasmUrl: resolvePdfjsAssetDirectory("../../wasm/"),
    disableFontFace: true,
    useSystemFonts: false,
    stopAtErrors: true,
  });
  try {
    const document = await loading.promise;
    if (document.numPages > MAX_DOCUMENT_PAGES) {
      throw new DocumentNormalizationError("DOCUMENT_SOURCE_TOO_LARGE");
    }
    const pages: string[] = [];
    for (let number = 1; number <= document.numPages; number++) {
      const page = await document.getPage(number);
      try {
        const content = await page.getTextContent();
        // Form XObjects and backward jumps can reset PDF.js's position tracking
        // without emitting a separator, unlike adjacent inline font changes.
        let previous: TextItem | undefined;
        const native = content.items
          .flatMap((item) => {
            if (!("str" in item)) return [];
            const separator =
              previous && item.str ? pdfTextSeparator(previous, item) : "";
            if (item.str || item.hasEOL) previous = item;
            return [separator, item.str, item.hasEOL ? "\n" : ""];
          })
          .join("")
          .replace(/ +\n/g, "\n")
          .trim();
        pages.push(native);
      } finally {
        page.cleanup();
      }
    }
    return pages.join("\n\n");
  } catch (error) {
    if (error instanceof DocumentNormalizationError) throw error;
    throw new DocumentNormalizationError("DOCUMENT_SOURCE_INVALID");
  } finally {
    await loading.destroy().catch(() => undefined);
  }
}

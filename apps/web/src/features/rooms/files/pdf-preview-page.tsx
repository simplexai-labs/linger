import { memo, useEffect, useLayoutEffect, useRef } from "react";
import type { PDFDocumentProxy } from "pdfjs-dist";

import { translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";
import { filePreviewMessages as m } from "./file-preview.messages";
import {
  computePdfPageScale,
  type PdfPageLayout,
  type PdfPageRange,
  type PdfPageSize,
} from "./pdf-preview-layout";

export interface PdfPageListProps {
  availableWidth: number;
  blob: Blob;
  document: PDFDocumentProxy;
  initialPage: number;
  initialRendered: boolean;
  onError: (blob: Blob, message: string) => void;
  onMeasured: (
    document: PDFDocumentProxy,
    pageNumber: number,
    size: PdfPageSize,
  ) => void;
  onRendered: (document: PDFDocumentProxy, pageNumber: number) => void;
  pageLayouts: readonly PdfPageLayout[];
  renderRange: PdfPageRange;
  scale: number;
}

export function PdfPageList({
  availableWidth,
  blob,
  document,
  initialPage,
  initialRendered,
  onError,
  onMeasured,
  onRendered,
  pageLayouts,
  renderRange,
  scale,
}: PdfPageListProps) {
  return (
    <div className="flex min-h-full w-max min-w-full flex-col items-center gap-4 p-6">
      {pageLayouts.map((layout) => {
        const shouldRender =
          (layout.pageNumber >= renderRange.start &&
            layout.pageNumber <= renderRange.end) ||
          (!initialRendered && layout.pageNumber === initialPage);
        return (
          <div
            className="relative shrink-0 bg-white shadow-sm"
            data-pdf-page={layout.pageNumber}
            key={layout.pageNumber}
            style={{ height: layout.height, width: layout.width }}
          >
            {shouldRender ? (
              <PdfPageCanvas
                availableWidth={availableWidth}
                blob={blob}
                document={document}
                onError={onError}
                onMeasured={onMeasured}
                onRendered={onRendered}
                pageNumber={layout.pageNumber}
                scale={scale}
              />
            ) : null}
          </div>
        );
      })}
    </div>
  );
}

interface PdfPageCanvasProps {
  availableWidth: number;
  blob: Blob;
  document: PDFDocumentProxy;
  onError: (blob: Blob, message: string) => void;
  onMeasured: (
    document: PDFDocumentProxy,
    pageNumber: number,
    size: PdfPageSize,
  ) => void;
  onRendered: (document: PDFDocumentProxy, pageNumber: number) => void;
  pageNumber: number;
  scale: number;
}

const PdfPageCanvas = memo(function PdfPageCanvas({
  availableWidth,
  blob,
  document,
  onError,
  onMeasured,
  onRendered,
  pageNumber,
  scale,
}: PdfPageCanvasProps) {
  const t = useT();
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const callbacksRef = useRef({ blob, onError, onMeasured, onRendered });

  useLayoutEffect(() => {
    callbacksRef.current = { blob, onError, onMeasured, onRendered };
  }, [blob, onError, onMeasured, onRendered]);

  useEffect(() => {
    const canvas = canvasRef.current;
    return () => {
      if (canvas) {
        canvas.width = 0;
        canvas.height = 0;
      }
    };
  }, []);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    let active = true;
    let renderTask: { cancel: () => void; promise: Promise<void> } | undefined;
    void document
      .getPage(pageNumber)
      .then((page) => {
        if (!active) return;
        const natural = page.getViewport({ scale: 1 });
        callbacksRef.current.onMeasured(document, pageNumber, {
          width: natural.width,
          height: natural.height,
        });
        const effectiveScale = computePdfPageScale(
          natural.width,
          availableWidth,
          scale,
        );
        const viewport = page.getViewport({ scale: effectiveScale });
        const pixelRatio = Math.min(window.devicePixelRatio || 1, 2);
        const context = canvas.getContext("2d", { alpha: false });
        if (!context) throw new Error(translate(m.canvasUnavailable));
        canvas.width = Math.floor(viewport.width * pixelRatio);
        canvas.height = Math.floor(viewport.height * pixelRatio);
        canvas.style.width = `${Math.floor(viewport.width)}px`;
        canvas.style.height = `${Math.floor(viewport.height)}px`;
        renderTask = page.render({
          canvas,
          canvasContext: context,
          transform:
            pixelRatio === 1 ? undefined : [pixelRatio, 0, 0, pixelRatio, 0, 0],
          viewport,
        });
        return renderTask.promise;
      })
      .then(() => {
        if (active) {
          callbacksRef.current.onRendered(document, pageNumber);
        }
      })
      .catch((renderError: unknown) => {
        if (
          !active ||
          (renderError instanceof Error &&
            renderError.name === "RenderingCancelledException")
        ) {
          return;
        }
        const message =
          renderError instanceof Error
            ? translate(m.pdfPageFailedDetail, { detail: renderError.message })
            : translate(m.pdfPageFailed);
        callbacksRef.current.onError(callbacksRef.current.blob, message);
      });
    return () => {
      active = false;
      renderTask?.cancel();
    };
  }, [availableWidth, document, pageNumber, scale]);

  return (
    <canvas
      aria-label={t(m.pdfPage, { page: pageNumber })}
      className="block"
      ref={canvasRef}
    />
  );
});

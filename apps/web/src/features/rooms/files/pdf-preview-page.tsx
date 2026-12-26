import { memo, useEffect, useLayoutEffect, useRef, useState } from "react";
import type { PDFDocumentProxy } from "pdfjs-dist";

import { Button } from "@/components/ui/button";
import { commonMessages } from "@/i18n/common.messages";
import { translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";
import { filePreviewMessages as m } from "./file-preview.messages";
import {
  computePdfPageScale,
  pdfPageGap,
  pdfViewportPadding,
  type PdfPageLayout,
  type PdfPageRange,
  type PdfPageSize,
} from "./pdf-preview-layout";

export interface PdfPageListProps {
  availableWidth: number;
  document: PDFDocumentProxy;
  initialPage: number;
  initialSettled: boolean;
  onMeasured: (
    document: PDFDocumentProxy,
    pageNumber: number,
    size: PdfPageSize,
  ) => void;
  onSettled: (document: PDFDocumentProxy, pageNumber: number) => void;
  pageLayouts: readonly PdfPageLayout[];
  renderRange: PdfPageRange;
  scale: number;
}

export function PdfPageList({
  availableWidth,
  document,
  initialPage,
  initialSettled,
  onMeasured,
  onSettled,
  pageLayouts,
  renderRange,
  scale,
}: PdfPageListProps) {
  return (
    <div
      className="flex min-h-full w-max min-w-full flex-col items-center"
      style={{ gap: pdfPageGap, padding: pdfViewportPadding }}
    >
      {pageLayouts.map((layout) => {
        const shouldRender =
          (layout.pageNumber >= renderRange.start &&
            layout.pageNumber <= renderRange.end) ||
          (!initialSettled && layout.pageNumber === initialPage);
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
                document={document}
                onMeasured={onMeasured}
                onSettled={onSettled}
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
  document: PDFDocumentProxy;
  onMeasured: (
    document: PDFDocumentProxy,
    pageNumber: number,
    size: PdfPageSize,
  ) => void;
  onSettled: (document: PDFDocumentProxy, pageNumber: number) => void;
  pageNumber: number;
  scale: number;
}

const PdfPageCanvas = memo(function PdfPageCanvas({
  availableWidth,
  document,
  onMeasured,
  onSettled,
  pageNumber,
  scale,
}: PdfPageCanvasProps) {
  const t = useT();
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const callbacksRef = useRef({ onMeasured, onSettled });
  const [retryCount, setRetryCount] = useState(0);
  const [pageFailure, setPageFailure] = useState<{
    document: PDFDocumentProxy;
    key: string;
    message: string;
  }>();

  const renderKey = `${availableWidth}:${scale}:${retryCount}`;
  const pageError =
    pageFailure &&
    pageFailure.document === document &&
    pageFailure.key === renderKey
      ? pageFailure.message
      : undefined;

  useLayoutEffect(() => {
    callbacksRef.current = { onMeasured, onSettled };
  }, [onMeasured, onSettled]);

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
        // Transparent context avoids flashing opaque black while pdfjs renders asynchronously.
        const context = canvas.getContext("2d");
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
          callbacksRef.current.onSettled(document, pageNumber);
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
        setPageFailure({ document, key: renderKey, message });
        callbacksRef.current.onSettled(document, pageNumber);
      });
    return () => {
      active = false;
      renderTask?.cancel();
    };
  }, [availableWidth, document, pageNumber, renderKey, scale]);

  return (
    <div className="relative h-full w-full">
      <canvas
        aria-label={t(m.pdfPage, { page: pageNumber })}
        className={pageError ? "hidden" : "block"}
        ref={canvasRef}
      />
      {pageError ? (
        <div className="flex h-full w-full overflow-auto p-3" role="alert">
          <div className="my-auto flex w-full flex-col items-center gap-2 text-center">
            <p className="max-w-sm text-sm text-app-danger">{pageError}</p>
            <Button
              onClick={() => setRetryCount((count) => count + 1)}
              size="compact"
              tone="ghost"
            >
              {t(commonMessages.retry)}
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  );
});

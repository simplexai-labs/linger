import { Spinner } from "@/components/ui/spinner";
import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useReducer,
  useRef,
  type UIEvent,
} from "react";
import {
  GlobalWorkerOptions,
  getDocument,
  type PDFDocumentLoadingTask,
  type PDFDocumentProxy,
} from "pdfjs-dist";
import pdfWorkerUrl from "pdfjs-dist/build/pdf.worker.min.mjs?url";

import { translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";
import type { ArtifactReadingPosition } from "./artifact-preview-cache";
import { filePreviewMessages as m } from "./file-preview.messages";
import { repairEscapedNewlinePdf } from "./pdf-preview-bytes";
import {
  clampPdfScale,
  computePdfPageLayouts,
  computePdfRenderRange,
  defaultPdfAvailableWidth,
  defaultPdfViewportHeight,
  findActivePdfPage,
  pdfViewportPadding,
  type PdfPageLayout,
  type PdfPageRange,
  type PdfPageSize,
} from "./pdf-preview-layout";
import { PdfPageList } from "./pdf-preview-page";
import {
  computeNextZoomScroll,
  createInitialPdfPreviewState,
  emptyPdfPageSizes,
  pdfPreviewReducer,
  resolveLoadedPdfDocument,
  type LoadedPdfDocument,
  type PdfPreviewAction,
  type PdfScrollCorrection,
} from "./pdf-preview-state";
import { PdfPreviewToolbar } from "./pdf-preview-toolbar";

GlobalWorkerOptions.workerSrc = pdfWorkerUrl;

const maxPdfPages = 500;

interface PendingProgrammaticScroll {
  scrollTop: number;
}

interface SavedScrollOffset {
  scrollLeft: number;
  scrollTop: number;
}

export interface PdfPreviewAdapterProps {
  blob: Blob;
  readingPosition?: ArtifactReadingPosition;
  filename: string;
  onError?: (message: string) => void;
}

export function PdfPreviewAdapter({
  blob,
  filename,
  onError,
  readingPosition,
}: PdfPreviewAdapterProps) {
  const t = useT();
  const onErrorRef = useRef(onError);
  const readingPositionRef = useRef(readingPosition);
  const viewportRef = useRef<HTMLDivElement>(null);
  const availableWidthRef = useRef(defaultPdfAvailableWidth);
  const viewportHeightRef = useRef(defaultPdfViewportHeight);
  const appliedCorrectionIdRef = useRef(0);
  const pendingProgrammaticScrollRef = useRef<PendingProgrammaticScroll | null>(
    null,
  );
  const lastVisibleScrollRef = useRef<SavedScrollOffset>({
    scrollLeft: readingPosition?.scrollLeft ?? 0,
    scrollTop: readingPosition?.scrollTop ?? 0,
  });
  const wasHiddenRef = useRef(false);
  const reportedErrorBlobRef = useRef<Blob | null>(null);

  const [state, dispatch] = useReducer(
    pdfPreviewReducer,
    readingPosition,
    createInitialPdfPreviewState,
  );

  const activeDocument =
    state.loadedDocument?.blob === blob ? state.loadedDocument : undefined;
  const document = activeDocument?.document;
  const error =
    state.errorState?.blob === blob ? state.errorState.message : undefined;
  const initialRendered = Boolean(
    activeDocument && state.renderedDocument === activeDocument.document,
  );
  const rendering = !activeDocument || !initialRendered;
  const pageSizes =
    activeDocument && state.measuredPages?.document === activeDocument.document
      ? state.measuredPages.sizes
      : emptyPdfPageSizes;

  useLayoutEffect(() => {
    onErrorRef.current = onError;
    readingPositionRef.current = readingPosition;
    availableWidthRef.current = state.availableWidth;
    viewportHeightRef.current = state.viewportHeight;
  }, [onError, readingPosition, state.availableWidth, state.viewportHeight]);

  usePdfViewportResize({
    appliedCorrectionIdRef,
    dispatch,
    lastVisibleScrollRef,
    viewportRef,
    wasHiddenRef,
  });
  usePdfDocumentLoad({
    availableWidthRef,
    blob,
    dispatch,
    onErrorRef,
    readingPositionRef,
    reportedErrorBlobRef,
    viewportHeightRef,
  });

  const pageLayouts = useMemo(() => {
    if (!activeDocument) return [];
    return computePdfPageLayouts(
      activeDocument.document.numPages,
      activeDocument.defaultPageSize,
      pageSizes,
      state.availableWidth,
      state.scale,
    );
  }, [activeDocument, pageSizes, state.availableWidth, state.scale]);

  const renderRange = useMemo(
    () =>
      computePdfRenderRange(
        pageLayouts,
        state.scrollTopForWindow,
        state.viewportHeight,
      ),
    [pageLayouts, state.scrollTopForWindow, state.viewportHeight],
  );

  usePdfScrollAnchor({
    appliedCorrectionIdRef,
    lastVisibleScrollRef,
    pendingProgrammaticScrollRef,
    readingPositionRef,
    scrollCorrection: state.scrollCorrection,
    viewportRef,
    wasHiddenRef,
  });

  const handlePageMeasured = useCallback(
    (
      measuredDoc: PDFDocumentProxy,
      measuredPage: number,
      size: PdfPageSize,
    ) => {
      dispatch({
        appliedCorrectionId: appliedCorrectionIdRef.current,
        document: measuredDoc,
        pageNumber: measuredPage,
        scrollTop: wasHiddenRef.current
          ? lastVisibleScrollRef.current.scrollTop
          : (viewportRef.current?.scrollTop ?? 0),
        size,
        type: "pageMeasured",
      });
    },
    [],
  );

  const handlePageRendered = useCallback(
    (renderedDoc: PDFDocumentProxy, renderedPage: number) => {
      dispatch({
        document: renderedDoc,
        pageNumber: renderedPage,
        type: "pageRendered",
      });
    },
    [],
  );

  const handlePageError = useCallback((failedBlob: Blob, message: string) => {
    dispatch({ blob: failedBlob, message, type: "loadError" });
    if (reportedErrorBlobRef.current !== failedBlob) {
      reportedErrorBlobRef.current = failedBlob;
      onErrorRef.current?.(message);
    }
  }, []);

  const { changePage, changeScale, clearProgrammaticScroll, handleScroll } =
    usePdfViewportHandlers({
      activeDocument,
      availableWidth: state.availableWidth,
      dispatch,
      error,
      initialRendered,
      lastVisibleScrollRef,
      pageLayouts,
      pageNumber: state.pageNumber,
      pageSizes,
      pendingProgrammaticScrollRef,
      readingPosition,
      renderRange,
      scale: state.scale,
      viewportHeight: state.viewportHeight,
      viewportRef,
      wasHiddenRef,
    });

  return (
    <section
      aria-label={t(m.pdfPreview, { name: filename })}
      className="flex h-full min-h-[420px] flex-col bg-app-surface-soft"
      role="document"
    >
      <PdfPreviewToolbar
        numPages={document?.numPages}
        onChangePage={changePage}
        onChangeScale={changeScale}
        pageNumber={state.pageNumber}
        scale={state.scale}
      />
      <div className="relative flex min-h-0 flex-1 flex-col">
        <div
          className="min-h-0 flex-1 overflow-auto"
          onPointerDown={clearProgrammaticScroll}
          onScroll={handleScroll}
          onWheel={clearProgrammaticScroll}
          ref={viewportRef}
        >
          {error ? (
            <p
              className="m-auto max-w-md px-6 py-10 text-center text-sm text-app-danger"
              role="alert"
            >
              {error}
            </p>
          ) : activeDocument ? (
            <PdfPageList
              availableWidth={state.availableWidth}
              blob={blob}
              document={activeDocument.document}
              initialPage={activeDocument.initialPage}
              initialRendered={initialRendered}
              onError={handlePageError}
              onMeasured={handlePageMeasured}
              onRendered={handlePageRendered}
              pageLayouts={pageLayouts}
              renderRange={renderRange}
              scale={state.scale}
            />
          ) : null}
        </div>
        {rendering && !error ? (
          <div
            className="absolute inset-0 flex items-center justify-center gap-2 bg-app-surface-soft/80 text-sm text-app-subtle"
            role="status"
          >
            <Spinner size={16} />
            {t(m.renderingPdf)}
          </div>
        ) : null}
      </div>
    </section>
  );
}

function usePdfViewportHandlers({
  activeDocument,
  availableWidth,
  dispatch,
  error,
  initialRendered,
  lastVisibleScrollRef,
  pageLayouts,
  pageNumber,
  pageSizes,
  pendingProgrammaticScrollRef,
  readingPosition,
  renderRange,
  scale,
  viewportHeight,
  viewportRef,
  wasHiddenRef,
}: {
  activeDocument?: LoadedPdfDocument;
  availableWidth: number;
  dispatch: (action: PdfPreviewAction) => void;
  error?: string;
  initialRendered: boolean;
  lastVisibleScrollRef: { current: SavedScrollOffset };
  pageLayouts: readonly PdfPageLayout[];
  pageNumber: number;
  pageSizes: Readonly<Record<number, PdfPageSize>>;
  pendingProgrammaticScrollRef: { current: PendingProgrammaticScroll | null };
  readingPosition?: ArtifactReadingPosition;
  renderRange: PdfPageRange;
  scale: number;
  viewportHeight: number;
  viewportRef: { current: HTMLDivElement | null };
  wasHiddenRef: { current: boolean };
}) {
  function clearProgrammaticScroll() {
    pendingProgrammaticScrollRef.current = null;
  }

  function changePage(rawNext: number) {
    if (!activeDocument) return;
    const next = Math.min(
      activeDocument.document.numPages,
      Math.max(1, rawNext),
    );
    const targetLayout = pageLayouts[next - 1];
    const targetTop = Math.max(
      0,
      (targetLayout?.top ?? pdfViewportPadding) - pdfViewportPadding,
    );
    const host = viewportRef.current;
    let appliedScrollTop = targetTop;
    if (host) {
      const previousScrollTop = host.scrollTop;
      host.scrollTop = targetTop;
      appliedScrollTop = host.scrollTop;
      if (host.scrollTop !== previousScrollTop) {
        pendingProgrammaticScrollRef.current = { scrollTop: host.scrollTop };
      }
      lastVisibleScrollRef.current = {
        scrollLeft: host.scrollLeft,
        scrollTop: appliedScrollTop,
      };
    } else {
      lastVisibleScrollRef.current = {
        scrollLeft: lastVisibleScrollRef.current.scrollLeft,
        scrollTop: appliedScrollTop,
      };
    }
    if (readingPosition) {
      readingPosition.pageNumber = next;
      readingPosition.scrollTop = appliedScrollTop;
    }
    dispatch({
      pageNumber: next,
      scrollTopForWindow: appliedScrollTop,
      type: "navigatePage",
    });
  }

  function changeScale(rawNext: number) {
    const nextScale = clampPdfScale(rawNext);
    if (nextScale === scale) return;
    if (activeDocument && viewportRef.current) {
      const nextZoomScroll = computeNextZoomScroll({
        activeDocument,
        availableWidth,
        host: viewportRef.current,
        nextScale,
        pageLayouts,
        pageSizes,
        scale,
        viewportHeight,
      });
      if (readingPosition) {
        readingPosition.scale = nextScale;
        readingPosition.scrollTop = nextZoomScroll.scrollTop;
        readingPosition.scrollLeft = nextZoomScroll.scrollLeft;
      }
      dispatch({
        scale: nextScale,
        scrollLeft: nextZoomScroll.scrollLeft,
        scrollTop: nextZoomScroll.scrollTop,
        type: "changeScale",
      });
      return;
    }
    if (readingPosition) {
      readingPosition.scale = nextScale;
    }
    dispatch({ scale: nextScale, type: "changeScale" });
  }

  function handleScroll(event: UIEvent<HTMLDivElement>) {
    if (
      wasHiddenRef.current ||
      !activeDocument ||
      error ||
      pageLayouts.length === 0
    ) {
      return;
    }
    const host = event.currentTarget;
    const nextScrollTop = host.scrollTop;
    const nextScrollLeft = host.scrollLeft;
    const effectiveHeight =
      host.clientHeight > 0 ? host.clientHeight : viewportHeight;

    lastVisibleScrollRef.current = {
      scrollLeft: nextScrollLeft,
      scrollTop: nextScrollTop,
    };

    if (readingPosition && initialRendered) {
      readingPosition.scrollTop = nextScrollTop;
      readingPosition.scrollLeft = nextScrollLeft;
    }

    const nextRange = computePdfRenderRange(
      pageLayouts,
      nextScrollTop,
      effectiveHeight,
    );
    const scrollTopForWindow =
      nextRange.start !== renderRange.start || nextRange.end !== renderRange.end
        ? nextScrollTop
        : undefined;

    const pending = pendingProgrammaticScrollRef.current;
    if (pending) {
      pendingProgrammaticScrollRef.current = null;
      if (Math.abs(nextScrollTop - pending.scrollTop) <= 2) {
        if (scrollTopForWindow !== undefined) {
          dispatch({ scrollTopForWindow, type: "scrollSync" });
        }
        return;
      }
    }

    const nextPage = findActivePdfPage(
      pageLayouts,
      nextScrollTop,
      effectiveHeight,
    );
    if (readingPosition && initialRendered) {
      readingPosition.pageNumber = nextPage;
    }
    if (nextPage !== pageNumber || scrollTopForWindow !== undefined) {
      dispatch({
        pageNumber: nextPage,
        scrollTopForWindow,
        type: "scrollSync",
      });
    }
  }

  return { changePage, changeScale, clearProgrammaticScroll, handleScroll };
}

function usePdfScrollAnchor({
  appliedCorrectionIdRef,
  lastVisibleScrollRef,
  pendingProgrammaticScrollRef,
  readingPositionRef,
  scrollCorrection,
  viewportRef,
  wasHiddenRef,
}: {
  appliedCorrectionIdRef: { current: number };
  lastVisibleScrollRef: { current: SavedScrollOffset };
  pendingProgrammaticScrollRef: { current: PendingProgrammaticScroll | null };
  readingPositionRef: { current: ArtifactReadingPosition | undefined };
  scrollCorrection?: PdfScrollCorrection;
  viewportRef: { current: HTMLDivElement | null };
  wasHiddenRef: { current: boolean };
}) {
  useLayoutEffect(() => {
    const host = viewportRef.current;
    if (
      !host ||
      !scrollCorrection ||
      appliedCorrectionIdRef.current === scrollCorrection.id
    ) {
      return;
    }
    appliedCorrectionIdRef.current = scrollCorrection.id;
    const previousScrollTop = host.scrollTop;
    host.scrollTop = scrollCorrection.scrollTop;
    if (scrollCorrection.scrollLeft !== undefined) {
      host.scrollLeft = scrollCorrection.scrollLeft;
    }
    lastVisibleScrollRef.current = {
      scrollLeft:
        scrollCorrection.scrollLeft ?? lastVisibleScrollRef.current.scrollLeft,
      scrollTop: scrollCorrection.scrollTop,
    };
    if (!wasHiddenRef.current && host.scrollTop !== previousScrollTop) {
      pendingProgrammaticScrollRef.current = { scrollTop: host.scrollTop };
    }
    if (scrollCorrection.persistReadingPosition && readingPositionRef.current) {
      readingPositionRef.current.scrollTop = wasHiddenRef.current
        ? scrollCorrection.scrollTop
        : host.scrollTop;
      if (scrollCorrection.scrollLeft !== undefined) {
        readingPositionRef.current.scrollLeft = wasHiddenRef.current
          ? scrollCorrection.scrollLeft
          : host.scrollLeft;
      }
    }
  }, [
    appliedCorrectionIdRef,
    lastVisibleScrollRef,
    pendingProgrammaticScrollRef,
    readingPositionRef,
    scrollCorrection,
    viewportRef,
    wasHiddenRef,
  ]);
}

function usePdfDocumentLoad({
  availableWidthRef,
  blob,
  dispatch,
  onErrorRef,
  readingPositionRef,
  reportedErrorBlobRef,
  viewportHeightRef,
}: {
  availableWidthRef: { current: number };
  blob: Blob;
  dispatch: (action: PdfPreviewAction) => void;
  onErrorRef: { current: ((message: string) => void) | undefined };
  readingPositionRef: { current: ArtifactReadingPosition | undefined };
  reportedErrorBlobRef: { current: Blob | null };
  viewportHeightRef: { current: number };
}) {
  useEffect(() => {
    let active = true;
    let task: PDFDocumentLoadingTask | undefined;
    reportedErrorBlobRef.current = null;
    void blob
      .arrayBuffer()
      .then((data) => {
        if (!active) return undefined;
        task = getDocument({
          data: new Uint8Array(repairEscapedNewlinePdf(data)),
          stopAtErrors: true,
          useWorkerFetch: false,
        });
        return task.promise;
      })
      .then(async (nextDocument) => {
        if (!nextDocument) return;
        if (!active) {
          void task?.destroy();
          return;
        }
        if (nextDocument.numPages > maxPdfPages) {
          void task?.destroy();
          throw new Error(translate(m.pdfTooManyPages, { max: maxPdfPages }));
        }
        if (nextDocument.numPages < 1) {
          void task?.destroy();
          throw new Error(translate(m.pdfPreviewFailed));
        }
        const resolved = await resolveLoadedPdfDocument(
          blob,
          nextDocument,
          availableWidthRef.current,
          viewportHeightRef.current,
          readingPositionRef.current,
        );
        if (!active) {
          void task?.destroy();
          return;
        }
        dispatch({
          loadedDocument: resolved.loadedDocument,
          pageNumber: resolved.initialPage,
          scale: resolved.initialScale,
          scrollTopForWindow: resolved.initialScrollTop,
          type: "documentLoaded",
        });
      })
      .catch((loadError: unknown) => {
        if (!active) return;
        const message =
          loadError instanceof Error
            ? translate(m.pdfPreviewFailedDetail, { detail: loadError.message })
            : translate(m.pdfPreviewFailed);
        dispatch({ blob, message, type: "loadError" });
        if (reportedErrorBlobRef.current !== blob) {
          reportedErrorBlobRef.current = blob;
          onErrorRef.current?.(message);
        }
      });
    return () => {
      active = false;
      void task?.destroy();
      dispatch({ blob, type: "documentUnloaded" });
    };
  }, [
    availableWidthRef,
    blob,
    dispatch,
    onErrorRef,
    readingPositionRef,
    reportedErrorBlobRef,
    viewportHeightRef,
  ]);
}

function usePdfViewportResize({
  appliedCorrectionIdRef,
  dispatch,
  lastVisibleScrollRef,
  viewportRef,
  wasHiddenRef,
}: {
  appliedCorrectionIdRef: { current: number };
  dispatch: (action: PdfPreviewAction) => void;
  lastVisibleScrollRef: { current: SavedScrollOffset };
  viewportRef: { current: HTMLDivElement | null };
  wasHiddenRef: { current: boolean };
}) {
  useEffect(() => {
    const host = viewportRef.current;
    if (!host || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(([entry]) => {
      if (!entry) return;
      const rectWidth = entry.contentRect.width;
      const rectHeight = entry.contentRect.height;
      // Sidebar hosts keep inactive file tabs mounted with `display: none`,
      // which resets DOM scrollTop to 0 and emits a 0x0 ResizeObserver entry.
      if (
        rectWidth <= 0 ||
        (typeof rectHeight === "number" && rectHeight <= 0)
      ) {
        wasHiddenRef.current = true;
        return;
      }
      const restoredFromHidden = wasHiddenRef.current;
      wasHiddenRef.current = false;
      const availableWidth = Math.round(Math.max(280, rectWidth - 48));
      const viewportHeight =
        typeof rectHeight === "number" && rectHeight > 0
          ? Math.round(rectHeight)
          : undefined;
      dispatch({
        appliedCorrectionId: appliedCorrectionIdRef.current,
        availableWidth,
        clientHeight: host.clientHeight,
        restoredFromHidden,
        scrollLeft: restoredFromHidden
          ? lastVisibleScrollRef.current.scrollLeft
          : host.scrollLeft,
        scrollTop: restoredFromHidden
          ? lastVisibleScrollRef.current.scrollTop
          : host.scrollTop,
        type: "viewportResized",
        viewportHeight,
      });
    });
    observer.observe(host);
    return () => observer.disconnect();
  }, [
    appliedCorrectionIdRef,
    dispatch,
    lastVisibleScrollRef,
    viewportRef,
    wasHiddenRef,
  ]);
}

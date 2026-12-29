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
  computeAvailablePdfWidth,
  computePdfRenderRange,
  findActivePdfPage,
  getPdfPageScrollTop,
  type PdfPageLayout,
  type PdfPageRange,
  type PdfPageSize,
} from "./pdf-preview-layout";
import { PdfPageList } from "./pdf-preview-page";
import {
  computeNextZoomScroll,
  createInitialPdfPreviewState,
  getPdfStateLayouts,
  pdfPreviewReducer,
  syncPdfReadingPosition,
  type PdfPreviewAction,
  type PdfScrollCorrection,
} from "./pdf-preview-state";
import { PdfPreviewToolbar } from "./pdf-preview-toolbar";

GlobalWorkerOptions.workerSrc = pdfWorkerUrl;

const maxPdfPages = 500;

interface ScrollTracker {
  appliedCorrectionId: number;
  explicitNavigationGuard: { scrollLeft: number; scrollTop: number } | null;
  lastVisible: { scrollLeft: number; scrollTop: number };
  wasHidden: boolean;
}

class PdfLoadError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "PdfLoadError";
  }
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
  const viewportRef = useRef<HTMLDivElement>(null);
  const onErrorRef = useRef(onError);
  const readingPositionRef = useRef(readingPosition);
  const reportedErrorBlobRef = useRef<Blob | null>(null);
  const scrollTrackerRef = useRef<ScrollTracker>({
    appliedCorrectionId: 0,
    explicitNavigationGuard: null,
    lastVisible: {
      scrollLeft: readingPosition?.scrollLeft ?? 0,
      scrollTop: readingPosition?.scrollTop ?? 0,
    },
    wasHidden: false,
  });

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
  const initialSettled = Boolean(
    activeDocument && state.settledDocument === activeDocument.document,
  );
  const rendering = !activeDocument || !initialSettled;

  useLayoutEffect(() => {
    onErrorRef.current = onError;
    readingPositionRef.current = readingPosition;
  }, [onError, readingPosition]);

  usePdfViewportResize(viewportRef, scrollTrackerRef, dispatch);
  usePdfDocumentLoad({
    blob,
    dispatch,
    onErrorRef,
    readingPositionRef,
    reportedErrorBlobRef,
  });

  const pageLayouts = useMemo(
    () =>
      activeDocument
        ? getPdfStateLayouts({
            availableWidth: state.availableWidth,
            loadedDocument: activeDocument,
            measuredPages: state.measuredPages,
            scale: state.scale,
          })
        : [],
    [activeDocument, state.availableWidth, state.measuredPages, state.scale],
  );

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
    dispatch,
    pageLayouts,
    pageNumber: state.pageNumber,
    readingPositionRef,
    renderRange,
    scrollCorrection: state.scrollCorrection,
    scrollTrackerRef,
    viewportHeight: state.viewportHeight,
    viewportRef,
  });

  const handlePageMeasured = useCallback(
    (
      measuredDoc: PDFDocumentProxy,
      measuredPage: number,
      size: PdfPageSize,
    ) => {
      const tracker = scrollTrackerRef.current;
      dispatch({
        appliedCorrectionId: tracker.appliedCorrectionId,
        document: measuredDoc,
        pageNumber: measuredPage,
        scrollTop: tracker.wasHidden
          ? tracker.lastVisible.scrollTop
          : (viewportRef.current?.scrollTop ?? 0),
        size,
        type: "pageMeasured",
      });
    },
    [],
  );

  const handlePageSettled = useCallback(
    (settledDoc: PDFDocumentProxy, settledPage: number) => {
      dispatch({
        document: settledDoc,
        pageNumber: settledPage,
        type: "pageSettled",
      });
    },
    [],
  );

  function clearNavigationGuard() {
    scrollTrackerRef.current.explicitNavigationGuard = null;
  }

  function changePage(rawNext: number) {
    if (!document) return;
    const next = Math.min(document.numPages, Math.max(1, rawNext));
    const targetTop = getPdfPageScrollTop(pageLayouts, next);
    const host = viewportRef.current;
    const tracker = scrollTrackerRef.current;
    let appliedScrollTop = targetTop;
    let appliedScrollLeft = tracker.lastVisible.scrollLeft;
    if (host) {
      const previousScrollTop = host.scrollTop;
      host.scrollTop = targetTop;
      appliedScrollTop = host.scrollTop;
      appliedScrollLeft = host.scrollLeft;
      if (host.scrollTop !== previousScrollTop) {
        tracker.explicitNavigationGuard = {
          scrollLeft: appliedScrollLeft,
          scrollTop: appliedScrollTop,
        };
      }
    }
    tracker.lastVisible = {
      scrollLeft: appliedScrollLeft,
      scrollTop: appliedScrollTop,
    };
    syncPdfReadingPosition(readingPosition, {
      pageLayouts,
      pageNumber: next,
      scrollLeft: appliedScrollLeft,
      scrollTop: appliedScrollTop,
    });
    dispatch({
      pageNumber: next,
      scrollTopForWindow: appliedScrollTop,
      type: "navigatePage",
    });
  }

  function changeScale(rawNext: number) {
    const nextScale = clampPdfScale(rawNext);
    if (nextScale === state.scale) return;
    if (activeDocument && viewportRef.current) {
      const nextZoomScroll = computeNextZoomScroll({
        host: viewportRef.current,
        nextScale,
        pageLayouts,
        state,
      });
      syncPdfReadingPosition(readingPosition, { scale: nextScale });
      dispatch({
        scale: nextScale,
        scrollLeft: nextZoomScroll.scrollLeft,
        scrollTop: nextZoomScroll.scrollTop,
        type: "changeScale",
      });
      return;
    }
    syncPdfReadingPosition(readingPosition, { scale: nextScale });
    dispatch({ scale: nextScale, type: "changeScale" });
  }

  function handleScroll(event: UIEvent<HTMLDivElement>) {
    if (!activeDocument || error || pageLayouts.length === 0) return;
    syncPdfViewportScroll({
      dispatch,
      host: event.currentTarget,
      initialSettled,
      pageLayouts,
      pageNumber: state.pageNumber,
      readingPosition,
      renderRange,
      tracker: scrollTrackerRef.current,
      viewportHeight: state.viewportHeight,
    });
  }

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
          onPointerDown={clearNavigationGuard}
          onScroll={handleScroll}
          onWheel={clearNavigationGuard}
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
              document={activeDocument.document}
              initialPage={activeDocument.initialPage}
              initialSettled={initialSettled}
              onMeasured={handlePageMeasured}
              onSettled={handlePageSettled}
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

function syncPdfViewportScroll({
  dispatch,
  host,
  initialSettled,
  pageLayouts,
  pageNumber,
  readingPosition,
  renderRange,
  tracker,
  viewportHeight,
}: {
  dispatch: (action: PdfPreviewAction) => void;
  host: HTMLDivElement;
  initialSettled: boolean;
  pageLayouts: readonly PdfPageLayout[];
  pageNumber: number;
  readingPosition?: ArtifactReadingPosition;
  renderRange: PdfPageRange;
  tracker: ScrollTracker;
  viewportHeight: number;
}) {
  if (tracker.wasHidden || !initialSettled) return;
  const nextScrollTop = host.scrollTop;
  const nextScrollLeft = host.scrollLeft;
  const effectiveHeight =
    host.clientHeight > 0 ? host.clientHeight : viewportHeight;

  tracker.lastVisible = {
    scrollLeft: nextScrollLeft,
    scrollTop: nextScrollTop,
  };

  const nextRange = computePdfRenderRange(
    pageLayouts,
    nextScrollTop,
    effectiveHeight,
  );
  const scrollTopForWindow =
    nextRange.start !== renderRange.start || nextRange.end !== renderRange.end
      ? nextScrollTop
      : undefined;

  const guard = tracker.explicitNavigationGuard;
  if (guard) {
    tracker.explicitNavigationGuard = null;
    if (
      Math.abs(nextScrollTop - guard.scrollTop) <= 2 &&
      Math.abs(nextScrollLeft - guard.scrollLeft) <= 2
    ) {
      syncPdfReadingPosition(readingPosition, {
        pageLayouts,
        pageNumber,
        scrollLeft: nextScrollLeft,
        scrollTop: nextScrollTop,
      });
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
  syncPdfReadingPosition(readingPosition, {
    pageLayouts,
    pageNumber: nextPage,
    scrollLeft: nextScrollLeft,
    scrollTop: nextScrollTop,
  });
  dispatch({
    clearPendingRestore: true,
    pageNumber: nextPage,
    scrollTopForWindow,
    type: "scrollSync",
  });
}

function usePdfScrollAnchor({
  dispatch,
  pageLayouts,
  pageNumber,
  readingPositionRef,
  renderRange,
  scrollCorrection,
  scrollTrackerRef,
  viewportHeight,
  viewportRef,
}: {
  dispatch: (action: PdfPreviewAction) => void;
  pageLayouts: readonly PdfPageLayout[];
  pageNumber: number;
  readingPositionRef: { current: ArtifactReadingPosition | undefined };
  renderRange: PdfPageRange;
  scrollCorrection?: PdfScrollCorrection;
  scrollTrackerRef: { current: ScrollTracker };
  viewportHeight: number;
  viewportRef: { current: HTMLDivElement | null };
}) {
  useLayoutEffect(() => {
    const host = viewportRef.current;
    const tracker = scrollTrackerRef.current;
    if (
      !host ||
      !scrollCorrection ||
      tracker.appliedCorrectionId === scrollCorrection.id
    ) {
      return;
    }
    tracker.appliedCorrectionId = scrollCorrection.id;
    const previousScrollTop = host.scrollTop;
    const previousScrollLeft = host.scrollLeft;
    const priorVisibleScrollTop = tracker.lastVisible.scrollTop;
    const priorVisibleScrollLeft = tracker.lastVisible.scrollLeft;
    host.scrollTop = scrollCorrection.scrollTop;
    if (scrollCorrection.scrollLeft !== undefined) {
      host.scrollLeft = scrollCorrection.scrollLeft;
    }

    const effectiveScrollTop = tracker.wasHidden
      ? scrollCorrection.scrollTop
      : host.scrollTop;
    const effectiveScrollLeft =
      scrollCorrection.scrollLeft !== undefined
        ? tracker.wasHidden
          ? scrollCorrection.scrollLeft
          : host.scrollLeft
        : tracker.wasHidden
          ? tracker.lastVisible.scrollLeft
          : host.scrollLeft;
    tracker.lastVisible = {
      scrollLeft: effectiveScrollLeft,
      scrollTop: effectiveScrollTop,
    };

    const effectiveHeight =
      !tracker.wasHidden && host.clientHeight > 0
        ? host.clientHeight
        : viewportHeight;
    const reconciledPage =
      !scrollCorrection.preservePageNumber && pageLayouts.length > 0
        ? findActivePdfPage(pageLayouts, effectiveScrollTop, effectiveHeight)
        : pageNumber;

    if (
      scrollCorrection.preservePageNumber &&
      !tracker.wasHidden &&
      (host.scrollTop !== previousScrollTop ||
        host.scrollLeft !== previousScrollLeft ||
        host.scrollTop !== priorVisibleScrollTop ||
        host.scrollLeft !== priorVisibleScrollLeft)
    ) {
      tracker.explicitNavigationGuard = {
        scrollLeft: host.scrollLeft,
        scrollTop: host.scrollTop,
      };
    }

    if (scrollCorrection.persistReadingPosition) {
      syncPdfReadingPosition(readingPositionRef.current, {
        pageLayouts,
        pageNumber: reconciledPage,
        scrollLeft:
          scrollCorrection.scrollLeft !== undefined
            ? effectiveScrollLeft
            : undefined,
        scrollTop: effectiveScrollTop,
      });
    }

    if (!scrollCorrection.preservePageNumber && pageLayouts.length > 0) {
      const nextRange = computePdfRenderRange(
        pageLayouts,
        effectiveScrollTop,
        effectiveHeight,
      );
      const scrollTopForWindow =
        nextRange.start !== renderRange.start ||
        nextRange.end !== renderRange.end
          ? effectiveScrollTop
          : undefined;
      if (reconciledPage !== pageNumber || scrollTopForWindow !== undefined) {
        dispatch({
          pageNumber: reconciledPage,
          scrollTopForWindow,
          type: "scrollSync",
        });
      }
    }
  }, [
    dispatch,
    pageLayouts,
    pageNumber,
    readingPositionRef,
    renderRange.end,
    renderRange.start,
    scrollCorrection,
    scrollTrackerRef,
    viewportHeight,
    viewportRef,
  ]);
}

function usePdfDocumentLoad({
  blob,
  dispatch,
  onErrorRef,
  readingPositionRef,
  reportedErrorBlobRef,
}: {
  blob: Blob;
  dispatch: (action: PdfPreviewAction) => void;
  onErrorRef: { current: ((message: string) => void) | undefined };
  readingPositionRef: { current: ArtifactReadingPosition | undefined };
  reportedErrorBlobRef: { current: Blob | null };
}) {
  useEffect(() => {
    let active = true;
    let task: PDFDocumentLoadingTask | undefined;
    let destroyed = false;
    function destroyTask() {
      if (destroyed || !task) return;
      destroyed = true;
      void task.destroy();
    }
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
          destroyTask();
          return;
        }
        if (nextDocument.numPages > maxPdfPages) {
          destroyTask();
          throw new Error(translate(m.pdfTooManyPages, { max: maxPdfPages }));
        }
        if (nextDocument.numPages < 1) {
          destroyTask();
          throw new PdfLoadError(translate(m.pdfPreviewFailed));
        }
        const firstPage = await nextDocument.getPage(1);
        if (!active) {
          destroyTask();
          return;
        }
        const natural = firstPage.getViewport({ scale: 1 });
        dispatch({
          blob,
          defaultPageSize: { height: natural.height, width: natural.width },
          document: nextDocument,
          readingPosition: readingPositionRef.current,
          type: "documentLoaded",
        });
      })
      .catch((loadError: unknown) => {
        destroyTask();
        if (!active) return;
        const message =
          loadError instanceof PdfLoadError
            ? loadError.message
            : loadError instanceof Error
              ? translate(m.pdfPreviewFailedDetail, {
                  detail: loadError.message,
                })
              : translate(m.pdfPreviewFailed);
        dispatch({ blob, message, type: "loadError" });
        if (reportedErrorBlobRef.current !== blob) {
          reportedErrorBlobRef.current = blob;
          onErrorRef.current?.(message);
        }
      });
    return () => {
      active = false;
      destroyTask();
      dispatch({ blob, type: "documentUnloaded" });
    };
  }, [blob, dispatch, onErrorRef, readingPositionRef, reportedErrorBlobRef]);
}

function usePdfViewportResize(
  viewportRef: { current: HTMLDivElement | null },
  scrollTrackerRef: { current: ScrollTracker },
  dispatch: (action: PdfPreviewAction) => void,
) {
  useLayoutEffect(() => {
    const host = viewportRef.current;
    if (!host) return;
    // Seed live layout dimensions synchronously before documentLoaded commits.
    if (host.clientWidth > 0) {
      dispatch({
        appliedCorrectionId: scrollTrackerRef.current.appliedCorrectionId,
        availableWidth: computeAvailablePdfWidth(host.clientWidth),
        clientHeight: host.clientHeight,
        restoredFromHidden: false,
        scrollLeft: host.scrollLeft,
        scrollTop: host.scrollTop,
        type: "viewportResized",
        viewportHeight:
          host.clientHeight > 0 ? Math.round(host.clientHeight) : undefined,
      });
    }
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(([entry]) => {
      if (!entry) return;
      const rectWidth = entry.contentRect.width;
      const rectHeight = entry.contentRect.height;
      const tracker = scrollTrackerRef.current;
      // Sidebar hosts keep inactive file tabs mounted with `display: none`,
      // which resets DOM scrollTop to 0 and emits a 0x0 ResizeObserver entry.
      if (
        rectWidth <= 0 ||
        (typeof rectHeight === "number" && rectHeight <= 0)
      ) {
        tracker.wasHidden = true;
        return;
      }
      const restoredFromHidden = tracker.wasHidden;
      tracker.wasHidden = false;
      dispatch({
        appliedCorrectionId: tracker.appliedCorrectionId,
        availableWidth: computeAvailablePdfWidth(rectWidth),
        clientHeight: host.clientHeight,
        restoredFromHidden,
        scrollLeft: restoredFromHidden
          ? tracker.lastVisible.scrollLeft
          : host.scrollLeft,
        scrollTop: restoredFromHidden
          ? tracker.lastVisible.scrollTop
          : host.scrollTop,
        type: "viewportResized",
        viewportHeight:
          typeof rectHeight === "number" && rectHeight > 0
            ? Math.round(rectHeight)
            : undefined,
      });
    });
    observer.observe(host);
    return () => observer.disconnect();
  }, [dispatch, scrollTrackerRef, viewportRef]);
}

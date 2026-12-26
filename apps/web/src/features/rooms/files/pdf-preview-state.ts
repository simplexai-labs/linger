import type { PDFDocumentProxy } from "pdfjs-dist";

import type { ArtifactReadingPosition } from "./artifact-preview-cache";
import {
  clampPdfScale,
  computeAnchoredPdfScrollTop,
  computeMeasuredPdfScrollTop,
  computePdfPageLayouts,
  computePdfPageOffsetRatio,
  defaultPdfAvailableWidth,
  defaultPdfViewportHeight,
  findActivePdfPage,
  getPdfPageScrollTop,
  resolvePdfPageOffsetScrollTop,
  type PdfPageLayout,
  type PdfPageSize,
} from "./pdf-preview-layout";

const emptyPdfPageSizes: Readonly<Record<number, PdfPageSize>> = {};

export interface LoadedPdfDocument {
  blob: Blob;
  defaultPageSize: PdfPageSize;
  document: PDFDocumentProxy;
  initialPage: number;
}

export interface PdfScrollCorrection {
  id: number;
  persistReadingPosition: boolean;
  preservePageNumber: boolean;
  scrollLeft?: number;
  scrollTop: number;
}

export interface PendingPdfPageRestore {
  offsetRatio: number;
  pageNumber: number;
}

export interface PdfPreviewState {
  availableWidth: number;
  errorState?: { blob: Blob; message: string };
  loadedDocument?: LoadedPdfDocument;
  measuredPages?: {
    document: PDFDocumentProxy;
    sizes: Record<number, PdfPageSize>;
  };
  nextCorrectionId: number;
  pageNumber: number;
  pendingPageRestore?: PendingPdfPageRestore;
  scale: number;
  scrollCorrection?: PdfScrollCorrection;
  scrollTopForWindow: number;
  settledDocument?: PDFDocumentProxy;
  viewportHeight: number;
}

export type PdfPreviewAction =
  | {
      type: "documentLoaded";
      blob: Blob;
      defaultPageSize: PdfPageSize;
      document: PDFDocumentProxy;
      readingPosition?: ArtifactReadingPosition;
    }
  | { type: "documentUnloaded"; blob: Blob }
  | { type: "loadError"; blob: Blob; message: string }
  | {
      type: "pageMeasured";
      appliedCorrectionId: number;
      document: PDFDocumentProxy;
      pageNumber: number;
      scrollTop: number;
      size: PdfPageSize;
    }
  | { type: "pageSettled"; document: PDFDocumentProxy; pageNumber: number }
  | { type: "navigatePage"; pageNumber: number; scrollTopForWindow: number }
  | {
      type: "changeScale";
      scale: number;
      scrollLeft?: number;
      scrollTop?: number;
    }
  | {
      type: "scrollSync";
      clearPendingRestore?: boolean;
      pageNumber?: number;
      scrollTopForWindow?: number;
    }
  | {
      type: "viewportResized";
      appliedCorrectionId: number;
      availableWidth: number;
      clientHeight: number;
      restoredFromHidden: boolean;
      scrollLeft: number;
      scrollTop: number;
      viewportHeight?: number;
    };

export function createInitialPdfPreviewState(
  readingPosition?: ArtifactReadingPosition,
): PdfPreviewState {
  return {
    availableWidth: defaultPdfAvailableWidth,
    nextCorrectionId: 1,
    pageNumber: readingPosition?.pageNumber ?? 1,
    scale: clampPdfScale(readingPosition?.scale ?? 1),
    scrollTopForWindow: readingPosition?.scrollTop ?? 0,
    viewportHeight: defaultPdfViewportHeight,
  };
}

export function getPdfStateLayouts(
  state: Pick<
    PdfPreviewState,
    "availableWidth" | "loadedDocument" | "measuredPages" | "scale"
  >,
  overrides?: {
    availableWidth?: number;
    pageSizes?: Readonly<Record<number, PdfPageSize>>;
    scale?: number;
  },
): PdfPageLayout[] {
  const loaded = state.loadedDocument;
  if (!loaded) return [];
  const sizes =
    overrides?.pageSizes ??
    (state.measuredPages?.document === loaded.document
      ? state.measuredPages.sizes
      : emptyPdfPageSizes);
  return computePdfPageLayouts(
    loaded.document.numPages,
    loaded.defaultPageSize,
    sizes,
    overrides?.availableWidth ?? state.availableWidth,
    overrides?.scale ?? state.scale,
  );
}

export function syncPdfReadingPosition(
  readingPosition: ArtifactReadingPosition | undefined,
  {
    pageLayouts,
    pageNumber,
    scale,
    scrollLeft,
    scrollTop,
  }: {
    pageLayouts?: readonly PdfPageLayout[];
    pageNumber?: number;
    scale?: number;
    scrollLeft?: number;
    scrollTop?: number;
  },
) {
  if (!readingPosition) return;
  if (pageNumber !== undefined) readingPosition.pageNumber = pageNumber;
  if (scale !== undefined) readingPosition.scale = scale;
  if (scrollTop !== undefined) readingPosition.scrollTop = scrollTop;
  if (scrollLeft !== undefined) readingPosition.scrollLeft = scrollLeft;
  const activePage = pageNumber ?? readingPosition.pageNumber;
  if (
    pageLayouts &&
    pageLayouts.length > 0 &&
    activePage !== undefined &&
    scrollTop !== undefined
  ) {
    readingPosition.pageOffsetRatio = computePdfPageOffsetRatio(
      pageLayouts,
      activePage,
      scrollTop,
    );
  }
}

export function computeNextZoomScroll({
  host,
  nextScale,
  pageLayouts,
  state,
}: {
  host: HTMLDivElement;
  nextScale: number;
  pageLayouts: readonly PdfPageLayout[];
  state: PdfPreviewState;
}): { scrollLeft: number; scrollTop: number } {
  const effectiveHeight =
    host.clientHeight > 0 ? host.clientHeight : state.viewportHeight;
  const nextLayouts = getPdfStateLayouts(state, { scale: nextScale });
  const scrollTop = computeAnchoredPdfScrollTop(
    pageLayouts,
    nextLayouts,
    host.scrollTop,
    effectiveHeight,
  );
  const scrollLeft =
    host.scrollLeft > 0 && host.clientWidth > 0
      ? Math.max(
          0,
          Math.round(
            ((host.scrollLeft + host.clientWidth / 2) * nextScale) /
              state.scale -
              host.clientWidth / 2,
          ),
        )
      : 0;
  return { scrollLeft, scrollTop };
}

function resolveBaseScrollTop(
  state: PdfPreviewState,
  appliedCorrectionId: number,
  fallbackScrollTop: number,
) {
  return state.scrollCorrection &&
    state.scrollCorrection.id > appliedCorrectionId
    ? state.scrollCorrection.scrollTop
    : fallbackScrollTop;
}

export function pdfPreviewReducer(
  state: PdfPreviewState,
  action: PdfPreviewAction,
): PdfPreviewState {
  switch (action.type) {
    case "documentLoaded": {
      const initialPage = Math.min(
        action.document.numPages,
        Math.max(1, action.readingPosition?.pageNumber ?? 1),
      );
      const initialScale = clampPdfScale(action.readingPosition?.scale ?? 1);
      const initialLayouts = computePdfPageLayouts(
        action.document.numPages,
        action.defaultPageSize,
        emptyPdfPageSizes,
        state.availableWidth,
        initialScale,
      );
      const savedOffsetRatio = action.readingPosition?.pageOffsetRatio;
      const savedScrollTop = action.readingPosition?.scrollTop;
      const hasOffsetRatio =
        savedOffsetRatio !== undefined && savedOffsetRatio > 0;
      const canReuseSavedScrollTop =
        savedScrollTop !== undefined &&
        savedScrollTop > 0 &&
        findActivePdfPage(
          initialLayouts,
          savedScrollTop,
          state.viewportHeight,
        ) === initialPage;
      const initialScrollTop = hasOffsetRatio
        ? resolvePdfPageOffsetScrollTop(
            initialLayouts,
            initialPage,
            savedOffsetRatio,
          )
        : canReuseSavedScrollTop
          ? savedScrollTop
          : initialPage > 1
            ? getPdfPageScrollTop(initialLayouts, initialPage)
            : 0;
      const initialScrollLeft = action.readingPosition?.scrollLeft ?? 0;
      const pendingPageRestore =
        hasOffsetRatio && initialPage > 1
          ? { offsetRatio: savedOffsetRatio, pageNumber: initialPage }
          : undefined;

      return {
        ...state,
        errorState: undefined,
        loadedDocument: {
          blob: action.blob,
          defaultPageSize: action.defaultPageSize,
          document: action.document,
          initialPage,
        },
        measuredPages: undefined,
        nextCorrectionId: state.nextCorrectionId + 1,
        pageNumber: initialPage,
        pendingPageRestore,
        scale: initialScale,
        scrollCorrection: {
          id: state.nextCorrectionId,
          persistReadingPosition: false,
          preservePageNumber: true,
          scrollLeft: initialScrollLeft,
          scrollTop: initialScrollTop,
        },
        scrollTopForWindow: initialScrollTop,
        settledDocument: undefined,
      };
    }
    case "documentUnloaded":
      if (state.loadedDocument?.blob !== action.blob) return state;
      return {
        ...state,
        loadedDocument: undefined,
        measuredPages: undefined,
        pendingPageRestore: undefined,
        settledDocument: undefined,
      };
    case "loadError": {
      const sameError = state.errorState?.blob === action.blob;
      const staleDocument = state.loadedDocument?.blob === action.blob;
      if (sameError && !staleDocument) return state;
      return {
        ...state,
        errorState: sameError
          ? state.errorState
          : { blob: action.blob, message: action.message },
        loadedDocument: staleDocument ? undefined : state.loadedDocument,
        measuredPages: staleDocument ? undefined : state.measuredPages,
        pendingPageRestore: staleDocument
          ? undefined
          : state.pendingPageRestore,
        settledDocument: staleDocument ? undefined : state.settledDocument,
      };
    }
    case "pageMeasured": {
      const loaded = state.loadedDocument;
      if (!loaded || loaded.document !== action.document) return state;
      const currentSizes =
        state.measuredPages?.document === action.document
          ? state.measuredPages.sizes
          : {};
      const existing =
        currentSizes[action.pageNumber] ?? loaded.defaultPageSize;
      const sizeUnchanged =
        Math.abs(existing.width - action.size.width) < 0.5 &&
        Math.abs(existing.height - action.size.height) < 0.5;
      const isPendingRestoreTarget =
        state.pendingPageRestore?.pageNumber === action.pageNumber;
      if (sizeUnchanged) {
        return isPendingRestoreTarget
          ? { ...state, pendingPageRestore: undefined }
          : state;
      }

      const nextSizes = { ...currentSizes, [action.pageNumber]: action.size };
      const prevLayouts = getPdfStateLayouts(state, {
        pageSizes: currentSizes,
      });
      const nextLayouts = getPdfStateLayouts(state, { pageSizes: nextSizes });
      const baseScrollTop = resolveBaseScrollTop(
        state,
        action.appliedCorrectionId,
        action.scrollTop,
      );
      const nextScrollTop = isPendingRestoreTarget
        ? resolvePdfPageOffsetScrollTop(
            nextLayouts,
            action.pageNumber,
            state.pendingPageRestore!.offsetRatio,
          )
        : computeMeasuredPdfScrollTop(prevLayouts, nextLayouts, baseScrollTop);
      const shifted = nextScrollTop !== baseScrollTop;
      return {
        ...state,
        measuredPages: { document: action.document, sizes: nextSizes },
        nextCorrectionId: shifted
          ? state.nextCorrectionId + 1
          : state.nextCorrectionId,
        pendingPageRestore: isPendingRestoreTarget
          ? undefined
          : state.pendingPageRestore,
        scrollCorrection: shifted
          ? {
              id: state.nextCorrectionId,
              persistReadingPosition: true,
              preservePageNumber: true,
              scrollTop: nextScrollTop,
            }
          : state.scrollCorrection,
        scrollTopForWindow: shifted ? nextScrollTop : state.scrollTopForWindow,
      };
    }
    case "pageSettled":
      if (
        state.settledDocument === action.document ||
        state.loadedDocument?.document !== action.document
      ) {
        return state;
      }
      if (
        action.pageNumber !== state.loadedDocument.initialPage &&
        action.pageNumber !== state.pageNumber
      ) {
        return state;
      }
      return {
        ...state,
        settledDocument: action.document,
      };
    case "navigatePage":
      return {
        ...state,
        pageNumber: action.pageNumber,
        pendingPageRestore: undefined,
        scrollTopForWindow: action.scrollTopForWindow,
      };
    case "changeScale":
      return {
        ...state,
        nextCorrectionId:
          action.scrollTop !== undefined
            ? state.nextCorrectionId + 1
            : state.nextCorrectionId,
        pendingPageRestore: undefined,
        scale: action.scale,
        scrollCorrection:
          action.scrollTop !== undefined
            ? {
                id: state.nextCorrectionId,
                persistReadingPosition: true,
                preservePageNumber: false,
                scrollLeft: action.scrollLeft,
                scrollTop: action.scrollTop,
              }
            : state.scrollCorrection,
        scrollTopForWindow: action.scrollTop ?? state.scrollTopForWindow,
      };
    case "scrollSync": {
      const nextPage = action.pageNumber ?? state.pageNumber;
      const nextScrollTop =
        action.scrollTopForWindow ?? state.scrollTopForWindow;
      const nextPendingRestore = action.clearPendingRestore
        ? undefined
        : state.pendingPageRestore;
      if (
        nextPage === state.pageNumber &&
        nextScrollTop === state.scrollTopForWindow &&
        nextPendingRestore === state.pendingPageRestore
      ) {
        return state;
      }
      return {
        ...state,
        pageNumber: nextPage,
        pendingPageRestore: nextPendingRestore,
        scrollTopForWindow: nextScrollTop,
      };
    }
    case "viewportResized": {
      const nextHeight = action.viewportHeight ?? state.viewportHeight;
      const widthChanged = action.availableWidth !== state.availableWidth;
      const heightChanged = nextHeight !== state.viewportHeight;
      if (!widthChanged && !heightChanged && !action.restoredFromHidden) {
        return state;
      }

      if (!state.loadedDocument) {
        return {
          ...state,
          availableWidth: action.availableWidth,
          viewportHeight: nextHeight,
        };
      }

      const baseScrollTop = resolveBaseScrollTop(
        state,
        action.appliedCorrectionId,
        action.scrollTop,
      );

      if (state.pendingPageRestore) {
        const nextLayouts = getPdfStateLayouts(state, {
          availableWidth: action.availableWidth,
        });
        const nextScrollTop = resolvePdfPageOffsetScrollTop(
          nextLayouts,
          state.pendingPageRestore.pageNumber,
          state.pendingPageRestore.offsetRatio,
        );
        return {
          ...state,
          availableWidth: action.availableWidth,
          nextCorrectionId: state.nextCorrectionId + 1,
          scrollCorrection: {
            id: state.nextCorrectionId,
            persistReadingPosition: false,
            preservePageNumber: true,
            scrollLeft: action.restoredFromHidden
              ? action.scrollLeft
              : undefined,
            scrollTop: nextScrollTop,
          },
          scrollTopForWindow: nextScrollTop,
          viewportHeight: nextHeight,
        };
      }

      if (widthChanged && baseScrollTop > 0) {
        const prevLayouts = getPdfStateLayouts(state);
        const nextLayouts = getPdfStateLayouts(state, {
          availableWidth: action.availableWidth,
        });
        const effectiveHeight =
          action.clientHeight > 0 ? action.clientHeight : nextHeight;
        const nextScrollTop = computeAnchoredPdfScrollTop(
          prevLayouts,
          nextLayouts,
          baseScrollTop,
          effectiveHeight,
        );
        return {
          ...state,
          availableWidth: action.availableWidth,
          nextCorrectionId: state.nextCorrectionId + 1,
          scrollCorrection: {
            id: state.nextCorrectionId,
            persistReadingPosition: true,
            preservePageNumber: false,
            scrollLeft: action.restoredFromHidden
              ? action.scrollLeft
              : undefined,
            scrollTop: nextScrollTop,
          },
          scrollTopForWindow: nextScrollTop,
          viewportHeight: nextHeight,
        };
      }

      if (action.restoredFromHidden) {
        return {
          ...state,
          availableWidth: action.availableWidth,
          nextCorrectionId: state.nextCorrectionId + 1,
          scrollCorrection: {
            id: state.nextCorrectionId,
            persistReadingPosition: true,
            preservePageNumber: !widthChanged && !heightChanged,
            scrollLeft: action.scrollLeft,
            scrollTop: baseScrollTop,
          },
          scrollTopForWindow: baseScrollTop,
          viewportHeight: nextHeight,
        };
      }

      if (
        (heightChanged && baseScrollTop > 0) ||
        ((widthChanged || heightChanged) && state.pageNumber !== 1)
      ) {
        return {
          ...state,
          availableWidth: action.availableWidth,
          nextCorrectionId: state.nextCorrectionId + 1,
          scrollCorrection: {
            id: state.nextCorrectionId,
            persistReadingPosition: true,
            preservePageNumber: false,
            scrollTop: baseScrollTop,
          },
          scrollTopForWindow: baseScrollTop,
          viewportHeight: nextHeight,
        };
      }

      return {
        ...state,
        availableWidth: action.availableWidth,
        scrollTopForWindow: baseScrollTop,
        viewportHeight: nextHeight,
      };
    }
  }
}

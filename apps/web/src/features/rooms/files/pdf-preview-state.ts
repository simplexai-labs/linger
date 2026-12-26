import type { PDFDocumentProxy } from "pdfjs-dist";

import type { ArtifactReadingPosition } from "./artifact-preview-cache";
import {
  clampPdfScale,
  computeAnchoredPdfScrollTop,
  computeMeasuredPdfScrollTop,
  computePdfPageLayouts,
  defaultPdfAvailableWidth,
  defaultPdfViewportHeight,
  findActivePdfPage,
  pdfViewportPadding,
  type PdfPageLayout,
  type PdfPageSize,
} from "./pdf-preview-layout";

export const emptyPdfPageSizes: Readonly<Record<number, PdfPageSize>> = {};

export interface LoadedPdfDocument {
  blob: Blob;
  defaultPageSize: PdfPageSize;
  document: PDFDocumentProxy;
  initialPage: number;
  initialScrollLeft: number;
  initialScrollTop: number;
}

export interface PdfScrollCorrection {
  id: number;
  persistReadingPosition: boolean;
  scrollLeft?: number;
  scrollTop: number;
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
  renderedDocument?: PDFDocumentProxy;
  scale: number;
  scrollCorrection?: PdfScrollCorrection;
  scrollTopForWindow: number;
  viewportHeight: number;
}

export type PdfPreviewAction =
  | {
      type: "documentLoaded";
      loadedDocument: LoadedPdfDocument;
      pageNumber: number;
      scale: number;
      scrollTopForWindow: number;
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
  | { type: "pageRendered"; document: PDFDocumentProxy; pageNumber: number }
  | { type: "navigatePage"; pageNumber: number; scrollTopForWindow: number }
  | {
      type: "changeScale";
      scale: number;
      scrollLeft?: number;
      scrollTop?: number;
    }
  | {
      type: "scrollSync";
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

function resolveBaseScrollTop(
  state: PdfPreviewState,
  appliedCorrectionId: number,
  domScrollTop: number,
) {
  return state.scrollCorrection &&
    state.scrollCorrection.id > appliedCorrectionId
    ? state.scrollCorrection.scrollTop
    : domScrollTop;
}

export function pdfPreviewReducer(
  state: PdfPreviewState,
  action: PdfPreviewAction,
): PdfPreviewState {
  switch (action.type) {
    case "documentLoaded":
      return {
        ...state,
        errorState: undefined,
        loadedDocument: action.loadedDocument,
        measuredPages: undefined,
        nextCorrectionId: state.nextCorrectionId + 1,
        pageNumber: action.pageNumber,
        renderedDocument: undefined,
        scale: action.scale,
        scrollCorrection: {
          id: state.nextCorrectionId,
          persistReadingPosition: false,
          scrollLeft: action.loadedDocument.initialScrollLeft,
          scrollTop: action.loadedDocument.initialScrollTop,
        },
        scrollTopForWindow: action.scrollTopForWindow,
      };
    case "documentUnloaded":
      if (state.loadedDocument?.blob !== action.blob) return state;
      return {
        ...state,
        loadedDocument: undefined,
        measuredPages: undefined,
        renderedDocument: undefined,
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
        renderedDocument: staleDocument ? undefined : state.renderedDocument,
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
      if (
        Math.abs(existing.width - action.size.width) < 0.5 &&
        Math.abs(existing.height - action.size.height) < 0.5
      ) {
        return state;
      }
      const nextSizes = { ...currentSizes, [action.pageNumber]: action.size };
      const prevLayouts = computePdfPageLayouts(
        loaded.document.numPages,
        loaded.defaultPageSize,
        currentSizes,
        state.availableWidth,
        state.scale,
      );
      const nextLayouts = computePdfPageLayouts(
        loaded.document.numPages,
        loaded.defaultPageSize,
        nextSizes,
        state.availableWidth,
        state.scale,
      );
      const baseScrollTop = resolveBaseScrollTop(
        state,
        action.appliedCorrectionId,
        action.scrollTop,
      );
      const nextScrollTop = computeMeasuredPdfScrollTop(
        prevLayouts,
        nextLayouts,
        baseScrollTop,
      );
      const shifted = nextScrollTop !== baseScrollTop;
      return {
        ...state,
        measuredPages: { document: action.document, sizes: nextSizes },
        nextCorrectionId: shifted
          ? state.nextCorrectionId + 1
          : state.nextCorrectionId,
        scrollCorrection: shifted
          ? {
              id: state.nextCorrectionId,
              persistReadingPosition: true,
              scrollTop: nextScrollTop,
            }
          : state.scrollCorrection,
        scrollTopForWindow: shifted ? nextScrollTop : state.scrollTopForWindow,
      };
    }
    case "pageRendered":
      if (
        state.renderedDocument === action.document ||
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
        renderedDocument: action.document,
      };
    case "navigatePage":
      return {
        ...state,
        pageNumber: action.pageNumber,
        scrollTopForWindow: action.scrollTopForWindow,
      };
    case "changeScale":
      return {
        ...state,
        nextCorrectionId:
          action.scrollTop !== undefined
            ? state.nextCorrectionId + 1
            : state.nextCorrectionId,
        scale: action.scale,
        scrollCorrection:
          action.scrollTop !== undefined
            ? {
                id: state.nextCorrectionId,
                persistReadingPosition: true,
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
      if (
        nextPage === state.pageNumber &&
        nextScrollTop === state.scrollTopForWindow
      ) {
        return state;
      }
      return {
        ...state,
        pageNumber: nextPage,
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

      const loaded = state.loadedDocument;
      if (!loaded) {
        return {
          ...state,
          availableWidth: action.availableWidth,
          viewportHeight: nextHeight,
        };
      }

      const baseScrollTop = action.restoredFromHidden
        ? action.scrollTop
        : resolveBaseScrollTop(
            state,
            action.appliedCorrectionId,
            action.scrollTop,
          );

      if (widthChanged && baseScrollTop > 0) {
        const currentSizes =
          state.measuredPages?.document === loaded.document
            ? state.measuredPages.sizes
            : emptyPdfPageSizes;
        const prevLayouts = computePdfPageLayouts(
          loaded.document.numPages,
          loaded.defaultPageSize,
          currentSizes,
          state.availableWidth,
          state.scale,
        );
        const nextLayouts = computePdfPageLayouts(
          loaded.document.numPages,
          loaded.defaultPageSize,
          currentSizes,
          action.availableWidth,
          state.scale,
        );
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
            scrollLeft: action.scrollLeft,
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

export async function resolveLoadedPdfDocument(
  blob: Blob,
  nextDocument: PDFDocumentProxy,
  availableWidth: number,
  viewportHeight: number,
  readingPosition?: ArtifactReadingPosition,
): Promise<{
  initialPage: number;
  initialScale: number;
  initialScrollTop: number;
  loadedDocument: LoadedPdfDocument;
}> {
  const firstPage = await nextDocument.getPage(1);
  const natural = firstPage.getViewport({ scale: 1 });
  const defaultPageSize: PdfPageSize = {
    width: natural.width,
    height: natural.height,
  };
  const initialPage = Math.min(
    nextDocument.numPages,
    Math.max(1, readingPosition?.pageNumber ?? 1),
  );
  const initialScale = clampPdfScale(readingPosition?.scale ?? 1);
  const initialLayouts = computePdfPageLayouts(
    nextDocument.numPages,
    defaultPageSize,
    emptyPdfPageSizes,
    availableWidth,
    initialScale,
  );
  const savedScrollTop = readingPosition?.scrollTop;
  // Shared readingPosition objects can be reopened at a different viewport width
  // (e.g. Room sidebar vs full-page document view). Reuse pixel scrollTop only
  // when it still resolves to initialPage at the current layout; otherwise jump
  // directly to initialPage so the viewport and toolbar indicator stay in sync.
  const canReuseSavedScrollTop =
    savedScrollTop !== undefined &&
    savedScrollTop > 0 &&
    findActivePdfPage(initialLayouts, savedScrollTop, viewportHeight) ===
      initialPage;
  const initialScrollTop = canReuseSavedScrollTop
    ? savedScrollTop
    : initialPage > 1
      ? Math.max(
          0,
          (initialLayouts[initialPage - 1]?.top ?? pdfViewportPadding) -
            pdfViewportPadding,
        )
      : 0;
  return {
    initialPage,
    initialScale,
    initialScrollTop,
    loadedDocument: {
      blob,
      defaultPageSize,
      document: nextDocument,
      initialPage,
      initialScrollLeft: readingPosition?.scrollLeft ?? 0,
      initialScrollTop,
    },
  };
}

export function computeNextZoomScroll({
  activeDocument,
  availableWidth,
  host,
  nextScale,
  pageLayouts,
  pageSizes,
  scale,
  viewportHeight,
}: {
  activeDocument: LoadedPdfDocument;
  availableWidth: number;
  host: HTMLDivElement;
  nextScale: number;
  pageLayouts: readonly PdfPageLayout[];
  pageSizes: Readonly<Record<number, PdfPageSize>>;
  scale: number;
  viewportHeight: number;
}): { scrollLeft: number; scrollTop: number } {
  const effectiveHeight =
    host.clientHeight > 0 ? host.clientHeight : viewportHeight;
  const nextLayouts = computePdfPageLayouts(
    activeDocument.document.numPages,
    activeDocument.defaultPageSize,
    pageSizes,
    availableWidth,
    nextScale,
  );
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
            ((host.scrollLeft + host.clientWidth / 2) * nextScale) / scale -
              host.clientWidth / 2,
          ),
        )
      : 0;
  return { scrollLeft, scrollTop };
}

export interface PdfPageSize {
  width: number;
  height: number;
}

export interface PdfPageLayout {
  pageNumber: number;
  top: number;
  bottom: number;
  width: number;
  height: number;
}

export interface PdfPageRange {
  start: number;
  end: number;
}

export const defaultPdfAvailableWidth = 720;
export const defaultPdfViewportHeight = 600;
export const pdfPageGap = 16;
export const pdfViewportPadding = 24;
export const pdfPageOverscan = 1;
export const minPdfScale = 0.6;
export const maxPdfScale = 2;
export const pdfScaleStep = 0.2;

export function computeAvailablePdfWidth(viewportWidth: number) {
  return Math.round(Math.max(280, viewportWidth - 2 * pdfViewportPadding));
}

export function clampPdfScale(scale: number) {
  return (
    Math.round(Math.min(maxPdfScale, Math.max(minPdfScale, scale)) * 100) / 100
  );
}

export function computePdfPageScale(
  naturalWidth: number,
  availableWidth: number,
  scale: number,
) {
  const safeNaturalWidth = naturalWidth > 0 ? naturalWidth : 1;
  const fittedScale = Math.min(2.25, availableWidth / safeNaturalWidth);
  return fittedScale * scale;
}

export function computePdfPageLayouts(
  numPages: number,
  defaultPageSize: PdfPageSize,
  pageSizes: Readonly<Record<number, PdfPageSize>>,
  availableWidth: number,
  scale: number,
): PdfPageLayout[] {
  const layouts: PdfPageLayout[] = [];
  let top = pdfViewportPadding;
  for (let pageNumber = 1; pageNumber <= numPages; pageNumber += 1) {
    const natural = pageSizes[pageNumber] ?? defaultPageSize;
    const effectiveScale = computePdfPageScale(
      natural.width,
      availableWidth,
      scale,
    );
    const width = Math.max(1, Math.floor(natural.width * effectiveScale));
    const height = Math.max(1, Math.floor(natural.height * effectiveScale));
    const bottom = top + height;
    layouts.push({ pageNumber, top, bottom, width, height });
    top = bottom + pdfPageGap;
  }
  return layouts;
}

export function getPdfPageScrollTop(
  layouts: readonly PdfPageLayout[],
  pageNumber: number,
) {
  const layout = layouts[pageNumber - 1];
  return Math.max(0, (layout?.top ?? pdfViewportPadding) - pdfViewportPadding);
}

export function computePdfPageOffsetRatio(
  layouts: readonly PdfPageLayout[],
  pageNumber: number,
  scrollTop: number,
) {
  const layout = layouts[pageNumber - 1];
  if (!layout || layout.height <= 0) return 0;
  const pageTargetTop = getPdfPageScrollTop(layouts, pageNumber);
  const offset = scrollTop - pageTargetTop;
  if (offset <= 0) return 0;
  return Math.min(1, offset / layout.height);
}

export function resolvePdfPageOffsetScrollTop(
  layouts: readonly PdfPageLayout[],
  pageNumber: number,
  offsetRatio: number,
) {
  const layout = layouts[pageNumber - 1];
  const pageTargetTop = getPdfPageScrollTop(layouts, pageNumber);
  if (!layout || offsetRatio <= 0) return pageTargetTop;
  const clampedRatio = Math.min(1, offsetRatio);
  return Math.max(0, Math.round(pageTargetTop + clampedRatio * layout.height));
}

export function findActivePdfPage(
  layouts: readonly PdfPageLayout[],
  scrollTop: number,
  viewportHeight: number,
) {
  if (layouts.length <= 1 || scrollTop <= 0) return 1;
  const safeViewportHeight = Math.max(1, viewportHeight);
  const viewTop = scrollTop;
  const viewBottom = scrollTop + safeViewportHeight;
  const totalHeight = layouts[layouts.length - 1]!.bottom + pdfViewportPadding;
  const maxScrollTop = Math.max(0, totalHeight - safeViewportHeight);
  // Sweep a focal line from viewport top (scrollTop = 0) to viewport bottom
  // (scrollTop = maxScrollTop) so tied fully-visible pages advance monotonically
  // all the way to the final page instead of getting stuck on the earliest one.
  const progress =
    maxScrollTop > 0 ? Math.min(1, Math.max(0, scrollTop / maxScrollTop)) : 0;
  const focalY = scrollTop + progress * safeViewportHeight;

  let bestPage = 1;
  let bestScore = -1;
  let bestFocalDistance = Number.POSITIVE_INFINITY;
  let nearestPage = 1;
  let nearestDistance = Number.POSITIVE_INFINITY;

  for (const layout of layouts) {
    const pageCenter = (layout.top + layout.bottom) / 2;
    const focalDistance = Math.abs(pageCenter - focalY);
    const overlap =
      Math.min(layout.bottom, viewBottom) - Math.max(layout.top, viewTop);
    if (overlap > 0) {
      const denominator = Math.min(layout.height, safeViewportHeight);
      const score = denominator > 0 ? overlap / denominator : 0;
      if (
        score > bestScore + 1e-6 ||
        (Math.abs(score - bestScore) <= 1e-6 &&
          focalDistance < bestFocalDistance)
      ) {
        bestScore = score;
        bestFocalDistance = focalDistance;
        bestPage = layout.pageNumber;
      }
    }
    if (focalDistance < nearestDistance) {
      nearestDistance = focalDistance;
      nearestPage = layout.pageNumber;
    }
  }

  return bestScore > 0 ? bestPage : nearestPage;
}

export function computePdfRenderRange(
  layouts: readonly PdfPageLayout[],
  scrollTop: number,
  viewportHeight: number,
  overscan = pdfPageOverscan,
): PdfPageRange {
  if (layouts.length === 0) {
    return { start: 1, end: 0 };
  }
  const viewTop = Math.max(0, scrollTop);
  const viewBottom = viewTop + Math.max(1, viewportHeight);
  let firstVisible = -1;
  let lastVisible = -1;

  for (const layout of layouts) {
    if (layout.bottom >= viewTop && layout.top <= viewBottom) {
      if (firstVisible === -1) firstVisible = layout.pageNumber;
      lastVisible = layout.pageNumber;
    } else if (layout.top > viewBottom && firstVisible !== -1) {
      break;
    }
  }

  if (firstVisible === -1) {
    const nearest = findActivePdfPage(layouts, scrollTop, viewportHeight);
    firstVisible = nearest;
    lastVisible = nearest;
  }

  return {
    start: Math.max(1, firstVisible - overscan),
    end: Math.min(layouts.length, lastVisible + overscan),
  };
}

export function computeAnchoredPdfScrollTop(
  prevLayouts: readonly PdfPageLayout[],
  nextLayouts: readonly PdfPageLayout[],
  prevScrollTop: number,
  viewportHeight: number,
) {
  if (
    prevScrollTop <= 0 ||
    prevLayouts.length === 0 ||
    prevLayouts.length !== nextLayouts.length
  ) {
    return 0;
  }
  const safeViewportHeight = Math.max(1, viewportHeight);
  const anchorY = prevScrollTop + safeViewportHeight / 2;
  let anchorIndex = prevLayouts.length - 1;
  for (let index = 0; index < prevLayouts.length; index += 1) {
    const layout = prevLayouts[index]!;
    if (anchorY <= layout.bottom + pdfPageGap / 2) {
      anchorIndex = index;
      break;
    }
  }
  const prevPage = prevLayouts[anchorIndex]!;
  const nextPage = nextLayouts[anchorIndex]!;
  const fraction =
    prevPage.height > 0 ? (anchorY - prevPage.top) / prevPage.height : 0;
  return Math.max(
    0,
    Math.round(
      nextPage.top + fraction * nextPage.height - safeViewportHeight / 2,
    ),
  );
}

/**
 * Compensates scrollTop strictly for top-offset shifts caused by pages above
 * the viewport resolving their true natural dimensions, leaving scrollTop
 * unchanged when the visible page itself or pages below it resize.
 */
export function computeMeasuredPdfScrollTop(
  prevLayouts: readonly PdfPageLayout[],
  nextLayouts: readonly PdfPageLayout[],
  prevScrollTop: number,
) {
  if (
    prevScrollTop <= 0 ||
    prevLayouts.length === 0 ||
    prevLayouts.length !== nextLayouts.length
  ) {
    return Math.max(0, prevScrollTop);
  }
  const referenceY = prevScrollTop + pdfViewportPadding;
  let anchorIndex = prevLayouts.length - 1;
  for (let index = 0; index < prevLayouts.length; index += 1) {
    if (prevLayouts[index]!.bottom > referenceY) {
      anchorIndex = index;
      break;
    }
  }
  const delta = nextLayouts[anchorIndex]!.top - prevLayouts[anchorIndex]!.top;
  return Math.max(0, prevScrollTop + delta);
}

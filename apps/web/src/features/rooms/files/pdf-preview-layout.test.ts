import { describe, expect, it } from "vitest";

import {
  clampPdfScale,
  computeAnchoredPdfScrollTop,
  computeMeasuredPdfScrollTop,
  computePdfPageLayouts,
  computePdfRenderRange,
  findActivePdfPage,
} from "./pdf-preview-layout";

describe("pdf-preview-layout", () => {
  it("clamps zoom scale cleanly without floating-point drift", () => {
    expect(clampPdfScale(0.8 - 0.2)).toBe(0.6);
    expect(clampPdfScale(0.4)).toBe(0.6);
    expect(clampPdfScale(1 + 0.2)).toBe(1.2);
    expect(clampPdfScale(1.4 + 0.2)).toBe(1.6);
    expect(clampPdfScale(2.4)).toBe(2);
  });

  it("computes stacked vertical page layouts including mixed page sizes", () => {
    const layouts = computePdfPageLayouts(
      3,
      { width: 600, height: 900 },
      { 2: { width: 1200, height: 600 } },
      720,
      1,
    );
    expect(layouts).toEqual([
      { pageNumber: 1, top: 24, bottom: 1104, width: 720, height: 1080 },
      { pageNumber: 2, top: 1120, bottom: 1480, width: 720, height: 360 },
      { pageNumber: 3, top: 1496, bottom: 2576, width: 720, height: 1080 },
    ]);
  });

  it("finds the active page by normalized viewport overlap", () => {
    const layouts = computePdfPageLayouts(
      3,
      { width: 600, height: 900 },
      {},
      720,
      1,
    );
    expect(findActivePdfPage(layouts, 0, 600)).toBe(1);
    expect(findActivePdfPage(layouts, 500, 600)).toBe(1);
    expect(findActivePdfPage(layouts, 820, 600)).toBe(2);
    expect(findActivePdfPage(layouts, 1096, 600)).toBe(2);
    expect(findActivePdfPage(layouts, 2192, 600)).toBe(3);

    // Short last page becomes active once fully in view.
    const mixedLayouts = computePdfPageLayouts(
      2,
      { width: 600, height: 900 },
      { 2: { width: 600, height: 200 } },
      720,
      1,
    );
    expect(findActivePdfPage(mixedLayouts, 780, 600)).toBe(2);
  });

  it("computes bounded visible render ranges with overscan", () => {
    const layouts = computePdfPageLayouts(
      20,
      { width: 600, height: 900 },
      {},
      720,
      1,
    );
    expect(computePdfRenderRange(layouts, 0, 600)).toEqual({
      start: 1,
      end: 2,
    });
    expect(computePdfRenderRange(layouts, 9900, 600)).toEqual({
      start: 9,
      end: 11,
    });
    expect(computePdfRenderRange(layouts, 9864, 600)).toEqual({
      start: 8,
      end: 11,
    });
    expect(computePdfRenderRange(layouts, 22000, 600)).toEqual({
      start: 19,
      end: 20,
    });
  });

  it("anchors vertical scroll position across zoom changes", () => {
    const atOne = computePdfPageLayouts(
      3,
      { width: 600, height: 900 },
      {},
      720,
      1,
    );
    const atZoomed = computePdfPageLayouts(
      3,
      { width: 600, height: 900 },
      {},
      720,
      1.2,
    );
    expect(computeAnchoredPdfScrollTop(atOne, atZoomed, 0, 600)).toBe(0);
    const zoomedTop = computeAnchoredPdfScrollTop(atOne, atZoomed, 1096, 600);
    expect(zoomedTop).toBe(1367);
    expect(computeAnchoredPdfScrollTop(atZoomed, atOne, zoomedTop, 600)).toBe(
      1096,
    );
  });

  it("shifts scrollTop on pageMeasured only for height changes above the viewport", () => {
    const portraitDefault = { width: 600, height: 900 };
    const landscape = { width: 1200, height: 600 };

    // Jumping to page 5 (top 4408 -> scrollTop 4384) and measuring page 5 as landscape
    // leaves scrollTop unchanged instead of yanking backwards into page 4.
    const beforeP5 = computePdfPageLayouts(6, portraitDefault, {}, 720, 1);
    const afterP5 = computePdfPageLayouts(
      6,
      portraitDefault,
      { 5: landscape },
      720,
      1,
    );
    expect(computeMeasuredPdfScrollTop(beforeP5, afterP5, 4384)).toBe(4384);

    // Reverse case: landscape default (360px) and portrait page 5 (1080px)
    // leaves scrollTop unchanged at page 5 top instead of skipping ahead.
    const landscapeDefault = { width: 900, height: 450 };
    const beforeRev = computePdfPageLayouts(6, landscapeDefault, {}, 720, 1);
    const afterRev = computePdfPageLayouts(
      6,
      landscapeDefault,
      { 5: portraitDefault },
      720,
      1,
    );
    const revPage5ScrollTop = beforeRev[4]!.top - 24;
    expect(
      computeMeasuredPdfScrollTop(beforeRev, afterRev, revPage5ScrollTop),
    ).toBe(revPage5ScrollTop);

    // Resolving a page strictly above the viewport (page 4 shrinks by 720px)
    // shifts scrollTop by -720px so page 5 stays pinned at the viewport top.
    const afterP4 = computePdfPageLayouts(
      6,
      portraitDefault,
      { 4: landscape },
      720,
      1,
    );
    expect(computeMeasuredPdfScrollTop(beforeP5, afterP4, 4384)).toBe(
      4384 - 720,
    );
  });
});

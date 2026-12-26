import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import type { PDFDocumentProxy } from "pdfjs-dist";
import { beforeEach, describe, expect, it, vi } from "vitest";

const pdf = vi.hoisted(() => ({
  getDocument: vi.fn(),
  loadingDestroy: vi.fn(),
  renderCancel: vi.fn(),
  renderPage: vi.fn(),
}));
const resizeObservers: TestResizeObserver[] = [];

vi.mock("pdfjs-dist", () => ({
  GlobalWorkerOptions: {},
  getDocument: pdf.getDocument,
}));

vi.mock("pdfjs-dist/build/pdf.worker.min.mjs?url", () => ({
  default: "/pdf.worker.mjs",
}));

import { PdfPreviewAdapter } from "./pdf-preview-adapter";
import {
  createInitialPdfPreviewState,
  pdfPreviewReducer,
} from "./pdf-preview-state";

interface MockPdfPage {
  getViewport: (args: { scale: number }) => { height: number; width: number };
  render: typeof pdf.renderPage;
}

function createMockPdfPage(width = 600, height = 900): MockPdfPage {
  return {
    getViewport: ({ scale }: { scale: number }) => ({
      height: height * scale,
      width: width * scale,
    }),
    render: pdf.renderPage,
  };
}

function mockPdfDocument(
  numPages: number,
  pageSize: (pageNumber: number) => { height: number; width: number } = () => ({
    height: 900,
    width: 600,
  }),
) {
  const getPage = vi.fn().mockImplementation((pageNumber: number) => {
    const size = pageSize(pageNumber);
    return Promise.resolve(createMockPdfPage(size.width, size.height));
  });
  const document = { getPage, numPages };
  pdf.getDocument.mockReturnValue({
    destroy: pdf.loadingDestroy,
    promise: Promise.resolve(document),
  });
  return document;
}

function getViewport(container: HTMLElement) {
  const viewport = container.querySelector(".overflow-auto");
  if (!(viewport instanceof HTMLDivElement)) {
    throw new Error("Expected PDF scroll viewport");
  }
  return viewport;
}

describe("PdfPreviewAdapter task lifecycle and scrolling", () => {
  let getContextSpy: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    vi.clearAllMocks();
    getContextSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockReturnValue({} as CanvasRenderingContext2D);
    resizeObservers.length = 0;
    vi.stubGlobal("ResizeObserver", TestResizeObserver);
    pdf.renderPage.mockImplementation(() => ({
      cancel: pdf.renderCancel,
      promise: Promise.resolve(),
    }));
    mockPdfDocument(2);
  });

  it("restores the saved page and zoom when the same version reopens", async () => {
    const readingPosition = { pageNumber: 1, scale: 1 };
    const blob = new Blob(["pdf"]);
    const view = render(
      <PdfPreviewAdapter
        blob={blob}
        filename="brief.pdf"
        readingPosition={readingPosition}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    // Uses transparent 2D context so the bg-white slot shows through instead of flashing black.
    expect(getContextSpy).toHaveBeenCalledWith("2d");
    fireEvent.click(screen.getByRole("button", { name: "Next PDF page" }));
    fireEvent.click(screen.getByRole("button", { name: "Zoom PDF in" }));
    expect(readingPosition.pageNumber).toBe(2);
    expect(readingPosition.scale).toBe(1.2);
    view.unmount();

    const reopened = render(
      <PdfPreviewAdapter
        blob={blob}
        filename="brief.pdf"
        readingPosition={readingPosition}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    expect(screen.getByLabelText("PDF page 2")).toBeVisible();
    expect(screen.getByText("2 / 2")).toBeVisible();
    expect(getViewport(reopened.container).scrollTop).toBeGreaterThan(0);
  });

  it("does not rebuild tasks or flash Rendering for the same blob and viewport", async () => {
    const blob = new Blob(["%PDF-1.4\n%%EOF"]);
    const { rerender } = render(
      <PdfPreviewAdapter
        blob={blob}
        filename="brief.pdf"
        onError={vi.fn()}
        readingPosition={{ pageNumber: 1, scale: 1 }}
      />,
    );

    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    expect(pdf.getDocument).toHaveBeenCalledTimes(1);
    expect(pdf.renderPage).toHaveBeenCalledTimes(2);

    resizeObservers[0]?.notify(768);
    resizeObservers[0]?.notify(768);
    await Promise.resolve();
    expect(pdf.renderPage).toHaveBeenCalledTimes(2);

    // Rerendering with a fresh readingPosition object for the same blob must not destroy/reload.
    rerender(
      <PdfPreviewAdapter
        blob={blob}
        filename="brief.pdf"
        onError={vi.fn()}
        readingPosition={{ pageNumber: 1, scale: 1 }}
      />,
    );

    await Promise.resolve();
    expect(pdf.loadingDestroy).not.toHaveBeenCalled();
    expect(pdf.getDocument).toHaveBeenCalledTimes(1);
    expect(pdf.renderPage).toHaveBeenCalledTimes(2);
    expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument();
  });

  it("never renders a destroyed PDFDocumentProxy when switching blobs through an error", async () => {
    const blobA = new Blob(["pdf-a"]);
    const blobB = new Blob(["pdf-b-broken"]);
    let docADestroyed = false;
    const makeDoc = (onDestroy?: () => void) => {
      const getPage = vi.fn().mockImplementation(() => {
        if (onDestroy && docADestroyed) {
          return Promise.reject(new Error("Document destroyed"));
        }
        return Promise.resolve(createMockPdfPage());
      });
      return {
        destroy: vi.fn(() => {
          onDestroy?.();
        }),
        document: { getPage, numPages: 1 },
      };
    };

    const firstA = makeDoc(() => {
      docADestroyed = true;
    });
    const secondA = makeDoc();
    pdf.getDocument
      .mockImplementationOnce(() => ({
        destroy: firstA.destroy,
        promise: Promise.resolve(firstA.document),
      }))
      .mockImplementationOnce(() => ({
        destroy: vi.fn(),
        promise: Promise.reject(new Error("Invalid PDF")),
      }))
      .mockImplementationOnce(() => ({
        destroy: secondA.destroy,
        promise: Promise.resolve(secondA.document),
      }));

    const onError = vi.fn();
    const { rerender } = render(
      <PdfPreviewAdapter blob={blobA} filename="a.pdf" onError={onError} />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    rerender(
      <PdfPreviewAdapter blob={blobB} filename="b.pdf" onError={onError} />,
    );
    await waitFor(() => expect(screen.getByRole("alert")).toBeVisible());
    expect(firstA.destroy).toHaveBeenCalledTimes(1);

    rerender(
      <PdfPreviewAdapter blob={blobA} filename="a.pdf" onError={onError} />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(onError).toHaveBeenCalledTimes(1);
    expect(secondA.document.getPage).toHaveBeenCalled();
  });

  it("reports a single failure message on 0-page PDFs and destroys task immediately on getPage(1) rejection", async () => {
    const destroyZero = vi.fn();
    pdf.getDocument.mockReturnValueOnce({
      destroy: destroyZero,
      promise: Promise.resolve({ getPage: vi.fn(), numPages: 0 }),
    });
    const onZeroError = vi.fn();
    const zeroView = render(
      <PdfPreviewAdapter
        blob={new Blob(["zero"])}
        filename="empty.pdf"
        onError={onZeroError}
      />,
    );
    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(
        /^PDF preview failed for this file\.$/,
      ),
    );
    expect(destroyZero).toHaveBeenCalledTimes(1);
    expect(onZeroError).toHaveBeenCalledWith(
      "PDF preview failed for this file.",
    );
    zeroView.unmount();

    const destroyPageReject = vi.fn();
    pdf.getDocument.mockImplementationOnce(() => ({
      destroy: destroyPageReject,
      promise: Promise.resolve({
        getPage: vi.fn().mockRejectedValue(new Error("Corrupt page tree")),
        numPages: 2,
      }),
    }));
    const onPageError = vi.fn();
    render(
      <PdfPreviewAdapter
        blob={new Blob(["bad-page-1"])}
        filename="bad.pdf"
        onError={onPageError}
      />,
    );
    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(
        "PDF preview failed: Corrupt page tree",
      ),
    );
    // Task is destroyed immediately on rejection rather than waiting for unmount.
    expect(destroyPageReject).toHaveBeenCalledTimes(1);
  });

  it("cancels in-flight page tasks and re-renders mounted pages on zoom", async () => {
    const pendingPage1 = deferred<void>();
    const pendingPage2 = deferred<void>();
    pdf.renderPage
      .mockReturnValueOnce({
        cancel: pdf.renderCancel,
        promise: pendingPage1.promise,
      })
      .mockReturnValueOnce({
        cancel: pdf.renderCancel,
        promise: pendingPage2.promise,
      })
      .mockReturnValue({
        cancel: pdf.renderCancel,
        promise: Promise.resolve(),
      });
    render(
      <PdfPreviewAdapter
        blob={new Blob(["%PDF-1.4\n%%EOF"])}
        filename="brief.pdf"
      />,
    );
    await waitFor(() => expect(pdf.renderPage).toHaveBeenCalledTimes(2));

    fireEvent.click(screen.getByRole("button", { name: "Zoom PDF in" }));

    await waitFor(() => expect(pdf.renderCancel).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(pdf.renderPage).toHaveBeenCalledTimes(4));
    pendingPage1.resolve();
    pendingPage2.resolve();

    // Navigating to an already-mounted page scrolls without cancelling or re-rendering.
    fireEvent.click(screen.getByRole("button", { name: "Next PDF page" }));
    expect(screen.getByText("2 / 2")).toBeVisible();
    expect(pdf.renderCancel).toHaveBeenCalledTimes(2);
    expect(pdf.renderPage).toHaveBeenCalledTimes(4);
  });

  it("syncs the current page indicator and reading position on vertical scroll", async () => {
    mockPdfDocument(3);
    const readingPosition: {
      pageNumber?: number;
      scale?: number;
      scrollLeft?: number;
      scrollTop?: number;
    } = {};
    const { container } = render(
      <PdfPreviewAdapter
        blob={new Blob(["pdf"])}
        filename="report.pdf"
        readingPosition={readingPosition}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    const viewport = getViewport(container);
    expect(screen.getByText("1 / 3")).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Previous PDF page" }),
    ).toBeDisabled();
    expect(screen.getByRole("button", { name: "Next PDF page" })).toBeEnabled();

    // Each 600x900 page scales to 720x1080 with 16px gaps and 24px top padding.
    viewport.scrollTop = 1096;
    fireEvent.scroll(viewport);
    expect(screen.getByText("2 / 3")).toBeVisible();
    expect(readingPosition.pageNumber).toBe(2);
    expect(readingPosition.scrollTop).toBe(1096);
    await waitFor(() =>
      expect(screen.getByLabelText("PDF page 3")).toBeVisible(),
    );

    viewport.scrollTop = 2192;
    fireEvent.scroll(viewport);
    expect(screen.getByText("3 / 3")).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Next PDF page" }),
    ).toBeDisabled();
    expect(readingPosition.pageNumber).toBe(3);

    viewport.scrollTop = 0;
    fireEvent.scroll(viewport);
    expect(screen.getByText("1 / 3")).toBeVisible();
    expect(readingPosition.pageNumber).toBe(1);
  });

  it("reaches the final slide by scrolling and reopens it cleanly when multiple slides fit in the viewport", async () => {
    mockPdfDocument(10, () => ({ height: 540, width: 960 }));
    const readingPosition: {
      pageNumber?: number;
      scale?: number;
      scrollTop?: number;
    } = {};
    const blob = new Blob(["slides"]);
    const view = render(
      <PdfPreviewAdapter
        blob={blob}
        filename="deck.pdf"
        readingPosition={readingPosition}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    act(() => {
      resizeObservers[0]?.notify(448, 760);
    });
    const viewport = getViewport(view.container);
    // 10 slides of 400x225 + 9*16 gaps + 48 padding = 2442 -> maxScrollTop 1682 at 760px height.
    viewport.scrollTop = 1682;
    fireEvent.scroll(viewport);
    expect(screen.getByText("10 / 10")).toBeVisible();
    expect(readingPosition.pageNumber).toBe(10);
    expect(readingPosition.scrollTop).toBe(1682);

    // Slight scroll near bottom stays on slide 10 instead of snapping back to 8 / 10.
    viewport.scrollTop = 1672;
    fireEvent.scroll(viewport);
    expect(screen.getByText("10 / 10")).toBeVisible();
    view.unmount();

    const loadOnReopen = deferred<{
      getPage: ReturnType<typeof vi.fn>;
      numPages: number;
    }>();
    pdf.getDocument.mockReturnValueOnce({
      destroy: pdf.loadingDestroy,
      promise: loadOnReopen.promise,
    });
    const reopened = render(
      <PdfPreviewAdapter
        blob={blob}
        filename="deck.pdf"
        readingPosition={readingPosition}
      />,
    );
    act(() => {
      resizeObservers[resizeObservers.length - 1]?.notify(448, 760);
    });
    loadOnReopen.resolve({
      getPage: vi.fn().mockResolvedValue(createMockPdfPage(960, 540)),
      numPages: 10,
    });
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    expect(screen.getByText("10 / 10")).toBeVisible();
    expect(getViewport(reopened.container).scrollTop).toBe(1672);
  });

  it("scrolls to the target page on button clicks without scroll-sync feedback loops", async () => {
    mockPdfDocument(4);
    const readingPosition: {
      pageNumber?: number;
      scrollTop?: number;
    } = {};
    const { container } = render(
      <PdfPreviewAdapter
        blob={new Blob(["pdf"])}
        filename="slides.pdf"
        readingPosition={readingPosition}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    const viewport = getViewport(container);
    const nextButton = screen.getByRole("button", { name: "Next PDF page" });
    const prevButton = screen.getByRole("button", {
      name: "Previous PDF page",
    });

    fireEvent.click(nextButton);
    fireEvent.click(nextButton);
    expect(screen.getByText("3 / 4")).toBeVisible();
    expect(viewport.scrollTop).toBe(2192);
    expect(readingPosition.pageNumber).toBe(3);

    // Programmatic scroll event at the target offset keeps the requested page.
    fireEvent.scroll(viewport);
    expect(screen.getByText("3 / 4")).toBeVisible();

    fireEvent.click(prevButton);
    expect(screen.getByText("2 / 4")).toBeVisible();
    expect(viewport.scrollTop).toBe(1096);

    // Subsequent user scroll takes over page synchronization cleanly.
    viewport.scrollTop = 0;
    fireEvent.scroll(viewport);
    expect(screen.getByText("1 / 4")).toBeVisible();
  });

  it("handles single-page PDFs with navigation disabled and preserves scroll", async () => {
    mockPdfDocument(1);
    const readingPosition: {
      pageNumber?: number;
      scrollLeft?: number;
      scrollTop?: number;
    } = {};
    const { container } = render(
      <PdfPreviewAdapter
        blob={new Blob(["pdf"])}
        filename="single.pdf"
        readingPosition={readingPosition}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    expect(pdf.renderPage).toHaveBeenCalledTimes(1);
    expect(screen.getByText("1 / 1")).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Previous PDF page" }),
    ).toBeDisabled();
    expect(
      screen.getByRole("button", { name: "Next PDF page" }),
    ).toBeDisabled();

    const viewport = getViewport(container);
    viewport.scrollTop = 240;
    viewport.scrollLeft = 40;
    fireEvent.scroll(viewport);
    expect(screen.getByText("1 / 1")).toBeVisible();
    expect(readingPosition.scrollTop).toBe(240);
    expect(readingPosition.scrollLeft).toBe(40);
  });

  it("preserves vertical and horizontal scroll anchors when zooming in and out", async () => {
    mockPdfDocument(3);
    const { container } = render(
      <PdfPreviewAdapter blob={new Blob(["pdf"])} filename="zoom.pdf" />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    const viewport = getViewport(container);
    fireEvent.click(screen.getByRole("button", { name: "Next PDF page" }));
    expect(viewport.scrollTop).toBe(1096);

    fireEvent.click(screen.getByRole("button", { name: "Zoom PDF in" }));
    expect(viewport.scrollTop).toBeGreaterThan(1096);
    expect(screen.getByText("2 / 3")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Zoom PDF out" }));
    expect(viewport.scrollTop).toBe(1096);
    expect(screen.getByText("2 / 3")).toBeVisible();

    // Horizontal-only scrollLeft zoom adjustment at scrollTop = 0 guards the resulting scroll event.
    viewport.scrollTop = 0;
    fireEvent.scroll(viewport);
    Object.defineProperty(viewport, "clientWidth", {
      configurable: true,
      value: 400,
    });
    viewport.scrollLeft = 100;
    fireEvent.scroll(viewport);
    fireEvent.click(screen.getByRole("button", { name: "Zoom PDF in" }));
    expect(viewport.scrollTop).toBe(0);
    expect(viewport.scrollLeft).toBe(160);
    fireEvent.scroll(viewport);
    expect(screen.getByText("1 / 3")).toBeVisible();
  });

  it("uses live viewport dimensions when ResizeObserver fires while getPage(1) is in flight", async () => {
    const firstPageDeferred = deferred<MockPdfPage>();
    const doc = {
      getPage: vi.fn().mockImplementation((pageNumber: number) => {
        if (pageNumber === 1) return firstPageDeferred.promise;
        return Promise.resolve(createMockPdfPage());
      }),
      numPages: 10,
    };
    pdf.getDocument.mockReturnValueOnce({
      destroy: pdf.loadingDestroy,
      promise: Promise.resolve(doc),
    });

    const readingPosition = { pageNumber: 5, scale: 1, scrollTop: 2464 };
    const { container } = render(
      <PdfPreviewAdapter
        blob={new Blob(["in-flight-resize"])}
        filename="sidebar-race.pdf"
        readingPosition={readingPosition}
      />,
    );

    // Wait until getPage(1) has been invoked, then deliver sidebar width (448 -> 400px) before it resolves.
    await waitFor(() => expect(doc.getPage).toHaveBeenCalledWith(1));
    act(() => {
      resizeObservers[0]?.notify(448, 600);
    });
    firstPageDeferred.resolve(createMockPdfPage());

    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    // Live 400px layout recognizes cached scrollTop 2464 as page 5 instead of jumping to 4384 (page 8).
    expect(getViewport(container).scrollTop).toBe(2464);
    expect(screen.getByText("5 / 10")).toBeVisible();
    expect(screen.getByLabelText("PDF page 5")).toBeVisible();
    expect(readingPosition.scrollTop).toBe(2464);
  });

  it("seeds initial viewport dimensions synchronously from host clientWidth/clientHeight on mount", async () => {
    const clientWidthSpy = vi
      .spyOn(HTMLElement.prototype, "clientWidth", "get")
      .mockReturnValue(448);
    const clientHeightSpy = vi
      .spyOn(HTMLElement.prototype, "clientHeight", "get")
      .mockReturnValue(600);
    try {
      mockPdfDocument(10);
      const readingPosition = { pageNumber: 5, scale: 1, scrollTop: 2464 };
      const { container } = render(
        <PdfPreviewAdapter
          blob={new Blob(["sync-mount"])}
          filename="sync-sidebar.pdf"
          readingPosition={readingPosition}
        />,
      );
      await waitFor(() =>
        expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
      );
      // Rendered directly at 400px width (400x600 slots) with zero render cancellations.
      expect(container.querySelector('[data-pdf-page="5"]')).toHaveStyle({
        height: "600px",
        width: "400px",
      });
      expect(getViewport(container).scrollTop).toBe(2464);
      expect(pdf.renderCancel).not.toHaveBeenCalled();
    } finally {
      clientWidthSpy.mockRestore();
      clientHeightSpy.mockRestore();
    }
  });

  it("does not jump scrollTop when resolving mixed portrait/landscape page sizes", async () => {
    // Portrait default (600x900 -> 720x1080) with landscape page 5 (1200x600 -> 720x360).
    mockPdfDocument(6, (pageNumber) =>
      pageNumber === 5
        ? { height: 600, width: 1200 }
        : { height: 900, width: 600 },
    );
    const { container, unmount } = render(
      <PdfPreviewAdapter
        blob={new Blob(["mixed-1"])}
        filename="mixed-portrait-first.pdf"
        readingPosition={{ pageNumber: 5, scale: 1 }}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    const page5Slot = container.querySelector('[data-pdf-page="5"]');
    await waitFor(() => expect(page5Slot).toHaveStyle({ height: "360px" }));
    expect(getViewport(container).scrollTop).toBe(4384);
    expect(screen.getByText("5 / 6")).toBeVisible();
    unmount();

    // Reverse: landscape default (900x450 -> 720x360) with portrait page 5 (600x900 -> 720x1080).
    mockPdfDocument(6, (pageNumber) =>
      pageNumber === 5
        ? { height: 900, width: 600 }
        : { height: 450, width: 900 },
    );
    const reverse = render(
      <PdfPreviewAdapter
        blob={new Blob(["mixed-2"])}
        filename="mixed-landscape-first.pdf"
        readingPosition={{ pageNumber: 5, scale: 1 }}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    const revPage5Slot = reverse.container.querySelector('[data-pdf-page="5"]');
    await waitFor(() => expect(revPage5Slot).toHaveStyle({ height: "1080px" }));
    // 4 landscape pages of 360px + 16px gaps -> page 5 top 1528, scrollTop 1504.
    expect(getViewport(reverse.container).scrollTop).toBe(1504);
    expect(screen.getByText("5 / 6")).toBeVisible();
  });

  it("bounds rendered canvases to the visible window plus overscan for large PDFs", async () => {
    mockPdfDocument(20);
    const { container } = render(
      <PdfPreviewAdapter blob={new Blob(["pdf"])} filename="book.pdf" />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    expect(container.querySelectorAll("[data-pdf-page]")).toHaveLength(20);
    expect(container.querySelectorAll("canvas")).toHaveLength(2);
    expect(pdf.renderPage).toHaveBeenCalledTimes(2);
    expect(screen.getByLabelText("PDF page 1")).toBeVisible();
    expect(screen.getByLabelText("PDF page 2")).toBeVisible();
    expect(screen.queryByLabelText("PDF page 10")).not.toBeInTheDocument();

    const viewport = getViewport(container);
    // Page 10 spans [9888, 10968]; scrolling to 9900 puts only page 10 in view.
    viewport.scrollTop = 9900;
    fireEvent.scroll(viewport);

    await waitFor(() =>
      expect(screen.getByLabelText("PDF page 10")).toBeVisible(),
    );
    expect(screen.getByText("10 / 20")).toBeVisible();
    expect(container.querySelectorAll("canvas")).toHaveLength(3);
    expect(screen.getByLabelText("PDF page 9")).toBeVisible();
    expect(screen.getByLabelText("PDF page 11")).toBeVisible();
    expect(screen.queryByLabelText("PDF page 1")).not.toBeInTheDocument();
  });

  it("anchors scrollTopForWindow atomically on sidebar-to-fullscreen resize without thrashing early pages", async () => {
    const doc = mockPdfDocument(20);
    const { container } = render(
      <PdfPreviewAdapter blob={new Blob(["pdf"])} filename="book.pdf" />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    // Narrow sidebar width: 448 - 48 = 400px -> each 600x900 page scales to 400x600.
    act(() => {
      resizeObservers[0]?.notify(448, 600);
    });
    const viewport = getViewport(container);
    // Page 10 top at 400px width: 24 + 9 * (600 + 16) = 5568 -> scrollTop 5544.
    viewport.scrollTop = 5544;
    fireEvent.scroll(viewport);
    await waitFor(() =>
      expect(screen.getByLabelText("PDF page 10")).toBeVisible(),
    );
    expect(screen.getByText("10 / 20")).toBeVisible();
    doc.getPage.mockClear();

    // Expand to full screen: 1248 - 48 = 1200px -> each page scales to 1200x1800.
    act(() => {
      resizeObservers[0]?.notify(1248, 800);
    });

    await waitFor(() => expect(viewport.scrollTop).toBeGreaterThan(15000));
    expect(screen.getByLabelText("PDF page 10")).toBeVisible();
    expect(screen.queryByLabelText("PDF page 3")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("PDF page 4")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("PDF page 5")).not.toBeInTheDocument();
    const requestedPages = doc.getPage.mock.calls.map((args) => args[0]);
    expect(requestedPages).not.toContain(3);
    expect(requestedPages).not.toContain(4);
    expect(requestedPages).not.toContain(5);
  });

  it("accumulates scroll compensations across batched pageMeasured updates", async () => {
    // Portrait default (720x1080) with landscape pages 3, 4, and 5 (720x360, -720px each).
    mockPdfDocument(6, (pageNumber) =>
      pageNumber >= 3 && pageNumber <= 5
        ? { height: 600, width: 1200 }
        : { height: 900, width: 600 },
    );
    const { container, unmount } = render(
      <PdfPreviewAdapter
        blob={new Blob(["batched-shrink"])}
        filename="batched-shrink.pdf"
        readingPosition={{ pageNumber: 5, scale: 1 }}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    await waitFor(() => expect(getViewport(container).scrollTop).toBe(2944));
    expect(screen.getByText("5 / 6")).toBeVisible();
    expect(screen.getByLabelText("PDF page 5")).toBeVisible();
    unmount();

    // Reverse: landscape default (720x360) with portrait pages 3 and 4 (720x1080, +720px each).
    mockPdfDocument(6, (pageNumber) =>
      pageNumber === 3 || pageNumber === 4
        ? { height: 900, width: 600 }
        : { height: 450, width: 900 },
    );
    const reverse = render(
      <PdfPreviewAdapter
        blob={new Blob(["batched-grow"])}
        filename="batched-grow.pdf"
        readingPosition={{ pageNumber: 5, scale: 1 }}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    await waitFor(() =>
      expect(getViewport(reverse.container).scrollTop).toBe(2944),
    );
    expect(screen.getByText("5 / 6")).toBeVisible();
    expect(screen.getByLabelText("PDF page 5")).toBeVisible();
  });

  it("ignores 0x0 hidden ResizeObserver entries and restores scroll when a hidden tab reappears", async () => {
    mockPdfDocument(10);
    const { container } = render(
      <PdfPreviewAdapter blob={new Blob(["pdf"])} filename="sidebar.pdf" />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    // Sidebar width: 448 - 48 = 400px -> each 600x900 page scales to 400x600.
    act(() => {
      resizeObservers[0]?.notify(448, 600);
    });
    const viewport = getViewport(container);
    // Page 5 top at 400px width: 24 + 4 * (600 + 16) = 2488 -> scrollTop 2464.
    viewport.scrollTop = 2464;
    viewport.scrollLeft = 18;
    fireEvent.scroll(viewport);
    await waitFor(() =>
      expect(screen.getByLabelText("PDF page 5")).toBeVisible(),
    );
    expect(screen.getByText("5 / 10")).toBeVisible();

    // Hide tab (`display: none` resets DOM scroll offsets to 0 and emits 0x0).
    viewport.scrollTop = 0;
    viewport.scrollLeft = 0;
    act(() => {
      resizeObservers[0]?.notify(0, 0);
    });
    expect(screen.getByText("5 / 10")).toBeVisible();
    expect(screen.queryByLabelText("PDF page 1")).not.toBeInTheDocument();

    // Return to tab at the same width: restores scrollTop, scrollLeft, and page 5.
    act(() => {
      resizeObservers[0]?.notify(448, 600);
    });
    expect(viewport.scrollTop).toBe(2464);
    expect(viewport.scrollLeft).toBe(18);
    expect(screen.getByText("5 / 10")).toBeVisible();
    expect(screen.getByLabelText("PDF page 5")).toBeVisible();

    // Narrow sidebar already clamped at minimum availableWidth (280px):
    // hide/show must still restore DOM scrollTop instead of leaving it at 0.
    act(() => {
      resizeObservers[0]?.notify(320, 600);
    });
    const narrowScrollTop = viewport.scrollTop;
    expect(narrowScrollTop).toBeGreaterThan(0);
    viewport.scrollTop = 0;
    act(() => {
      resizeObservers[0]?.notify(0, 0);
    });
    act(() => {
      resizeObservers[0]?.notify(320, 600);
    });
    expect(viewport.scrollTop).toBe(narrowScrollTop);
    expect(screen.getByLabelText("PDF page 5")).toBeVisible();

    // Hide again and reappear at a wider width (1248px -> 1200px availableWidth):
    // restores anchored scroll position for the new width.
    viewport.scrollTop = 0;
    act(() => {
      resizeObservers[0]?.notify(0, 0);
    });
    act(() => {
      resizeObservers[0]?.notify(1248, 800);
    });
    expect(viewport.scrollTop).toBeGreaterThan(6000);
    expect(screen.getByLabelText("PDF page 5")).toBeVisible();
  });

  it("falls back to initialPage when reopening a shared readingPosition at a different viewport width", async () => {
    const blob = new Blob(["pdf"]);
    const loadDoc = deferred<{
      getPage: ReturnType<typeof vi.fn>;
      numPages: number;
    }>();
    const doc = {
      getPage: vi.fn().mockResolvedValue(createMockPdfPage()),
      numPages: 10,
    };

    // Reopen full-page readingPosition (1200px width, page 5 at scrollTop 7264) in 400px sidebar.
    pdf.getDocument.mockReturnValueOnce({
      destroy: pdf.loadingDestroy,
      promise: loadDoc.promise,
    });
    const sidebar = render(
      <PdfPreviewAdapter
        blob={blob}
        filename="shared.pdf"
        readingPosition={{ pageNumber: 5, scale: 1, scrollTop: 7264 }}
      />,
    );
    act(() => {
      resizeObservers[0]?.notify(448, 600);
    });
    loadDoc.resolve(doc);
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    // At 400px width (pages 600px tall), page 5 top is 2488 -> scrollTop 2464.
    expect(getViewport(sidebar.container).scrollTop).toBe(2464);
    expect(screen.getByText("5 / 10")).toBeVisible();
    expect(screen.getByLabelText("PDF page 5")).toBeVisible();
    sidebar.unmount();

    // Reverse: reopen sidebar readingPosition (400px width, page 5 at scrollTop 2464) in 1200px full page.
    const loadDocFull = deferred<typeof doc>();
    pdf.getDocument.mockReturnValueOnce({
      destroy: pdf.loadingDestroy,
      promise: loadDocFull.promise,
    });
    const fullPage = render(
      <PdfPreviewAdapter
        blob={blob}
        filename="shared.pdf"
        readingPosition={{ pageNumber: 5, scale: 1, scrollTop: 2464 }}
      />,
    );
    act(() => {
      resizeObservers[resizeObservers.length - 1]?.notify(1248, 800);
    });
    loadDocFull.resolve(doc);
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    // At 1200px width (pages 1800px tall), page 5 top is 7288 -> scrollTop 7264.
    expect(getViewport(fullPage.container).scrollTop).toBe(7264);
    expect(screen.getByText("5 / 10")).toBeVisible();
    expect(screen.getByLabelText("PDF page 5")).toBeVisible();
  });

  it("compensates pageMeasured and preserves readingPosition while a sidebar tab is hidden", async () => {
    const page3Deferred = deferred<MockPdfPage>();
    const page4Deferred = deferred<MockPdfPage>();
    const doc = {
      getPage: vi.fn().mockImplementation((pageNumber: number) => {
        if (pageNumber === 3) return page3Deferred.promise;
        if (pageNumber === 4) return page4Deferred.promise;
        if (pageNumber === 5) {
          return Promise.resolve(createMockPdfPage(1200, 600));
        }
        return Promise.resolve(createMockPdfPage());
      }),
      numPages: 6,
    };
    pdf.getDocument.mockReturnValue({
      destroy: pdf.loadingDestroy,
      promise: Promise.resolve(doc),
    });

    const readingPosition = { pageNumber: 5, scale: 1, scrollTop: 4384 };
    const { container } = render(
      <PdfPreviewAdapter
        blob={new Blob(["hidden-mixed"])}
        filename="hidden-mixed.pdf"
        readingPosition={readingPosition}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    const viewport = getViewport(container);
    expect(viewport.scrollTop).toBe(4384);

    // Hide the sidebar tab (`display: none` clamps DOM scrollTop to 0) before pages 3 & 4 resolve.
    const scrollTopDescriptor = Object.getOwnPropertyDescriptor(
      Element.prototype,
      "scrollTop",
    );
    Object.defineProperty(viewport, "scrollTop", {
      configurable: true,
      get: () => 0,
      set: () => {},
    });
    act(() => {
      resizeObservers[0]?.notify(0, 0);
    });

    await act(async () => {
      page3Deferred.resolve(createMockPdfPage(1200, 600));
      page4Deferred.resolve(createMockPdfPage(1200, 600));
      await Promise.resolve();
    });

    // Compensated scrollTop (4384 - 1440 = 2944) must be preserved in readingPosition, not clobbered with 0.
    expect(readingPosition.scrollTop).toBe(2944);

    // Restore real scrollTop behavior and show the tab again.
    if (scrollTopDescriptor) {
      Object.defineProperty(viewport, "scrollTop", scrollTopDescriptor);
    } else {
      delete (viewport as { scrollTop?: number }).scrollTop;
    }
    viewport.scrollTop = 0;
    act(() => {
      resizeObservers[0]?.notify(768, 600);
    });
    expect(viewport.scrollTop).toBe(2944);
    expect(screen.getByText("5 / 6")).toBeVisible();
    expect(screen.getByLabelText("PDF page 5")).toBeVisible();
  });

  it("preserves an unapplied pageMeasured compensation queued right before returning from a hidden tab", () => {
    const fakeDoc = { numPages: 6 } as PDFDocumentProxy;
    const blob = new Blob(["queued-hidden-measure"]);
    let state = createInitialPdfPreviewState({
      pageNumber: 5,
      scale: 1,
      scrollTop: 4384,
    });
    state = pdfPreviewReducer(state, {
      blob,
      defaultPageSize: { height: 900, width: 600 },
      document: fakeDoc,
      readingPosition: { pageNumber: 5, scale: 1, scrollTop: 4384 },
      type: "documentLoaded",
    });
    const appliedId = state.scrollCorrection!.id;

    // Queue a pageMeasured compensation (-720px) whose correction has not yet committed to the DOM.
    state = pdfPreviewReducer(state, {
      appliedCorrectionId: appliedId,
      document: fakeDoc,
      pageNumber: 3,
      scrollTop: 4384,
      size: { height: 600, width: 1200 },
      type: "pageMeasured",
    });
    expect(state.scrollCorrection?.scrollTop).toBe(3664);

    // Return from hidden in the same batch before appliedId advances: must keep 3664, not stale 4384.
    state = pdfPreviewReducer(state, {
      appliedCorrectionId: appliedId,
      availableWidth: 720,
      clientHeight: 600,
      restoredFromHidden: true,
      scrollLeft: 0,
      scrollTop: 4384,
      type: "viewportResized",
      viewportHeight: 600,
    });
    expect(state.scrollCorrection?.scrollTop).toBe(3664);
    expect(state.scrollTopForWindow).toBe(3664);
  });

  it("uses inline pixel gap and padding constants instead of rem-scaled Tailwind utilities", async () => {
    mockPdfDocument(2);
    const { container } = render(
      <PdfPreviewAdapter blob={new Blob(["spacing"])} filename="spacing.pdf" />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    const stack = container.querySelector('[data-pdf-page="1"]')?.parentElement;
    expect(stack).toBeTruthy();
    expect(stack).toHaveStyle({ gap: "16px", padding: "24px" });
    expect(stack?.className).not.toMatch(/\bgap-4\b/);
    expect(stack?.className).not.toMatch(/\bp-6\b/);
  });

  it("reconciles toolbar page and Next button immediately when maximizing the sidebar from the final slide", async () => {
    mockPdfDocument(10, () => ({ height: 540, width: 960 }));
    const readingPosition: {
      pageNumber?: number;
      pageOffsetRatio?: number;
      scale?: number;
      scrollTop?: number;
    } = {};
    const { container } = render(
      <PdfPreviewAdapter
        blob={new Blob(["maximize-deck"])}
        filename="deck.pdf"
        readingPosition={readingPosition}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    const viewport = getViewport(container);
    Object.defineProperty(viewport, "clientHeight", {
      configurable: true,
      value: 767,
    });
    act(() => {
      resizeObservers[0]?.notify(422, 767);
    });

    // At 422x767 (374x210 slides), maxScrollTop = 1525 shows slide 10 fully and sets 10 / 10.
    viewport.scrollTop = 1525;
    fireEvent.scroll(viewport);
    expect(screen.getByText("10 / 10")).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Next PDF page" }),
    ).toBeDisabled();
    expect(readingPosition.pageNumber).toBe(10);

    // Maximize sidebar to 1248x767 (1200x675 slides): center anchor lands on slides 8 & 9,
    // leaving slide 10 offscreen. Toolbar and cache must reconcile to 9 / 10 before any scroll.
    act(() => {
      resizeObservers[0]?.notify(1248, 767);
    });
    expect(screen.getByText("9 / 10")).toBeVisible();
    expect(screen.getByRole("button", { name: "Next PDF page" })).toBeEnabled();
    expect(readingPosition.pageNumber).toBe(9);
    expect(readingPosition.scrollTop).toBe(viewport.scrollTop);
  });

  it("preserves intra-page scroll position when reopening mixed-size and uniform PDFs at 2x zoom", async () => {
    const clientWidthSpy = vi
      .spyOn(HTMLElement.prototype, "clientWidth", "get")
      .mockReturnValue(422);
    const clientHeightSpy = vi
      .spyOn(HTMLElement.prototype, "clientHeight", "get")
      .mockReturnValue(600);
    try {
      // Mixed document: 4 landscape slides (960x540) + A4 portrait page 5 (595x842) at 2x zoom.
      const mixedBlob = new Blob(["mixed-intra-page"]);
      const mixedPosition: {
        pageNumber?: number;
        pageOffsetRatio?: number;
        scale?: number;
        scrollTop?: number;
      } = { pageNumber: 1, scale: 2 };
      mockPdfDocument(5, (pageNumber) =>
        pageNumber === 5
          ? { height: 842, width: 595 }
          : { height: 540, width: 960 },
      );

      const firstOpen = render(
        <PdfPreviewAdapter
          blob={mixedBlob}
          filename="mixed.pdf"
          readingPosition={mixedPosition}
        />,
      );
      await waitFor(() =>
        expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
      );
      const viewport = getViewport(firstOpen.container);
      // Scroll to page 5 so it mounts and resolves its A4 portrait dimensions (748x1058),
      // then scroll 456px past the page 5 target (1744 + 456 = 2200).
      viewport.scrollTop = 1744;
      fireEvent.scroll(viewport);
      await waitFor(() =>
        expect(
          firstOpen.container.querySelector('[data-pdf-page="5"]'),
        ).toHaveStyle({ height: "1058px" }),
      );
      viewport.scrollTop = 2200;
      fireEvent.scroll(viewport);
      expect(screen.getByText("5 / 5")).toBeVisible();
      expect(mixedPosition.pageNumber).toBe(5);
      expect(mixedPosition.scrollTop).toBe(2200);
      expect(mixedPosition.pageOffsetRatio).toBeCloseTo(456 / 1058, 5);
      firstOpen.unmount();

      // Reopen at the same 422px width: position within page 5 must restore to 2200, not 1744.
      const reopenedMixed = render(
        <PdfPreviewAdapter
          blob={mixedBlob}
          filename="mixed.pdf"
          readingPosition={mixedPosition}
        />,
      );
      await waitFor(() =>
        expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
      );
      await waitFor(() =>
        expect(getViewport(reopenedMixed.container).scrollTop).toBe(2200),
      );
      expect(screen.getByText("5 / 5")).toBeVisible();
      expect(mixedPosition.scrollTop).toBe(2200);
      reopenedMixed.unmount();

      // Uniform all-A4 control at 2x zoom: restores 4752 (4296 + 456) to 4752 exactly.
      const uniformBlob = new Blob(["uniform-a4"]);
      const uniformPosition: {
        pageNumber?: number;
        pageOffsetRatio?: number;
        scale?: number;
        scrollTop?: number;
      } = { pageNumber: 1, scale: 2 };
      mockPdfDocument(5, () => ({ height: 842, width: 595 }));
      const uniformOpen = render(
        <PdfPreviewAdapter
          blob={uniformBlob}
          filename="uniform.pdf"
          readingPosition={uniformPosition}
        />,
      );
      await waitFor(() =>
        expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
      );
      const uniformViewport = getViewport(uniformOpen.container);
      uniformViewport.scrollTop = 4752;
      fireEvent.scroll(uniformViewport);
      expect(screen.getByText("5 / 5")).toBeVisible();
      expect(uniformPosition.scrollTop).toBe(4752);
      uniformOpen.unmount();

      const uniformReopen = render(
        <PdfPreviewAdapter
          blob={uniformBlob}
          filename="uniform.pdf"
          readingPosition={uniformPosition}
        />,
      );
      await waitFor(() =>
        expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
      );
      expect(getViewport(uniformReopen.container).scrollTop).toBe(4752);
      expect(screen.getByText("5 / 5")).toBeVisible();
    } finally {
      clientWidthSpy.mockRestore();
      clientHeightSpy.mockRestore();
    }
  });

  it("keeps offscreen page failures local with per-page retry without taking down the preview", async () => {
    let failPage3 = true;
    const doc = {
      getPage: vi.fn().mockImplementation((pageNumber: number) => {
        if (pageNumber === 3 && failPage3) {
          return Promise.reject(new Error("Broken page 3 xref"));
        }
        return Promise.resolve(createMockPdfPage(960, 540));
      }),
      numPages: 4,
    };
    pdf.getDocument.mockReturnValueOnce({
      destroy: pdf.loadingDestroy,
      promise: Promise.resolve(doc),
    });

    const onError = vi.fn();
    const { container } = render(
      <PdfPreviewAdapter
        blob={new Blob(["broken-page-3"])}
        filename="partial.pdf"
        onError={onError}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    // Narrow sidebar mounts pages 1-3 simultaneously (page 3 in overscan).
    act(() => {
      resizeObservers[0]?.notify(422, 767);
    });
    const page3Slot = container.querySelector('[data-pdf-page="3"]');
    expect(page3Slot).toBeTruthy();

    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(
        "PDF page rendering failed: Broken page 3 xref",
      ),
    );
    // Pages 1 and 2 remain rendered and readable; document-level onError is never triggered.
    expect(onError).not.toHaveBeenCalled();
    expect(screen.getByLabelText("PDF page 1")).toBeVisible();
    expect(screen.getByLabelText("PDF page 2")).toBeVisible();
    const page3Alert = page3Slot?.querySelector('[role="alert"]');
    expect(page3Alert).toBeTruthy();
    expect(page3Alert?.className).toContain("overflow-auto");

    // Retrying page 3 recovers the slot without reloading the document.
    failPage3 = false;
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(screen.queryByRole("alert")).not.toBeInTheDocument(),
    );
    expect(screen.getByLabelText("PDF page 3")).toBeVisible();
    expect(pdf.getDocument).toHaveBeenCalledTimes(1);
  });

  it("clears the loading overlay when the initial page fails to render and allows slot retry", async () => {
    let attempts = 0;
    pdf.renderPage.mockImplementation(() => {
      attempts += 1;
      if (attempts === 1) {
        return {
          cancel: pdf.renderCancel,
          promise: Promise.reject(new Error("Corrupt stream")),
        };
      }
      return {
        cancel: pdf.renderCancel,
        promise: Promise.resolve(),
      };
    });
    mockPdfDocument(1);
    const onError = vi.fn();
    render(
      <PdfPreviewAdapter
        blob={new Blob(["bad-page-render"])}
        filename="bad-page.pdf"
        onError={onError}
      />,
    );

    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );
    expect(onError).not.toHaveBeenCalled();
    expect(screen.getByRole("alert")).toHaveTextContent(
      "PDF page rendering failed: Corrupt stream",
    );

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(screen.queryByRole("alert")).not.toBeInTheDocument(),
    );
    expect(screen.getByLabelText("PDF page 1")).toBeVisible();
  });

  it("preserves pendingPageRestore and readingPosition when a scrollbar resize and scroll event arrive before page 5 resolves", async () => {
    const clientWidthSpy = vi
      .spyOn(HTMLElement.prototype, "clientWidth", "get")
      .mockReturnValue(422);
    const clientHeightSpy = vi
      .spyOn(HTMLElement.prototype, "clientHeight", "get")
      .mockReturnValue(600);
    try {
      const page5Deferred = deferred<MockPdfPage>();
      const doc = {
        getPage: vi.fn().mockImplementation((pageNumber: number) => {
          if (pageNumber === 5) return page5Deferred.promise;
          return Promise.resolve(createMockPdfPage(960, 540));
        }),
        numPages: 5,
      };
      pdf.getDocument.mockReturnValueOnce({
        destroy: pdf.loadingDestroy,
        promise: Promise.resolve(doc),
      });

      const savedRatio = 456 / 1058;
      const readingPosition: {
        pageNumber?: number;
        pageOffsetRatio?: number;
        scale?: number;
        scrollTop?: number;
      } = {
        pageNumber: 5,
        pageOffsetRatio: savedRatio,
        scale: 2,
        scrollTop: 2200,
      };

      const { container } = render(
        <PdfPreviewAdapter
          blob={new Blob(["scrollbar-resize-reopen"])}
          filename="mixed-scrollbar.pdf"
          readingPosition={readingPosition}
        />,
      );

      // Wait until page 5 has been requested (documentLoaded committed with pendingPageRestore).
      await waitFor(() => expect(doc.getPage).toHaveBeenCalledWith(5));
      const viewport = getViewport(container);

      // Classic scrollbars shrink the viewport (422x600 -> 407x585) before getPage(5) resolves,
      // clamping DOM scrollTop and emitting an async scroll event at the clamped offset.
      let clampedMaxScroll = 1542;
      let rawScrollTop = 1542;
      Object.defineProperty(viewport, "scrollTop", {
        configurable: true,
        get: () => rawScrollTop,
        set: (value: number) => {
          rawScrollTop = Math.min(clampedMaxScroll, Math.max(0, value));
        },
      });
      clientWidthSpy.mockReturnValue(407);
      clientHeightSpy.mockReturnValue(585);
      act(() => {
        resizeObservers[0]?.notify(407, 585);
      });
      fireEvent.scroll(viewport);

      // Neither the resize nor the browser's echo scroll event may clobber pageOffsetRatio or pageNumber.
      expect(readingPosition.pageOffsetRatio).toBeCloseTo(savedRatio, 6);
      expect(screen.getByText("5 / 5")).toBeVisible();

      // Once page 5 resolves its true A4 dimensions (595x842 -> 718x1016 at 359px width, 2x zoom),
      // total height grows so scrollTop restores to 1676 + round(savedRatio * 1016) = 2114.
      clampedMaxScroll = 3000;
      await act(async () => {
        page5Deferred.resolve(createMockPdfPage(595, 842));
        await Promise.resolve();
      });
      await waitFor(() =>
        expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
      );
      expect(viewport.scrollTop).toBe(2114);
      expect(readingPosition.scrollTop).toBe(2114);
      expect(readingPosition.pageOffsetRatio).toBeCloseTo(savedRatio, 3);
      expect(screen.getByText("5 / 5")).toBeVisible();
    } finally {
      clientWidthSpy.mockRestore();
      clientHeightSpy.mockRestore();
    }
  });

  it("ignores clamping scroll events dispatched before ResizeObserver while the initial page has not settled", async () => {
    const clientWidthSpy = vi
      .spyOn(HTMLElement.prototype, "clientWidth", "get")
      .mockReturnValue(422);
    const clientHeightSpy = vi
      .spyOn(HTMLElement.prototype, "clientHeight", "get")
      .mockReturnValue(600);
    try {
      const page5Deferred = deferred<MockPdfPage>();
      const doc = {
        getPage: vi.fn().mockImplementation((pageNumber: number) => {
          if (pageNumber === 5) return page5Deferred.promise;
          return Promise.resolve(createMockPdfPage(960, 540));
        }),
        numPages: 5,
      };
      pdf.getDocument.mockReturnValueOnce({
        destroy: pdf.loadingDestroy,
        promise: Promise.resolve(doc),
      });

      const savedRatio = 456 / 1058;
      const readingPosition: {
        pageNumber?: number;
        pageOffsetRatio?: number;
        scale?: number;
        scrollTop?: number;
      } = {
        pageNumber: 5,
        pageOffsetRatio: savedRatio,
        scale: 2,
        scrollTop: 2200,
      };

      const { container } = render(
        <PdfPreviewAdapter
          blob={new Blob(["scroll-before-resize-reopen"])}
          filename="mixed-step11.pdf"
          readingPosition={readingPosition}
        />,
      );

      await waitFor(() => expect(doc.getPage).toHaveBeenCalledWith(5));
      const viewport = getViewport(container);

      // HTML rendering step 11 dispatches a clamping scroll event BEFORE ResizeObserver (step 14)
      // while the Rendering PDF overlay is still up (!initialSettled).
      let clampedMaxScroll = 1400;
      let rawScrollTop = 1400;
      Object.defineProperty(viewport, "scrollTop", {
        configurable: true,
        get: () => rawScrollTop,
        set: (value: number) => {
          rawScrollTop = Math.min(clampedMaxScroll, Math.max(0, value));
        },
      });
      fireEvent.scroll(viewport);

      clientWidthSpy.mockReturnValue(407);
      clientHeightSpy.mockReturnValue(585);
      act(() => {
        resizeObservers[0]?.notify(407, 585);
      });

      // pendingPageRestore and pageOffsetRatio must both survive the pre-settle clamping scroll.
      expect(readingPosition.pageOffsetRatio).toBeCloseTo(savedRatio, 6);
      expect(screen.getByText("5 / 5")).toBeVisible();

      clampedMaxScroll = 3000;
      await act(async () => {
        page5Deferred.resolve(createMockPdfPage(595, 842));
        await Promise.resolve();
      });
      await waitFor(() =>
        expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
      );
      expect(viewport.scrollTop).toBe(2114);
      expect(readingPosition.scrollTop).toBe(2114);
      expect(readingPosition.pageOffsetRatio).toBeCloseTo(savedRatio, 3);
      expect(screen.getByText("5 / 5")).toBeVisible();
    } finally {
      clientWidthSpy.mockRestore();
      clientHeightSpy.mockRestore();
    }
  });

  it("reconciles toolbar page and Next button when resizing from scrollTop 0 after Next navigation", async () => {
    mockPdfDocument(3, () => ({ height: 540, width: 960 }));
    const readingPosition: {
      pageNumber?: number;
      pageOffsetRatio?: number;
      scale?: number;
      scrollTop?: number;
    } = {};
    const { container } = render(
      <PdfPreviewAdapter
        blob={new Blob(["short-deck"])}
        filename="short-deck.pdf"
        readingPosition={readingPosition}
      />,
    );
    await waitFor(() =>
      expect(screen.queryByText("Rendering PDF...")).not.toBeInTheDocument(),
    );

    const viewport = getViewport(container);
    let maxScrollTop = 0;
    let currentScrollTop = 0;
    Object.defineProperty(viewport, "scrollTop", {
      configurable: true,
      get: () => currentScrollTop,
      set: (value: number) => {
        currentScrollTop = Math.min(maxScrollTop, Math.max(0, value));
      },
    });
    let currentHeight = 767;
    Object.defineProperty(viewport, "clientHeight", {
      configurable: true,
      get: () => currentHeight,
    });
    act(() => {
      resizeObservers[0]?.notify(422, 767);
    });

    // All 3 slides fit vertically (710px <= 767px), so clicking Next twice reaches 3 / 3 at scrollTop 0.
    const nextButton = screen.getByRole("button", { name: "Next PDF page" });
    fireEvent.click(nextButton);
    fireEvent.click(nextButton);
    expect(viewport.scrollTop).toBe(0);
    expect(screen.getByText("3 / 3")).toBeVisible();
    expect(nextButton).toBeDisabled();

    // Maximizing sidebar (1248x767 -> slides 1200x675) puts slide 3 offscreen at scrollTop 0.
    maxScrollTop = 1338;
    act(() => {
      resizeObservers[0]?.notify(1248, 767);
    });
    expect(screen.getByText("1 / 3")).toBeVisible();
    expect(nextButton).toBeEnabled();
    expect(readingPosition.pageNumber).toBe(1);

    // Return to 422x767, navigate back to 3 / 3 at scrollTop 0, then shrink height to 300px.
    maxScrollTop = 0;
    act(() => {
      resizeObservers[0]?.notify(422, 767);
    });
    fireEvent.click(nextButton);
    fireEvent.click(nextButton);
    expect(screen.getByText("3 / 3")).toBeVisible();
    expect(nextButton).toBeDisabled();

    currentHeight = 300;
    maxScrollTop = 410;
    act(() => {
      resizeObservers[0]?.notify(422, 300);
    });
    expect(screen.getByText("1 / 3")).toBeVisible();
    expect(nextButton).toBeEnabled();
    expect(readingPosition.pageNumber).toBe(1);
  });
});

function deferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void;
  const promise = new Promise<T>((next) => {
    resolve = next;
  });
  return { promise, resolve };
}

class TestResizeObserver {
  constructor(private readonly callback: ResizeObserverCallback) {
    resizeObservers.push(this);
  }

  disconnect() {}
  observe() {}
  unobserve() {}

  notify(width: number, height?: number) {
    this.callback(
      [{ contentRect: { height, width } } as ResizeObserverEntry],
      this,
    );
  }
}

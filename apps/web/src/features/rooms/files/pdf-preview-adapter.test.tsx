import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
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

function mockPdfDocument(
  numPages: number,
  pageSize: (pageNumber: number) => { height: number; width: number } = () => ({
    height: 900,
    width: 600,
  }),
) {
  const getPage = vi.fn().mockImplementation((pageNumber: number) => {
    const size = pageSize(pageNumber);
    return Promise.resolve({
      getViewport: ({ scale }: { scale: number }) => ({
        height: size.height * scale,
        width: size.width * scale,
      }),
      render: pdf.renderPage,
    });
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
  beforeEach(() => {
    vi.clearAllMocks();
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(
      {} as CanvasRenderingContext2D,
    );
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
        return Promise.resolve({
          getViewport: ({ scale }: { scale: number }) => ({
            height: 900 * scale,
            width: 600 * scale,
          }),
          render: pdf.renderPage,
        });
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

  it("preserves the vertical scroll anchor when zooming in and out", async () => {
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
    // Opening at page 5 (initialScrollTop = 4384) mounts pages 3..6 simultaneously;
    // both page 3 and page 4 deltas must accumulate to 4384 - 1440 = 2944.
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
    // Initial page 5 scrollTop = 1504; both deltas must accumulate to 1504 + 1440 = 2944.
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
    const makePage = () => ({
      getViewport: ({ scale }: { scale: number }) => ({
        height: 900 * scale,
        width: 600 * scale,
      }),
      render: pdf.renderPage,
    });
    const doc = {
      getPage: vi.fn().mockResolvedValue(makePage()),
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
    const page3Deferred = deferred<{
      getViewport: (args: { scale: number }) => {
        height: number;
        width: number;
      };
      render: typeof pdf.renderPage;
    }>();
    const page4Deferred = deferred<{
      getViewport: (args: { scale: number }) => {
        height: number;
        width: number;
      };
      render: typeof pdf.renderPage;
    }>();
    const makePage = (width: number, height: number) => ({
      getViewport: ({ scale }: { scale: number }) => ({
        height: height * scale,
        width: width * scale,
      }),
      render: pdf.renderPage,
    });
    const doc = {
      getPage: vi.fn().mockImplementation((pageNumber: number) => {
        if (pageNumber === 3) return page3Deferred.promise;
        if (pageNumber === 4) return page4Deferred.promise;
        if (pageNumber === 5) return Promise.resolve(makePage(1200, 600));
        return Promise.resolve(makePage(600, 900));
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
    let hiddenDomScrollTop = 0;
    const scrollTopDescriptor = Object.getOwnPropertyDescriptor(
      Element.prototype,
      "scrollTop",
    );
    Object.defineProperty(viewport, "scrollTop", {
      configurable: true,
      get: () => hiddenDomScrollTop,
      set: (value: number) => {
        // Real browsers keep scrollTop clamped at 0 while display: none.
        if (readingPosition && hiddenDomScrollTop === 0 && value > 0) {
          hiddenDomScrollTop = 0;
        }
      },
    });
    act(() => {
      resizeObservers[0]?.notify(0, 0);
    });

    await act(async () => {
      page3Deferred.resolve(makePage(1200, 600));
      page4Deferred.resolve(makePage(1200, 600));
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

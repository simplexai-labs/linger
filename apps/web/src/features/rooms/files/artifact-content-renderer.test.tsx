import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { ArtifactContentRenderer } from "./artifact-content-renderer";
import { ArtifactContentRendererLoader } from "./artifact-content-renderer-loader";
import type {
  DesktopArtifactPreviewApi,
  DesktopArtifactPreviewState,
} from "./native-artifact-preview";

vi.mock("./office-preview-adapter-loader", () => ({
  OfficePreviewAdapterLoader: ({ filename }: { filename: string }) => (
    <div data-testid="office-preview-adapter">{filename}</div>
  ),
}));
vi.mock("./pdf-preview-adapter-loader", () => ({
  PdfPreviewAdapterLoader: ({ filename }: { filename: string }) => (
    <section aria-label={`PDF preview ${filename}`} role="document" />
  ),
}));
vi.mock("./data-preview-adapter-loader", () => ({
  DataPreviewAdapterLoader: ({ filename }: { filename: string }) => (
    <section aria-label={`Data preview ${filename}`} role="table" />
  ),
}));
vi.mock("./media-preview-adapter-loader", () => ({
  MediaPreviewAdapterLoader: ({
    filename,
    mediaType,
    objectUrl,
  }: {
    filename: string;
    mediaType: string;
    objectUrl: string;
  }) => (
    <section aria-label={`Media preview ${filename}`}>
      {mediaType} {objectUrl}
    </section>
  ),
}));

describe("ArtifactContentRenderer", () => {
  it("keeps filename chrome out of image, text, html, and svg bodies", () => {
    const { rerender } = render(
      <ArtifactContentRenderer
        filename="shot.png"
        kind="image"
        objectUrl="blob:png"
      />,
    );
    expect(screen.queryByRole("heading")).toBeNull();
    expect(screen.getByRole("img", { name: "shot.png" })).toBeVisible();

    rerender(
      <ArtifactContentRenderer
        filename="notes.txt"
        kind="text"
        textContent="hello"
      />,
    );
    expect(screen.queryByRole("heading")).toBeNull();

    rerender(
      <ArtifactContentRenderer
        filename="page.html"
        kind="html"
        previewUrl="https://preview.example.test/site/index.html"
      />,
    );
    expect(screen.queryByRole("heading")).toBeNull();
    expect(screen.getByTitle("Preview page.html")).toBeVisible();

    rerender(
      <ArtifactContentRenderer
        filename="mark.svg"
        kind="svg"
        objectUrl="blob:svg"
      />,
    );
    expect(screen.queryByRole("heading")).toBeNull();
    expect(screen.getByRole("img", { name: "mark.svg" })).toBeVisible();
  });

  it("keeps image zoom inside the neutral preview canvas", () => {
    render(
      <ArtifactContentRenderer
        filename="shot.png"
        kind="image"
        objectUrl="blob:png"
      />,
    );

    expect(screen.getByText("100%")).toBeVisible();
    expect(screen.getByRole("img", { name: "shot.png" })).toHaveClass(
      "m-auto",
      "shrink-0",
    );
    expect(screen.getByRole("img", { name: "shot.png" })).toHaveStyle({
      zoom: "1",
    });
    expect(screen.getByRole("img", { name: "shot.png" })).not.toHaveStyle({
      transform: "scale(1)",
    });
    fireEvent.click(screen.getByRole("button", { name: "Zoom image in" }));
    expect(screen.getByText("110%")).toBeVisible();
    expect(screen.getByRole("img", { name: "shot.png" })).toHaveStyle({
      zoom: "1.1",
    });
    expect(screen.getByTestId("image-preview-canvas")).toHaveClass("bg-muted");
  });

  it("keeps filename chrome out of office, pdf, csv, and media adapters", () => {
    const { rerender } = render(
      <ArtifactContentRendererLoader
        blob={new Blob(["office"])}
        filename="quarterly-report.xlsx"
        kind="office"
        mediaType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
        onError={() => undefined}
      />,
    );
    expect(screen.queryByRole("heading")).toBeNull();

    rerender(
      <ArtifactContentRendererLoader
        blob={new Blob(["pdf"])}
        filename="quarterly-report.pdf"
        kind="pdf"
        mediaType="application/pdf"
      />,
    );
    expect(screen.queryByRole("heading")).toBeNull();

    rerender(
      <ArtifactContentRendererLoader
        blob={new Blob(["name,value\nJenny,1"])}
        filename="accounts.csv"
        kind="csv"
        mediaType="text/csv"
      />,
    );
    expect(screen.queryByRole("heading")).toBeNull();

    rerender(
      <ArtifactContentRendererLoader
        filename="meeting.mp4"
        kind="media"
        mediaType="video/mp4"
        objectUrl="/v0/artifact-versions/version-1/content"
      />,
    );
    expect(screen.queryByRole("heading")).toBeNull();
  });

  it("routes Office files through the isolated preview adapter", () => {
    render(
      <ArtifactContentRendererLoader
        blob={new Blob(["office"])}
        filename="quarterly-report.xlsx"
        kind="office"
        mediaType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
        onError={() => undefined}
      />,
    );

    expect(screen.getByTestId("office-preview-adapter")).toHaveTextContent(
      "quarterly-report.xlsx",
    );
  });
  it("explains an adapter whose content never arrived instead of rendering nothing", async () => {
    const onError = vi.fn();
    render(
      <ArtifactContentRendererLoader
        filename="deck.pptx"
        kind="office"
        mediaType="application/vnd.openxmlformats-officedocument.presentationml.presentation"
        onError={onError}
      />,
    );

    // A blank pane is indistinguishable from a preview of an empty file.
    expect(screen.getByRole("alert")).toHaveTextContent(
      "This Office preview could not start because its content was unavailable.",
    );
    await waitFor(() =>
      expect(onError).toHaveBeenCalledWith(
        "This Office preview could not start because its content was unavailable.",
      ),
    );
    expect(
      screen.queryByTestId("office-preview-adapter"),
    ).not.toBeInTheDocument();
  });

  it("routes PDF files through the project preview adapter", () => {
    render(
      <ArtifactContentRendererLoader
        blob={new Blob(["pdf"])}
        filename="quarterly-report.pdf"
        kind="pdf"
        mediaType="application/pdf"
      />,
    );

    expect(
      screen.getByRole("document", {
        name: "PDF preview quarterly-report.pdf",
      }),
    ).toBeVisible();
    expect(screen.queryByTitle("Preview quarterly-report.pdf")).toBeNull();
  });
  it("routes CSV files through the Worker-backed data adapter", () => {
    render(
      <ArtifactContentRendererLoader
        blob={new Blob(["name,value\nJenny,1"])}
        filename="accounts.csv"
        kind="csv"
        mediaType="text/csv"
      />,
    );

    expect(
      screen.getByRole("table", { name: "Data preview accounts.csv" }),
    ).toBeVisible();
  });
  it("routes audio and video through the lazy media adapter", () => {
    render(
      <ArtifactContentRendererLoader
        filename="meeting.mp4"
        kind="media"
        mediaType="video/mp4"
        objectUrl="/v0/artifact-versions/version-1/content"
      />,
    );

    expect(
      screen.getByRole("region", { name: "Media preview meeting.mp4" }),
    ).toHaveTextContent("video/mp4 /v0/artifact-versions/version-1/content");
  });
  it("recreates the media adapter when its object URL changes", () => {
    const { rerender } = render(
      <ArtifactContentRendererLoader
        filename="meeting.webm"
        kind="media"
        mediaType="video/webm"
        objectUrl="blob:media-first"
      />,
    );
    const firstPreview = screen.getByRole("region", {
      name: "Media preview meeting.webm",
    });

    rerender(
      <ArtifactContentRendererLoader
        filename="meeting.webm"
        kind="media"
        mediaType="video/webm"
        objectUrl="blob:media-second"
      />,
    );

    expect(
      screen.getByRole("region", { name: "Media preview meeting.webm" }),
    ).not.toBe(firstPreview);
  });
  it("renders Markdown through the shared safe BlockNote document", async () => {
    render(
      <ArtifactContentRendererLoader
        filename="tracking.md"
        kind="markdown"
        textContent="![Customer chart](https://tracker.example.test/pixel.png)"
      />,
    );

    expect(screen.queryByRole("img")).not.toBeInTheDocument();
    expect(
      await screen.findByText("Customer chart", undefined, {
        timeout: 10_000,
      }),
    ).toBeVisible();
    expect(
      screen.getByRole("article", { name: "Read-only Markdown document" }),
    ).toHaveAttribute("data-content-renderer", "blocknote");
  });

  it("renders authored HTML in an origin-isolated sandbox", () => {
    render(
      <ArtifactContentRenderer
        filename="unsafe.html"
        kind="html"
        previewUrl="https://preview.example.test/v0/document-previews/token/index.html"
      />,
    );

    const frame = screen.getByTitle("Preview unsafe.html");
    expect(frame).toHaveAttribute("sandbox", "allow-scripts");
    expect(frame).toHaveAttribute(
      "src",
      "https://preview.example.test/v0/document-previews/token/index.html",
    );
    expect(frame).not.toHaveAttribute("srcdoc");
    expect(document.querySelector("script")).toBeNull();
  });

  it("keeps non-Room HTML content in the existing scriptless sandbox", () => {
    render(
      <ArtifactContentRenderer
        filename="wiki.html"
        kind="html"
        textContent="<script>window.parent.pwned=true</script><h1>Preview</h1>"
      />,
    );

    const frame = screen.getByTitle("Preview wiki.html");
    expect(frame).toHaveAttribute("sandbox", "");
    expect(frame.getAttribute("srcdoc")).toContain("default-src 'none'");
  });

  it("keeps code-like text readable in the shared preview", () => {
    render(
      <ArtifactContentRenderer
        filename="workspace.yaml"
        kind="text"
        textContent="workspace: northstar"
      />,
    );

    const preview = screen.getByText("workspace: northstar").closest("pre");
    expect(preview).toHaveAttribute("data-content-renderer", "text");
    expect(preview).toHaveClass("text-[15px]");
  });

  it("renders SVG as an image so its animation runs without scripts", () => {
    render(
      <ArtifactContentRenderer
        filename="pelican.svg"
        kind="svg"
        objectUrl="blob:pelican"
      />,
    );

    const image = screen.getByRole("img", { name: "pelican.svg" });
    expect(image).toHaveAttribute("src", "blob:pelican");
    expect(image).toHaveStyle({ height: "100%", width: "100%" });
    expect(screen.queryByTitle("Preview pelican.svg")).toBeNull();
  });
});

describe("ArtifactContentRenderer desktop native HTML preview", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  function setupDesktopArtifactPreview() {
    let listener:
      | ((id: string, state: DesktopArtifactPreviewState) => void)
      | undefined;
    const api: DesktopArtifactPreviewApi = {
      open: vi.fn(async () => ({ status: "opened" as const })),
      place: vi.fn(async () => undefined),
      hide: vi.fn(async () => undefined),
      reload: vi.fn(async () => undefined),
      close: vi.fn(async () => undefined),
      onState: vi.fn((callback) => {
        listener = callback;
        return () => {
          listener = undefined;
        };
      }),
    };
    vi.stubGlobal("lingerDesktop", { artifactPreview: api });
    return {
      api,
      emit: (id: string, next: DesktopArtifactPreviewState) =>
        listener?.(id, next),
    };
  }

  it("mounts isolated WebContentsView for HTTP document preview URLs and closes on tab switch to revoke grants", () => {
    const { api, emit } = setupDesktopArtifactPreview();
    vi.useFakeTimers({
      toFake: [
        "setInterval",
        "clearInterval",
        "requestAnimationFrame",
        "cancelAnimationFrame",
        "performance",
      ],
    });
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue(
      DOMRect.fromRect({ x: 600, y: 48, width: 400, height: 640 }),
    );
    const previewUrlA =
      "http://127.0.0.1:7799/v0/document-previews/tok-1/camera-app.html";
    const previewUrlB =
      "http://127.0.0.1:7799/v0/document-previews/tok-2/slides.html";

    const { rerender, unmount } = render(
      <>
        <ArtifactContentRenderer
          filename="camera-app.html"
          hidden={false}
          kind="html"
          previewUrl={previewUrlA}
        />
        <ArtifactContentRenderer
          filename="slides.html"
          hidden
          kind="html"
          previewUrl={previewUrlB}
        />
      </>,
    );

    expect(document.querySelector("iframe")).toBeNull();
    // Only the visible tab opens a native WebContentsView.
    expect(api.open).toHaveBeenCalledTimes(1);
    const { id: idA } = vi.mocked(api.open).mock.calls[0]![0];
    expect(api.open).toHaveBeenCalledWith({
      id: idA,
      url: previewUrlA,
      filename: "camera-app.html",
    });

    act(() => {
      vi.advanceTimersByTime(16);
    });
    expect(api.place).toHaveBeenCalledWith(idA, {
      x: 600,
      y: 48,
      width: 400,
      height: 640,
    });

    act(() => emit(idA, { status: "ready", url: previewUrlA }));
    expect(screen.queryByRole("status")).toBeNull();

    // Switching to another file tab closes Tab A's view (revoking grants &
    // releasing capture) and opens Tab B's view.
    rerender(
      <>
        <ArtifactContentRenderer
          filename="camera-app.html"
          hidden
          kind="html"
          previewUrl={previewUrlA}
        />
        <ArtifactContentRenderer
          filename="slides.html"
          hidden={false}
          kind="html"
          previewUrl={previewUrlB}
        />
      </>,
    );
    expect(api.close).toHaveBeenCalledWith(idA);
    expect(api.open).toHaveBeenCalledTimes(2);
    const { id: idB } = vi.mocked(api.open).mock.calls[1]![0];
    expect(api.open).toHaveBeenLastCalledWith({
      id: idB,
      url: previewUrlB,
      filename: "slides.html",
    });

    unmount();
    expect(api.close).toHaveBeenCalledWith(idB);
  });

  it("reports HTTP 404 and load failures upward so preview surfaces render fallback instead of a blank screen", () => {
    const { api, emit } = setupDesktopArtifactPreview();
    const onError = vi.fn();
    const previewUrl =
      "http://127.0.0.1:7799/v0/document-previews/tok-expired/index.html";

    render(
      <ArtifactContentRenderer
        filename="expired.html"
        kind="html"
        onError={onError}
        previewUrl={previewUrl}
      />,
    );

    const { id } = vi.mocked(api.open).mock.calls[0]![0];
    act(() =>
      emit(id, {
        status: "failed",
        url: previewUrl,
        reason: "http_error",
        httpStatus: 404,
      }),
    );

    expect(onError).toHaveBeenCalledWith(
      "This HTML preview is unavailable or its link has expired. Retry to load a fresh preview.",
    );
    expect(screen.getByRole("alert")).toHaveTextContent(/unavailable|expired/i);
  });

  it("keeps blob: HTML previews on the sandboxed iframe even when desktop native preview exists", () => {
    const { api } = setupDesktopArtifactPreview();
    render(
      <ArtifactContentRenderer
        filename="snapshot.html"
        kind="html"
        previewUrl="blob:http://127.0.0.1:3100/snapshot-id"
      />,
    );

    expect(api.open).not.toHaveBeenCalled();
    const frame = screen.getByTitle("Preview snapshot.html");
    expect(frame).toHaveAttribute("sandbox", "allow-scripts");
    expect(frame).toHaveAttribute(
      "src",
      "blob:http://127.0.0.1:3100/snapshot-id",
    );
  });

  it("surfaces policy and capacity_exceeded failures through error UI without ever falling back to an iframe, and recovers on reactivation", async () => {
    const { api } = setupDesktopArtifactPreview();
    const onError = vi.fn();
    const policyUrl =
      "http://127.0.0.1:7799/v0/document-previews/tok-policy/index.html";

    // Policy failure (e.g. internal port policy unavailable) must NOT fall back to executable HTML iframe.
    vi.mocked(api.open).mockResolvedValueOnce({
      status: "failed",
      message: "Internal service port policy unavailable",
    });
    const { rerender } = render(
      <ArtifactContentRenderer
        filename="policy.html"
        kind="html"
        onError={onError}
        previewUrl={policyUrl}
      />,
    );

    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(/unavailable|load/i),
    );
    expect(onError).toHaveBeenCalledTimes(1);
    expect(document.querySelector("iframe")).toBeNull();

    // Capacity overflow MUST also fail closed with an error alert (never mount
    // an executable iframe in the main WebContents session that would bypass
    // WebContentsView SSRF and permission gates), and reactivating recovers cleanly.
    const overflowUrl =
      "http://127.0.0.1:7799/v0/document-previews/tok-9/index.html";
    vi.mocked(api.open).mockResolvedValueOnce({ status: "capacity_exceeded" });
    rerender(
      <ArtifactContentRenderer
        filename="overflow.html"
        hidden={false}
        kind="html"
        onError={onError}
        previewUrl={overflowUrl}
      />,
    );

    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(
        /too many html previews/i,
      ),
    );
    expect(document.querySelector("iframe")).toBeNull();
    expect(onError).toHaveBeenCalledTimes(2);

    rerender(
      <ArtifactContentRenderer
        filename="overflow.html"
        hidden
        kind="html"
        onError={onError}
        previewUrl={overflowUrl}
      />,
    );
    vi.mocked(api.open).mockResolvedValueOnce({ status: "opened" });
    rerender(
      <ArtifactContentRenderer
        filename="overflow.html"
        hidden={false}
        kind="html"
        onError={onError}
        previewUrl={overflowUrl}
      />,
    );

    await waitFor(() =>
      expect(
        document.querySelector("[data-native-artifact-preview]"),
      ).not.toBeNull(),
    );
    expect(document.querySelector("iframe")).toBeNull();
  });

  it("reopens and re-places a fresh isolated WebContentsView at identical bounds when suspended during close-to-tray and later resumed", async () => {
    const { api, emit } = setupDesktopArtifactPreview();
    const previewUrl =
      "http://127.0.0.1:7799/v0/document-previews/tok-tray/camera.html";

    // Give the surface a stable non-zero rectangle so NativeViewSurface places
    // the view at identical bounds before and after close-to-tray suspension.
    const rectSpy = vi
      .spyOn(HTMLElement.prototype, "getBoundingClientRect")
      .mockReturnValue(new DOMRect(600, 80, 500, 620));
    try {
      render(
        <ArtifactContentRenderer
          filename="camera.html"
          kind="html"
          previewUrl={previewUrl}
        />,
      );

      expect(api.open).toHaveBeenCalledTimes(1);
      const { id } = vi.mocked(api.open).mock.calls[0]![0];
      await waitFor(() => expect(api.place).toHaveBeenCalledTimes(1));
      const initialBounds = vi.mocked(api.place).mock.calls[0]![1];
      act(() => emit(id, { status: "ready", url: previewUrl }));

      // Main window hides to tray -> main process tears down the view and reports suspended.
      act(() => emit(id, { status: "suspended", url: previewUrl }));
      expect(api.open).toHaveBeenCalledTimes(1);

      // Main window shows again with identical layout geometry -> renderer reopens
      // AND remounts NativeViewSurface so the replacement view is placed again.
      act(() => emit(id, { status: "resumed", url: previewUrl }));
      await waitFor(() => expect(api.open).toHaveBeenCalledTimes(2));
      expect(api.open).toHaveBeenLastCalledWith({
        id,
        url: previewUrl,
        filename: "camera.html",
      });
      await waitFor(() => expect(api.place).toHaveBeenCalledTimes(2));
      expect(api.place).toHaveBeenLastCalledWith(id, initialBounds);
    } finally {
      rectSpy.mockRestore();
    }
  });

  it("re-places the native view and re-sends overlay spec when previewUrl changes in place", async () => {
    const { api } = setupDesktopArtifactPreview();
    const setOverlay = vi.fn(async () => undefined);
    api.setOverlay = setOverlay;
    const previewUrlA =
      "http://127.0.0.1:7799/v0/document-previews/tok-v1/report.html";
    const previewUrlB =
      "http://127.0.0.1:7799/v0/document-previews/tok-v2/report.html";
    const overlaySpec = {
      buttons: [
        { id: "download", icon: "download" as const, label: "Download" },
      ],
      menuItems: [],
      moreLabel: "More",
    };

    const rectSpy = vi
      .spyOn(HTMLElement.prototype, "getBoundingClientRect")
      .mockReturnValue(new DOMRect(600, 80, 500, 620));
    try {
      const { rerender } = render(
        <ArtifactContentRenderer
          filename="report.html"
          kind="html"
          overlaySpec={overlaySpec}
          previewUrl={previewUrlA}
        />,
      );

      expect(api.open).toHaveBeenCalledTimes(1);
      const { id } = vi.mocked(api.open).mock.calls[0]![0];
      await waitFor(() => expect(api.place).toHaveBeenCalledTimes(1));
      await waitFor(() =>
        expect(setOverlay).toHaveBeenCalledWith(id, overlaySpec),
      );
      const initialPlaceCalls = vi.mocked(api.place).mock.calls.length;
      const initialOverlayCalls = setOverlay.mock.calls.length;

      rerender(
        <ArtifactContentRenderer
          filename="report.html"
          kind="html"
          overlaySpec={overlaySpec}
          previewUrl={previewUrlB}
        />,
      );

      await waitFor(() => expect(api.close).toHaveBeenCalledWith(id));
      await waitFor(() => expect(api.open).toHaveBeenCalledTimes(2));
      expect(api.open).toHaveBeenLastCalledWith({
        id,
        url: previewUrlB,
        filename: "report.html",
      });
      await waitFor(() =>
        expect(vi.mocked(api.place).mock.calls.length).toBeGreaterThan(
          initialPlaceCalls,
        ),
      );
      await waitFor(() =>
        expect(setOverlay.mock.calls.length).toBeGreaterThan(
          initialOverlayCalls,
        ),
      );
      expect(setOverlay).toHaveBeenLastCalledWith(id, overlaySpec);
    } finally {
      rectSpy.mockRestore();
    }
  });
});

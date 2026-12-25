import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import {
  createDocumentTestRuntime,
  seedRoomUpload,
} from "@/test/document-scenarios";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import type { TeamHubDocument } from "@/features/teamhub/teamhub-types";

import { ArtifactPreviewSurface } from "./artifact-preview-surface";
import {
  markArtifactFileDownloaded,
  resetDesktopArtifactFileStoreForTests,
} from "./desktop-artifact-files";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";

describe("ArtifactPreviewSurface trust boundary", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("does not expose the legacy Artifact-to-Wiki copy command", async () => {
    const { node, runtime } = await previewFixture();

    renderPreview(runtime, node);

    expect(await screen.findByText(node.title)).toBeVisible();
    expect(screen.queryByRole("button", { name: /personal copy/i })).toBeNull();
    expect("importPersonalWikiArtifactVersion" in runtime.client).toBe(false);
  });

  it("keeps immutable download available without a Wiki identity branch", async () => {
    const { node, runtime } = await previewFixture();

    renderPreview(runtime, node);

    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: `Download ${node.title}` }),
      ).toBeEnabled(),
    );
    expect(screen.queryByRole("button", { name: /personal copy/i })).toBeNull();
  });

  it("does not restore the legacy copy action when the selected Version changes", async () => {
    const { node, runtime } = await previewFixture();
    const firstVersionId = node.current_version!.id;
    const view = renderPreview(runtime, node);
    expect(await screen.findByText(node.title)).toBeVisible();

    const nextVersionId = `${firstVersionId}-next`;
    view.rerender(
      previewElement(runtime, {
        ...node,
        current_version: {
          ...node.current_version!,
          id: nextVersionId,
          version_number: node.current_version!.version_number + 1,
        },
      }),
    );
    expect(screen.queryByRole("button", { name: /personal copy/i })).toBeNull();
  });

  it("rejects Version metadata outside the selected Document scope", async () => {
    const { node, runtime } = await previewFixture();
    const version = await readDocumentVersion(
      runtime.client,
      node.current_version!.id,
    );
    runtime.server.on(
      "GET",
      "/v0/document-versions/{documentVersionId}",
      () => ({
        ...version,
        document_id: "document-other",
      }),
    );
    const download = vi.spyOn(runtime.client, "downloadDocumentVersion");

    renderPreview(runtime, node);

    expect(
      await screen.findByText("This version can't be previewed here."),
    ).toBeVisible();
    const downloadButton = screen.getByRole("button", {
      name: `Download ${node.title}`,
    });
    expect(downloadButton).toBeDisabled();
    fireEvent.click(downloadButton);
    expect(download).not.toHaveBeenCalled();
  });

  it("rejects preview bytes that disagree with immutable Version metadata", async () => {
    const { node, runtime } = await previewFixture();
    const version = await readDocumentVersion(
      runtime.client,
      node.current_version!.id,
    );
    runtime.server.on(
      "GET",
      "/v0/document-versions/{documentVersionId}",
      () => ({
        ...version,
        media_type: "text/markdown",
        size_bytes: 10,
      }),
    );
    vi.spyOn(runtime.client, "downloadDocumentVersion").mockResolvedValue({
      blob: new Blob(["longer than ten bytes"], { type: "text/markdown" }),
      mediaType: "text/markdown",
    });

    renderPreview(runtime, node);

    expect(
      await screen.findByText(
        /bytes do not match its immutable Version metadata/,
      ),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: `Download ${node.title}` }),
    ).toBeDisabled();
    expect(
      screen.queryByRole("button", { name: "Download" }),
    ).not.toBeInTheDocument();
  });

  it("uses immutable Version media metadata for an octet-stream download", async () => {
    const { node, runtime } = await previewFixture();
    const versionId = node.current_version!.id;
    const original = await runtime.client.downloadDocumentVersion(versionId);
    vi.spyOn(runtime.client, "downloadDocumentVersion").mockResolvedValue({
      blob: original.blob.slice(
        0,
        original.blob.size,
        "application/octet-stream",
      ),
      mediaType: "application/octet-stream",
    });

    renderPreview(runtime, node);

    expect(await screen.findByText("Product V0")).toBeVisible();
    expect(
      screen.queryByText(/media type does not match its immutable Version/),
    ).not.toBeInTheDocument();
  });

  it("aborts an active content transfer when the preview closes", async () => {
    const { node, runtime } = await previewFixture();
    let downloadSignal: AbortSignal | undefined;
    vi.spyOn(runtime.client, "downloadDocumentVersion").mockImplementation(
      (_versionId, options) => {
        downloadSignal = options?.signal;
        return new Promise((_resolve, reject) => {
          options?.signal?.addEventListener(
            "abort",
            () => reject(options.signal?.reason),
            { once: true },
          );
        });
      },
    );
    const onClose = vi.fn();

    renderPreview(runtime, node, onClose);
    await waitFor(() => expect(downloadSignal).toBeDefined());
    fireEvent.click(screen.getByRole("button", { name: "Close file preview" }));

    expect(downloadSignal?.aborted).toBe(true);
    expect(onClose).toHaveBeenCalledOnce();
  });

  it("aborts an active download when the preview is unmounted", async () => {
    const { node, runtime } = await previewFixture("zip");
    let downloadSignal: AbortSignal | undefined;
    vi.spyOn(runtime.client, "downloadLatestDocument").mockImplementation(
      (_versionId, options) => {
        downloadSignal = options?.signal;
        return new Promise((_resolve, reject) => {
          options?.signal?.addEventListener(
            "abort",
            () => reject(options.signal?.reason),
            { once: true },
          );
        });
      },
    );
    const view = renderPreview(runtime, node);
    expect(
      await screen.findByText("This format is available as a download only."),
    ).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    await waitFor(() => expect(downloadSignal).toBeDefined());
    view.unmount();

    expect(downloadSignal?.aborted).toBe(true);
  });

  it.each([false, true])(
    "downloads latest content even when the current Version is explicitly selected (%s)",
    async (explicitVersion) => {
      const { node, runtime } = await previewFixture();
      const download = vi.spyOn(runtime.client, "downloadDocumentVersion");
      const latestBlob = new Blob(["# Edited after preview"]);
      const downloadLatest = vi
        .spyOn(runtime.client, "downloadLatestDocument")
        .mockResolvedValue({ blob: latestBlob, mediaType: "text/markdown" });
      vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:preview");
      vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => undefined);
      const click = vi
        .spyOn(HTMLAnchorElement.prototype, "click")
        .mockImplementation(() => undefined);

      render(
        previewElement(
          runtime,
          node,
          vi.fn(),
          explicitVersion ? node.current_version!.id : undefined,
        ),
      );
      expect(await screen.findByText("Product V0")).toBeVisible();
      fireEvent.click(
        screen.getByRole("button", { name: `Download ${node.title}` }),
      );

      expect(download).toHaveBeenCalledOnce();
      await waitFor(() => expect(click).toHaveBeenCalledOnce());
      expect(downloadLatest).toHaveBeenCalledWith(
        node.id,
        expect.objectContaining({
          onProgress: expect.any(Function),
          signal: expect.any(AbortSignal),
        }),
      );
      expect(URL.createObjectURL).toHaveBeenLastCalledWith(latestBlob);
    },
  );

  it("keeps an explicitly selected historical Version download pinned", async () => {
    const { node, runtime } = await previewFixture();
    const downloadLatest = vi.spyOn(runtime.client, "downloadLatestDocument");
    const click = vi
      .spyOn(HTMLAnchorElement.prototype, "click")
      .mockImplementation(() => undefined);
    render(
      previewElement(
        runtime,
        {
          ...node,
          current_version: { ...node.current_version!, id: "newer-version" },
        },
        vi.fn(),
        node.current_version!.id,
      ),
    );
    expect(await screen.findByText("Product V0")).toBeVisible();
    fireEvent.click(
      screen.getByRole("button", { name: `Download ${node.title}` }),
    );
    await waitFor(() => expect(click).toHaveBeenCalledOnce());
    expect(downloadLatest).not.toHaveBeenCalled();
  });

  it("clears a failed download after a successful retry", async () => {
    const { node, runtime } = await previewFixture("zip");
    const downloadLatestDocument = runtime.client.downloadLatestDocument.bind(
      runtime.client,
    );
    vi.spyOn(runtime.client, "downloadLatestDocument")
      .mockRejectedValueOnce(new Error("File download failed."))
      .mockImplementation(downloadLatestDocument);
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(
      () => undefined,
    );

    renderPreview(runtime, node);
    expect(
      await screen.findByText("This format is available as a download only."),
    ).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    expect(await screen.findByText("File download failed.")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Download" }));

    await waitFor(() =>
      expect(
        screen.queryByText("File download failed."),
      ).not.toBeInTheDocument(),
    );
    expect(
      await screen.findByText("This format is available as a download only."),
    ).toBeVisible();
  });

  it("keeps readable preview content visible when download fails", async () => {
    const { node, runtime } = await previewFixture("markdown");
    vi.spyOn(runtime.client, "downloadLatestDocument").mockRejectedValueOnce(
      new Error("Download interrupted."),
    );

    renderPreview(runtime, node);
    expect(await screen.findByText("Product V0")).toBeVisible();

    fireEvent.click(
      screen.getByRole("button", { name: `Download ${node.title}` }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Download interrupted.",
    );
    expect(screen.getByText("Product V0")).toBeVisible();
  });

  it("places sidebar floating actions below the download error banner", async () => {
    const { node, runtime } = await previewFixture("markdown");
    vi.spyOn(runtime.client, "downloadLatestDocument").mockRejectedValueOnce(
      new Error("Download interrupted."),
    );

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <ArtifactPreviewSurface node={node} variant="sidebar" />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    expect(await screen.findByText("Product V0")).toBeVisible();

    fireEvent.click(
      screen.getByRole("button", { name: `Download ${node.title}` }),
    );
    const alert = await screen.findByRole("alert");
    const retryAction = screen.getByRole("button", {
      name: `Retry downloading ${node.title}`,
    });
    expect(alert.compareDocumentPosition(retryAction)).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    );
    expect(alert.contains(retryAction)).toBe(false);
    expect(
      alert.querySelector("button")?.textContent?.includes("Retry download"),
    ).toBe(true);
  });

  it("registers native hover overlay pill actions with zero docked bar, dispatches overlay clicks, and surfaces Retry fallback on HTTP 404", async () => {
    let stateListener:
      | ((
          id: string,
          state: {
            status: string;
            url: string;
            reason?: string;
            httpStatus?: number;
          },
        ) => void)
      | undefined;
    let actionListener: ((id: string, actionId: string) => void) | undefined;
    const artifactPreview = {
      open: vi.fn(
        async (_request: { id: string; url: string; filename: string }) => ({
          status: "opened" as const,
        }),
      ),
      place: vi.fn(async () => undefined),
      hide: vi.fn(async () => undefined),
      reload: vi.fn(async () => undefined),
      close: vi.fn(async () => undefined),
      setOverlay: vi.fn(async () => undefined),
      onState: vi.fn((cb) => {
        stateListener = cb;
        return () => {
          stateListener = undefined;
        };
      }),
      onAction: vi.fn((cb) => {
        actionListener = cb;
        return () => {
          actionListener = undefined;
        };
      }),
    };
    const openWithDefaultApp = vi.fn(async () => ({
      ok: true as const,
      path: "/tmp/camera.html",
    }));
    const downloadFile = vi.fn(async () => ({
      ok: true as const,
      path: "/tmp/camera.html",
    }));
    const revealInFolder = vi.fn(async () => ({
      ok: true as const,
      path: "/tmp/camera.html",
    }));
    vi.stubGlobal("lingerDesktop", {
      artifactPreview,
      artifactFiles: {
        openWithDefaultApp,
        downloadFile,
        revealInFolder,
      },
    });

    try {
      const runtime = createDocumentTestRuntime();
      const node = await seedRoomUpload(runtime, "native-html-sidebar", {
        file: new File(["<h1>Live</h1>"], "camera.html", { type: "text/html" }),
        representationFormat: "binary",
      });
      let sessionCount = 0;
      runtime.server.on(
        "POST",
        "/v0/document-versions/{documentVersionId}/preview-sessions",
        () => ({
          expires_at: new Date(Date.now() + 600_000).toISOString(),
          preview_url: `http://127.0.0.1:7799/v0/document-previews/tok-${++sessionCount}/camera.html`,
        }),
      );
      const onOpenDocument = vi.fn();

      render(
        <QueryClientProvider client={new QueryClient()}>
          <TeamHubRuntimeProvider runtime={runtime}>
            <ArtifactPreviewSurface
              node={node}
              onOpenDocument={onOpenDocument}
              openDocumentHref={`/t/tenant-northstar/documents/${node.id}`}
              variant="sidebar"
            />
          </TeamHubRuntimeProvider>
        </QueryClientProvider>,
      );

      await waitFor(() =>
        expect(artifactPreview.open).toHaveBeenCalledTimes(1),
      );
      // Zero in-card docked bar or floating DOM pill for native HTML views.
      expect(
        document.querySelector('[data-preview-sidebar-actions="docked"]'),
      ).toBeNull();
      expect(
        document.querySelector('[data-preview-sidebar-actions="floating"]'),
      ).toBeNull();

      // Overlay pill spec registered with high-frequency buttons + native menu items.
      const { id, url } = artifactPreview.open.mock.calls[0]![0];
      expect(artifactPreview.open.mock.calls[0]![0]).toEqual(
        expect.objectContaining({
          documentVersionId: node.current_version!.id,
        }),
      );
      await waitFor(() =>
        expect(artifactPreview.setOverlay).toHaveBeenCalledWith(
          id,
          expect.objectContaining({
            buttons: [
              expect.objectContaining({
                id: "open-default",
                icon: "open-default",
                label: "Open with default app",
              }),
              expect.objectContaining({
                id: "download",
                icon: "download",
                label: "Download",
              }),
            ],
            menuItems: expect.arrayContaining([
              expect.objectContaining({
                id: "open-document",
                label: "Open document",
              }),
              expect.objectContaining({
                id: "open-default",
                label: "Open with default app",
              }),
              expect.objectContaining({ id: "download", label: "Download" }),
            ]),
            moreLabel: "More file actions",
            keepVisible: false,
          }),
        ),
      );

      // Once downloaded (status "done", not actively transferring), the overlay
      // switches to Reveal in Folder while keeping keepVisible=false at rest.
      markArtifactFileDownloaded(node.id);
      await waitFor(() =>
        expect(artifactPreview.setOverlay).toHaveBeenLastCalledWith(
          id,
          expect.objectContaining({
            buttons: expect.arrayContaining([
              expect.objectContaining({ id: "reveal", icon: "reveal" }),
            ]),
            keepVisible: false,
          }),
        ),
      );

      // Dispatching native overlay actions invokes desktop & navigation handlers.
      actionListener?.(id, "open-default");
      await waitFor(() => expect(openWithDefaultApp).toHaveBeenCalledOnce());
      actionListener?.(id, "open-document");
      expect(onOpenDocument).toHaveBeenCalledOnce();

      stateListener?.(id, {
        status: "failed",
        url,
        reason: "http_error",
        httpStatus: 404,
      });

      expect(
        await screen.findByText(
          "This HTML preview is unavailable or its link has expired. Retry to load a fresh preview.",
        ),
      ).toBeVisible();

      fireEvent.click(
        screen.getByRole("button", { name: "Retry preview camera.html" }),
      );
      await waitFor(() =>
        expect(artifactPreview.open).toHaveBeenCalledTimes(2),
      );
      expect(artifactPreview.open.mock.calls[1]![0]).toEqual(
        expect.objectContaining({
          url: "http://127.0.0.1:7799/v0/document-previews/tok-2/camera.html",
        }),
      );
    } finally {
      resetDesktopArtifactFileStoreForTests();
      vi.unstubAllGlobals();
    }
  });
});

async function previewFixture(format = "markdown") {
  const runtime = createDocumentTestRuntime();

  const filename = format === "zip" ? "archive.zip" : "product-v0-brief.md";
  const mediaType = format === "zip" ? "application/zip" : "text/markdown";
  const content = format === "zip" ? "zip bytes" : "# Product V0";
  const node = await seedRoomUpload(runtime, `preview-${format}`, {
    file: new File([content], filename, { type: mediaType }),
    representationFormat: format,
  });
  return { node, runtime };
}

function renderPreview(
  runtime: ReturnType<typeof createDocumentTestRuntime>,
  node: TeamHubDocument,
  onClose = vi.fn(),
) {
  return render(previewElement(runtime, node, onClose));
}

function previewElement(
  runtime: ReturnType<typeof createDocumentTestRuntime>,
  node: TeamHubDocument,
  onClose = vi.fn(),
  versionId?: string,
) {
  return (
    <QueryClientProvider client={new QueryClient()}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <ArtifactPreviewSurface
          node={node}
          onClose={onClose}
          versionId={versionId}
        />
      </TeamHubRuntimeProvider>
    </QueryClientProvider>
  );
}

function readDocumentVersion(client: TeamHubClient, documentVersionId: string) {
  return teamHubData(
    client.api.GET("/v0/document-versions/{documentVersionId}", {
      params: { path: { documentVersionId } },
    }),
  );
}

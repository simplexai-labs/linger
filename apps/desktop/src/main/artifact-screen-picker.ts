// Browsable, thumbnail-backed display/window picker modal for isolated HTML
// artifact screen-sharing requests. Uses a sandboxed BaseWindow + WebContentsView
// with strict CSP (`default-src 'none'; img-src data:; style-src 'unsafe-inline';
// script-src 'unsafe-inline'`) and zero preload so every available screen and
// window (without truncation) can be identified visually by thumbnail + trusted
// prefixed label while keeping Cancel unambiguous.
//
// The modal loads a tiny static HTML shell (< 5 KiB) via `data:text/html` and
// injects JPEG thumbnails + labels via `executeJavaScript` on `did-finish-load`
// so large window counts never exceed Chromium's 2 MiB `kMaxURLChars` limit.

import {
  BaseWindow,
  WebContentsView,
  desktopCapturer,
  type DesktopCapturerSource,
} from "electron";

import { sanitizeArtifactDisplaySourceTitle } from "./artifact-preview-policy.js";

export interface ArtifactDisplaySourceLabelFormat {
  readonly screen: (index: number, name: string) => string;
  readonly window: (index: number, name: string) => string;
  readonly untitled: string;
}

export interface ScreenPickerItem {
  readonly index: number;
  readonly id: string;
  readonly kind: "screen" | "window";
  readonly label: string;
  readonly thumbnailDataUrl: string;
}

const SELECT_PREFIX = "app-picker://select/";
const CANCEL_URL = "app-picker://cancel";
const THUMBNAIL_JPEG_QUALITY = 80;
const SAFE_DATA_IMAGE_URL_RE =
  /^data:image\/(?:png|jpeg|webp);base64,[A-Za-z0-9+/=]+$/;

const SCREEN_PICKER_STYLES = `
  :root { color-scheme: light dark; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", system-ui, sans-serif; }
  * { box-sizing: border-box; }
  body { margin: 0; height: 100vh; display: flex; flex-direction: column; background: #faf9f6; color: #171715; overflow: hidden; }
  .header { padding: 16px 20px 12px; border-bottom: 1px solid rgba(23,23,21,0.08); flex-shrink: 0; }
  .title { margin: 0; font-size: 15px; font-weight: 600; line-height: 1.35; }
  .detail { margin: 4px 0 0; font-size: 12px; color: #676661; line-height: 1.4; }
  .grid-wrap { flex: 1; min-height: 0; overflow-y: auto; padding: 16px 20px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(180px, 1fr)); gap: 12px; }
  .card { display: flex; flex-direction: column; padding: 8px; border-radius: 10px; border: 1.5px solid rgba(23,23,21,0.1); background: #fff; color: inherit; cursor: pointer; text-align: left; transition: border-color 120ms ease, background 120ms ease; }
  .card:hover, .card:focus-visible { outline: none; border-color: #2563eb; background: #f3f6ff; }
  .thumb-wrap { width: 100%; aspect-ratio: 16 / 9; border-radius: 6px; overflow: hidden; background: #ecebe7; display: flex; align-items: center; justify-content: center; }
  .thumb { width: 100%; height: 100%; object-fit: contain; display: block; }
  .label { margin-top: 8px; font-size: 12px; font-weight: 500; line-height: 1.35; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; word-break: break-word; }
  .footer { padding: 12px 20px; border-top: 1px solid rgba(23,23,21,0.08); display: flex; justify-content: flex-end; flex-shrink: 0; }
  .cancel { padding: 6px 16px; border-radius: 8px; border: 1px solid rgba(23,23,21,0.16); background: #fff; color: inherit; font-size: 13px; font-weight: 500; cursor: pointer; }
  .cancel:hover { background: #f2f1ed; }
  @media (prefers-color-scheme: dark) {
    body { background: #191918; color: #f3f2ee; }
    .header, .footer { border-color: rgba(255,255,255,0.1); }
    .detail { color: #a7a6a1; }
    .card { background: #232321; border-color: rgba(255,255,255,0.12); color: #f3f2ee; }
    .card:hover, .card:focus-visible { border-color: #6b8afd; background: #2b2c30; }
    .thumb-wrap { background: #121211; }
    .cancel { background: #2b2b29; color: #f3f2ee; border-color: rgba(255,255,255,0.15); }
    .cancel:hover { background: #363633; }
  }`;

/**
 * Formats display/window picker labels with trusted source-type prefixes and
 * 1-based numbering so no untrusted window title (such as a window named
 * "Cancel" or duplicate titles sharing a path leaf) can masquerade as the
 * dialog's Cancel action or collide with another option.
 */
export function formatArtifactDisplaySourceLabels(
  sources: readonly Pick<DesktopCapturerSource, "id" | "name">[],
  format: ArtifactDisplaySourceLabelFormat,
): string[] {
  return sources.map((source, idx) => {
    const index = idx + 1;
    const safeName =
      sanitizeArtifactDisplaySourceTitle(source.name) || format.untitled;
    return source.id.startsWith("screen:")
      ? format.screen(index, safeName)
      : format.window(index, safeName);
  });
}

/**
 * Maps every available capturer source (without truncation) into a view model
 * with its trusted prefixed label and a compact JPEG (or validated PNG/WebP
 * fallback) data-URL thumbnail.
 */
export function buildScreenPickerItems(
  sources: readonly Pick<DesktopCapturerSource, "id" | "name" | "thumbnail">[],
  format: ArtifactDisplaySourceLabelFormat,
): ScreenPickerItem[] {
  const labels = formatArtifactDisplaySourceLabels(sources, format);
  return sources.map((source, index) => {
    let thumbnailDataUrl = "";
    try {
      const thumb = source.thumbnail;
      if (thumb) {
        const empty =
          typeof thumb.isEmpty === "function" ? thumb.isEmpty() : false;
        if (!empty) {
          if (typeof thumb.toJPEG === "function") {
            const jpeg = thumb.toJPEG(THUMBNAIL_JPEG_QUALITY);
            if (jpeg && jpeg.byteLength > 0) {
              thumbnailDataUrl = `data:image/jpeg;base64,${Buffer.from(jpeg).toString("base64")}`;
            }
          }
          if (!thumbnailDataUrl && typeof thumb.toDataURL === "function") {
            const url = thumb.toDataURL();
            if (typeof url === "string" && SAFE_DATA_IMAGE_URL_RE.test(url)) {
              thumbnailDataUrl = url;
            }
          }
        }
      }
    } catch {
      thumbnailDataUrl = "";
    }
    return {
      index,
      id: source.id,
      kind: source.id.startsWith("screen:") ? "screen" : "window",
      label: labels[index]!,
      thumbnailDataUrl,
    };
  });
}

function serializeForInlineJs(value: unknown): string {
  return JSON.stringify(value)
    .replaceAll("\u2028", "\\u2028")
    .replaceAll("\u2029", "\\u2029");
}

/**
 * Renders the tiny static, CSP-locked HTML shell loaded via `data:text/html`.
 * Populated via `window.__setPickerData(payload)` after `did-finish-load` so
 * thumbnail payloads never inflate the navigation URL past `kMaxURLChars`.
 */
export function renderScreenPickerShellHtml(): string {
  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'" />
<title></title>
<style>${SCREEN_PICKER_STYLES}
</style>
</head>
<body>
  <header class="header">
    <h1 class="title" id="picker-title"></h1>
    <p class="detail" id="picker-detail"></p>
  </header>
  <main class="grid-wrap">
    <div class="grid" id="picker-grid" role="list"></div>
  </main>
  <footer class="footer">
    <button type="button" class="cancel" id="cancel-btn"></button>
  </footer>
  <script>
    (function() {
      const SAFE_IMG_RE = /^data:image\\/(?:png|jpeg|webp);base64,[A-Za-z0-9+/=]+$/;
      const titleEl = document.getElementById("picker-title");
      const detailEl = document.getElementById("picker-detail");
      const gridEl = document.getElementById("picker-grid");
      const cancelBtn = document.getElementById("cancel-btn");

      cancelBtn?.addEventListener("click", () => {
        window.location.href = "${CANCEL_URL}";
      });
      window.addEventListener("keydown", (event) => {
        if (event.key === "Escape") {
          window.location.href = "${CANCEL_URL}";
        }
      });

      window.__setPickerData = function(data) {
        if (!data || typeof data !== "object") return;
        document.title = String(data.title || "");
        if (titleEl) titleEl.textContent = String(data.title || "");
        if (detailEl) detailEl.textContent = String(data.detail || "");
        if (cancelBtn) cancelBtn.textContent = String(data.cancelLabel || "");
        if (!gridEl) return;
        gridEl.textContent = "";
        const items = Array.isArray(data.items) ? data.items : [];
        for (const item of items) {
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = "card";
          btn.setAttribute("data-source-index", String(item.index));
          btn.setAttribute("data-source-kind", item.kind === "screen" ? "screen" : "window");
          const labelText = String(item.label || "");
          btn.title = labelText;

          const thumbWrap = document.createElement("div");
          thumbWrap.className = "thumb-wrap";
          if (typeof item.thumbnailDataUrl === "string" && SAFE_IMG_RE.test(item.thumbnailDataUrl)) {
            const img = document.createElement("img");
            img.className = "thumb";
            img.alt = "";
            img.src = item.thumbnailDataUrl;
            thumbWrap.appendChild(img);
          } else {
            const empty = document.createElement("div");
            empty.className = "thumb thumb--empty";
            empty.setAttribute("aria-hidden", "true");
            thumbWrap.appendChild(empty);
          }

          const labelEl = document.createElement("div");
          labelEl.className = "label";
          labelEl.textContent = labelText;

          btn.appendChild(thumbWrap);
          btn.appendChild(labelEl);
          btn.addEventListener("click", () => {
            window.location.href = "${SELECT_PREFIX}" + String(item.index);
          });
          gridEl.appendChild(btn);
        }
      };
    })();
  </script>
</body>
</html>`;
}

/**
 * Parses a picker navigation URL into a chosen source index or cancellation.
 */
export function parseScreenPickerNavigation(
  url: string,
  itemCount: number,
):
  | { readonly kind: "select"; readonly index: number }
  | { readonly kind: "cancel" }
  | null {
  if (url === CANCEL_URL) return { kind: "cancel" };
  if (!url.startsWith(SELECT_PREFIX)) return null;
  const raw = url.slice(SELECT_PREFIX.length);
  if (!/^\d+$/.test(raw)) return null;
  const index = Number(raw);
  if (!Number.isSafeInteger(index) || index < 0 || index >= itemCount) {
    return null;
  }
  return { kind: "select", index };
}

/**
 * Opens a modal thumbnail screen/window picker window covering every available
 * source and resolves with the selected `DesktopCapturerSource` or `undefined`
 * if cancelled, closed, crashed, or dismissed externally.
 */
export function openArtifactScreenPickerWindow(options: {
  readonly parent: BaseWindow | undefined;
  readonly title: string;
  readonly detail: string;
  readonly cancelLabel: string;
  readonly sources: readonly DesktopCapturerSource[];
  readonly format: ArtifactDisplaySourceLabelFormat;
  readonly onCloseHandle?: (close: () => void) => void;
  readonly platform?: NodeJS.Platform;
}): Promise<DesktopCapturerSource | undefined> {
  if (options.sources.length === 0) return Promise.resolve(undefined);
  const platform = options.platform ?? process.platform;
  const items = buildScreenPickerItems(options.sources, options.format);
  const shellHtml = renderScreenPickerShellHtml();
  const payload = {
    title: options.title,
    detail: options.detail,
    cancelLabel: options.cancelLabel,
    items,
  };

  return new Promise<DesktopCapturerSource | undefined>((resolve) => {
    let settled = false;
    const parentWindow =
      options.parent && !options.parent.isDestroyed()
        ? options.parent
        : undefined;
    // On Linux X11 WMs (such as Openbox), `modal: true` switches the window
    // type to `dialog`, which can hide titlebar close controls and ignore
    // `WM_DELETE_WINDOW` / `Alt+F4`; keeping `parent` alone preserves transient
    // stacking above the main window while retaining standard close semantics.
    const parentOptions = parentWindow
      ? platform === "linux"
        ? { parent: parentWindow }
        : { parent: parentWindow, modal: true }
      : {};
    const modal = new BaseWindow({
      width: 680,
      height: 500,
      minWidth: 460,
      minHeight: 360,
      resizable: true,
      minimizable: false,
      maximizable: false,
      closable: true,
      autoHideMenuBar: true,
      show: true,
      title: options.title,
      ...parentOptions,
    });
    // Strip the default application menu bar on Windows and Linux before
    // sizing the content view so the bottom Cancel button is never clipped.
    if (typeof modal.setMenu === "function") {
      modal.setMenu(null);
    }
    if (typeof modal.setMenuBarVisibility === "function") {
      modal.setMenuBarVisibility(false);
    }
    const view = new WebContentsView({
      webPreferences: {
        sandbox: true,
        contextIsolation: true,
        nodeIntegration: false,
        webSecurity: true,
      },
    });
    modal.contentView.addChildView(view);
    const syncBounds = () => {
      if (modal.isDestroyed()) return;
      const bounds = modal.getContentBounds();
      view.setBounds({
        x: 0,
        y: 0,
        width: bounds.width,
        height: bounds.height,
      });
    };
    syncBounds();
    modal.on("resize", syncBounds);

    const finish = (
      choice: DesktopCapturerSource | undefined,
      fromModalClose = false,
    ) => {
      if (settled) return;
      settled = true;
      if (!fromModalClose && !modal.isDestroyed()) modal.close();
      if (!view.webContents.isDestroyed()) view.webContents.close();
      resolve(choice);
    };

    options.onCloseHandle?.(() => finish(undefined));

    const focusView = () => {
      if (
        !settled &&
        !view.webContents.isDestroyed() &&
        typeof view.webContents.focus === "function"
      ) {
        view.webContents.focus();
      }
    };
    modal.on("focus", focusView);
    modal.on("close", () => {
      finish(undefined, true);
    });
    modal.on("closed", () => {
      finish(undefined, true);
    });

    view.webContents.setWindowOpenHandler(() => ({ action: "deny" }));
    view.webContents.on("before-input-event", (event, input) => {
      if (input.type !== "keyDown") return;
      const key = input.key.toLowerCase();
      const isEscape = key === "escape";
      const isAltF4 = platform !== "darwin" && input.alt && key === "f4";
      const isCloseShortcut =
        (platform === "darwin" ? input.meta : input.control) &&
        !input.alt &&
        key === "w";
      if (isEscape || isAltF4 || isCloseShortcut) {
        event.preventDefault();
        finish(undefined);
      }
    });
    view.webContents.on("render-process-gone", () => {
      finish(undefined);
    });
    view.webContents.once("did-finish-load", () => {
      if (settled || view.webContents.isDestroyed()) return;
      focusView();
      const script = `window.__setPickerData && window.__setPickerData(${serializeForInlineJs(payload)});`;
      void view.webContents
        .executeJavaScript(script)
        .catch(() => finish(undefined));
    });
    view.webContents.on("will-navigate", (event, targetUrl) => {
      const parsed = parseScreenPickerNavigation(targetUrl, items.length);
      if (parsed) {
        event.preventDefault();
        finish(
          parsed.kind === "select" ? options.sources[parsed.index] : undefined,
        );
        return;
      }
      if (!targetUrl.startsWith("data:text/html;charset=utf-8,")) {
        event.preventDefault();
      }
    });

    const dataUrl = `data:text/html;charset=utf-8,${encodeURIComponent(shellHtml)}`;
    void view.webContents.loadURL(dataUrl).catch(() => finish(undefined));
  });
}

export interface ArtifactScreenPickerControllerHost {
  window(): BaseWindow | undefined;
  canShow(): boolean;
  strings(filename: string): {
    readonly title: string;
    readonly detail: string;
    readonly cancelLabel: string;
    readonly format: ArtifactDisplaySourceLabelFormat;
  };
  getSources?: (
    options: Electron.SourcesOptions,
  ) => Promise<DesktopCapturerSource[]>;
  warn(event: string, fields: Record<string, unknown>): void;
}

/**
 * Serializes and guards screen-picker requests against concurrent opens,
 * window hide/quit/destroy races during `desktopCapturer.getSources()`, and
 * main-window teardown.
 */
export class ArtifactScreenPickerController {
  readonly #host: ArtifactScreenPickerControllerHost;
  #active = false;
  #activePreviewId: string | undefined;
  #generation = 0;
  #closeActive: (() => void) | undefined;

  constructor(host: ArtifactScreenPickerControllerHost) {
    this.#host = host;
  }

  /**
   * Immediately closes any open picker modal, invalidates any in-flight
   * `getSources()` enumeration, and resolves its caller with `undefined`.
   * When `previewId` is provided, only dismisses if that preview owns the
   * active picker request.
   */
  dismiss(previewId?: string): void {
    if (previewId !== undefined && this.#activePreviewId !== previewId) {
      return;
    }
    this.#generation += 1;
    this.#activePreviewId = undefined;
    const close = this.#closeActive;
    this.#closeActive = undefined;
    close?.();
  }

  async pick(
    filename: string,
    previewId?: string,
    options?: {
      readonly title?: string;
      readonly detail?: string;
      readonly canShow?: () => boolean;
      readonly parent?: () => BaseWindow | undefined;
    },
  ): Promise<DesktopCapturerSource | undefined> {
    const canShow = options?.canShow ?? (() => this.#host.canShow());
    if (this.#active || !canShow()) return undefined;
    const gen = this.#generation;
    this.#active = true;
    this.#activePreviewId = previewId;
    try {
      let sources: DesktopCapturerSource[];
      try {
        const fetchSources =
          this.#host.getSources ??
          ((opts: Electron.SourcesOptions) => desktopCapturer.getSources(opts));
        sources = await fetchSources({
          types: ["screen", "window"],
          thumbnailSize: { width: 320, height: 180 },
        });
      } catch (error) {
        this.#host.warn("window.artifact_screen_sources_failed", {
          error: String(error),
        });
        return undefined;
      }
      if (sources.length === 0 || gen !== this.#generation || !canShow()) {
        return undefined;
      }
      const strings = this.#host.strings(filename);
      return await openArtifactScreenPickerWindow({
        parent: options?.parent ? options.parent() : this.#host.window(),
        title: options?.title ?? strings.title,
        detail: options?.detail ?? strings.detail,
        cancelLabel: strings.cancelLabel,
        sources,
        format: strings.format,
        onCloseHandle: (close) => {
          this.#closeActive = close;
        },
      });
    } finally {
      this.#closeActive = undefined;
      this.#activePreviewId = undefined;
      this.#active = false;
    }
  }
}

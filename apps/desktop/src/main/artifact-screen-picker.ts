// Browsable, thumbnail-backed display/window picker modal for isolated HTML
// artifact screen-sharing requests. Uses a sandboxed BaseWindow + WebContentsView
// with strict CSP (`default-src 'none'; img-src data:; style-src 'unsafe-inline';
// script-src 'unsafe-inline'`) and zero preload so every available screen and
// window (without truncation) can be identified visually by thumbnail + trusted
// prefixed label while keeping Cancel unambiguous.

import {
  BaseWindow,
  WebContentsView,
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
 * with its trusted prefixed label and safe PNG/JPEG data-URL thumbnail.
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
      if (thumb && typeof thumb.toDataURL === "function") {
        const empty =
          typeof thumb.isEmpty === "function" ? thumb.isEmpty() : false;
        if (!empty) {
          const url = thumb.toDataURL();
          if (
            typeof url === "string" &&
            /^data:image\/(?:png|jpeg|webp);base64,[A-Za-z0-9+/=]+$/.test(url)
          ) {
            thumbnailDataUrl = url;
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

function escapeHtml(value: string): string {
  return value
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

/**
 * Renders the self-contained, CSP-locked HTML document for the browsable
 * display/window picker modal. Every source card displays its thumbnail preview
 * and escaped trusted label; selecting a card navigates to
 * `app-picker://select/<index>` and Cancel/Escape navigates to
 * `app-picker://cancel`.
 */
export function renderScreenPickerHtml(options: {
  readonly title: string;
  readonly detail: string;
  readonly cancelLabel: string;
  readonly items: readonly ScreenPickerItem[];
}): string {
  const cards = options.items
    .map((item) => {
      const thumb = item.thumbnailDataUrl
        ? `<img class="thumb" src="${escapeHtml(item.thumbnailDataUrl)}" alt="" />`
        : `<div class="thumb thumb--empty" aria-hidden="true"></div>`;
      return `<button type="button" class="card" data-source-index="${item.index}" data-source-kind="${item.kind}" title="${escapeHtml(item.label)}">
        <div class="thumb-wrap">${thumb}</div>
        <div class="label">${escapeHtml(item.label)}</div>
      </button>`;
    })
    .join("\n");

  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'" />
<title>${escapeHtml(options.title)}</title>
<style>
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
  }
</style>
</head>
<body>
  <header class="header">
    <h1 class="title">${escapeHtml(options.title)}</h1>
    <p class="detail">${escapeHtml(options.detail)}</p>
  </header>
  <main class="grid-wrap">
    <div class="grid" role="list">
      ${cards}
    </div>
  </main>
  <footer class="footer">
    <button type="button" class="cancel" id="cancel-btn">${escapeHtml(options.cancelLabel)}</button>
  </footer>
  <script>
    document.querySelectorAll("[data-source-index]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const idx = btn.getAttribute("data-source-index");
        if (idx !== null) window.location.href = "${SELECT_PREFIX}" + idx;
      });
    });
    document.getElementById("cancel-btn")?.addEventListener("click", () => {
      window.location.href = "${CANCEL_URL}";
    });
    window.addEventListener("keydown", (event) => {
      if (event.key === "Escape") {
        window.location.href = "${CANCEL_URL}";
      }
    });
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
 * if cancelled or closed.
 */
export function openArtifactScreenPickerWindow(options: {
  readonly parent: BaseWindow | undefined;
  readonly title: string;
  readonly detail: string;
  readonly cancelLabel: string;
  readonly sources: readonly DesktopCapturerSource[];
  readonly format: ArtifactDisplaySourceLabelFormat;
}): Promise<DesktopCapturerSource | undefined> {
  if (options.sources.length === 0) return Promise.resolve(undefined);
  const items = buildScreenPickerItems(options.sources, options.format);
  const html = renderScreenPickerHtml({
    title: options.title,
    detail: options.detail,
    cancelLabel: options.cancelLabel,
    items,
  });

  return new Promise<DesktopCapturerSource | undefined>((resolve) => {
    let settled = false;
    const parentWindow =
      options.parent && !options.parent.isDestroyed()
        ? options.parent
        : undefined;
    const modal = new BaseWindow({
      width: 680,
      height: 500,
      minWidth: 460,
      minHeight: 360,
      resizable: true,
      minimizable: false,
      maximizable: false,
      show: true,
      title: options.title,
      ...(parentWindow ? { parent: parentWindow, modal: true } : {}),
    });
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

    const finish = (choice: DesktopCapturerSource | undefined) => {
      if (settled) return;
      settled = true;
      if (!modal.isDestroyed()) modal.close();
      resolve(choice);
    };

    modal.on("closed", () => {
      if (!view.webContents.isDestroyed()) view.webContents.close();
      finish(undefined);
    });

    view.webContents.setWindowOpenHandler(() => ({ action: "deny" }));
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

    const dataUrl = `data:text/html;charset=utf-8,${encodeURIComponent(html)}`;
    void view.webContents.loadURL(dataUrl).catch(() => finish(undefined));
  });
}

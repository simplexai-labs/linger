import { type ReactNode, useEffect, useRef } from "react";

export interface NativeViewBounds {
  x: number;
  y: number;
  width: number;
  height: number;
}

export interface NativeViewHandle {
  place(id: string, bounds: NativeViewBounds): Promise<void>;
  hide(id: string): Promise<void>;
}

// Points inset from the edges, where handles such as the panel's resize
// grip overlap the surface by a few pixels without covering the page.
const SAMPLES = [0.08, 0.3, 0.5, 0.7, 0.92];
// How often an idle panel is checked for moves and covering layers. For a
// moment after input, a transition or a resize, which open menus and move
// the panel, it is checked every frame.
const IDLE_CHECK_MS = 100;
const ACTIVE_WATCH_MS = 400;

function intersects(rect: DOMRect, bounds: NativeViewBounds) {
  return (
    rect.width > 0 &&
    rect.height > 0 &&
    rect.left < bounds.x + bounds.width &&
    rect.right > bounds.x &&
    rect.top < bounds.y + bounds.height &&
    rect.bottom > bounds.y
  );
}

// Layers drawn over the app: portals beside its root, open dialogs and
// popovers.
function overlayLayers(element: HTMLElement): Element[] {
  const root = document.getElementById("root");
  const layers = [...document.body.children].filter(
    (child) =>
      child !== root &&
      !child.contains(element) &&
      !(child instanceof HTMLScriptElement),
  );
  try {
    layers.push(...document.querySelectorAll("dialog[open], :popover-open"));
  } catch {
    // Browsers without popovers have none open.
    layers.push(...document.querySelectorAll("dialog[open]"));
  }
  return layers;
}

// Whether anything of the page, such as a menu, dialog, tooltip or toast,
// lies over the surface: the native view would hide it.
function covered(element: HTMLElement, bounds: NativeViewBounds) {
  if (
    overlayLayers(element).some((layer) =>
      intersects(layer.getBoundingClientRect(), bounds),
    )
  ) {
    return true;
  }
  if (typeof document.elementFromPoint !== "function") return false;
  for (const fx of SAMPLES) {
    for (const fy of SAMPLES) {
      const hit = document.elementFromPoint(
        bounds.x + bounds.width * fx,
        bounds.y + bounds.height * fy,
      );
      if (hit && !element.contains(hit)) return true;
    }
  }
  return false;
}

// The part of the surface on screen, or null when the view must hide: the
// surface is hidden, inert or off screen, or the panel is being resized,
// whose pointer the view would take over.
function visibleBounds(element: HTMLElement): NativeViewBounds | null {
  if (
    !element.isConnected ||
    document.visibilityState === "hidden" ||
    element.closest("[inert], [data-dragging]")
  ) {
    return null;
  }
  const rect = element.getBoundingClientRect();
  const x = Math.max(rect.left, 0);
  const y = Math.max(rect.top, 0);
  const width = Math.min(rect.right, window.innerWidth) - x;
  const height = Math.min(rect.bottom, window.innerHeight) - y;
  if (width < 1 || height < 1) return null;
  return { x, y, width, height };
}

/**
 * Keeps an Electron native WebContentsView aligned over this element: every
 * frame while the page is active, ten times a second while idle. While a
 * page layer covers the element (dialogs, menus, popovers, tooltips) or the
 * panel is hidden/inert/dragging, the view hides automatically.
 */
export function NativeViewSurface({
  children,
  className = "h-full w-full bg-white",
  hidden,
  id,
  view,
}: {
  children?: ReactNode;
  className?: string;
  hidden: boolean;
  id: string;
  view: NativeViewHandle;
}) {
  const ref = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (hidden) return;
    let frame = 0;
    // The bounds the view was last placed at; null while it is hidden.
    let placed: string | null = null;
    let activeUntil = 0;
    const check = () => {
      const element = ref.current;
      const bounds = element ? visibleBounds(element) : null;
      if (element && bounds && !covered(element, bounds)) {
        const key = `${bounds.x},${bounds.y},${bounds.width},${bounds.height}`;
        if (key === placed) return;
        placed = key;
        void view.place(id, bounds).catch(() => undefined);
      } else if (placed !== null) {
        placed = null;
        void view.hide(id).catch(() => undefined);
      }
    };
    const everyFrame = () => {
      check();
      frame =
        performance.now() < activeUntil ? requestAnimationFrame(everyFrame) : 0;
    };
    const watch = () => {
      activeUntil = performance.now() + ACTIVE_WATCH_MS;
      if (!frame) frame = requestAnimationFrame(everyFrame);
    };
    const timer = window.setInterval(check, IDLE_CHECK_MS);
    const resized =
      typeof ResizeObserver === "undefined" ? null : new ResizeObserver(watch);
    if (ref.current) resized?.observe(ref.current);
    window.addEventListener("pointerdown", watch, true);
    window.addEventListener("keydown", watch, true);
    window.addEventListener("focusin", watch, true);
    window.addEventListener("transitionrun", watch, true);
    window.addEventListener("animationstart", watch, true);
    window.addEventListener("resize", watch);
    window.addEventListener("scroll", watch, true);
    watch();
    return () => {
      window.clearInterval(timer);
      cancelAnimationFrame(frame);
      resized?.disconnect();
      window.removeEventListener("pointerdown", watch, true);
      window.removeEventListener("keydown", watch, true);
      window.removeEventListener("focusin", watch, true);
      window.removeEventListener("transitionrun", watch, true);
      window.removeEventListener("animationstart", watch, true);
      window.removeEventListener("resize", watch);
      window.removeEventListener("scroll", watch, true);
      if (placed !== null) void view.hide(id).catch(() => undefined);
    };
  }, [hidden, id, view]);

  return (
    <div className={className} ref={ref}>
      {children}
    </div>
  );
}

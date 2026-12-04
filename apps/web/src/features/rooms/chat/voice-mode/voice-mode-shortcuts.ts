import { useEffect, useLayoutEffect, useRef } from "react";

export interface VoiceModeShortcutOptions {
  /** Whether keyboard shortcuts are active for this surface. */
  enabled: boolean;
  /** The window whose keyboard events to observe (main window or PiP window). */
  targetWindow?: Window | null;
  /** Whether the microphone can currently be muted/unmuted. */
  canMute?: boolean;
  /** Whether the live reply can currently be interrupted with Space. */
  canInterrupt?: boolean;
  /** Whether Escape is allowed to exit Voice Mode when not expanded. */
  canExit?: boolean;
  /** True when the floating capsule's conversation drawer is open. */
  expanded?: boolean;
  onToggleMute?: () => void;
  onInterrupt?: () => void;
  onCollapse?: () => void;
  onExit?: () => void;
}

type WindowWithDom = Window & {
  Element: typeof Element;
  HTMLElement: typeof HTMLElement;
};

function isEditableElement(target: EventTarget | null, view: Window): boolean {
  const { Element: ViewElement, HTMLElement: ViewHTMLElement } =
    view as WindowWithDom;
  if (!(target instanceof ViewElement)) return false;
  if (target instanceof ViewHTMLElement && target.isContentEditable)
    return true;
  return Boolean(
    target.closest(
      'input, textarea, select, [contenteditable=""], [contenteditable="true"], [role="textbox"], [role="combobox"]',
    ),
  );
}

function isInteractiveElement(
  target: EventTarget | null,
  view: Window,
): boolean {
  const { Element: ViewElement } = view as WindowWithDom;
  if (!(target instanceof ViewElement)) return false;
  return Boolean(
    target.closest(
      'button, a[href], summary, [role="button"], [role="link"], [role="menuitem"], [role="checkbox"], [role="switch"]',
    ),
  );
}

function hasOpenModal(doc: Document): boolean {
  return Boolean(
    doc.querySelector('dialog[open], [role="dialog"], [role="alertdialog"]'),
  );
}

const dismissibleOverlaySelector = [
  "[data-voice-closable]",
  '.panel-sidebar[data-open="true"]',
  '[role="menu"]',
  '[role="listbox"]',
].join(", ");

/**
 * True while a non-modal panel, drawer, menu, or listbox outside the Voice Mode
 * window owns the next `Escape` keypress.
 */
function hasDismissibleOverlay(doc: Document): boolean {
  const matches = doc.querySelectorAll?.(dismissibleOverlaySelector);
  if (!matches) return false;
  for (const element of matches) {
    if (!element.closest("[data-voice-window]")) return true;
  }
  return false;
}

/**
 * Scoped keyboard shortcuts for an active Voice Mode surface:
 * - `M`: toggle microphone mute
 * - `Space`: interrupt live speaking reply (when focus is not on another control)
 * - `Escape`: collapse expanded conversation drawer first, otherwise exit Voice Mode
 *
 * Strictly ignores editable inputs, IME composition, modifier combinations, and
 * open modal dialogs so typing or modal interaction is never intercepted, and
 * defers `Escape` to open dismissible panels, drawers, menus, and popovers.
 */
export function useVoiceModeShortcuts(options: VoiceModeShortcutOptions) {
  const latest = useRef(options);
  useLayoutEffect(() => {
    latest.current = options;
  });

  const view =
    options.targetWindow ?? (typeof window !== "undefined" ? window : null);

  useEffect(() => {
    if (!options.enabled || !view) return;
    const handleKeyDown = (event: KeyboardEvent) => {
      const current = latest.current;
      if (!current.enabled) return;
      if (
        event.defaultPrevented ||
        event.isComposing ||
        event.repeat ||
        event.metaKey ||
        event.ctrlKey ||
        event.altKey
      ) {
        return;
      }
      if (isEditableElement(event.target, view)) return;
      if (hasOpenModal(view.document)) return;

      const key = event.key;
      if (
        (key === "m" || key === "M") &&
        current.canMute &&
        current.onToggleMute
      ) {
        event.preventDefault();
        current.onToggleMute();
        return;
      }

      if (
        (key === " " || event.code === "Space") &&
        current.canInterrupt &&
        current.onInterrupt &&
        !isInteractiveElement(event.target, view)
      ) {
        event.preventDefault();
        current.onInterrupt();
        return;
      }

      if (key === "Escape") {
        if (hasDismissibleOverlay(view.document)) return;
        if (current.expanded && current.onCollapse) {
          event.preventDefault();
          current.onCollapse();
          return;
        }
        if (current.canExit && current.onExit) {
          event.preventDefault();
          current.onExit();
        }
      }
    };

    view.addEventListener("keydown", handleKeyDown);
    return () => view.removeEventListener("keydown", handleKeyDown);
  }, [options.enabled, view]);
}

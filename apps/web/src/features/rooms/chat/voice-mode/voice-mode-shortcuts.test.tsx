import { cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  useVoiceModeShortcuts,
  type VoiceModeShortcutOptions,
} from "./voice-mode-shortcuts";

afterEach(cleanup);

function ShortcutHarness(props: VoiceModeShortcutOptions) {
  useVoiceModeShortcuts(props);
  return null;
}

describe("useVoiceModeShortcuts", () => {
  it("ignores repeated M keydowns so holding M does not flap mute", () => {
    const onToggleMute = vi.fn();
    render(
      <ShortcutHarness
        canMute
        enabled
        onToggleMute={onToggleMute}
        targetWindow={window}
      />,
    );

    window.dispatchEvent(
      new KeyboardEvent("keydown", { key: "m", repeat: false }),
    );
    window.dispatchEvent(
      new KeyboardEvent("keydown", { key: "m", repeat: true }),
    );
    window.dispatchEvent(
      new KeyboardEvent("keydown", { key: "M", repeat: true }),
    );

    expect(onToggleMute).toHaveBeenCalledOnce();
  });

  it("checks target instanceof view.Element across popup/PiP realms", () => {
    const onToggleMute = vi.fn();
    const onInterrupt = vi.fn();
    const listeners = new Map<string, Set<EventListener>>();

    class ForeignElement {
      private readonly selectorMatches: string;
      constructor(selectorMatches: string) {
        this.selectorMatches = selectorMatches;
      }
      closest(selector: string) {
        return selector.includes(this.selectorMatches) ? this : null;
      }
    }
    class ForeignHTMLElement extends ForeignElement {
      isContentEditable = false;
    }

    const fakePip = {
      Element: ForeignElement,
      HTMLElement: ForeignHTMLElement,
      document: {
        querySelector: () => null,
      },
      addEventListener(type: string, listener: EventListener) {
        if (!listeners.has(type)) listeners.set(type, new Set());
        listeners.get(type)!.add(listener);
      },
      removeEventListener(type: string, listener: EventListener) {
        listeners.get(type)?.delete(listener);
      },
    } as unknown as Window;

    render(
      <ShortcutHarness
        canInterrupt
        canMute
        enabled
        onInterrupt={onInterrupt}
        onToggleMute={onToggleMute}
        targetWindow={fakePip}
      />,
    );

    const dispatch = (event: Record<string, unknown>) => {
      for (const listener of listeners.get("keydown") ?? []) {
        listener(event as unknown as Event);
      }
    };

    // Space on a focused PiP button must activate the button, not interrupt.
    const pipButton = new ForeignHTMLElement("button");
    const preventButton = vi.fn();
    dispatch({
      code: "Space",
      defaultPrevented: false,
      isComposing: false,
      key: " ",
      preventDefault: preventButton,
      repeat: false,
      target: pipButton,
    });
    expect(onInterrupt).not.toHaveBeenCalled();
    expect(preventButton).not.toHaveBeenCalled();

    // M inside a foreign PiP input must not toggle mute.
    const pipInput = new ForeignHTMLElement("input");
    dispatch({
      defaultPrevented: false,
      isComposing: false,
      key: "m",
      preventDefault: vi.fn(),
      repeat: false,
      target: pipInput,
    });
    expect(onToggleMute).not.toHaveBeenCalled();

    // Space on a non-interactive PiP container interrupts normally.
    const pipSurface = new ForeignHTMLElement("div");
    const preventSurface = vi.fn();
    dispatch({
      code: "Space",
      defaultPrevented: false,
      isComposing: false,
      key: " ",
      preventDefault: preventSurface,
      repeat: false,
      target: pipSurface,
    });
    expect(onInterrupt).toHaveBeenCalledOnce();
    expect(preventSurface).toHaveBeenCalledOnce();
  });

  it("defers Escape without preventDefault when a dismissible panel, menu, or listbox is open, without blocking inline disclosures", () => {
    const onExit = vi.fn();
    const onCollapse = vi.fn();
    const onToggleMute = vi.fn();

    render(
      <ShortcutHarness
        canExit
        canMute
        enabled
        onCollapse={onCollapse}
        onExit={onExit}
        onToggleMute={onToggleMute}
        targetWindow={window}
      />,
    );

    // Register a panel Escape listener AFTER Voice Mode (mirrors lazily mounted
    // TaskSidebar / WorkItemDetailDrawer panels) that respects defaultPrevented.
    const panelClosed = vi.fn();
    const onPanelEscape = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !event.defaultPrevented) {
        panelClosed();
      }
    };
    window.addEventListener("keydown", onPanelEscape);

    const surfaces: Array<() => HTMLElement> = [
      () => {
        const aside = document.createElement("aside");
        aside.setAttribute("data-voice-closable", "");
        return aside;
      },
      () => {
        const sidebar = document.createElement("aside");
        sidebar.className = "panel-sidebar";
        sidebar.setAttribute("data-open", "true");
        return sidebar;
      },
      () => {
        const menu = document.createElement("div");
        menu.setAttribute("role", "menu");
        return menu;
      },
      () => {
        const listbox = document.createElement("div");
        listbox.setAttribute("role", "listbox");
        return listbox;
      },
    ];

    try {
      for (const createSurface of surfaces) {
        const node = createSurface();
        document.body.append(node);
        const event = new KeyboardEvent("keydown", {
          cancelable: true,
          key: "Escape",
        });
        window.dispatchEvent(event);
        expect(event.defaultPrevented).toBe(false);
        expect(onExit).not.toHaveBeenCalled();
        expect(onCollapse).not.toHaveBeenCalled();
        node.remove();
      }
      expect(panelClosed).toHaveBeenCalledTimes(surfaces.length);

      // M still works while a non-modal closable panel is open.
      const aside = document.createElement("aside");
      aside.setAttribute("data-voice-closable", "");
      document.body.append(aside);
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "m" }));
      expect(onToggleMute).toHaveBeenCalledOnce();
      aside.remove();

      // Persistent inline disclosures (e.g. expanded sidebar trees or details
      // toggles) do not listen for Escape and must NOT disable Voice Mode Escape.
      const disclosure = document.createElement("button");
      disclosure.setAttribute("aria-expanded", "true");
      disclosure.setAttribute("aria-controls", "library-meetings-collection");
      document.body.append(disclosure);

      const exitEvent = new KeyboardEvent("keydown", {
        cancelable: true,
        key: "Escape",
      });
      window.dispatchEvent(exitEvent);
      expect(exitEvent.defaultPrevented).toBe(true);
      expect(onExit).toHaveBeenCalledOnce();
      disclosure.remove();
    } finally {
      window.removeEventListener("keydown", onPanelEscape);
    }
  });
});

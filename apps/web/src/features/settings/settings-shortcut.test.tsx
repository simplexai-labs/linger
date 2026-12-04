import { fireEvent, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { isSettingsShortcut, useSettingsShortcut } from "./settings-shortcut";

function Harness({
  enabled = true,
  onOpen,
}: {
  enabled?: boolean;
  onOpen: () => void;
}) {
  useSettingsShortcut(onOpen, enabled);
  return <textarea aria-label="Editor" />;
}

describe("Settings shortcut (Cmd+,)", () => {
  const originalPlatform = Object.getOwnPropertyDescriptor(
    navigator,
    "platform",
  );

  afterEach(() => {
    if (originalPlatform) {
      Object.defineProperty(navigator, "platform", originalPlatform);
    }
  });

  function setPlatform(value: string) {
    Object.defineProperty(navigator, "platform", {
      configurable: true,
      value,
    });
  }

  it("opens Settings on Cmd+, on macOS and ignores non-Mac or extra modifiers", () => {
    setPlatform("MacIntel");
    const onOpen = vi.fn();
    render(<Harness onOpen={onOpen} />);

    fireEvent.keyDown(window, { key: ",", metaKey: true });
    expect(onOpen).toHaveBeenCalledTimes(1);

    fireEvent.keyDown(window, { key: ",", metaKey: true, shiftKey: true });
    fireEvent.keyDown(window, { key: ",", ctrlKey: true });
    fireEvent.keyDown(window, { key: ",", metaKey: true, repeat: true });
    expect(onOpen).toHaveBeenCalledTimes(1);

    setPlatform("Win32");
    expect(
      isSettingsShortcut(
        new KeyboardEvent("keydown", { key: ",", metaKey: true }),
      ),
    ).toBe(false);
  });

  it("ignores Cmd+, when disabled", () => {
    setPlatform("MacIntel");
    const onOpen = vi.fn();
    render(<Harness enabled={false} onOpen={onOpen} />);

    const event = new KeyboardEvent("keydown", {
      cancelable: true,
      key: ",",
      metaKey: true,
    });
    window.dispatchEvent(event);
    expect(onOpen).not.toHaveBeenCalled();
    expect(event.defaultPrevented).toBe(false);
  });
});

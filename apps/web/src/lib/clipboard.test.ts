// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { defineGlobalProperty } from "@/test/global-properties";

import { writeClipboardText } from "./clipboard";

const originalExecCommand = document.execCommand;

describe("clipboard fallback", () => {
  afterEach(() => {
    document.execCommand = originalExecCommand;
    document.body.replaceChildren();
    vi.restoreAllMocks();
  });

  it("uses the browser copy command when Clipboard API access is rejected", async () => {
    const writeText = vi.fn().mockRejectedValue(new Error("Permission denied"));
    defineGlobalProperty(Navigator.prototype, "clipboard", {
      configurable: true,
      value: { writeText },
    });
    document.execCommand = vi.fn(() => true);

    await expect(writeClipboardText("copy me")).resolves.toBeUndefined();

    expect(writeText).toHaveBeenCalledWith("copy me");
    expect(document.execCommand).toHaveBeenCalledWith("copy");
    expect(document.querySelector("textarea")).toBeNull();
  });

  it("keeps the fallback control inside the active modal dialog", async () => {
    defineGlobalProperty(Navigator.prototype, "clipboard", {
      configurable: true,
      value: undefined,
    });
    const dialog = document.createElement("dialog");
    dialog.setAttribute("open", "");
    const copyButton = document.createElement("button");
    dialog.append(copyButton);
    document.body.append(dialog);
    copyButton.focus();
    document.execCommand = vi.fn(() =>
      Boolean(document.querySelector("textarea")?.closest("dialog[open]")),
    );

    await expect(writeClipboardText("copy me")).resolves.toBeUndefined();

    expect(document.execCommand).toHaveBeenCalledWith("copy");
    expect(document.activeElement).toBe(copyButton);
    expect(document.querySelector("textarea")).toBeNull();
  });

  it.each(["supports", "does not support"])(
    "finds the dialog without focus when the browser %s :modal",
    async (support) => {
      defineGlobalProperty(Navigator.prototype, "clipboard", {
        configurable: true,
        value: undefined,
      });
      const modal = document.createElement("dialog");
      modal.setAttribute("open", "");
      modal.dataset.fixtureModal = "";
      const laterOpen = document.createElement("dialog");
      laterOpen.setAttribute("open", "");
      document.body.append(modal, laterOpen);
      expect(document.activeElement).toBe(document.body);
      const supportsModal = support === "supports";
      const supportedResult = document.querySelectorAll(
        "dialog[data-fixture-modal]",
      );
      const query = vi
        .spyOn(document, "querySelectorAll")
        .mockImplementationOnce(() => {
          if (!supportsModal)
            throw new DOMException("Unsupported selector", "SyntaxError");
          return supportedResult;
        });
      const expectedDialog = supportsModal ? modal : laterOpen;
      document.execCommand = vi.fn(
        () => expectedDialog.querySelector("textarea") !== null,
      );

      await expect(writeClipboardText("copy me")).resolves.toBeUndefined();

      expect(query).toHaveBeenCalledWith("dialog:modal");
      expect(document.execCommand).toHaveBeenCalledWith("copy");
      expect(document.querySelector("textarea")).toBeNull();
    },
  );

  it.each([
    ["returns false", vi.fn(() => false)],
    [
      "throws",
      vi.fn(() => {
        throw new Error("copy failed");
      }),
    ],
  ])(
    "restores focus and selection when execCommand %s",
    async (_label, execCommand) => {
      defineGlobalProperty(Navigator.prototype, "clipboard", {
        configurable: true,
        value: undefined,
      });
      document.execCommand = execCommand;
      const input = document.createElement("input");
      input.value = "before and after";
      document.body.append(input);
      input.focus();
      input.setSelectionRange(3, 9, "forward");

      await expect(writeClipboardText("copy me")).rejects.toThrow();

      expect(document.activeElement).toBe(input);
      expect(input.selectionStart).toBe(3);
      expect(input.selectionEnd).toBe(9);
      expect(document.querySelector("textarea")).toBeNull();
    },
  );
});

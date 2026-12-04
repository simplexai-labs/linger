import { render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { ModalDialog } from "./modal-dialog";

// jsdom does not move focus on showModal, so mimic browsers: open the dialog and focus its first control.
function stubShowModal() {
  const original = HTMLDialogElement.prototype.showModal;
  HTMLDialogElement.prototype.showModal = function showModal(
    this: HTMLDialogElement,
  ) {
    this.open = true;
    this.querySelector<HTMLElement>("button, input")?.focus();
  };
  return () => {
    HTMLDialogElement.prototype.showModal = original;
  };
}

describe("ModalDialog initial focus", () => {
  let restore: () => void;

  beforeEach(() => {
    restore = stubShowModal();
  });

  afterEach(() => {
    restore();
  });

  it("moves initial focus from the header close button into the body", () => {
    render(
      <ModalDialog onClose={vi.fn()} title="Rename">
        <input aria-label="File name" />
      </ModalDialog>,
    );

    expect(screen.getByRole("textbox", { name: "File name" })).toHaveFocus();
  });

  it("moves initial focus past a header action into the body", () => {
    render(
      <ModalDialog
        headerActions={<button type="button">Contents</button>}
        onClose={vi.fn()}
        title="Report"
      >
        <input aria-label="Filter" />
      </ModalDialog>,
    );

    expect(screen.getByRole("textbox", { name: "Filter" })).toHaveFocus();
    expect(screen.getByRole("button", { name: "Contents" })).not.toHaveFocus();
  });

  it("falls back to the footer when the body has nothing focusable", () => {
    render(
      <ModalDialog
        footer={<button type="button">Save</button>}
        onClose={vi.fn()}
        title="Notice"
      >
        <p>Read only</p>
      </ModalDialog>,
    );

    expect(screen.getByRole("button", { name: "Save" })).toHaveFocus();
  });

  it("keeps focus on the close button when nothing else is focusable", () => {
    render(
      <ModalDialog onClose={vi.fn()} title="Info">
        <p>Read only</p>
      </ModalDialog>,
    );

    expect(screen.getByRole("button", { name: "Close" })).toHaveFocus();
  });

  it("supports role=alertdialog and focuses data-autofocus once on open", () => {
    const view = render(
      <ModalDialog
        footer={
          <>
            <button data-autofocus="" type="button">
              Keep recording
            </button>
            <button type="button">End recording</button>
          </>
        }
        onClose={vi.fn()}
        role="alertdialog"
        title="Recording (0:05)"
      >
        <p>Body</p>
      </ModalDialog>,
    );

    expect(screen.getByRole("alertdialog")).toBeVisible();
    const keepButton = screen.getByRole("button", { name: "Keep recording" });
    const endButton = screen.getByRole("button", { name: "End recording" });
    expect(keepButton).toHaveFocus();

    endButton.focus();
    expect(endButton).toHaveFocus();

    // Updating the title (e.g. elapsed clock tick) must not yank focus back.
    view.rerender(
      <ModalDialog
        footer={
          <>
            <button data-autofocus="" type="button">
              Keep recording
            </button>
            <button type="button">End recording</button>
          </>
        }
        onClose={vi.fn()}
        role="alertdialog"
        title="Recording (0:06)"
      >
        <p>Body</p>
      </ModalDialog>,
    );
    expect(endButton).toHaveFocus();
  });
});

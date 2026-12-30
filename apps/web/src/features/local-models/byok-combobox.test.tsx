// @vitest-environment jsdom
import { fireEvent, render } from "@testing-library/react";
import { expect, test, vi } from "vitest";

import { ByokCombobox } from "./byok-combobox";

function combobox(onCommit: () => void, onOpenChange: (open: boolean) => void) {
  return render(
    <ByokCombobox
      disabled={false}
      id="endpoint"
      label="Endpoint"
      onCommit={onCommit}
      onOpenChange={onOpenChange}
      onValueChange={() => {}}
      open
      options={[]}
      placeholder="https://"
      value=""
    />,
  );
}

test("keeps an Enter that picks an input method candidate from settling the value", () => {
  const onCommit = vi.fn();
  const onOpenChange = vi.fn();
  const view = combobox(onCommit, onOpenChange);
  const field = view.getByRole("combobox");
  // Browsers report the Enter that picks a candidate as the 229 key code.
  fireEvent.keyDown(field, { key: "Enter", keyCode: 229 });
  expect(onCommit).not.toHaveBeenCalled();
  expect(onOpenChange).not.toHaveBeenCalled();
  fireEvent.keyDown(field, { key: "Enter" });
  expect(onCommit).toHaveBeenCalledTimes(1);
  expect(onOpenChange).toHaveBeenCalledWith(false);
});

test("ticks several options without closing the list", () => {
  const onAdd = vi.fn();
  const onOpenChange = vi.fn();
  const onToggle = vi.fn();
  const onValueChange = vi.fn();
  const view = render(
    <ByokCombobox
      disabled={false}
      id="models"
      label="Models"
      onOpenChange={onOpenChange}
      onValueChange={onValueChange}
      open
      options={[{ value: "vendor/one" }, { value: "vendor/two" }]}
      placeholder="provider/model-name"
      selection={{ onAdd, onToggle, values: ["vendor/one"] }}
      value=""
    />,
  );
  expect(view.getByRole("listbox")).toHaveAttribute(
    "aria-multiselectable",
    "true",
  );
  expect(view.getByRole("option", { name: "vendor/one" })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  const other = view.getByRole("option", { name: "vendor/two" });
  expect(other).toHaveAttribute("aria-selected", "false");
  fireEvent.click(other);
  expect(onToggle).toHaveBeenCalledWith("vendor/two");
  expect(onValueChange).not.toHaveBeenCalled();
  expect(onOpenChange).not.toHaveBeenCalled();
  fireEvent.keyDown(view.getByRole("combobox"), { key: "Enter" });
  expect(onAdd).toHaveBeenCalledTimes(1);
});

test("stays usable while only its trailing control is disabled", () => {
  const view = render(
    <ByokCombobox
      disabled={false}
      id="model"
      label="Model"
      onOpenChange={() => {}}
      onValueChange={() => {}}
      open={false}
      options={[]}
      placeholder="provider/model-name"
      trailing={
        <button disabled type="button">
          List models
        </button>
      }
      value=""
    />,
  );
  const field = view.getByRole("combobox");
  expect(field).toBeEnabled();
  expect(field.parentElement).not.toHaveClass("pointer-events-none");
  expect(field.parentElement).not.toHaveClass("opacity-50");
});

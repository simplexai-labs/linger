import { fireEvent, render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { MoveFolderPickerDialog } from "./move-folder-picker-dialog";
const props = {
  folders: [
    { id: "a", name: "Alpha" },
    { id: "b", name: "Beta", parent_id: "a" },
  ],
  label: undefined,
  onMove: vi.fn(),
  onCancel: vi.fn(),
  rootLabel: "Home",
};
it("disables submission if the selected destination becomes unavailable", () => {
  const view = render(<MoveFolderPickerDialog {...props} />);
  fireEvent.click(screen.getByRole("button", { name: "Select Alpha" }));
  const move = screen.getByRole("button", { name: "Move here" });
  expect(move).toBeEnabled();
  view.rerender(
    <MoveFolderPickerDialog {...props} disabledFolderIds={new Set(["a"])} />,
  );
  expect(move).toBeDisabled();
  fireEvent.click(move);
  expect(props.onMove).not.toHaveBeenCalled();
});

it("matches nested folders by parent path even when collapsed", () => {
  render(<MoveFolderPickerDialog {...props} />);
  fireEvent.change(screen.getByRole("searchbox", { name: "Search folders" }), {
    target: { value: "ALPHA / be" },
  });
  expect(screen.getByText("Alpha / Beta")).toBeInTheDocument();
});

it("orders breadcrumbs from the root for out-of-order folders", () => {
  render(
    <MoveFolderPickerDialog
      {...props}
      folders={[{ id: "c", name: "Leaf", parent_id: "b" }, ...props.folders]}
    />,
  );
  fireEvent.change(screen.getByRole("searchbox", { name: "Search folders" }), {
    target: { value: "leaf" },
  });
  expect(screen.getByText("Alpha / Beta / Leaf")).toBeInTheDocument();
});

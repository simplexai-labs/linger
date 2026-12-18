import { renderToStaticMarkup } from "react-dom/server";
import { expect, it } from "vitest";
import { HighlightedText } from "./search-highlight";
it("marks original letters without losing adjacent text", () => {
  const html = renderToStaticMarkup(<HighlightedText text="İ-X-X" query="x" />);
  expect(html.replace(/<mark [^>]*>/g, "<mark>")).toBe(
    "İ-<mark>X</mark>-<mark>X</mark>",
  );
});

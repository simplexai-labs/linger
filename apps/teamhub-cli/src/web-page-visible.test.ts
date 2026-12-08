import { describe, expect, it } from "vitest";
import { htmlToMarkdown } from "./web-page.js";

describe("direct web content selection", () => {
  it.each([
    "<main hidden>Hidden template</main><main><p>Visible text</p></main>",
    '<main aria-hidden="true">Hidden template</main><main><p>Visible text</p></main>',
    "<div hidden><article>Hidden template</article></div><main><p>Visible text</p></main>",
    '<div aria-hidden="true"><article>Hidden template</article></div><article><p>Visible text</p></article>',
    "<dialog><article>Dialog content</article></dialog><main><p>Visible text</p></main>",
    "<body><noscript><main>Enable scripts</main></noscript><main><p>Visible text</p></main></body>",
    '<div role="dialog"><article>Modal content</article></div><main><p>Visible text</p></main>',
    "<nav><article>Navigation content</article></nav><main><p>Visible text</p></main>",
    "<form><article>Form content</article></form><main><p>Visible text</p></main>",
  ])("selects readable content outside hidden landmarks", async (html) => {
    const page = await htmlToMarkdown(html, "https://docs.example/page");
    expect(page.markdown).toBe("Visible text");
  });

  it.each([
    '<head hidden><base href="/docs/"><title>Docs</title></head>',
    '<head><base hidden href="/docs/"><title>Docs</title></head>',
  ])("keeps metadata independent of content visibility: %s", async (head) => {
    const page = await htmlToMarkdown(
      `${head}<body><main><a href="intro">Guide</a></main></body>`,
      "https://docs.example/site/page",
    );
    expect(page).toEqual({
      title: "Docs",
      markdown: "[Guide](https://docs.example/docs/intro)",
    });
  });

  it("keeps a visible article ahead of its surrounding main", async () => {
    const page = await htmlToMarkdown(
      '<main><p>Other content</p><article aria-hidden="false"><p>Article text</p></article></main>',
      "https://docs.example/page",
    );
    expect(page.markdown).toBe("Article text");
  });
});

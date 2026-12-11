import { expect, it } from "vitest";
import { openDirect } from "./web-page.js";

it.each([false, true])(
  "preserves complete Unicode characters at the web output limit (extra=%s)",
  async (extra) => {
    const prefix = "\u{1f600}".repeat(20_000);
    const page = await openDirect("https://example.test/text", {
      fetch: async () =>
        new Response(prefix + (extra ? "tail" : ""), {
          headers: { "content-type": "text/plain; charset=utf-8" },
        }),
    });
    expect(page.markdown).toBe(prefix);
    expect(page.truncated).toBe(extra);
  },
);

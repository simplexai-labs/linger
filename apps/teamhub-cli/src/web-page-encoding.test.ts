import { describe, expect, it } from "vitest";
import { openDirect } from "./web-page.js";

async function read(bytes: Uint8Array<ArrayBuffer>, contentType: string) {
  return openDirect("https://docs.example/page", {
    fetch: async () =>
      new Response(bytes, { headers: { "content-type": contentType } }),
  });
}

describe("direct web page encodings", () => {
  it.each([
    '<meta name="description" content="charset=windows-1252">',
    '<!-- <meta charset="windows-1252"> -->',
    "<script>const example = '<meta charset=\"windows-1252\">';</script>",
    '<meta http-equiv="x content-type" content="text/html; charset=windows-1252">',
  ])("ignores encoding text outside an encoding declaration", async (head) => {
    const page = await read(
      Buffer.from(`${head}<main>Café</main>`),
      "text/html",
    );
    expect(page.markdown).toBe("Café");
  });

  it.each([
    "text/plain; x-charset=windows-1252",
    'text/plain; note="charset=windows-1252"',
  ])("uses only the charset MIME parameter in %s", async (contentType) => {
    expect((await read(Buffer.from("Café"), contentType)).markdown).toBe(
      "Café",
    );
  });

  it.each([
    '<meta charset="windows-1252">',
    '<meta http-equiv="Content-Type" content="text/html; charset=windows-1252">',
  ])("honors a real HTML encoding declaration", async (head) => {
    const bytes = Buffer.from(`${head}<main>Café</main>`, "latin1");
    expect((await read(bytes, "text/html")).markdown).toBe("Café");
  });

  it.each([
    "text/html; charset='windows-1252'",
    "text/html; charset = windows-1252",
    "charset=windows-1252",
  ])("accepts legacy HTML meta content syntax: %s", async (content) => {
    const bytes = Buffer.from(
      `<meta http-equiv="Content-Type" content="${content}"><main>Café</main>`,
      "latin1",
    );
    expect((await read(bytes, "text/html")).markdown).toBe("Café");
  });

  it.each([
    '<meta charset="utf-16">',
    '<meta charset="utf-16le">',
    '<meta charset="utf-16be">',
    '<meta charset="ucs-2">',
    '<meta charset="unicode">',
    '<meta http-equiv="Content-Type" content="text/html; charset=utf-16be">',
  ])("uses UTF-8 for a UTF-16 label declared in HTML: %s", async (head) => {
    const bytes = Buffer.from(`${head}<main>Hello Café</main>`);
    expect((await read(bytes, "text/html")).markdown).toBe("Hello Café");
  });

  it.each([
    Buffer.from("\ufeffCafé"),
    Buffer.from("\ufeffCafé", "utf16le"),
    Buffer.from("\ufeffCafé", "utf16le").swap16(),
  ])(
    "honors a Unicode byte-order mark before the served charset",
    async (bytes) => {
      expect(
        (await read(bytes, "text/plain; charset=windows-1252")).markdown,
      ).toBe("Café");
    },
  );
});

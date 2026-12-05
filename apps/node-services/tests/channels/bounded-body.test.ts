import { describe, expect, it } from "vitest";

import { readBoundedBytes } from "../../src/channels/bounded-body.js";

function streamed(chunks: readonly number[]): Response {
  let cancelled = false;
  const body = new ReadableStream<Uint8Array>({
    pull(controller) {
      const size = chunks[0];
      if (size === undefined || cancelled) {
        controller.close();
        return;
      }
      chunks = chunks.slice(1);
      controller.enqueue(new Uint8Array(size).fill(1));
    },
    cancel() {
      cancelled = true;
    },
  });
  // No content-length, as a chunked or lying server would send.
  return new Response(body);
}

describe("readBoundedBytes", () => {
  it("reads a body within the limit", async () => {
    const bytes = await readBoundedBytes(streamed([3, 4]), 10);
    expect(bytes?.byteLength).toBe(7);
  });

  it("stops at the limit without a content-length", async () => {
    expect(await readBoundedBytes(streamed([6, 6, 6]), 10)).toBeUndefined();
  });

  it("refuses a declared length over the limit before reading", async () => {
    const res = new Response(new Uint8Array(4), {
      headers: { "content-length": "999" },
    });
    expect(await readBoundedBytes(res, 10)).toBeUndefined();
  });
});

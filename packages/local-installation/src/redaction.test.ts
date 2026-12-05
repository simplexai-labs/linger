import { describe, expect, it } from "vitest";
import { redactWithUrlStrip } from "./redaction.js";

describe("redactWithUrlStrip", () => {
  it("strips HTTP(S) query strings and fragments and redacts tokens and URL credentials", () => {
    const raw =
      "Download failed for https://user:pass@cdn.example/kit.tgz?token=secret123#frag with Bearer top-secret-token and api_key=abc123";
    expect(redactWithUrlStrip(raw)).toBe(
      "Download failed for https://[REDACTED]@cdn.example/kit.tgz with Bearer [REDACTED] and api_key=[REDACTED]",
    );
  });

  it("strips standalone URL fragments without query strings", () => {
    expect(
      redactWithUrlStrip("Fetch error at http://cdn.example/kit.tgz#section"),
    ).toBe("Fetch error at http://cdn.example/kit.tgz");
  });
});

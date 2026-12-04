import { expect, it } from "vitest";
import { redact } from "./redaction.js";

it("keeps a credential value on its own line so tracebacks stay intact", () => {
  for (const scheme of ["Bearer", "Basic", "ApiKey"]) {
    const tail = "\nTraceback (most recent call last):\nValueError: bad state";
    expect(redact(`Authorization: ${scheme}${tail}`)).toBe(
      `Authorization: [REDACTED]${tail}`,
    );
    expect(redact(`${scheme}\nTraceback (most recent call last):`)).toBe(
      `${scheme}\nTraceback (most recent call last):`,
    );
  }
  expect(redact("api_key:\nTraceback (most recent call last):")).toBe(
    "api_key:\nTraceback (most recent call last):",
  );
  expect(redact("Authorization: Bearer\tabc.def.ghi")).toBe(
    "Authorization: [REDACTED]",
  );
  expect(redact("Bearer  abc.def.ghi")).toBe("Bearer [REDACTED]");
});

it("redacts punctuated standalone ApiKey tokens that start with a word", () => {
  for (const token of [
    "a-9f8e7d6c5b4a",
    "a/b+c0123456789",
    "in-prod-0123456789",
    "the_live_secret_42",
    "missing-but-secret-9",
    "status.9f8e7d6c",
  ]) {
    const redacted = redact(`request sent ApiKey ${token} upstream`);
    expect(redacted).toBe("request sent ApiKey [REDACTED] upstream");
  }
});

it("leaves ApiKey prose whose whole next word is ordinary text alone", () => {
  for (const prose of [
    "ApiKey header is required.",
    "ApiKey authentication failed.",
    "ApiKey missing.",
    "ApiKey invalid: check settings",
    "ApiKey is not set",
    "ApiKey value was empty",
  ]) {
    expect(redact(prose)).toBe(prose);
  }
});

it("redacts assignments whose key starts with a digit", () => {
  expect(redact("1-token=abc123 0.api_key=def456 2fa-token=ghi789")).toBe(
    "1-token=[REDACTED] 0.api_key=[REDACTED] 2fa-token=[REDACTED]",
  );
  expect(redact("--api-key=flagsecret99 MY_TOKEN: xyz")).toBe(
    "--api-key=[REDACTED] MY_TOKEN: [REDACTED]",
  );
});

it("stays linear on long hyphen and digit runs", () => {
  for (const input of ["a-".repeat(32_768), "1-".repeat(32_768)]) {
    const started = performance.now();
    expect(redact(input)).toBe(input);
    expect(performance.now() - started).toBeLessThan(100);
  }
});

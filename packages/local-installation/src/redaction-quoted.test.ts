import { expect, it } from "vitest";
import { excerptLine, lineRedactor, redact } from "./redaction.js";

it.each(["password", "api_key", "token", "client_secret"])(
  "redacts the complete escaped JSON %s value",
  (key) => {
    const secret = 'prefix"private-tail\\suffix';
    const line = JSON.stringify({ [key]: secret, status: "failed" });
    expect(redact(line)).toBe(`{"${key}":[REDACTED],"status":"failed"}`);
  },
);

it("keeps escaped single quotes inside the value being redacted", () => {
  expect(redact("password='prefix\\'private-tail' status=failed")).toBe(
    "password=[REDACTED] status=failed",
  );
});

it("does not consume a diagnostic after a quoted value ending in a backslash", () => {
  expect(
    redact(JSON.stringify({ token: "private\\", reason: "timeout" })),
  ).toBe('{"token":[REDACTED],"reason":"timeout"}');
});

it("redacts escaped credentials split across log stream writes", () => {
  const lines: string[] = [];
  const output = lineRedactor((line) => lines.push(line));
  output.write('password="prefix\\');
  output.write('"private-tail" status=failed\n');
  output.flush();
  expect(lines).toEqual(["password=[REDACTED] status=failed\n"]);
});

it.each(["my secret", "abc,def"])(
  "masks a literal trailing backslash in the quoted value %s",
  (secret) => {
    expect(redact(`password='${secret}\\' status=failed`)).toBe(
      "password=[REDACTED]",
    );
  },
);

it.each(["'", '"'])(
  "masks an unclosed %s credential ending with a backslash",
  (quote) => {
    expect(redact(`token=${quote}prefix private\\`)).toBe("token=[REDACTED]");
  },
);

it("redacts diagnostic excerpts cut inside a quoted credential", () => {
  const line = `password="prefix\\"private tail ${"secret ".repeat(50)}" status=failed`;
  const excerpt = excerptLine(line, 60);
  expect(excerpt.endsWith("\u2026")).toBe(true);
  expect(redact(excerpt)).toBe("password=[REDACTED]");
});

it.each(["\n", "\r\n"])(
  "preserves the next diagnostic after an unclosed credential and %j",
  (newline) => {
    expect(redact(`password="prefix private${newline}reason=timeout`)).toBe(
      `password=[REDACTED]${newline}reason=timeout`,
    );
  },
);

it("redacts an unclosed quoted credential when a split stream is flushed", () => {
  const lines: string[] = [];
  const output = lineRedactor((line) => lines.push(line));
  output.write('password="prefix\\');
  output.write('"private tail\\');
  output.flush();
  expect(lines).toEqual(["password=[REDACTED]\n"]);
});

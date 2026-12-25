import { copyFileSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const source = path.resolve(
  import.meta.dirname,
  "../local-daemon/internal/provider/native/pi_structured_output.mjs",
);

type RequestHook = (event: {
  payload: Record<string, unknown>;
}) => Record<string, unknown> | undefined;

let directory = "";

afterEach(() => {
  vi.unstubAllEnvs();
  rmSync(directory, { recursive: true, force: true });
});

beforeEach(() => {
  directory = mkdtempSync(path.join(os.tmpdir(), "pi-structured-"));
  copyFileSync(source, path.join(directory, "pi_structured_output.mjs"));
  writeFileSync(path.join(directory, "structured.json"), '{"type":"object"}');
});

/** Loads the module anew, as Pi does for every session of one process. */
async function loadHook(session = 1): Promise<RequestHook> {
  const file = pathToFileURL(path.join(directory, "pi_structured_output.mjs"));
  const extension = (await import(`${file.href}?session=${session}`)) as {
    default: (pi: { on: (name: string, hook: RequestHook) => void }) => void;
  };
  let hook: RequestHook | undefined;
  extension.default({
    on: (_name, registered) => {
      hook = registered;
    },
  });
  return hook!;
}

it("cuts only a warm-up's own request to one output token", async () => {
  vi.stubEnv("LINGER_PI_WARMUP_READ_ONLY", "1");
  const hook = await loadHook();
  const payload = { messages: [], max_completion_tokens: 8192 };

  const warmup = hook({ payload });
  expect(warmup).toMatchObject({
    max_tokens: 1,
    response_format: { json_schema: { schema: { type: "object" } } },
  });
  expect(warmup).not.toHaveProperty("max_completion_tokens");

  const firstTurn = (await loadHook(2))({ payload });
  expect(firstTurn).toMatchObject({ max_completion_tokens: 8192 });
  expect(firstTurn).not.toHaveProperty("max_tokens");
});

it("leaves the output limit alone without a warm-up", async () => {
  vi.stubEnv("LINGER_PI_WARMUP_READ_ONLY", "");
  const hook = await loadHook();
  expect(
    hook({ payload: { messages: [], max_completion_tokens: 8192 } }),
  ).toMatchObject({ max_completion_tokens: 8192 });
});

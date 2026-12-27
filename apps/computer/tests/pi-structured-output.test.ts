import {
  copyFileSync,
  mkdtempSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createRequire } from "node:module";
import os from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const source = path.resolve(
  import.meta.dirname,
  "../local-daemon/internal/provider/native/pi_structured_output.mjs",
);

const SKYDIVE_PRIORITY_CACHE_KEY = Symbol.for("linger.pi.skydivePriority");

type Hook = (
  event: Record<string, unknown>,
  ctx?: Record<string, unknown>,
) => unknown;

let directory = "";

afterEach(() => {
  vi.unstubAllEnvs();
  delete (globalThis as Record<symbol, unknown>)[SKYDIVE_PRIORITY_CACHE_KEY];
  rmSync(directory, { recursive: true, force: true });
});

beforeEach(() => {
  directory = mkdtempSync(path.join(os.tmpdir(), "pi-structured-"));
  copyFileSync(source, path.join(directory, "pi_structured_output.mjs"));
  writeFileSync(path.join(directory, "structured.json"), '{"type":"object"}');
});

/** Loads the module anew, as Pi does for every session of one process. */
async function loadHooks(session = 1) {
  const file = pathToFileURL(path.join(directory, "pi_structured_output.mjs"));
  const extension = (await import(`${file.href}?session=${session}`)) as {
    default: (pi: { on: (name: string, hook: Hook) => void }) => void;
  };
  const hooks = new Map<string, Hook>();
  extension.default({
    on: (name, hook) => hooks.set(name, hook),
  });
  return (
    name: string,
    event: Record<string, unknown> = {},
    ctx?: Record<string, unknown>,
  ) => hooks.get(name)?.(event, ctx);
}

const recovery = { reason: "overflow", willRetry: true };
const lengthStop = {
  role: "assistant",
  stopReason: "length",
  usage: { output: 1 },
};

it("cuts only a warm-up's own request to one output token", async () => {
  vi.stubEnv("LINGER_PI_WARMUP_READ_ONLY", "1");
  const emit = await loadHooks();
  const payload = { messages: [], max_completion_tokens: 8192 };

  const warmup = emit("before_provider_request", { payload });
  expect(warmup).toMatchObject({
    max_tokens: 1,
    response_format: { json_schema: { schema: { type: "object" } } },
  });
  expect(warmup).not.toHaveProperty("max_completion_tokens");

  emit("message_end", { message: lengthStop });
  expect(emit("session_before_compact", recovery)).toEqual({ cancel: true });
  expect(emit("session_before_compact", recovery)).toBeUndefined();
  emit("agent_settled");

  const next = await loadHooks(2);
  const firstTurn = next("before_provider_request", { payload });
  expect(firstTurn).toMatchObject({ max_completion_tokens: 8192 });
  expect(firstTurn).not.toHaveProperty("max_tokens");
  next("message_end", { message: lengthStop });
  expect(next("session_before_compact", recovery)).toBeUndefined();
});

it.each([
  { ...lengthStop, stopReason: "error" },
  { ...lengthStop, usage: { output: 0 } },
])("preserves recovery for unexpected warm-up results %o", async (message) => {
  vi.stubEnv("LINGER_PI_WARMUP_READ_ONLY", "1");
  const emit = await loadHooks();
  emit("before_provider_request", { payload: {} });
  emit("message_end", { message });
  expect(emit("session_before_compact", recovery)).toBeUndefined();
  emit("before_provider_request", { payload: {} });
  emit("message_end", { message: lengthStop });
  expect(emit("session_before_compact", recovery)).toBeUndefined();
});

it("forgets a capped response on settlement even when Pi skips recovery", async () => {
  vi.stubEnv("LINGER_PI_WARMUP_READ_ONLY", "1");
  const emit = await loadHooks();
  emit("before_provider_request", { payload: {} });
  emit("message_end", { message: lengthStop });
  expect(emit("session_before_compact", { reason: "manual" })).toBeUndefined();
  expect(
    emit("session_before_compact", { ...recovery, willRetry: false }),
  ).toBeUndefined();
  emit("agent_settled");
  expect(emit("session_before_compact", recovery)).toBeUndefined();
});

it("does not cap the next session when a warm-up settles without a request", async () => {
  vi.stubEnv("LINGER_PI_WARMUP_READ_ONLY", "1");
  (await loadHooks())("agent_settled");

  const next = await loadHooks(2);
  const payload = { messages: [], max_completion_tokens: 8192 };
  const firstTurn = next("before_provider_request", { payload });
  expect(firstTurn).toMatchObject({ max_completion_tokens: 8192 });
  expect(firstTurn).not.toHaveProperty("max_tokens");
});

it("leaves the output limit alone without a warm-up", async () => {
  vi.stubEnv("LINGER_PI_WARMUP_READ_ONLY", "");
  const emit = await loadHooks();
  expect(
    emit("before_provider_request", {
      payload: { messages: [], max_completion_tokens: 8192 },
    }),
  ).toMatchObject({ max_completion_tokens: 8192 });
  emit("message_end", { message: lengthStop });
  expect(emit("session_before_compact", recovery)).toBeUndefined();
});

it("retains X-Skydive-Priority across session reloads and avoids OpenAI buildHeaders tombstones", async () => {
  const piAiDir = realpathSync(
    path.join(
      realpathSync(
        path.resolve(
          import.meta.dirname,
          "../node_modules/@earendil-works/pi-coding-agent",
        ),
      ),
      "../pi-ai",
    ),
  );
  const openaiEntry = createRequire(path.join(piAiDir, "package.json")).resolve(
    "openai",
  );
  const { buildHeaders } = (await import(
    pathToFileURL(path.join(path.dirname(openaiEntry), "internal/headers.mjs"))
      .href
  )) as {
    buildHeaders: (headers: Record<string, string | null | undefined>[]) => {
      values: Headers;
      nulls: Set<string>;
    };
  };

  vi.stubEnv("LINGER_PI_SKYDIVE_PRIORITY", "foreground");
  const emit1 = await loadHooks(101);
  // Consumed once at load so child processes never inherit it.
  expect(process.env.LINGER_PI_SKYDIVE_PRIORITY).toBeUndefined();

  // Session reload within the same resident process retains cached priority.
  const emit2 = await loadHooks(102);

  for (const [label, emit, modelHeaders, eventHeaders] of [
    [
      "load 1: model canonical + event lower",
      emit1,
      { "X-Skydive-Priority": "old" },
      { "x-skydive-priority": "old2" },
    ],
    [
      "load 2: event canonical + event lower",
      emit2,
      undefined,
      { "X-Skydive-Priority": "old", "x-skydive-priority": "old2" },
    ],
    [
      "load 2: model canonical + model lower",
      emit2,
      { "X-Skydive-Priority": "old", "x-skydive-priority": "old2" },
      {},
    ],
  ] as const) {
    const headers: Record<string, string | null | undefined> = {
      ...eventHeaders,
    };
    const model = {
      provider: "localmodels-lib-remote.0123456789abcdef01234567",
      id: "qwen4",
      api: "openai-completions",
      ...(modelHeaders ? { headers: modelHeaders } : {}),
    };
    emit("before_provider_headers", { headers }, { model });
    const built = buildHeaders([
      Object.assign({ ...(modelHeaders ?? {}) }, headers),
    ]);
    expect(built.values.get("x-skydive-priority"), label).toBe("foreground");
    expect(built.nulls.has("x-skydive-priority"), label).toBe(false);
  }

  // BYOK strips stray headers even on reload.
  const byokHeaders: Record<string, string | null | undefined> = {
    "X-Skydive-Priority": "foreground",
  };
  emit2(
    "before_provider_headers",
    { headers: byokHeaders },
    {
      model: {
        provider: "localmodels-byok",
        id: "demo",
        api: "openai-completions",
      },
    },
  );
  const byokBuilt = buildHeaders([byokHeaders]);
  expect(byokBuilt.values.get("x-skydive-priority")).toBeNull();
  expect(byokBuilt.nulls.has("x-skydive-priority")).toBe(true);

  // Explicit empty env clears cached priority on next load and strips stray headers.
  vi.stubEnv("LINGER_PI_SKYDIVE_PRIORITY", "");
  const emit3 = await loadHooks(103);
  const unsetHeaders: Record<string, string | null | undefined> = {
    "X-Skydive-Priority": "background",
  };
  emit3(
    "before_provider_headers",
    { headers: unsetHeaders },
    {
      model: {
        provider: "localmodels-lib-qwen",
        id: "qwen3.5",
        api: "openai-completions",
      },
    },
  );
  const unsetBuilt = buildHeaders([unsetHeaders]);
  expect(unsetBuilt.values.get("x-skydive-priority")).toBeNull();
  expect(unsetBuilt.nulls.has("x-skydive-priority")).toBe(true);
});

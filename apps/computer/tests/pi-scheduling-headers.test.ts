import {
  copyFileSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { ModelRegistry, ModelRuntime } from "@earendil-works/pi-coding-agent";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

interface PiUiObsMetaExports {
  isOnDeviceLocalKitModel: (model: unknown) => boolean;
  validateSchedulingHeaders: (
    rawHeaders: unknown,
  ) => Record<string, string> | undefined;
}

interface PiMcpExports {
  registerSkydivePriorityHeaders: (
    pi: unknown,
    options?: { priority?: string },
  ) => boolean;
  registerSchedulingHeaderHooks: (
    pi: unknown,
    schedulingFile: unknown,
    options?: { isWarmup?: boolean },
  ) => boolean;
  registerCompactionGuard: (
    pi: unknown,
    options?: {
      compactFn?: (...args: unknown[]) => Promise<unknown>;
      schedulingFile?: string;
    },
  ) => boolean;
}

async function loadPiUiObsMeta(): Promise<PiUiObsMetaExports> {
  const url = new URL("../tools/pi-ui-obs-meta.mjs", import.meta.url).href;
  return (await import(url)) as PiUiObsMetaExports;
}

async function loadPiMcp(): Promise<PiMcpExports> {
  const url = new URL("../tools/pi-mcp.mjs", import.meta.url).href;
  return (await import(url)) as PiMcpExports;
}

const piSchedulingSrc = path.resolve(
  import.meta.dirname,
  "../local-daemon/internal/provider/native/pi_scheduling.mjs",
);
const piStructuredSrc = path.resolve(
  import.meta.dirname,
  "../local-daemon/internal/provider/native/pi_structured_output.mjs",
);

const sampleHeaders = {
  "X-Linger-Tier": "interactive",
  "X-Linger-Priority": "10",
  "X-Linger-Blocking-Parent": "op-parent-1",
  "X-Linger-Session-Key": "room:main",
  "X-Linger-Request-Id": "req-1",
  "X-Linger-Room-Id": "room-1",
  "X-Linger-Run-Kind": "chat",
};

const onDeviceLocalModel = {
  provider: "localmodels-lib-qwen4",
  api: "openai-completions",
  baseUrl: "http://127.0.0.1:43210/v1",
};

const forbiddenModels = [
  [
    "remote Kit (loopback URL)",
    {
      provider: "localmodels-lib-remote.aabbccdd1122334455667788",
      api: "openai-completions",
      baseUrl: "http://127.0.0.1:43210/v1",
    },
  ],
  [
    "remote Kit (remote URL)",
    {
      provider: "localmodels-lib-remote.aabbccdd1122334455667788",
      api: "openai-completions",
      baseUrl: "https://kit.example.com/v1",
    },
  ],
  [
    "BYOK provider",
    {
      provider: "localmodels-byok",
      api: "openai-completions",
      baseUrl: "https://api.openai.com/v1",
    },
  ],
  [
    "self-hosted non-Kit provider",
    {
      provider: "localmodels-byok-aabbccdd1122334455667788",
      api: "openai-completions",
      baseUrl: "http://127.0.0.1:11434/v1",
    },
  ],
  [
    "local provider name with non-loopback baseUrl",
    {
      provider: "localmodels-lib-qwen4",
      api: "openai-completions",
      baseUrl: "http://192.168.1.50:8080/v1",
    },
  ],
  [
    "local provider name with https scheme",
    {
      provider: "localmodels-lib-qwen4",
      api: "openai-completions",
      baseUrl: "https://127.0.0.1:8080/v1",
    },
  ],
  [
    "local provider name with missing baseUrl (would default to OpenAI cloud)",
    {
      provider: "localmodels-lib-qwen4",
      api: "openai-completions",
    },
  ],
  [
    "local provider name with blank baseUrl",
    {
      provider: "localmodels-lib-qwen4",
      api: "openai-completions",
      baseUrl: "   ",
    },
  ],
  [
    "cloud provider",
    {
      provider: "anthropic",
      api: "anthropic-messages",
      baseUrl: "https://api.anthropic.com",
    },
  ],
] as const;

let directory = "";

beforeEach(() => {
  directory = mkdtempSync(path.join(os.tmpdir(), "pi-sched-test-"));
  copyFileSync(piSchedulingSrc, path.join(directory, "pi_scheduling.mjs"));
  copyFileSync(
    piStructuredSrc,
    path.join(directory, "pi_structured_output.mjs"),
  );
  writeFileSync(path.join(directory, "structured.json"), '{"type":"object"}');
  writeFileSync(
    path.join(directory, "linger-scheduling.json"),
    JSON.stringify({ headers: sampleHeaders }),
  );
});

afterEach(() => {
  rmSync(directory, { recursive: true, force: true });
});

async function loadExtension(filename: string, tag: number) {
  const url = pathToFileURL(path.join(directory, filename));
  const mod = (await import(`${url.href}?t=${tag}`)) as {
    default: (pi: {
      on: (
        name: string,
        fn: (
          event: Record<string, unknown>,
          ctx?: Record<string, unknown>,
        ) => unknown,
      ) => void;
    }) => void;
  };
  const hooks = new Map<
    string,
    (event: Record<string, unknown>, ctx?: Record<string, unknown>) => unknown
  >();
  mod.default({
    on: (name, fn) => hooks.set(name, fn),
  });
  return (
    name: string,
    event: Record<string, unknown>,
    ctx?: Record<string, unknown>,
  ) => hooks.get(name)?.(event, ctx);
}

describe("WS3 Pi scheduling header isolation", () => {
  it("identifies only on-device loopback localmodels-lib-* models", async () => {
    const { isOnDeviceLocalKitModel } = await loadPiUiObsMeta();
    expect(isOnDeviceLocalKitModel(onDeviceLocalModel)).toBe(true);
    expect(
      isOnDeviceLocalKitModel({
        provider: "localmodels-lib-qwen4",
        api: "openai-completions",
        baseUrl: "http://[::1]:8080/v1",
      }),
    ).toBe(true);
    for (const [, model] of forbiddenModels) {
      expect(isOnDeviceLocalKitModel(model)).toBe(false);
    }
  });

  it("rejects invalid values and __-prefixed session keys", async () => {
    const { validateSchedulingHeaders } = await loadPiUiObsMeta();
    expect(
      validateSchedulingHeaders({
        "X-Linger-Tier": "invalid",
        "X-Linger-Priority": "101",
        "X-Linger-Session-Key": "__reserved",
        "X-Linger-Run-Kind": "bogus",
        "X-Linger-Room-Id": "bad\r\nheader",
      }),
    ).toBeUndefined();
  });

  it.each(["pi_scheduling.mjs", "pi_structured_output.mjs"])(
    "%s injects X-Linger-* headers ONLY on on-device local Kit models",
    async (filename) => {
      const emit = await loadExtension(filename, Date.now());
      const localHeaders: Record<string, unknown> = {
        Authorization: "Bearer secret",
      };
      emit(
        "before_provider_headers",
        { headers: localHeaders },
        { model: onDeviceLocalModel },
      );
      const { "X-Linger-Request-Id": firstReqId, ...restSample } =
        sampleHeaders;
      expect(localHeaders).toMatchObject({
        Authorization: "Bearer secret",
        ...restSample,
      });
      expect(typeof localHeaders["X-Linger-Request-Id"]).toBe("string");
      expect(String(localHeaders["X-Linger-Request-Id"])).toMatch(
        new RegExp(`^${firstReqId}:[0-9a-f-]{36}$`),
      );

      // Consecutive requests in the same turn MUST emit distinct X-Linger-Request-Id
      // values so ModelServer never raises 409 CallConflictError.
      const secondHeaders: Record<string, unknown> = {};
      emit(
        "before_provider_headers",
        { headers: secondHeaders },
        { model: onDeviceLocalModel },
      );
      expect(secondHeaders["X-Linger-Request-Id"]).not.toBe(
        localHeaders["X-Linger-Request-Id"],
      );
      expect(String(secondHeaders["X-Linger-Request-Id"])).toMatch(
        /^[A-Za-z0-9._:/-]{1,128}$/,
      );

      for (const [, model] of forbiddenModels) {
        const untouched: Record<string, unknown> = {
          Authorization: "Bearer remote-key",
        };
        emit("before_provider_headers", { headers: untouched }, { model });
        expect(untouched).toEqual({ Authorization: "Bearer remote-key" });

        // Stale X-Linger-* headers on event.headers or model.headers MUST be
        // stripped (set to null for Pi deletion) even on non-local models!
        const withStale: Record<string, unknown> = {
          Authorization: "Bearer remote-key",
          "x-linger-room-id": "stale-room",
        };
        emit(
          "before_provider_headers",
          { headers: withStale },
          {
            model: {
              ...model,
              headers: { "X-Linger-Session-Key": "stale-session" },
            },
          },
        );
        expect(withStale).toEqual({
          Authorization: "Bearer remote-key",
          "x-linger-room-id": null,
          "X-Linger-Session-Key": null,
        });
      }
    },
  );

  it("pi-mcp registerSchedulingHeaderHooks handles foreground turns, inline compaction, internal CacheWarmer, and non-local isolation", async () => {
    const { registerSchedulingHeaderHooks } = await loadPiMcp();
    const hooks = new Map<
      string,
      Array<
        (
          event: Record<string, unknown>,
          ctx?: Record<string, unknown>,
        ) => unknown
      >
    >();
    const pi = {
      on: (
        name: string,
        fn: (
          event: Record<string, unknown>,
          ctx?: Record<string, unknown>,
        ) => unknown,
      ) => {
        const list = hooks.get(name) ?? [];
        list.push(fn);
        hooks.set(name, list);
      },
    };
    const emitAll = (
      name: string,
      event: Record<string, unknown> = {},
      ctx?: Record<string, unknown>,
    ) => {
      for (const fn of hooks.get(name) ?? []) {
        fn(event, ctx);
      }
    };

    const schedPath = path.join(directory, "linger-scheduling.json");
    expect(registerSchedulingHeaderHooks(pi, schedPath)).toBe(true);

    // 1. Foreground turn on on-device local model gets full headers + unique request id.
    emitAll("agent_start");
    const fgHeaders1: Record<string, unknown> = {};
    emitAll(
      "before_provider_headers",
      { headers: fgHeaders1 },
      { model: onDeviceLocalModel },
    );
    const { "X-Linger-Request-Id": baseReqId, ...restSample } = sampleHeaders;
    expect(fgHeaders1).toMatchObject(restSample);
    expect(String(fgHeaders1["X-Linger-Request-Id"])).toMatch(
      new RegExp(`^${baseReqId}:[0-9a-f-]{36}$`),
    );

    const fgHeaders2: Record<string, unknown> = {};
    emitAll(
      "before_provider_headers",
      { headers: fgHeaders2 },
      { model: onDeviceLocalModel },
    );
    expect(fgHeaders2["X-Linger-Request-Id"]).not.toBe(
      fgHeaders1["X-Linger-Request-Id"],
    );

    // 2. Inline auto-compaction during foreground turn marks X-Linger-Run-Kind=compact
    //    and uses a fresh unique request id.
    emitAll("session_before_compact");
    const compactHeaders: Record<string, unknown> = {};
    emitAll(
      "before_provider_headers",
      { headers: compactHeaders },
      { model: onDeviceLocalModel },
    );
    expect(compactHeaders).toMatchObject({
      "X-Linger-Tier": "interactive",
      "X-Linger-Run-Kind": "compact",
    });
    expect(compactHeaders["X-Linger-Request-Id"]).not.toBe(
      fgHeaders2["X-Linger-Request-Id"],
    );
    emitAll("session_compact");
    emitAll("agent_end");

    // 3. Internal CacheWarmer request outside foreground/compaction is downgraded to background/warmup.
    const cacheWarmerHeaders: Record<string, unknown> = {};
    emitAll(
      "before_provider_headers",
      { headers: cacheWarmerHeaders },
      { model: onDeviceLocalModel },
    );
    expect(cacheWarmerHeaders["X-Linger-Tier"]).toBe("background");
    expect(cacheWarmerHeaders["X-Linger-Run-Kind"]).toBe("warmup");
    expect(cacheWarmerHeaders["X-Linger-Blocking-Parent"]).toBeUndefined();

    // 4. Remote Kit / BYOK / cloud models remain strictly untouched.
    emitAll("agent_start");
    for (const [, model] of forbiddenModels) {
      const untouched: Record<string, unknown> = {
        Authorization: "Bearer other",
      };
      emitAll("before_provider_headers", { headers: untouched }, { model });
      expect(untouched).toEqual({ Authorization: "Bearer other" });
    }
  });

  it("pi-mcp registerCompactionGuard injects unique scheduling headers on automatic split-turn compaction streamSimple calls ONLY for on-device local Kit models", async () => {
    const { registerCompactionGuard } = await loadPiMcp();
    const hooks = new Map<
      string,
      Array<
        (
          event: Record<string, unknown>,
          ctx?: Record<string, unknown>,
        ) => unknown
      >
    >();
    const pi = {
      on: (
        name: string,
        fn: (
          event: Record<string, unknown>,
          ctx?: Record<string, unknown>,
        ) => unknown,
      ) => {
        const list = hooks.get(name) ?? [];
        list.push(fn);
        hooks.set(name, list);
      },
    };
    const capturedCalls: Array<{
      modelHeaders: Record<string, unknown> | undefined;
      headers: Record<string, unknown> | undefined;
    }> = [];
    const fakeCompactFn = async (
      _prep: unknown,
      model: unknown,
      _a: unknown,
      _b: unknown,
      _c: unknown,
      _d: unknown,
      _e: unknown,
      streamFn: (
        m: unknown,
        ctx: unknown,
        opts: Record<string, unknown>,
      ) => Promise<unknown>,
    ) => {
      // Simulate split-turn compaction making TWO provider calls (summary + turn prefix).
      await streamFn(model, { messages: [] }, { headers: { "X-Custom": "1" } });
      await streamFn(model, { messages: [] }, { headers: { "X-Custom": "2" } });
      return {
        summary: "ok",
        firstKeptEntryId: "keep",
        tokensBefore: 2000,
      };
    };

    const schedPath = path.join(directory, "linger-scheduling.json");
    expect(
      registerCompactionGuard(pi, {
        compactFn: fakeCompactFn as unknown as (
          ...args: unknown[]
        ) => Promise<unknown>,
        schedulingFile: schedPath,
      }),
    ).toBe(true);

    const handler = hooks.get("session_before_compact")![0]!;
    const makeCtx = (model: Record<string, unknown>) => ({
      model: { ...model, contextWindow: 32768 },
      thinkingLevel: "low",
      modelRegistry: {
        streamSimple: async (
          m: Record<string, unknown>,
          _c: unknown,
          opts: Record<string, unknown>,
        ) => {
          capturedCalls.push({
            modelHeaders: m.headers as Record<string, unknown> | undefined,
            headers: opts.headers as Record<string, unknown> | undefined,
          });
          return {
            async *[Symbol.asyncIterator]() {},
            result: async () => ({ stopReason: "stop" }),
          };
        },
      },
    });
    const prep = {
      firstKeptEntryId: "keep",
      messagesToSummarize: [{ role: "user", content: "hello" }],
      turnPrefixMessages: [],
      isSplitTurn: true,
      tokensBefore: 2000,
    };

    // 1. On-device local Kit model receives scheduling headers + unique per-call
    //    X-Linger-Request-Id, and strips stale X-Linger-* from model.headers.
    await handler(
      { reason: "threshold", preparation: prep, branchEntries: [] },
      makeCtx({
        ...onDeviceLocalModel,
        headers: {
          "X-LocalModels-Model": "qwen4-35b",
          "x-linger-blocking-parent": "stale-parent",
        },
      }),
    );
    expect(capturedCalls).toHaveLength(2);
    expect(capturedCalls[0]?.modelHeaders).toEqual({
      "X-LocalModels-Model": "qwen4-35b",
    });
    expect(capturedCalls[0]?.headers).toMatchObject({
      "X-Custom": "1",
      "X-Linger-Tier": "interactive",
      "X-Linger-Priority": "10",
      "X-Linger-Room-Id": "room-1",
      "X-Linger-Session-Key": "room:main",
      "X-Linger-Run-Kind": "compact",
    });
    expect(
      capturedCalls[0]?.headers?.["X-Linger-Blocking-Parent"],
    ).toBeUndefined();
    expect(capturedCalls[0]?.headers?.["X-Linger-Request-Id"]).not.toBe(
      capturedCalls[1]?.headers?.["X-Linger-Request-Id"],
    );

    // 2. Remote Kit, BYOK, and blank-baseUrl models receive ZERO X-Linger-* headers
    //    and have any stale X-Linger-* stripped from model.headers!
    for (const model of [
      forbiddenModels[0][1], // remote Kit (loopback)
      forbiddenModels[2][1], // BYOK provider
      {
        provider: "localmodels-lib-qwen4",
        api: "openai-completions",
        baseUrl: "",
      },
    ]) {
      capturedCalls.length = 0;
      await handler(
        { reason: "threshold", preparation: prep, branchEntries: [] },
        makeCtx({
          ...model,
          headers: {
            Authorization: "Bearer remote-key",
            "X-Linger-Room-Id": "stale-room",
            "x-linger-session-key": "stale-session",
          },
        }),
      );
      expect(capturedCalls).toHaveLength(2);
      expect(capturedCalls[0]?.modelHeaders).toEqual({
        Authorization: "Bearer remote-key",
      });
      expect(capturedCalls[0]?.headers).toEqual({ "X-Custom": "1" });
      expect(capturedCalls[1]?.modelHeaders).toEqual({
        Authorization: "Bearer remote-key",
      });
      expect(capturedCalls[1]?.headers).toEqual({ "X-Custom": "2" });
    }
  });

  it("enforces scheduling header isolation at the real Pi ModelRegistry + compact HTTP transport boundary", async () => {
    const { registerCompactionGuard } = await loadPiMcp();
    const wireRequests: Array<http.IncomingHttpHeaders> = [];
    const sseBody = [
      `data: ${JSON.stringify({
        id: "chatcmpl-test",
        object: "chat.completion.chunk",
        created: 1,
        model: "test-model",
        choices: [
          {
            index: 0,
            delta: { role: "assistant", content: "Summary text." },
            finish_reason: null,
          },
        ],
      })}`,
      `data: ${JSON.stringify({
        id: "chatcmpl-test",
        object: "chat.completion.chunk",
        created: 1,
        model: "test-model",
        choices: [{ index: 0, delta: {}, finish_reason: "stop" }],
        usage: { prompt_tokens: 10, completion_tokens: 5, total_tokens: 15 },
      })}`,
      "data: [DONE]",
      "",
    ].join("\n\n");

    const server = http.createServer((req, res) => {
      wireRequests.push({ ...req.headers });
      req.resume();
      req.on("end", () => {
        res.writeHead(200, { "Content-Type": "text/event-stream" });
        res.end(sseBody);
      });
    });
    await new Promise<void>((resolve) => {
      server.listen(0, "127.0.0.1", () => resolve());
    });
    const addr = server.address();
    if (!addr || typeof addr === "string") {
      throw new Error("Expected TCP address");
    }
    const baseUrl = `http://127.0.0.1:${addr.port}/v1`;

    try {
      const runtime = await ModelRuntime.create({
        modelsPath: null,
        authPath: path.join(directory, "auth.json"),
        allowModelNetwork: false,
      });
      const modelRegistry = new ModelRegistry(runtime);

      const staleProviderHeaders = {
        "X-Linger-Room-Id": "stale-configured-room",
        "X-Linger-Session-Key": "stale-configured-session",
        "X-Linger-Blocking-Parent": "stale-parent",
        "x-LiNgEr-Operation-Id": "stale-unrecognized-op",
        "X-Linger-Execution-Lease-Id": "stale-unrecognized-lease",
        "X-Non-Scheduling": "keep-me",
      };
      const baseModelDef = {
        id: "test-model",
        name: "test-model",
        contextWindow: 65536,
        maxTokens: 4096,
        reasoning: false,
        input: ["text"] as ("text" | "image")[],
        cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
      };

      modelRegistry.registerProvider("localmodels-lib-qwen4", {
        baseUrl,
        apiKey: "local-token",
        api: "openai-completions",
        headers: staleProviderHeaders,
        models: [baseModelDef],
      });
      modelRegistry.registerProvider(
        "localmodels-lib-remote.aabbccdd1122334455667788",
        {
          baseUrl,
          apiKey: "remote-kit-token",
          api: "openai-completions",
          headers: staleProviderHeaders,
          models: [baseModelDef],
        },
      );
      modelRegistry.registerProvider("localmodels-byok", {
        baseUrl,
        apiKey: "byok-token",
        api: "openai-completions",
        headers: staleProviderHeaders,
        models: [baseModelDef],
      });

      const hooks = new Map<
        string,
        Array<
          (
            event: Record<string, unknown>,
            ctx?: Record<string, unknown>,
          ) => unknown
        >
      >();
      const pi = {
        on: (
          name: string,
          fn: (
            event: Record<string, unknown>,
            ctx?: Record<string, unknown>,
          ) => unknown,
        ) => {
          const list = hooks.get(name) ?? [];
          list.push(fn);
          hooks.set(name, list);
        },
      };
      const schedPath = path.join(directory, "linger-scheduling.json");
      expect(registerCompactionGuard(pi, { schedulingFile: schedPath })).toBe(
        true,
      );
      const handler = hooks.get("session_before_compact")![0]!;

      const splitPrep = {
        firstKeptEntryId: "keep-1",
        messagesToSummarize: [
          {
            role: "user",
            content: [{ type: "text", text: "Earlier conversation" }],
            timestamp: 1,
          },
          {
            role: "assistant",
            content: [{ type: "text", text: "Earlier reply" }],
            api: "openai-completions",
            provider: "localmodels-lib-qwen4",
            model: "test-model",
            usage: {
              input: 10,
              output: 5,
              cacheRead: 0,
              cacheWrite: 0,
              totalTokens: 15,
              cost: {
                input: 0,
                output: 0,
                cacheRead: 0,
                cacheWrite: 0,
                total: 0,
              },
            },
            stopReason: "stop",
            timestamp: 2,
          },
        ],
        turnPrefixMessages: [
          {
            role: "user",
            content: [{ type: "text", text: "Split turn prefix" }],
            timestamp: 3,
          },
        ],
        isSplitTurn: true,
        tokensBefore: 2000,
        fileOps: {
          read: new Set<string>(),
          written: new Set<string>(),
          edited: new Set<string>(),
        },
      };

      // 1. Real split-turn compaction on BYOK and Remote Kit MUST strip configured
      //    X-Linger-* headers on BOTH HTTP requests while preserving Authorization & X-Non-Scheduling.
      for (const providerId of [
        "localmodels-lib-remote.aabbccdd1122334455667788",
        "localmodels-byok",
      ]) {
        wireRequests.length = 0;
        const model = modelRegistry.find(providerId, "test-model")!;
        expect(model).toBeTruthy();
        const res = await handler(
          { reason: "threshold", preparation: splitPrep, branchEntries: [] },
          { model, thinkingLevel: "low", modelRegistry },
        );
        expect(res).toMatchObject({
          compaction: { summary: expect.any(String) },
        });
        expect(wireRequests).toHaveLength(2);
        for (const reqHeaders of wireRequests) {
          expect(reqHeaders["x-non-scheduling"]).toBe("keep-me");
          for (const headerName of Object.keys(reqHeaders)) {
            expect(headerName.toLowerCase().startsWith("x-linger-")).toBe(
              false,
            );
          }
        }
      }

      // 2. Real split-turn compaction on on-device local Kit MUST send canonical
      //    X-Linger-* headers with distinct X-Linger-Request-Id and NO stale parent.
      wireRequests.length = 0;
      const localModel = modelRegistry.find(
        "localmodels-lib-qwen4",
        "test-model",
      )!;
      expect(localModel).toBeTruthy();
      const localRes = await handler(
        { reason: "threshold", preparation: splitPrep, branchEntries: [] },
        { model: localModel, thinkingLevel: "low", modelRegistry },
      );
      expect(localRes).toMatchObject({
        compaction: { summary: expect.any(String) },
      });
      expect(wireRequests).toHaveLength(2);
      for (const reqHeaders of wireRequests) {
        expect(reqHeaders["x-non-scheduling"]).toBe("keep-me");
        expect(reqHeaders["x-linger-tier"]).toBe("interactive");
        expect(reqHeaders["x-linger-priority"]).toBe("10");
        expect(reqHeaders["x-linger-room-id"]).toBe("room-1");
        expect(reqHeaders["x-linger-session-key"]).toBe("room:main");
        expect(reqHeaders["x-linger-run-kind"]).toBe("compact");
        expect(reqHeaders["x-linger-blocking-parent"]).toBeUndefined();
        expect(reqHeaders["x-linger-operation-id"]).toBeUndefined();
        expect(reqHeaders["x-linger-execution-lease-id"]).toBeUndefined();
      }
      expect(wireRequests[0]?.["x-linger-request-id"]).toBeTruthy();
      expect(wireRequests[1]?.["x-linger-request-id"]).toBeTruthy();
      expect(wireRequests[0]?.["x-linger-request-id"]).not.toBe(
        wireRequests[1]?.["x-linger-request-id"],
      );
    } finally {
      await new Promise<void>((resolve) => server.close(() => resolve()));
    }
  });

  it("coexists cleanly with WHI-1986 X-Skydive-Priority in pi-mcp and pi_structured_output extensions", async () => {
    // 1. pi-mcp.mjs: registerSkydivePriorityHeaders + registerSchedulingHeaderHooks
    const { registerSkydivePriorityHeaders, registerSchedulingHeaderHooks } =
      await loadPiMcp();
    const schedPath = path.join(directory, "coexist-scheduling.json");
    writeFileSync(
      schedPath,
      JSON.stringify({
        headers: {
          "X-Linger-Tier": "interactive",
          "X-Linger-Priority": "10",
          "X-Linger-Run-Kind": "chat",
          "X-Linger-Request-Id": "op-coexist",
        },
      }),
    );
    const listeners = new Map<
      string,
      Array<(event: unknown, ctx?: unknown) => unknown>
    >();
    const pi = {
      on(name: string, fn: (event: unknown, ctx?: unknown) => unknown) {
        const list = listeners.get(name) ?? [];
        list.push(fn);
        listeners.set(name, list);
      },
    };
    expect(registerSkydivePriorityHeaders(pi, { priority: "foreground" })).toBe(
      true,
    );
    expect(registerSchedulingHeaderHooks(pi, schedPath)).toBe(true);

    const emitPiMcp = (
      model: Record<string, unknown>,
      initial: Record<string, unknown> = {},
    ) => {
      const headers: Record<string, unknown> = { ...initial };
      for (const fn of listeners.get("turn_start") ?? []) {
        fn({}, { model });
      }
      for (const fn of listeners.get("before_provider_headers") ?? []) {
        fn({ headers }, { model });
      }
      for (const fn of listeners.get("turn_end") ?? []) {
        fn({}, { model });
      }
      return headers;
    };

    const localKitHeaders = emitPiMcp({
      provider: "localmodels-lib-qwen4",
      api: "openai-completions",
      baseUrl: "http://127.0.0.1:43210/v1",
    });
    expect(localKitHeaders["X-Skydive-Priority"]).toBe("foreground");
    expect(localKitHeaders["X-Linger-Tier"]).toBe("interactive");
    expect(localKitHeaders["X-Linger-Priority"]).toBe("10");
    expect(String(localKitHeaders["X-Linger-Request-Id"])).toMatch(
      /^op-coexist:/,
    );

    const remoteKitHeaders = emitPiMcp(
      {
        provider: "localmodels-lib-remote.aabbccdd1122334455667788",
        api: "openai-completions",
        baseUrl: "https://remote-kit.example/v1",
      },
      { "X-Linger-Tier": "interactive" },
    );
    expect(remoteKitHeaders["X-Skydive-Priority"]).toBe("foreground");
    expect(remoteKitHeaders["X-Linger-Tier"]).toBeNull();

    const byokHeaders = emitPiMcp(
      {
        provider: "localmodels-byok",
        api: "openai-completions",
        baseUrl: "http://127.0.0.1:11434/v1",
      },
      {
        "X-Skydive-Priority": "foreground",
        "X-Linger-Tier": "interactive",
      },
    );
    expect(byokHeaders["X-Skydive-Priority"]).toBeNull();
    expect(byokHeaders["X-Linger-Tier"]).toBeNull();

    // 2. pi_structured_output.mjs in header-only mode (WritePiPriorityExtension,
    //    no structured.json) with linger-scheduling.json in the same directory.
    const extDir = path.join(directory, "priority-plus-scheduling-ext");
    const extPath = path.join(extDir, "pi_structured_output.mjs");
    mkdirSync(extDir, { recursive: true });
    copyFileSync(piStructuredSrc, extPath);
    writeFileSync(
      path.join(extDir, "linger-scheduling.json"),
      JSON.stringify({
        headers: {
          "X-Linger-Tier": "background",
          "X-Linger-Priority": "60",
          "X-Linger-Run-Kind": "warmup",
          "X-Linger-Request-Id": "invoke-coexist",
        },
      }),
    );

    const priorEnv = process.env.LINGER_PI_SKYDIVE_PRIORITY;
    process.env.LINGER_PI_SKYDIVE_PRIORITY = "background";
    try {
      const mod = (await import(
        `${pathToFileURL(extPath).href}?coexist=${Date.now()}`
      )) as { default: (p: unknown) => void };
      const extListeners = new Map<
        string,
        Array<(event: unknown, ctx?: unknown) => unknown>
      >();
      mod.default({
        on(name: string, fn: (event: unknown, ctx?: unknown) => unknown) {
          const list = extListeners.get(name) ?? [];
          list.push(fn);
          extListeners.set(name, list);
        },
      });
      const emitExt = (
        model: Record<string, unknown>,
        initial: Record<string, unknown> = {},
      ) => {
        const headers: Record<string, unknown> = { ...initial };
        for (const fn of extListeners.get("before_provider_headers") ?? []) {
          fn({ headers }, { model });
        }
        return headers;
      };
      const extLocal = emitExt({
        provider: "localmodels-lib-qwen4",
        api: "openai-completions",
        baseUrl: "http://127.0.0.1:43210/v1",
      });
      expect(extLocal["X-Skydive-Priority"]).toBe("background");
      expect(extLocal["X-Linger-Tier"]).toBe("background");
      expect(extLocal["X-Linger-Priority"]).toBe("60");
      expect(String(extLocal["X-Linger-Request-Id"])).toMatch(
        /^invoke-coexist:/,
      );

      const extRemote = emitExt(
        {
          provider: "localmodels-lib-remote.aabbccdd1122334455667788",
          api: "openai-completions",
          baseUrl: "https://remote-kit.example/v1",
        },
        { "X-Linger-Tier": "background" },
      );
      expect(extRemote["X-Skydive-Priority"]).toBe("background");
      expect(extRemote["X-Linger-Tier"]).toBeNull();
    } finally {
      if (priorEnv === undefined) {
        delete process.env.LINGER_PI_SKYDIVE_PRIORITY;
      } else {
        process.env.LINGER_PI_SKYDIVE_PRIORITY = priorEnv;
      }
    }
  });
});

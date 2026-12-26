import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ModelBudgetSpentError,
  ModelCallError,
  ModelRunBudget,
  type ModelCall,
} from "../../src/runtime-model-call.js";
import { knowledgeOutputBudget } from "../../src/memory/knowledge-query.js";
import { createGatewayModelCall } from "../../scripts/gateway-model-call.js";
import { validateSearchInput } from "../../scripts/memory-benchmark/knowledge.js";
import { judge, judgePrompt } from "../../scripts/memory-benchmark/judge.js";
import {
  prepareCorpora,
  readPreparedReceipt,
  SessionFactExtractionError,
  type PreparedCorpus,
} from "../../scripts/memory-benchmark/product.js";
import {
  summarizeAnswers,
  type BenchmarkAnswer,
} from "../../scripts/memory-benchmark/summary.js";
import { CONNECTED } from "../../scripts/memory-benchmark/lifecycle-fixture.js";

function gatewayResponse(content: string) {
  return new Response(
    JSON.stringify({
      model: "mock-model",
      usage: {
        prompt_tokens: 10,
        completion_tokens: 5,
        prompt_tokens_details: { cached_tokens: 4 },
      },
      choices: [{ message: { content } }],
    }),
    { status: 200, headers: { "content-type": "application/json" } },
  );
}

describe("memory-benchmark harness parity", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    delete process.env.TEAMHUB_ONBOARDING_LLM_GATEWAY_URL;
    delete process.env.TEAMHUB_ONBOARDING_LLM_GATEWAY_API_KEY;
  });

  it("normalizes, validates schema, retries with Required Correction, and enforces validate()", async () => {
    process.env.TEAMHUB_ONBOARDING_LLM_GATEWAY_URL = "http://127.0.0.1:9999";
    process.env.TEAMHUB_ONBOARDING_LLM_GATEWAY_API_KEY = "test-key";
    const inputs: string[] = [];
    const replies = [
      '```json\n{"value": "not-a-number"}\n```',
      JSON.stringify({ value: "42" }),
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (_url: string, init?: RequestInit) => {
        const body = JSON.parse(
          typeof init?.body === "string" ? init.body : "",
        ) as {
          messages: { role: string; content: string }[];
        };
        inputs.push(body.messages.at(-1)?.content ?? "");
        return gatewayResponse(replies.shift()!);
      }),
    );

    const { modelCall, usage } = createGatewayModelCall({
      model: "mock-model",
    });
    const res = await modelCall.call({
      kind: "memory",
      key: "test:retry",
      input: "Return value",
      schemaName: "sample",
      outputSchema: {
        type: "object",
        additionalProperties: false,
        required: ["value"],
        properties: { value: { type: "number" } },
      },
      normalize: (raw) => (raw.value === "42" ? { value: 42 } : raw),
      validate: (out) =>
        (out as { value: number }).value === 42 ? undefined : "must equal 42",
    });
    expect(res.output).toEqual({ value: 42 });
    expect(usage.calls).toBe(2);
    expect(inputs[1]).toContain("## Required Correction");
    expect(inputs[1]).toContain("sample schema");
  });

  it("throws invalid_output after 3 failed validate() attempts and stops when budget is spent", async () => {
    process.env.TEAMHUB_ONBOARDING_LLM_GATEWAY_URL = "http://127.0.0.1:9999";
    process.env.TEAMHUB_ONBOARDING_LLM_GATEWAY_API_KEY = "test-key";
    const fetchMock = vi.fn(async () =>
      gatewayResponse(JSON.stringify({ value: 1 })),
    );
    vi.stubGlobal("fetch", fetchMock);

    const { modelCall } = createGatewayModelCall({ model: "mock-model" });
    await expect(
      modelCall.call({
        kind: "memory",
        key: "test:fail",
        input: "Return 42",
        schemaName: "sample",
        outputSchema: {
          type: "object",
          required: ["value"],
          properties: { value: { type: "number" } },
        },
        validate: () => "must equal 42",
      }),
    ).rejects.toMatchObject({
      name: ModelCallError.name,
      kind: "invalid_output",
    });
    expect(fetchMock).toHaveBeenCalledTimes(3);

    fetchMock.mockClear();
    const spentBudget = new ModelRunBudget(0);
    await expect(
      modelCall.chain({ kind: "memory", key: "test:budget" }, (chain) =>
        chain.call({
          step: "step1",
          input: "Return 42",
          schemaName: "sample",
          outputSchema: { type: "object" },
          budget: spentBudget,
        }),
      ),
    ).rejects.toBeInstanceOf(ModelBudgetSpentError);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("validates search parameters including asOf/scope/page and matches 200K output budget", () => {
    expect(
      validateSearchInput({
        query: "Atlas launch",
        asOf: "2026-11-01",
        scope: "originals",
        page: 2,
        dateFrom: "2026-10-01",
        dateTo: "2026-11-01",
      }),
    ).toMatchObject({ asOf: "2026-11-01", scope: "originals", page: 2 });

    expect(() =>
      validateSearchInput({ query: "Atlas", dateFrom: "last Tuesday" }),
    ).toThrow(TypeError);
    expect(() =>
      validateSearchInput({ query: "Atlas", asOf: "2026-02-30" }),
    ).toThrow(TypeError);
    expect(() =>
      validateSearchInput({
        query: "Atlas",
        dateFrom: "2026-11-02",
        dateTo: "2026-11-01",
      }),
    ).toThrow(TypeError);
    expect(() => validateSearchInput({ query: "Atlas", page: 11 })).toThrow(
      TypeError,
    );
    expect(() =>
      validateSearchInput({
        query: "Atlas",
        date_from: "2026-10-01",
      } as never),
    ).toThrow(/Unknown search parameter/);
    expect(() =>
      validateSearchInput({
        query: "Atlas",
        eventFrom: "2026-11-02",
        eventTo: "2026-11-01",
      }),
    ).toThrow(TypeError);
    expect(() =>
      validateSearchInput({ query: "Atlas", alternates: [""] }),
    ).toThrow(TypeError);
    expect(() => validateSearchInput({ query: "Atlas", page: 0 })).toThrow(
      TypeError,
    );
    expect(knowledgeOutputBudget(200_000)).toBe(30_000);
  });

  it("aligns judge prompt wording with {correct, reason} schema and rejects non-boolean correct", async () => {
    const prompt = judgePrompt(
      {
        id: "q1",
        benchmark: "longmemeval",
        type: "single-session-user",
        question: "When?",
        askedAt: "2026-11-01T00:00:00Z",
        answer: "Tuesday",
        unanswerable: false,
        corpus: { id: "c1", sessions: [] },
      },
      "Wednesday",
    );
    expect(prompt).not.toContain("correct=no");
    expect(prompt).not.toContain("- reasoning:");
    expect(prompt).toContain("- reason:");

    const abstention = judgePrompt(
      {
        id: "q2",
        benchmark: "longmemeval",
        type: "single-session-user",
        question: "What car?",
        askedAt: "2026-11-01T00:00:00Z",
        answer: "Not mentioned",
        unanswerable: true,
        corpus: { id: "c1", sessions: [] },
      },
      "Not mentioned.",
    );
    expect(abstention).toContain("- reason:");
    expect(abstention).toContain("- correct: true or false");

    const badJudgeModel = {
      call: async () => ({
        model: "mock",
        output: { correct: "no", reason: "wrong day" },
      }),
      text: async () => {
        throw new Error("unused");
      },
      workspace: async () => {
        throw new Error("unused");
      },
      chain: async () => {
        throw new Error("unused");
      },
    } as unknown as ModelCall;
    await expect(judge(badJudgeModel, "k1", prompt)).rejects.toMatchObject({
      kind: "invalid_output",
    });
  });

  it("uses strict boolean equality and reports answerable vs abstention accuracy", () => {
    const answers: BenchmarkAnswer[] = [
      {
        case_id: "a1",
        arm: "product",
        round: 1,
        type: "multi-session",
        unanswerable: false,
        judgment: { correct: true, reason: "ok", judge_model: "m" },
      },
      {
        case_id: "a2",
        arm: "product",
        round: 1,
        type: "multi-session",
        unanswerable: false,
        judgment: {
          correct: "no" as unknown as boolean,
          reason: "wrong",
          judge_model: "m",
        },
      },
      {
        case_id: "u1",
        arm: "product",
        round: 1,
        type: "multi-session",
        unanswerable: true,
        judgment: { correct: true, reason: "abstained", judge_model: "m" },
      },
    ];
    const summary = summarizeAnswers(answers, 3);
    expect(summary.product?.mean).toBeCloseTo(2 / 3);
    expect(summary.product?.answerable).toBeCloseTo(0.5);
    expect(summary.product?.abstention).toBe(1);
  });

  it("forwards spec.signal in chain.call and stops in-flight or queued calls on abort", async () => {
    process.env.TEAMHUB_ONBOARDING_LLM_GATEWAY_URL = "http://127.0.0.1:9999";
    process.env.TEAMHUB_ONBOARDING_LLM_GATEWAY_API_KEY = "test-key";

    let releaseFirstFetch!: () => void;
    const fetchMock = vi.fn((_url: string, init?: RequestInit) => {
      const signal = init?.signal;
      if (fetchMock.mock.calls.length === 1) {
        return new Promise<Response>((resolve, reject) => {
          const onAbort = () =>
            reject(signal?.reason ?? new DOMException("Aborted", "AbortError"));
          if (signal?.aborted) {
            onAbort();
            return;
          }
          signal?.addEventListener("abort", onAbort, { once: true });
          releaseFirstFetch = () => {
            signal?.removeEventListener("abort", onAbort);
            resolve(gatewayResponse(JSON.stringify({ value: 1 })));
          };
        });
      }
      return Promise.resolve(gatewayResponse(JSON.stringify({ value: 2 })));
    });
    vi.stubGlobal("fetch", fetchMock);

    const { modelCall } = createGatewayModelCall({
      model: "mock-model",
      concurrency: 1,
    });

    const preAborted = new AbortController();
    preAborted.abort(new Error("already stopped"));
    await expect(
      modelCall.chain(
        { kind: "wiki", key: "test:pre-aborted", signal: preAborted.signal },
        (chain) =>
          chain.call({
            step: "step0",
            input: "Return value",
            schemaName: "sample",
            outputSchema: { type: "object" },
          }),
      ),
    ).rejects.toMatchObject({
      name: ModelCallError.name,
      kind: "failed",
      canceled: true,
    });
    expect(fetchMock).not.toHaveBeenCalled();

    const inFlightAbort = new AbortController();
    const inFlight = modelCall.chain(
      { kind: "wiki", key: "test:in-flight", signal: inFlightAbort.signal },
      (chain) =>
        chain.call({
          step: "step1",
          input: "Return value",
          schemaName: "sample",
          outputSchema: { type: "object" },
        }),
    );

    const queuedAbort = new AbortController();
    const queued = modelCall.chain(
      { kind: "wiki", key: "test:queued", signal: queuedAbort.signal },
      (chain) =>
        chain.call({
          step: "step2",
          input: "Return value",
          schemaName: "sample",
          outputSchema: { type: "object" },
        }),
    );

    const third = modelCall.chain(
      { kind: "wiki", key: "test:third" },
      (chain) =>
        chain.call({
          step: "step3",
          input: "Return value",
          schemaName: "sample",
          outputSchema: { type: "object" },
        }),
    );

    queuedAbort.abort(new Error("sibling cancelled while queued"));
    await expect(queued).rejects.toMatchObject({
      name: ModelCallError.name,
      kind: "failed",
      canceled: true,
    });

    inFlightAbort.abort(new Error("sibling failed"));
    await expect(inFlight).rejects.toMatchObject({
      name: ModelCallError.name,
      kind: "failed",
      canceled: true,
    });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    await expect(third).resolves.toMatchObject({ output: { value: 2 } });
    expect(releaseFirstFetch).toBeTypeOf("function");
  });

  it("propagates failed fact window counts from fresh and cached failures through prepareCorpora", async () => {
    const tempDir = await fs.mkdtemp(
      path.join(os.tmpdir(), "linger-bench-receipt-"),
    );
    try {
      const makePrepared = (
        corpusId: string,
        failed: number,
      ): PreparedCorpus => ({
        scope: {
          tenant_id: "t1",
          user_artifact_owner_actor_id: "h1",
          agent_id: `a_${corpusId}`,
          agent_actor_id: `actor_${corpusId}`,
        },
        wiki_scope: {
          tenant_id: "t1",
          user_artifact_owner_actor_id: "h1",
          agent_id: `a_${corpusId}_wiki`,
          agent_actor_id: `actor_${corpusId}`,
        },
        corpus_id: corpusId,
        stages: ["room_raw", "raw_index", "session_facts"],
        raw_sources: 2,
        indexed_chunks: 10,
        facts: {
          sources: 2,
          windows: 4,
          extracted: 4 - failed,
          facts: 4 - failed,
          failed,
        },
        nights: 0,
        failed_wiki_nights: 0,
        failed_day_reads: 0,
        wiki_pages: 0,
        searchable_wiki_pages: 0,
        dailies: 0,
        memory: { version: 0, markdown: "" },
        seconds: 1,
      });

      const taintedReceipt = path.join(tempDir, "cached-tainted.json");
      await fs.writeFile(
        taintedReceipt,
        JSON.stringify(makePrepared("cached-tainted", 3)),
      );
      await expect(
        readPreparedReceipt(taintedReceipt, "cached-tainted"),
      ).rejects.toMatchObject({
        name: SessionFactExtractionError.name,
        corpusId: "cached-tainted",
        failedWindows: 3,
        cached: true,
      });

      const healthyReceipt = path.join(tempDir, "healthy.json");
      await fs.writeFile(
        healthyReceipt,
        JSON.stringify(makePrepared("healthy", 0)),
      );
      const healthy = await readPreparedReceipt(healthyReceipt, "healthy");
      expect(healthy?.corpus_id).toBe("healthy");

      const corpora = [
        { id: "healthy", sessions: [] },
        { id: "fresh-failed", sessions: [] },
        { id: "cached-tainted", sessions: [] },
        { id: "other-error", sessions: [] },
      ];
      const errors: string[] = [];
      const result = await prepareCorpora(
        corpora,
        async (corpus) => {
          if (corpus.id === "healthy") return healthy!;
          if (corpus.id === "fresh-failed") {
            throw new SessionFactExtractionError(corpus.id, 2);
          }
          if (corpus.id === "cached-tainted") {
            return (await readPreparedReceipt(taintedReceipt, corpus.id))!;
          }
          throw new Error("unrelated failure");
        },
        {
          onError: (corpus) => errors.push(corpus.id),
        },
      );

      expect(result.prepared.map((item) => item.corpus_id)).toEqual([
        "healthy",
      ]);
      expect(result.failedFactWindows).toBe(5);
      expect(errors.sort()).toEqual([
        "cached-tainted",
        "fresh-failed",
        "other-error",
      ]);
    } finally {
      await fs.rm(tempDir, { recursive: true, force: true });
    }
  });

  it("includes TeamHub mail class header in Day 0 lifecycle fixture", () => {
    const mail = CONNECTED.find((doc) => doc.origin === "mail");
    expect(mail).toBeDefined();
    expect(mail!.markdown).toMatch(/\n- Class: direct_inbound\n/u);
    expect(mail!.markdown).toMatch(/\n- Thread ID: `[^`\n]+`\n/u);
  });
});

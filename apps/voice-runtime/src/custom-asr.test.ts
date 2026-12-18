import { describe, expect, it, vi } from "vitest";

import {
  createCustomCloudTranscribe,
  type CustomCloudASRConfig,
} from "./custom-asr.js";
import { encodePcm16Wav } from "./local-asr.js";
import { VoiceFailure } from "./voice-failure.js";

const config: CustomCloudASRConfig = {
  url: "https://asr.example.com/v1",
  apiKey: "secret-key",
  model: "deepseek-flash-asr",
};

const wav = encodePcm16Wav(new Int16Array(160));

function transcribeWith(
  fetchImpl: (url: URL | string, init?: RequestInit) => Promise<Response>,
  input?: Partial<
    Parameters<ReturnType<typeof createCustomCloudTranscribe>>[0]
  >,
) {
  const transcribe = createCustomCloudTranscribe(
    config,
    fetchImpl as unknown as typeof fetch,
  );
  return transcribe({
    wav,
    partial: true,
    signal: new AbortController().signal,
    ...input,
  });
}

describe("createCustomCloudTranscribe", () => {
  it("posts the WAV segment to /audio/transcriptions with bearer auth and the configured model", async () => {
    const fetchImpl = vi.fn(async (_url: URL | string, _init?: RequestInit) =>
      Response.json({ text: "hello room" }),
    );
    const result = await transcribeWith(fetchImpl, { language: "zh" });
    expect(result.text).toBe("hello room");
    expect(String(fetchImpl.mock.calls[0]![0])).toBe(
      "https://asr.example.com/v1/audio/transcriptions",
    );
    const init = fetchImpl.mock.calls[0]![1]!;
    expect(init.method).toBe("POST");
    expect(new Headers(init.headers).get("authorization")).toBe(
      "Bearer secret-key",
    );
    const form = init.body as FormData;
    expect(form.get("model")).toBe("deepseek-flash-asr");
    expect(form.get("language")).toBe("zh");
    expect(form.get("response_format")).toBe("json");
    expect(form.get("file")).toBeInstanceOf(File);
  });

  it("normalizes a trailing slash on the configured base URL", async () => {
    const fetchImpl = vi.fn(async (_url: URL | string, _init?: RequestInit) =>
      Response.json({ text: "hello" }),
    );
    const transcribe = createCustomCloudTranscribe(
      { ...config, url: "https://asr.example.com/v1/" },
      fetchImpl as unknown as typeof fetch,
    );
    await transcribe({
      wav,
      partial: true,
      signal: new AbortController().signal,
    });
    expect(String(fetchImpl.mock.calls[0]![0])).toBe(
      "https://asr.example.com/v1/audio/transcriptions",
    );
  });

  it("omits the language field for auto", async () => {
    const fetchImpl = vi.fn(async (_url: URL | string, _init?: RequestInit) =>
      Response.json({ text: "hi" }),
    );
    await transcribeWith(fetchImpl, { language: "auto" });
    const form = fetchImpl.mock.calls[0]![1]!.body as FormData;
    expect(form.get("language")).toBeNull();
  });

  it.each([
    [401, "asr_custom_auth_rejected"],
    [402, "asr_custom_balance_exhausted"],
    [403, "asr_custom_permission_denied"],
  ] as const)("/audio/transcriptions %i maps to %s", async (status, code) => {
    const fetchImpl = vi.fn(async () =>
      Response.json({ error: { message: "nope" } }, { status }),
    );
    const error = await transcribeWith(fetchImpl).catch(
      (caught: unknown) => caught,
    );
    expect(error).toBeInstanceOf(VoiceFailure);
    expect((error as VoiceFailure).code).toBe(code);
    expect((error as VoiceFailure).recoverable).toBe(false);
    // An account refusal never retries.
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it("retries rate limits and server outages within a bounded budget", async () => {
    vi.useFakeTimers();
    try {
      const fetchImpl = vi
        .fn()
        .mockResolvedValueOnce(Response.json({}, { status: 429 }))
        .mockResolvedValueOnce(Response.json({ text: "recovered" }));
      const pending = transcribeWith(fetchImpl);
      await vi.advanceTimersByTimeAsync(750);
      const result = await pending;
      expect(result.text).toBe("recovered");
      expect(fetchImpl).toHaveBeenCalledTimes(2);

      const failing = vi.fn(async () => Response.json({}, { status: 503 }));
      const pendingFailure = transcribeWith(failing).catch(
        (caught: unknown) => caught,
      );
      await vi.advanceTimersByTimeAsync(750);
      await vi.advanceTimersByTimeAsync(1_500);
      const error = await pendingFailure;
      expect(error).toBeInstanceOf(VoiceFailure);
      expect((error as VoiceFailure).code).toBe("asr_http_503");
      expect((error as VoiceFailure).recoverable).toBe(true);
      expect(failing).toHaveBeenCalledTimes(3);
    } finally {
      vi.useRealTimers();
    }
  });

  it("stops retrying when the caller aborts during backoff", async () => {
    vi.useFakeTimers();
    try {
      const controller = new AbortController();
      const fetchImpl = vi.fn(async () => Response.json({}, { status: 429 }));
      const pending = transcribeWith(fetchImpl, {
        signal: controller.signal,
      }).catch((caught: unknown) => caught);
      await vi.advanceTimersByTimeAsync(750);
      controller.abort();
      const error = await pending;
      expect((error as Error).name).toBe("AbortError");
      // The second attempt started while the first backoff timer ran; the
      // shared sleep's aborted check then ended the loop instead of issuing
      // a third request.
      expect(fetchImpl).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("maps a stalled header exchange to a recoverable network_timeout", async () => {
    const timeoutFetch = vi.fn(async () => {
      throw new DOMException("The operation timed out", "TimeoutError");
    });
    const error = await transcribeWith(
      timeoutFetch as unknown as typeof fetch,
    ).catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(VoiceFailure);
    expect((error as VoiceFailure).code).toBe("network_timeout");
    expect((error as VoiceFailure).recoverable).toBe(true);
    // A timed-out request is not retried: the endpoint already had its 30 s.
    expect(timeoutFetch).toHaveBeenCalledTimes(1);
  });

  it("maps a stalled 200 body to network_timeout, and a caller abort to the abort itself", async () => {
    const timeoutResponse = new Response("ok");
    Object.defineProperty(timeoutResponse, "json", {
      value: async () => {
        throw new DOMException("The operation timed out", "TimeoutError");
      },
    });
    const timeoutFetch = vi.fn(async () => timeoutResponse);
    const timeoutError = await transcribeWith(
      timeoutFetch as unknown as typeof fetch,
    ).catch((caught: unknown) => caught);
    expect(timeoutError).toBeInstanceOf(VoiceFailure);
    expect((timeoutError as VoiceFailure).code).toBe("network_timeout");

    const abortReason = new DOMException(
      "The caller aborted the request",
      "AbortError",
    );
    const controller = new AbortController();
    controller.abort(abortReason);
    const abortResponse = new Response("ok");
    Object.defineProperty(abortResponse, "json", {
      value: async () => {
        throw abortReason;
      },
    });
    const abortFetch = vi.fn(async () => abortResponse);
    const abortError = await transcribeWith(
      abortFetch as unknown as typeof fetch,
      { signal: controller.signal },
    ).catch((caught: unknown) => caught);
    expect(abortError).toBe(abortReason);
  });

  it("surfaces the endpoint's own error message with an unknown status code", async () => {
    const fetchImpl = vi.fn(async () =>
      Response.json({ error: { message: "no such model" } }, { status: 404 }),
    );
    const error = await transcribeWith(fetchImpl).catch(
      (caught: unknown) => caught,
    );
    expect(error).toBeInstanceOf(VoiceFailure);
    expect((error as VoiceFailure).code).toBe("asr_http_404");
    expect((error as VoiceFailure).message).toBe("no such model");
  });

  it("rejects a response without text", async () => {
    const fetchImpl = vi.fn(async () => Response.json({ result: 3 }));
    const error = await transcribeWith(fetchImpl).catch(
      (caught: unknown) => caught,
    );
    expect(error).toBeInstanceOf(VoiceFailure);
    expect((error as VoiceFailure).code).toBe("asr_http_invalid_response");
  });

  it("rejects a 200 response whose body is not JSON", async () => {
    const fetchImpl = vi.fn(
      async () =>
        new Response("<html>gateway error</html>", {
          status: 200,
          headers: { "content-type": "text/html" },
        }),
    );
    const error = await transcribeWith(fetchImpl).catch(
      (caught: unknown) => caught,
    );
    expect(error).toBeInstanceOf(VoiceFailure);
    expect((error as VoiceFailure).code).toBe("asr_http_invalid_response");
  });

  it("propagates transport failures for the shared network code derivation", async () => {
    const failure = new TypeError("fetch failed", {
      cause: Object.assign(new Error("boom"), { code: "ENOTFOUND" }),
    });
    const fetchImpl = vi.fn(async () => {
      throw failure;
    });
    await expect(transcribeWith(fetchImpl)).rejects.toBe(failure);
  });

  it("reports the returned language when the endpoint detects one", async () => {
    const fetchImpl = vi.fn(async (_url: URL | string, _init?: RequestInit) =>
      Response.json({ text: "bonjour", language: "fr" }),
    );
    const result = await transcribeWith(fetchImpl);
    expect(result.language).toBe("fr");
  });
});

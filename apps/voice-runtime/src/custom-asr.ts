import { isRecord, sleep } from "@linger/service-kit";

import type { LocalASRTranscribeFn } from "./local-asr.js";
import { VoiceFailure } from "./voice-failure.js";

/**
 * The deployment's custom cloud ASR endpoint: an OpenAI-compatible
 * transcription API that dictation uses instead of Soniox or local speech.
 * Segments decode as non-streaming POST /audio/transcriptions requests, so
 * the provider speaks the same dialect as the local speech sidecar.
 */
export interface CustomCloudASRConfig {
  /** API base such as https://provider.example/v1, without a trailing slash. */
  readonly url: string;
  readonly apiKey: string;
  readonly model: string;
}

// The statuses that ask the person to act on their endpoint account. The
// codes carry the custom_ prefix: the Web words the Soniox codes with Soniox
// Console guidance that does not apply here, so these fall back to the
// generic transcription-failure wording while still stopping the retry loop.
const customAccountFailures: Partial<Record<number, string>> = {
  401: "asr_custom_auth_rejected",
  402: "asr_custom_balance_exhausted",
  403: "asr_custom_permission_denied",
};

// A stalled endpoint must not hold the segment-final serial queue open past
// the dictation flush budget; the caller aborts with the stream otherwise.
const REQUEST_TIMEOUT_MS = 30_000;
// A rate-limited or briefly unavailable endpoint retries inside the request
// instead of failing the segment: the track consumer does not retry a final
// decode on its own.
const RETRY_DELAYS_MS = [750, 1_500];

export function createCustomCloudTranscribe(
  config: CustomCloudASRConfig,
  fetchImpl: typeof fetch = fetch,
): LocalASRTranscribeFn {
  const endpoint = new URL(
    `${config.url.replace(/\/+$/, "")}/audio/transcriptions`,
  );
  const request = async (
    input: Parameters<LocalASRTranscribeFn>[0],
  ): Promise<Response> => {
    const form = new FormData();
    form.append(
      "file",
      new Blob([new Uint8Array(input.wav)], { type: "audio/wav" }),
      "segment.wav",
    );
    form.append("model", config.model);
    if (input.language && input.language !== "auto") {
      form.append("language", input.language);
    }
    form.append("response_format", "json");
    try {
      // Transport failures other than the request ceiling propagate raw:
      // voiceTrackFailureCode derives network_dns / network_tls /
      // network_refused / ... from the error's cause chain, the same way it
      // classifies the streaming providers' transport failures. The ceiling
      // itself is a DOMException with a numeric code no consumer can word,
      // so it becomes a recoverable network_timeout here.
      return await fetchImpl(endpoint, {
        method: "POST",
        headers: { Authorization: `Bearer ${config.apiKey}` },
        body: form,
        signal: AbortSignal.any([
          input.signal,
          AbortSignal.timeout(REQUEST_TIMEOUT_MS),
        ]),
      });
    } catch (error) {
      if (input.signal.aborted) throw error;
      if (error instanceof Error && error.name === "TimeoutError") {
        throw new VoiceFailure(
          "network_timeout",
          "Custom cloud ASR request timed out",
          { recoverable: true, cause: error },
        );
      }
      throw error;
    }
  };

  return async (input) => {
    let response: Response;
    let attempt = 0;
    for (;;) {
      response = await request(input);
      if (response.ok) break;
      const status = response.status;
      const recoverable = status === 429 || status >= 500;
      const delayMs = RETRY_DELAYS_MS[attempt];
      if (!recoverable || delayMs === undefined || input.signal.aborted) {
        const detail = await readErrorDetail(response);
        throw new VoiceFailure(
          customAccountFailures[status] ?? `asr_http_${status}`,
          detail ?? `Custom cloud ASR request failed with HTTP ${status}`,
          { recoverable },
        );
      }
      await response.body?.cancel().catch(() => undefined);
      await sleep(delayMs, input.signal);
      attempt += 1;
    }
    let payload: unknown;
    try {
      payload = await response.json();
    } catch (error) {
      // The body can outlive the header exchange: a caller abort or the 30 s
      // ceiling striking mid-body is a transport outcome, not a malformed
      // response.
      if (input.signal.aborted) throw error;
      if (error instanceof Error && error.name === "TimeoutError") {
        throw new VoiceFailure(
          "network_timeout",
          "Custom cloud ASR request timed out",
          { recoverable: true, cause: error },
        );
      }
      throw new VoiceFailure(
        "asr_http_invalid_response",
        "Custom cloud ASR endpoint returned an invalid response",
        { cause: error },
      );
    }
    if (!isRecord(payload) || typeof payload.text !== "string") {
      throw new VoiceFailure(
        "asr_http_invalid_response",
        "Custom cloud ASR endpoint returned an invalid response",
      );
    }
    return {
      text: payload.text,
      ...(typeof payload.language === "string"
        ? { language: payload.language }
        : {}),
    };
  };
}

async function readErrorDetail(
  response: Response,
): Promise<string | undefined> {
  try {
    const parsed = (await response.json()) as unknown;
    if (!isRecord(parsed)) return undefined;
    const error = isRecord(parsed.error) ? parsed.error : parsed;
    const message = error.message;
    return typeof message === "string" && message.trim()
      ? message.trim().slice(0, 300)
      : undefined;
  } catch {
    return undefined;
  }
}

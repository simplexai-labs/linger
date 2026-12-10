import { sha256Hex } from "@linger/service-kit/node";
import { describe, expect, it } from "vitest";
import type { components } from "@linger/wire-contracts/teamhub-internal/types";

import { workerKeys } from "../../src/voice/service.js";

type ProviderKeys = components["schemas"]["VoiceRuntimeProviderKeys"];

describe("workerKeys", () => {
  it("runs no provider workers without keys", () => {
    expect(workerKeys({}).has("asr")).toBe(false);
    expect(workerKeys({}).has("recorder")).toBe(false);
    expect(workerKeys({}).has("live")).toBe(false);
  });

  it("passes the custom cloud endpoint to the ASR worker and restarts it on change", () => {
    const keys: ProviderKeys = {
      custom_asr_url: "https://asr.example.com/v1",
      custom_asr_api_key: "secret-key",
      custom_asr_model: "deepseek-flash-asr",
    };
    const workers = workerKeys(keys);
    expect(workers.get("asr")?.env).toEqual({
      SONIOX_API_KEY: "",
      XAI_API_KEY: "",
      OPENAI_LIVE_API_KEY: "",
      VOICE_LOCAL_ASR_URL: "",
      VOICE_ASR_CLOUD_URL: "https://asr.example.com/v1",
      VOICE_ASR_CLOUD_API_KEY: "secret-key",
      VOICE_ASR_CLOUD_MODEL: "deepseek-flash-asr",
    });
    const digest = workers.get("asr")?.digest;
    expect(digest).toBe(
      sha256Hex(
        JSON.stringify([
          "",
          "",
          "https://asr.example.com/v1",
          "secret-key",
          "deepseek-flash-asr",
        ]),
      ),
    );
    // A changed model restarts the worker with the new env.
    const changed = workerKeys({
      ...keys,
      custom_asr_model: "deepseek-v4-asr",
    });
    expect(changed.get("asr")?.digest).not.toBe(digest);
    // A custom-only deployment records nothing: no idle recorder child.
    expect(workers.has("recorder")).toBe(false);
  });

  it("still starts the recorder only when Soniox or local speech backs it", () => {
    const sonioxRecorder = workerKeys({
      soniox_api_key: "soniox-key",
      custom_asr_url: "https://asr.example.com/v1",
      custom_asr_api_key: "secret-key",
      custom_asr_model: "deepseek-flash-asr",
    }).get("recorder");
    expect(sonioxRecorder?.env).toEqual({
      SONIOX_API_KEY: "soniox-key",
      XAI_API_KEY: "",
      OPENAI_LIVE_API_KEY: "",
    });
    const localRecorder = workerKeys({
      local_asr_enabled: true,
    }).get("recorder");
    expect(localRecorder?.env).toEqual({
      SONIOX_API_KEY: "",
      XAI_API_KEY: "",
      OPENAI_LIVE_API_KEY: "",
    });
  });

  it("ignores a lone custom field instead of starting a broken worker", () => {
    expect(
      workerKeys({ custom_asr_url: "https://asr.example.com/v1" }).has("asr"),
    ).toBe(false);
    expect(
      workerKeys({
        custom_asr_url: "https://asr.example.com/v1",
        custom_asr_api_key: "k",
      }).has("asr"),
    ).toBe(false);
  });

  it("still starts the Soniox workers when a custom endpoint is also configured", () => {
    const workers = workerKeys({
      soniox_api_key: "soniox-key",
      custom_asr_url: "https://asr.example.com/v1",
      custom_asr_api_key: "secret-key",
      custom_asr_model: "deepseek-flash-asr",
    });
    expect(workers.get("asr")?.env.SONIOX_API_KEY).toBe("soniox-key");
    expect(workers.get("asr")?.env.VOICE_ASR_CLOUD_API_KEY).toBe("secret-key");
  });

  it("keeps local speech and Live worker keys working", () => {
    const workers = workerKeys({
      local_asr_enabled: true,
      xai_api_key: "xai-key",
    });
    expect(workers.get("asr")?.env.VOICE_LOCAL_ASR_URL).toBe("");
    expect(workers.get("live")?.env.XAI_API_KEY).toBe("xai-key");
  });
});

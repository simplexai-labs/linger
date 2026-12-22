import http from "node:http";
import { mkdirSync, writeFileSync } from "node:fs";
import type net from "node:net";
import path from "node:path";

import { createSkydiveSettingsState } from "@open-skydive/core";
import { describe, expect, it } from "vitest";

import { resolveInitialSkydiveVoiceChoice } from "./skydive.js";
import {
  SKYDIVE_SECRETS_FILENAME,
  SkydiveModelBridge,
  SkydiveSecretStore,
  discoverLocalModelsState,
  type SafeStorageCipher,
} from "./skydive-model-bridge.js";
import { tempDirectory } from "./test-support.js";

function createFakeCipher(): SafeStorageCipher {
  const prefix = Buffer.from("ENC:", "utf8");
  return {
    isEncryptionAvailable: () => true,
    encryptString: (plain) =>
      Buffer.concat([prefix, Buffer.from(plain, "utf8")]),
    decryptString: (encrypted) =>
      encrypted.subarray(prefix.length).toString("utf8"),
  };
}

describe("SkydiveModelBridge local speech & TTS sidecar binding", () => {
  it("binds active_model and default_voice from runtime-index.json and enriches missing metadata from <kind>/runtime.json", () => {
    const home = tempDirectory();
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    const speechDir = path.join(stateDir, "speech");
    const ttsDir = path.join(stateDir, "tts");
    mkdirSync(speechDir, { recursive: true, mode: 0o700 });
    mkdirSync(ttsDir, { recursive: true, mode: 0o700 });
    writeFileSync(path.join(speechDir, "api-key"), "speech-local-token\n", {
      mode: 0o600,
    });
    writeFileSync(path.join(ttsDir, "api-key"), "tts-local-token\n", {
      mode: 0o600,
    });

    // Real localmodels runtime-index.json often records only loopback URLs while
    // <kind>/runtime.json stores active_model and default_voice.
    writeFileSync(
      path.join(stateDir, "runtime-index.json"),
      JSON.stringify({
        schema: "localmodels.runtime-index/v1",
        sidecars: {
          speech: {
            base_url: "http://127.0.0.1:29190",
            api_key_file: "api-key",
          },
          tts: {
            base_url: "http://127.0.0.1:29191",
            active_model: "moss-tts-nano-100m",
            default_voice: null,
          },
        },
      }),
      { mode: 0o600 },
    );
    writeFileSync(
      path.join(speechDir, "runtime.json"),
      JSON.stringify({
        running: true,
        state: "loaded",
        base_url: "http://127.0.0.1:29190",
        key_file: "api-key",
        active_model: "qwen3-asr-0.6b",
      }),
      { mode: 0o600 },
    );
    writeFileSync(
      path.join(ttsDir, "runtime.json"),
      JSON.stringify({
        running: true,
        state: "loaded",
        base_url: "http://127.0.0.1:29191",
        key_file: "api-key",
        active_model: "moss-tts-nano-100m",
        default_voice: "Xiaoyu",
      }),
      { mode: 0o600 },
    );

    const discovered = discoverLocalModelsState(home);
    expect(discovered.speechSidecar).toMatchObject({
      kind: "speech",
      baseUrl: "http://127.0.0.1:29190/v1",
      apiKey: "speech-local-token",
      model: "qwen3-asr-0.6b",
    });
    expect(discovered.ttsSidecar).toMatchObject({
      kind: "tts",
      baseUrl: "http://127.0.0.1:29191/v1",
      apiKey: "tts-local-token",
      model: "moss-tts-nano-100m",
      voice: "Xiaoyu",
    });

    const bridge = new SkydiveModelBridge({
      secretStore: new SkydiveSecretStore(
        path.join(home, SKYDIVE_SECRETS_FILENAME),
        createFakeCipher(),
      ),
      home: () => home,
      platform: "darwin",
      arch: "arm64",
    });
    const syncCfg = bridge.resolveVoiceConfig(
      createSkydiveSettingsState({ voiceMode: "local-live" }),
    );
    expect(syncCfg.sttAdapter?.id).toBe("stt:qwen3-asr-0.6b");
    expect(syncCfg.ttsAdapter?.id).toBe("tts:moss-tts-nano-100m");
  });

  it("probes /health and implicit /v1/{speech,tts}/status when /health lacks active_model or default_voice, and delivers bound model & voice over loopback", async () => {
    const home = tempDirectory();
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    const speechDir = path.join(stateDir, "speech");
    const ttsDir = path.join(stateDir, "tts");
    mkdirSync(speechDir, { recursive: true, mode: 0o700 });
    mkdirSync(ttsDir, { recursive: true, mode: 0o700 });
    writeFileSync(path.join(speechDir, "api-key"), "speech-secret-1\n", {
      mode: 0o600,
    });
    writeFileSync(path.join(ttsDir, "api-key"), "tts-secret-1\n", {
      mode: 0o600,
    });

    let sawSpeechStatusProbe = 0;
    let sawTtsStatusProbe = 0;
    const sttModelsReceived: string[] = [];
    const ttsPayloadsReceived: Array<Record<string, unknown>> = [];

    const server = http.createServer((req, res) => {
      if (req.url === "/speech-health") {
        // Minimal health payload lacking active_model so default /v1/speech/status is probed.
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ status: "ok", state: "loaded" }));
        return;
      }
      if (req.url === "/v1/speech/status") {
        sawSpeechStatusProbe += 1;
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(
          JSON.stringify({
            running: true,
            state: "loaded",
            active_model: "qwen3-asr-0.6b",
          }),
        );
        return;
      }
      if (req.url === "/tts-health") {
        // Real TTS /health reports active_model without default_voice.
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(
          JSON.stringify({
            status: "ok",
            state: "loaded",
            active_model: "moss-tts-nano-100m",
          }),
        );
        return;
      }
      if (req.url === "/v1/tts/status") {
        sawTtsStatusProbe += 1;
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(
          JSON.stringify({
            running: true,
            state: "loaded",
            active_model: "moss-tts-nano-100m",
            default_voice: "default",
          }),
        );
        return;
      }
      if (req.url === "/v1/audio/transcriptions" && req.method === "POST") {
        const chunks: Buffer[] = [];
        req.on("data", (chunk: Buffer) => chunks.push(chunk));
        req.on("end", () => {
          void (async () => {
            const raw = Buffer.concat(chunks);
            const form = await new Request(
              "http://127.0.0.1/v1/audio/transcriptions",
              {
                method: "POST",
                headers: req.headers as Record<string, string>,
                body: raw,
              },
            ).formData();
            const model = String(form.get("model") ?? "");
            sttModelsReceived.push(model);
            if (model !== "qwen3-asr-0.6b") {
              res.writeHead(400, { "Content-Type": "application/json" });
              res.end(
                JSON.stringify({
                  error: { message: `unknown speech model: ${model}` },
                }),
              );
              return;
            }
            res.writeHead(200, { "Content-Type": "application/json" });
            res.end(JSON.stringify({ text: "open calculator" }));
          })();
        });
        return;
      }
      if (req.url === "/v1/audio/speech" && req.method === "POST") {
        const chunks: Buffer[] = [];
        req.on("data", (chunk: Buffer) => chunks.push(chunk));
        req.on("end", () => {
          const parsed = JSON.parse(
            Buffer.concat(chunks).toString("utf8"),
          ) as Record<string, unknown>;
          ttsPayloadsReceived.push(parsed);
          res.writeHead(200, {
            "Content-Type": "audio/pcm",
            "X-Audio-Sample-Rate": "24000",
          });
          res.end(Buffer.alloc(1_920));
        });
        return;
      }
      res.writeHead(404);
      res.end();
    });

    await new Promise<void>((resolve) =>
      server.listen(0, "127.0.0.1", resolve),
    );
    const port = (server.address() as net.AddressInfo).port;

    try {
      // Omit status_url, model, active_model, voice, and default_voice on disk
      // so probeLocalVoiceSidecar must bind them from live /health + default /v1/<kind>/status.
      writeFileSync(
        path.join(stateDir, "runtime-index.json"),
        JSON.stringify({
          schema: "localmodels.runtime-index/v1",
          sidecars: {
            speech: {
              base_url: `http://127.0.0.1:${port}`,
              health_url: `http://127.0.0.1:${port}/speech-health`,
            },
            tts: {
              base_url: `http://127.0.0.1:${port}`,
              health_url: `http://127.0.0.1:${port}/tts-health`,
            },
          },
        }),
        { mode: 0o600 },
      );

      const bridge = new SkydiveModelBridge({
        secretStore: new SkydiveSecretStore(
          path.join(home, SKYDIVE_SECRETS_FILENAME),
          createFakeCipher(),
        ),
        home: () => home,
        platform: "darwin",
        arch: "arm64",
      });

      expect(await bridge.canDefaultToLocalLive()).toBe(true);
      const voiceCfg = await bridge.resolveVoiceConfigAsync(
        createSkydiveSettingsState({ voiceMode: "local-live" }),
      );
      expect(sawSpeechStatusProbe).toBeGreaterThanOrEqual(1);
      expect(sawTtsStatusProbe).toBeGreaterThanOrEqual(1);
      expect(voiceCfg.configError).toBeUndefined();
      expect(voiceCfg.sttAdapter?.id).toBe("stt:qwen3-asr-0.6b");
      expect(voiceCfg.ttsAdapter?.id).toBe("tts:moss-tts-nano-100m");

      const wav = new Uint8Array(44 + 320);
      const transcribed = await voiceCfg.sttAdapter!.transcribe(wav);
      expect(transcribed.text).toBe("open calculator");
      expect(sttModelsReceived).toEqual(["qwen3-asr-0.6b"]);

      const ttsChunks: Uint8Array[] = [];
      for await (const chunk of voiceCfg.ttsAdapter!.synthesizeStream(
        "ready",
      )) {
        ttsChunks.push(chunk);
      }
      expect(ttsChunks.length).toBeGreaterThan(0);
      expect(ttsPayloadsReceived).toEqual([
        expect.objectContaining({
          input: "ready",
          model: "moss-tts-nano-100m",
          voice: "default",
        }),
      ]);
    } finally {
      await new Promise<void>((resolve) => server.close(() => resolve()));
    }
  });

  it("matches standalone initialVoiceMode semantics across new, legacy, and explicit profiles", () => {
    expect(resolveInitialSkydiveVoiceChoice(undefined, true)).toEqual({
      voiceMode: "local-live",
      voiceModeExplicit: false,
    });
    expect(resolveInitialSkydiveVoiceChoice({}, false)).toEqual({
      voiceMode: "off",
      voiceModeExplicit: false,
    });
    expect(
      resolveInitialSkydiveVoiceChoice({ voiceMode: "off" }, true),
    ).toEqual({
      voiceMode: "off",
      voiceModeExplicit: true,
    });
    expect(
      resolveInitialSkydiveVoiceChoice({ voiceSttEnabled: true }, true),
    ).toEqual({
      voiceMode: "push-to-talk",
      voiceModeExplicit: true,
    });
    expect(
      resolveInitialSkydiveVoiceChoice({ voiceSttEnabled: false }, true),
    ).toEqual({
      voiceMode: "off",
      voiceModeExplicit: true,
    });
    expect(
      resolveInitialSkydiveVoiceChoice(
        { voiceMode: "local-live", voiceModeExplicit: false },
        false,
      ),
    ).toEqual({
      voiceMode: "local-live",
      voiceModeExplicit: false,
    });
  });
});

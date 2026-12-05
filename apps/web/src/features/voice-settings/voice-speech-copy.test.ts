import { describe, expect, it } from "vitest";

import { translate } from "@/i18n/language";

import {
  formatSpeechDownloadStats,
  formatSpeechSize,
  speechDownloadStatsParts,
} from "./voice-speech-copy";

describe("formatSpeechSize", () => {
  it("floors small byte counts at 1 KB and formats normal KB, MB, and GB sizes", () => {
    expect(formatSpeechSize(0, translate)).toBe("1 KB");
    expect(formatSpeechSize(500, translate)).toBe("1 KB");
    expect(formatSpeechSize(1023 * 1024, translate)).toBe("1,023 KB");
    expect(formatSpeechSize(1023 * 1024 ** 2, translate)).toBe("1,023 MB");
    expect(formatSpeechSize(1.5 * 1024 ** 3, translate)).toBe("1.5 GB");
  });

  it("promotes to the next unit when rounding carries up to 1024", () => {
    expect(formatSpeechSize(1023.5 * 1024, translate)).toBe("1 MB");
    expect(formatSpeechSize(1024 * 1024 - 1, translate)).toBe("1 MB");
    expect(formatSpeechSize(1023.5 * 1024 ** 2, translate)).toBe("1.0 GB");
    expect(formatSpeechSize(1024 ** 3 - 1, translate)).toBe("1.0 GB");
  });
});

describe("speechDownloadStatsParts", () => {
  const mb = 1024 * 1024;

  it("separates core download stats from the source label across download states", () => {
    const active = {
      bytes_per_second: 6 * mb,
      done_bytes: 120 * mb,
      source: "huggingface",
      step: "download" as const,
      total_bytes: 1_200 * mb,
    };
    expect(speechDownloadStatsParts(active, translate)).toEqual({
      primary: "10% · 120 MB / 1.2 GB · 6 MB/s · 3m left",
      source: "Hugging Face",
    });
    expect(formatSpeechDownloadStats(active, translate)).toBe(
      "10% · 120 MB / 1.2 GB · 6 MB/s · 3m left · Hugging Face",
    );

    expect(
      speechDownloadStatsParts(
        {
          bytes_per_second: 0,
          done_bytes: 0,
          source: "huggingface",
          step: "download",
          total_bytes: 1_200 * mb,
        },
        translate,
      ),
    ).toEqual({
      primary:
        "Choosing the fastest download source (up to a minute on a slow network)…",
      source: "Hugging Face",
    });

    expect(
      speechDownloadStatsParts(
        {
          bytes_per_second: 0,
          done_bytes: 394 * mb,
          source: "modelscope",
          step: "verify",
          total_bytes: 394 * mb,
        },
        translate,
      ),
    ).toEqual({
      primary: "Verifying…",
      source: "ModelScope",
    });

    expect(
      speechDownloadStatsParts(
        {
          bytes_per_second: 10 * mb,
          done_bytes: 100 * mb,
          step: "download",
          total_bytes: 100 * mb,
        },
        translate,
      ),
    ).toEqual({
      primary: "100% · 100 MB / 100 MB · 10 MB/s",
    });

    expect(
      speechDownloadStatsParts(
        {
          bytes_per_second: 0,
          done_bytes: 50 * mb,
          step: "download",
          total_bytes: 100 * mb,
        },
        translate,
      ),
    ).toEqual({
      primary: "50% · 50 MB / 100 MB",
    });
  });
});

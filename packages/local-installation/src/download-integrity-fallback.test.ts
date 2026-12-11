import { createHash } from "node:crypto";
import { mkdtemp, readFile, readdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { requestUrlText } from "@linger/service-kit";
import { afterEach, expect, it, vi } from "vitest";
import { downloadVerified, type DownloadDiagnosticEvent } from "./download.js";

const roots: string[] = [];
const timing = { attempts: 1, retryDelayMs: 0, idleTimeoutMs: 1_000 };
const trusted = Buffer.from("trusted release archive");
const digest = createHash("sha256").update(trusted).digest("hex");

afterEach(async () => {
  await Promise.all(
    roots.splice(0).map((root) => rm(root, { recursive: true, force: true })),
  );
});

async function fixture() {
  const root = await mkdtemp(path.join(tmpdir(), "linger-integrity-fallback-"));
  roots.push(root);
  return {
    root,
    options: {
      url: "https://primary.example/release.tgz",
      mirrors: ["https://mirror.example/release.tgz"],
      output: path.join(root, "release.tgz"),
      algorithm: "sha256" as const,
      digest,
      maxBytes: 1_000,
      signal: new AbortController().signal,
      resumable: true,
    },
  };
}

it.each([false, true])(
  "restarts on a healthy mirror after a full transfer fails integrity (saved prefix: %s)",
  async (savedPrefix) => {
    const { root, options } = await fixture();
    if (savedPrefix) await writeFile(`${options.output}.part`, "bad");
    const requests: { host: string; range: string | null }[] = [];
    const events: DownloadDiagnosticEvent[] = [];
    const served = await downloadVerified(
      { ...options, onDiagnostic: (event) => events.push(event) },
      async (url, init) => {
        const host = new URL(requestUrlText(url)).host;
        requests.push({ host, range: new Headers(init?.headers).get("range") });
        return new Response(
          host === "primary.example" ? "damaged release archive" : trusted,
        );
      },
      timing,
    );
    expect(served).toBe(options.mirrors[0]);
    expect(requests).toEqual([
      { host: "primary.example", range: savedPrefix ? "bytes=3-" : null },
      { host: "mirror.example", range: null },
    ]);
    expect(await readFile(options.output)).toEqual(trusted);
    expect(await readdir(root)).toEqual(["release.tgz"]);
    expect(events).toEqual([
      expect.objectContaining({
        kind: "host_switch",
        reason: "checksum mismatch",
        completed: 0,
      }),
    ]);
  },
);

it.each([206, 416])(
  "retries the same healthy host from zero after a damaged saved partial (%s)",
  async (status) => {
    const { options } = await fixture();
    const prefixLength = status === 206 ? 5 : trusted.length;
    await writeFile(`${options.output}.part`, Buffer.alloc(prefixLength, 120));
    const requests: { host: string; range: string | null }[] = [];
    const events: DownloadDiagnosticEvent[] = [];
    const served = await downloadVerified(
      { ...options, mirrors: [], onDiagnostic: (event) => events.push(event) },
      async (url, init) => {
        const range = new Headers(init?.headers).get("range");
        requests.push({ host: new URL(requestUrlText(url)).host, range });
        if (!range) return new Response(trusted);
        return status === 416
          ? new Response(null, { status })
          : new Response(trusted.subarray(prefixLength), {
              status,
              headers: {
                "content-range": `bytes ${prefixLength}-${trusted.length - 1}/${trusted.length}`,
              },
            });
      },
      timing,
    );
    expect(served).toBe(options.url);
    expect(requests).toEqual([
      { host: "primary.example", range: `bytes=${prefixLength}-` },
      { host: "primary.example", range: null },
    ]);
    expect(events).toEqual([]);
    expect(await readFile(options.output)).toEqual(trusted);
  },
);

it("retries a healthy mirror from zero after resuming a corrupt interrupted prefix", async () => {
  const { root, options } = await fixture();
  const prefix = Buffer.from("wrong");
  const requests: { host: string; range: string | null }[] = [];
  const events: DownloadDiagnosticEvent[] = [];
  const served = await downloadVerified(
    { ...options, onDiagnostic: (event) => events.push(event) },
    async (url, init) => {
      const host = new URL(requestUrlText(url)).host;
      const range = new Headers(init?.headers).get("range");
      requests.push({ host, range });
      if (host === "primary.example") {
        let sent = false;
        return new Response(
          new ReadableStream<Uint8Array>(
            {
              pull(controller) {
                if (sent) controller.error(new Error("connection interrupted"));
                else {
                  sent = true;
                  controller.enqueue(prefix);
                }
              },
            },
            { highWaterMark: 0 },
          ),
        );
      }
      if (!range) return new Response(trusted);
      return new Response(trusted.subarray(prefix.length), {
        status: 206,
        headers: {
          "content-range": `bytes ${prefix.length}-${trusted.length - 1}/${trusted.length}`,
        },
      });
    },
    timing,
  );
  expect(served).toBe(options.mirrors[0]);
  expect(requests).toEqual([
    { host: "primary.example", range: null },
    { host: "mirror.example", range: `bytes=${prefix.length}-` },
    { host: "mirror.example", range: null },
  ]);
  expect(events).toEqual([
    expect.objectContaining({
      kind: "host_switch",
      fromHost: "primary.example",
      toHost: "mirror.example",
      reason: "interrupted",
    }),
  ]);
  expect(await readFile(options.output)).toEqual(trusted);
  expect(await readdir(root)).toEqual(["release.tgz"]);
});

it("leaves no unverified partial when every mirror serves bad bytes", async () => {
  const { root, options } = await fixture();
  const fetcher = vi.fn(async () => new Response("damaged archive"));
  await expect(downloadVerified(options, fetcher, timing)).rejects.toThrow(
    /checksum/i,
  );
  expect(fetcher).toHaveBeenCalledTimes(2);
  expect(await readdir(root)).toEqual([]);
});

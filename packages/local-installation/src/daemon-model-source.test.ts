import { describe, expect, it, vi } from "vitest";
import { runDaemonModelSource } from "./daemon-model-source.js";
import type { runProcess } from "./process.js";

it("returns null when no daemon executable is configured", async () => {
  const result = await runDaemonModelSource(["status", "--json"], {
    env: { PATH: "" },
  });
  expect(result).toBeNull();
});

it("invokes linger-computer-daemon model-source with stdin and options", async () => {
  const run = vi.fn(async () => ({
    code: 0,
    stdout: JSON.stringify({ ok: true }),
    stderr: "",
  }));
  const signal = new AbortController().signal;
  const result = await runDaemonModelSource(
    ["check", "--config-stdin", "--json"],
    {
      daemonExecutable: "/mock/linger-computer-daemon",
      input: '{"baseUrl":"https://api.example.com"}',
      timeoutMs: 15_000,
      signal,
      run,
    },
  );
  expect(result).toEqual({
    code: 0,
    stdout: '{"ok":true}',
    stderr: "",
  });
  expect(run).toHaveBeenCalledWith(
    "/mock/linger-computer-daemon",
    ["model-source", "check", "--config-stdin", "--json"],
    expect.objectContaining({
      input: '{"baseUrl":"https://api.example.com"}',
      timeoutMs: 15_000,
      signal,
    }),
  );
});

it.each([
  "linger-computer-daemon requires --config <path>",
  "unknown command: model-source",
  "flag provided but not defined: -state-dir",
])(
  "returns null when a pre-direct-Pi daemon rejects model-source (%s)",
  async (stderr) => {
    const run = vi.fn(async () => ({
      code: 1,
      stdout: "",
      stderr,
    }));
    const result = await runDaemonModelSource(["status", "--json"], {
      daemonExecutable: "/mock/old-linger-computer-daemon",
      run,
    });
    expect(result).toBeNull();
  },
);

it("preserves structured JSON errors returned by a compatible daemon", async () => {
  const run = vi.fn(async () => ({
    code: 1,
    stdout: JSON.stringify({ code: "BYOK_UNREACHABLE", message: "down" }),
    stderr: "requires --config",
  }));
  const result = await runDaemonModelSource(["status", "--json"], {
    daemonExecutable: "/mock/new-linger-computer-daemon",
    run,
  });
  expect(result).toEqual({
    code: 1,
    stdout: '{"code":"BYOK_UNREACHABLE","message":"down"}',
    stderr: "requires --config",
  });
});

describe("runDaemonModelSource BYOK system proxy forwarding", () => {
  it("forwards LINGER_SYSTEM_HTTPS_PROXY and loopback NO_PROXY to BYOK apply, check, and models", async () => {
    for (const args of [
      [
        "apply",
        "--state-dir",
        "/tmp/state",
        "--mode",
        "byok",
        "--runtime",
        "pi",
      ],
      ["apply", "--state-dir", "/tmp/state", "--mode=byok", "--runtime", "pi"],
      ["check", "--json"],
      ["models", "--json"],
    ]) {
      const run = vi.fn<typeof runProcess>(async () => ({
        code: 0,
        stdout: "{}",
        stderr: "",
      }));
      await runDaemonModelSource(args, {
        daemonExecutable: "/app/linger-computer-daemon",
        env: {
          LINGER_SYSTEM_HTTPS_PROXY: "http://127.0.0.1:7890",
          LINGER_SYSTEM_NO_PROXY: "corp.example",
          no_proxy: "local.corp",
          https_proxy: "",
          http_proxy: "  ",
        },
        run,
      });

      expect(run).toHaveBeenCalledTimes(1);
      const passedEnv = run.mock.calls[0]?.[2]?.env;
      expect(passedEnv).toEqual({
        LINGER_SYSTEM_HTTPS_PROXY: "http://127.0.0.1:7890",
        LINGER_SYSTEM_NO_PROXY: "corp.example",
        HTTPS_PROXY: "http://127.0.0.1:7890",
        HTTP_PROXY: "http://127.0.0.1:7890",
        no_proxy: "local.corp,corp.example,localhost,127.0.0.1,::1",
      });
    }
  });

  it("does not forward LINGER_SYSTEM_HTTPS_PROXY to non-BYOK model-source commands", async () => {
    for (const args of [
      ["status", "--state-dir", "/tmp/state", "--json"],
      [
        "apply",
        "--state-dir",
        "/tmp/state",
        "--mode",
        "local",
        "--runtime",
        "pi",
      ],
      [
        "apply",
        "--state-dir",
        "/tmp/state",
        "--mode",
        "subscription",
        "--runtime",
        "codex",
      ],
    ]) {
      const run = vi.fn<typeof runProcess>(async () => ({
        code: 0,
        stdout: "{}",
        stderr: "",
      }));
      await runDaemonModelSource(args, {
        daemonExecutable: "/app/linger-computer-daemon",
        env: {
          LINGER_SYSTEM_HTTPS_PROXY: "http://127.0.0.1:7890",
          LINGER_SYSTEM_NO_PROXY: "corp.example",
        },
        run,
      });

      expect(run.mock.calls[0]?.[2]?.env).toEqual({
        LINGER_SYSTEM_HTTPS_PROXY: "http://127.0.0.1:7890",
        LINGER_SYSTEM_NO_PROXY: "corp.example",
      });
    }
  });

  it("preserves user-supplied HTTPS_PROXY or HTTP_PROXY including behind an empty alternate-case key", async () => {
    for (const explicit of [
      { HTTPS_PROXY: "http://user:8080" },
      { HTTPS_PROXY: "", https_proxy: "http://user:8080" },
      { HTTP_PROXY: "http://user:8081" },
      { HTTP_PROXY: "", http_proxy: "http://user:8081" },
    ]) {
      const run = vi.fn<typeof runProcess>(async () => ({
        code: 0,
        stdout: "{}",
        stderr: "",
      }));
      const baseEnv: NodeJS.ProcessEnv = {
        LINGER_SYSTEM_HTTPS_PROXY: "http://127.0.0.1:7890",
        ...explicit,
      };
      await runDaemonModelSource(["apply", "--mode", "byok"], {
        daemonExecutable: "/app/linger-computer-daemon",
        env: baseEnv,
        run,
      });

      expect(run.mock.calls[0]?.[2]?.env).toEqual(baseEnv);
    }
  });
});

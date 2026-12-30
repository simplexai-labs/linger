import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { runCli } from "./cli.js";
import { commandManifest } from "./command-manifest.js";
import {
  buildScrubNeedles,
  runSecretExecChild,
  SecretScrubber,
  validateSecretEnvName,
} from "./secret-commands.js";
import { writeCliConfig } from "./test-support/cli-config.js";

function requestUrl(input: string | URL | Request): URL {
  if (typeof input === "string") return new URL(input);
  if (input instanceof URL) return input;
  return new URL(input.url);
}

function requestBodyText(body: RequestInit["body"]): string {
  return typeof body === "string" ? body : "{}";
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const tempDirs: string[] = [];

afterEach(async () => {
  while (tempDirs.length > 0) {
    const dir = tempDirs.pop()!;
    await rm(dir, { recursive: true, force: true });
  }
});

async function scopedEnv(
  scope: { kind: "room"; id: string } | { kind: "task"; id: string } = {
    kind: "room",
    id: "room_1",
  },
): Promise<NodeJS.ProcessEnv> {
  const dir = await mkdtemp(path.join(tmpdir(), "linger-secret-cli-"));
  tempDirs.push(dir);
  const cleanEnv: NodeJS.ProcessEnv = {};
  for (const [key, value] of Object.entries(process.env)) {
    if (!key.startsWith("TEAMHUB_")) {
      cleanEnv[key] = value;
    }
  }
  return {
    ...cleanEnv,
    ...writeCliConfig(dir, {
      url: "http://teamhub.test",
      token: "th_agent_" + "a".repeat(43),
      scope,
    }),
  };
}

describe("SecretScrubber", () => {
  it("redacts raw, trimmed, base64, base64url, and URL-encoded forms across arbitrary chunk boundaries", () => {
    const secret = "sk-live/magpie+key=987654321!";
    const b64 = Buffer.from(secret, "utf8").toString("base64");
    const b64url = Buffer.from(secret, "utf8").toString("base64url");
    const uri = encodeURIComponent(secret);
    const full = `raw=${secret} b64=${b64} b64url=${b64url} uri=${uri} done`;

    for (const chunkSize of [1, 2, 5, 11, 32]) {
      const scrubber = new SecretScrubber(secret);
      let out = "";
      for (let i = 0; i < full.length; i += chunkSize) {
        out += scrubber.write(full.slice(i, i + chunkSize));
      }
      out += scrubber.flush();
      expect(out).toBe(
        "raw=[REDACTED] b64=[REDACTED] b64url=[REDACTED] uri=[REDACTED] done",
      );
      expect(out).not.toContain(secret);
      expect(out).not.toContain(b64);
      expect(out).not.toContain(b64url);
      expect(out).not.toContain(uri);
    }
  });

  it("guards against over-scrubbing very short strings", () => {
    expect(buildScrubNeedles("a")).toEqual([]);
    expect(buildScrubNeedles("ab")).toEqual([]);
    expect(buildScrubNeedles("abc")).toEqual(["abc"]);
    const scrubber = new SecretScrubber("ab");
    expect(scrubber.write("about cab") + scrubber.flush()).toBe("about cab");
  });
});

describe("validateSecretEnvName", () => {
  it("accepts normal environment variable names and rejects invalid or protected ones", () => {
    expect(validateSecretEnvName("MAGPIE_API_KEY")).toBe("MAGPIE_API_KEY");
    expect(validateSecretEnvName("_SECRET_1")).toBe("_SECRET_1");
    for (const bad of [
      "123BAD",
      "FOO-BAR",
      "PATH",
      "path",
      "LD_PRELOAD",
      "LD_LIBRARY_PATH",
      "LD_AUDIT",
      "DYLD_INSERT_LIBRARIES",
      "DYLD_LIBRARY_PATH",
      "DYLD_FRAMEWORK_PATH",
      "DYLD_FALLBACK_LIBRARY_PATH",
      "NODE_OPTIONS",
      "TEAMHUB_TOKEN",
      "TEAMHUB_TOKEN_FILE",
      "TEAMHUB_CONFIG",
      "TEAMHUB_RUN_ID",
      "TEAMHUB_CONTEXT_ID",
      "teamhub_custom",
    ]) {
      expect(() => validateSecretEnvName(bad)).toThrow();
    }
  });
});

describe("teamhub secret commands", () => {
  it("registers secret request as allow and secret exec as judge in command manifest", () => {
    const manifest = commandManifest();
    const requestEntry = manifest.commands.find(
      (entry) => entry.command.join(" ") === "secret request",
    );
    const execEntry = manifest.commands.find(
      (entry) => entry.command.join(" ") === "secret exec",
    );
    expect(requestEntry?.approval).toBe("allow");
    expect(execEntry?.approval).toBe("judge");
  });

  it("posts a secret_input card via teamhub secret request", async () => {
    let capturedPath = "";
    let capturedBody: Record<string, unknown> | undefined;
    const fetchMock = vi.fn(
      async (input: string | URL | Request, init?: RequestInit) => {
        capturedPath = requestUrl(input).pathname;
        capturedBody = JSON.parse(requestBodyText(init?.body)) as Record<
          string,
          unknown
        >;
        return jsonResponse({
          interaction_id: "decision_sec_1",
          message_id: "message_sec_1",
          room_id: "room_1",
          status: "pending",
          expires_at: "2026-12-30T12:15:00Z",
        });
      },
    );

    let stdout = "";
    let stderr = "";
    const code = await runCli(
      [
        "secret",
        "request",
        "--title",
        "Magpie API Key",
        "--purpose",
        "Write provider key into Magpie config",
        "--field-label",
        "API Key",
        "--target",
        "~/.config/magpie/config.json",
        "--placeholder",
        "sk-...",
        "--ttl",
        "600",
        "--json",
      ],
      {
        cwd: process.cwd(),
        env: await scopedEnv({ kind: "room", id: "room_1" }),
        fetch: fetchMock,
        stdout: (text) => {
          stdout += text;
        },
        stderr: (text) => {
          stderr += text;
        },
      },
    );

    expect(code).toBe(0);
    expect(stderr).toBe("");
    expect(capturedPath).toBe("/api/agent/v1/secret-requests");
    expect(capturedBody).toMatchObject({
      title: "Magpie API Key",
      purpose: "Write provider key into Magpie config",
      field_label: "API Key",
      target: "~/.config/magpie/config.json",
      placeholder: "sk-...",
      ttl_seconds: 600,
    });
    expect(JSON.parse(stdout)).toMatchObject({
      interaction_id: "decision_sec_1",
      status: "pending",
    });
  });

  it("injects secret via --env, writes real value to target file, scrubs stdout/stderr, and propagates exit code", async () => {
    const secret = "sk-magpie/secret+value=424242";
    const tempDir = await mkdtemp(path.join(tmpdir(), "linger-secret-exec-"));
    const outFile = path.join(tempDir, "config.json");
    try {
      const fetchMock = vi.fn(async (input: string | URL | Request) => {
        expect(requestUrl(input).pathname).toBe(
          "/api/agent/v1/secrets/secret_abc123/redeem",
        );
        return jsonResponse({
          secret_id: "secret_abc123",
          decision_id: "decision_1",
          secret,
          expires_at: "2026-12-30T12:15:00Z",
        });
      });

      const script = [
        "const fs = require('node:fs');",
        "const s = process.env.MAGPIE_API_KEY || '';",
        `fs.writeFileSync(${JSON.stringify(outFile)}, JSON.stringify({ apiKey: s }));`,
        "process.stdout.write('raw=' + s + '\\n');",
        "process.stdout.write('b64=' + Buffer.from(s).toString('base64') + '\\n');",
        "process.stderr.write('uri=' + encodeURIComponent(s) + '\\n');",
        "process.exit(7);",
      ].join(" ");

      let stdout = "";
      let stderr = "";
      const code = await runCli(
        [
          "secret",
          "exec",
          "secret_abc123",
          "--env",
          "MAGPIE_API_KEY",
          "--",
          process.execPath,
          "-e",
          script,
        ],
        {
          cwd: tempDir,
          env: await scopedEnv({ kind: "room", id: "room_1" }),
          fetch: fetchMock,
          stdout: (text) => {
            stdout += text;
          },
          stderr: (text) => {
            stderr += text;
          },
        },
      );

      expect(code).toBe(7);
      expect(JSON.parse(await readFile(outFile, "utf8"))).toEqual({
        apiKey: secret,
      });
      expect(stdout).toBe("raw=[REDACTED]\nb64=[REDACTED]\n");
      expect(stderr).toBe("uri=[REDACTED]\n");
      expect(stdout).not.toContain(secret);
      expect(stderr).not.toContain(secret);
    } finally {
      await rm(tempDir, { recursive: true, force: true });
    }
  });

  it("injects secret via --stdin and scrubs echoed output", async () => {
    const secret = "ghp_super_secret_stdin_token_999";
    const fetchMock = vi.fn(async () =>
      jsonResponse({
        secret_id: "secret_stdin_1",
        decision_id: "decision_2",
        secret,
        expires_at: "2026-12-30T12:15:00Z",
      }),
    );

    const script = [
      "let data = '';",
      "process.stdin.setEncoding('utf8');",
      "process.stdin.on('data', (c) => { data += c; });",
      "process.stdin.on('end', () => {",
      "  process.stdout.write('len=' + data.length + ' echo=' + data + '\\n');",
      "});",
    ].join(" ");

    let stdout = "";
    let stderr = "";
    const code = await runCli(
      [
        "secret",
        "exec",
        "secret_stdin_1",
        "--stdin",
        "--",
        process.execPath,
        "-e",
        script,
      ],
      {
        cwd: process.cwd(),
        env: await scopedEnv({ kind: "room", id: "room_1" }),
        fetch: fetchMock,
        stdout: (text) => {
          stdout += text;
        },
        stderr: (text) => {
          stderr += text;
        },
      },
    );

    expect(code).toBe(0);
    expect(stderr).toBe("");
    expect(stdout).toBe(`len=${secret.length} echo=[REDACTED]\n`);
  });

  it("rejects invalid exec flags and surfaces already-consumed 404 errors", async () => {
    let stderr = "";
    const missingSeparatorCode = await runCli(
      ["secret", "exec", "secret_1", "--env", "API_KEY", "echo", "hi"],
      {
        cwd: process.cwd(),
        env: await scopedEnv({ kind: "room", id: "room_1" }),
        fetch: vi.fn(),
        stdout: () => {},
        stderr: (text) => {
          stderr += text;
        },
      },
    );
    expect(missingSeparatorCode).not.toBe(0);
    expect(stderr).toContain("--");

    stderr = "";
    const blockedEnvCode = await runCli(
      ["secret", "exec", "secret_1", "--env", "LD_PRELOAD", "--", "echo", "hi"],
      {
        cwd: process.cwd(),
        env: await scopedEnv({ kind: "room", id: "room_1" }),
        fetch: vi.fn(),
        stdout: () => {},
        stderr: (text) => {
          stderr += text;
        },
      },
    );
    expect(blockedEnvCode).not.toBe(0);
    expect(stderr).toContain("LD_PRELOAD");

    stderr = "";
    const consumedCode = await runCli(
      [
        "secret",
        "exec",
        "secret_spent",
        "--env",
        "API_KEY",
        "--",
        "echo",
        "hi",
      ],
      {
        cwd: process.cwd(),
        env: await scopedEnv({ kind: "room", id: "room_1" }),
        fetch: vi.fn(async () =>
          jsonResponse(
            {
              error: {
                code: "not_found",
                message:
                  "The ephemeral secret was not found, has expired, or was already consumed",
              },
            },
            404,
          ),
        ),
        stdout: () => {},
        stderr: (text) => {
          stderr += text;
        },
      },
    );
    expect(consumedCode).not.toBe(0);
    expect(stderr).toContain("not_found");
  });

  it("rejects empty executable and NUL bytes in command args before redeeming the secret", async () => {
    const fetchMock = vi.fn();
    for (const badCommand of [
      [""],
      ["   "],
      ["node", "-e", "console.log('a\0b')"],
      ["node\0evil"],
    ]) {
      let stderr = "";
      const code = await runCli(
        ["secret", "exec", "secret_1", "--env", "API_KEY", "--", ...badCommand],
        {
          cwd: process.cwd(),
          env: await scopedEnv({ kind: "room", id: "room_1" }),
          fetch: fetchMock,
          stdout: () => {},
          stderr: (text) => {
            stderr += text;
          },
        },
      );
      expect(code).not.toBe(0);
      expect(stderr).toContain("invalid_value");
    }
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("scrubs secrets from synchronous spawn() errors and rejects NUL bytes in --env values", async () => {
    const secret = "sk-live-sync-throw-secret-98765";
    await expect(
      runSecretExecChild(
        ["node", "-e", ""],
        secret,
        { envName: "API_KEY", stdin: false },
        {
          cwd: process.cwd(),
          env: {},
          stdout: () => {},
          stderr: () => {},
        } as never,
        () => {
          throw new Error(`spawn failed with leaked ${secret}`);
        },
      ),
    ).rejects.toThrow(
      "Could not execute command: spawn failed with leaked [REDACTED]",
    );

    await expect(
      runSecretExecChild(
        ["node", "-e", ""],
        "sk-with-\0-nul",
        { envName: "API_KEY", stdin: false },
        {
          cwd: process.cwd(),
          env: {},
          stdout: () => {},
          stderr: () => {},
        } as never,
      ),
    ).rejects.toThrow("NUL byte");
  });

  it("allows secret request in a delegated Task context", async () => {
    const fetchMock = vi.fn(async () =>
      jsonResponse({
        interaction_id: "decision_task_sec_1",
        message_id: "message_task_sec_1",
        room_id: "room_1",
        status: "pending",
        expires_at: "2026-12-30T12:15:00Z",
      }),
    );

    let stdout = "";
    let stderr = "";
    const code = await runCli(
      [
        "secret",
        "request",
        "--title",
        "Deploy Token",
        "--purpose",
        "Write token to local CLI config",
        "--json",
      ],
      {
        cwd: process.cwd(),
        env: await scopedEnv({ kind: "task", id: "workitem_1" }),
        fetch: fetchMock,
        stdout: (text) => {
          stdout += text;
        },
        stderr: (text) => {
          stderr += text;
        },
      },
    );

    expect(code).toBe(0);
    expect(stderr).toBe("");
    expect(JSON.parse(stdout)).toMatchObject({
      interaction_id: "decision_task_sec_1",
      status: "pending",
    });
  });
});

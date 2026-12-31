import { spawn } from "node:child_process";
import { StringDecoder } from "node:string_decoder";
import { agentOperationInvocationId } from "./business-routes.js";
import type {
  CommandDefinition,
  CommandExecutionContext,
} from "./command-definition.js";
import {
  assertPositionals,
  oneOf,
  option,
  requiredOption,
} from "./command-input.js";
import { CliError } from "./errors.js";
import { operationHeaders, teamHubData } from "./http-client.js";
import { inputIssue, invalidFlag, usageError } from "./input-issues.js";

const REDACTED = "[REDACTED]";
const ENV_NAME_PATTERN = /^[A-Za-z_][A-Za-z0-9_]*$/;
const SECRET_ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/;

const BLOCKED_ENV_NAMES = new Set(["PATH", "NODE_OPTIONS"]);

const BLOCKED_ENV_PREFIXES = ["DYLD_", "LD_", "TEAMHUB_"] as const;

/**
 * Builds deduplicated redaction needles (raw, trimmed, base64, base64url, and
 * URI-encoded) sorted longest-first. Short-string guards prevent corrupting
 * unrelated output when a secret is unusually short.
 */
export function buildScrubNeedles(secret: string): readonly string[] {
  const needles = new Set<string>();
  const add = (candidate: string, minLength: number) => {
    if (candidate.length >= minLength) needles.add(candidate);
  };
  const trimmed = secret.trim();
  add(secret, 3);
  if (trimmed && trimmed !== secret) add(trimmed, 3);

  const bases = trimmed && trimmed !== secret ? [secret, trimmed] : [secret];
  for (const value of bases) {
    if (value.length < 4) continue;
    const buf = Buffer.from(value, "utf8");
    add(buf.toString("base64"), 4);
    add(buf.toString("base64url"), 4);
    add(encodeURIComponent(value), 4);
  }

  return [...needles].sort((a, b) => b.length - a.length);
}

/**
 * Streaming, overlap-safe secret scrubber that redacts any occurrence of the
 * secret (and its encodings) even when split across arbitrary chunk boundaries.
 */
export class SecretScrubber {
  private readonly needles: readonly string[];
  private readonly maxNeedleLen: number;
  private pending = "";

  constructor(secret: string) {
    this.needles = buildScrubNeedles(secret);
    this.maxNeedleLen = this.needles.reduce(
      (max, item) => Math.max(max, item.length),
      0,
    );
  }

  write(chunk: string): string {
    if (!chunk) return "";
    if (this.maxNeedleLen === 0) return chunk;
    const combined = this.pending + chunk;
    const { output, tail } = this.replaceAll(combined, false);
    this.pending = tail;
    return output;
  }

  flush(): string {
    if (!this.pending) return "";
    const remaining = this.pending;
    this.pending = "";
    if (this.maxNeedleLen === 0) return remaining;
    return this.replaceAll(remaining, true).output;
  }

  private replaceAll(
    text: string,
    isFinal: boolean,
  ): { output: string; tail: string } {
    let out = "";
    let cursor = 0;
    while (cursor < text.length) {
      let bestIndex = -1;
      let bestLength = 0;
      for (const needle of this.needles) {
        const found = text.indexOf(needle, cursor);
        if (found === -1) continue;
        if (
          bestIndex === -1 ||
          found < bestIndex ||
          (found === bestIndex && needle.length > bestLength)
        ) {
          bestIndex = found;
          bestLength = needle.length;
        }
      }
      if (bestIndex === -1) break;
      if (!isFinal && bestIndex + this.maxNeedleLen > text.length) {
        const safeEnd = Math.min(
          bestIndex,
          Math.max(cursor, text.length - (this.maxNeedleLen - 1)),
        );
        out += text.slice(cursor, safeEnd);
        return { output: out, tail: text.slice(safeEnd) };
      }
      out += text.slice(cursor, bestIndex) + REDACTED;
      cursor = bestIndex + bestLength;
    }
    const rest = text.slice(cursor);
    if (isFinal || this.maxNeedleLen <= 1) {
      return { output: out + rest, tail: "" };
    }
    const keep = Math.min(rest.length, this.maxNeedleLen - 1);
    return {
      output: out + rest.slice(0, rest.length - keep),
      tail: rest.slice(rest.length - keep),
    };
  }
}

export function validateSecretEnvName(name: string): string {
  if (!ENV_NAME_PATTERN.test(name)) {
    throw invalidFlag(
      "--env",
      "invalid_value",
      "must match ^[A-Za-z_][A-Za-z0-9_]*$.",
    );
  }
  const upper = name.toUpperCase();
  if (
    BLOCKED_ENV_NAMES.has(upper) ||
    BLOCKED_ENV_PREFIXES.some((prefix) => upper.startsWith(prefix))
  ) {
    throw invalidFlag(
      "--env",
      "invalid_value",
      `cannot inject into protected environment variable ${name}.`,
    );
  }
  return name;
}

function parseTtlSeconds(raw: string | undefined): number | undefined {
  if (raw === undefined) return undefined;
  if (!/^\d+$/.test(raw)) {
    throw invalidFlag(
      "--ttl",
      "invalid_value",
      "must be an integer between 60 and 1800 seconds.",
    );
  }
  const value = Number.parseInt(raw, 10);
  if (value < 60 || value > 1800) {
    throw invalidFlag(
      "--ttl",
      "out_of_range",
      "must be between 60 and 1800 seconds.",
    );
  }
  return value;
}

export async function runSecretExecChild(
  command: readonly string[],
  secret: string,
  delivery: { envName?: string; stdin: boolean },
  context: CommandExecutionContext,
  spawnImpl: typeof spawn = spawn,
): Promise<number> {
  if (delivery.envName && secret.includes("\0")) {
    throw new CliError(
      "invalid_input",
      "Secret contains a NUL byte and cannot be injected via --env; use --stdin instead.",
    );
  }
  const stdoutScrubber = new SecretScrubber(secret);
  const stderrScrubber = new SecretScrubber(secret);
  const stdoutDecoder = new StringDecoder("utf8");
  const stderrDecoder = new StringDecoder("utf8");
  const writeStdout = context.stdout ?? (() => {});
  const writeStderr = context.stderr ?? (() => {});

  const childEnv: NodeJS.ProcessEnv = {
    ...(context.env ?? process.env),
    ...(delivery.envName ? { [delivery.envName]: secret } : {}),
  };

  const scrubError = (cause: unknown): CliError => {
    const raw =
      cause instanceof Error
        ? cause.message
        : typeof cause === "string"
          ? cause
          : "Failed to start child command.";
    const scrubber = new SecretScrubber(secret);
    const safeMessage =
      scrubber.write(raw) + scrubber.flush() ||
      "Failed to start child command.";
    return new CliError(
      "internal_error",
      `Could not execute command: ${safeMessage}`,
    );
  };

  return await new Promise<number>((resolve, reject) => {
    let child: ReturnType<typeof spawn>;
    try {
      child = spawnImpl(command[0]!, command.slice(1), {
        cwd: context.cwd,
        env: childEnv,
        shell: false,
        stdio: [delivery.stdin ? "pipe" : "ignore", "pipe", "pipe"],
      });
    } catch (cause) {
      reject(scrubError(cause));
      return;
    }

    if (delivery.stdin && child.stdin) {
      child.stdin.on("error", () => {});
      child.stdin.end(secret, "utf8");
    }

    let pendingWrites = Promise.resolve();
    const enqueueStdout = (text: string) => {
      if (!text) return;
      pendingWrites = pendingWrites.then(() => writeStdout(text));
    };

    const stdoutDone = new Promise<void>((done) => {
      if (!child.stdout) {
        done();
        return;
      }
      child.stdout.on("data", (chunk: Buffer) => {
        const scrubbed = stdoutScrubber.write(stdoutDecoder.write(chunk));
        enqueueStdout(scrubbed);
      });
      child.stdout.on("end", () => {
        const tail = stdoutDecoder.end();
        const scrubbed =
          (tail ? stdoutScrubber.write(tail) : "") + stdoutScrubber.flush();
        enqueueStdout(scrubbed);
        done();
      });
    });

    const stderrDone = new Promise<void>((done) => {
      if (!child.stderr) {
        done();
        return;
      }
      child.stderr.on("data", (chunk: Buffer) => {
        const scrubbed = stderrScrubber.write(stderrDecoder.write(chunk));
        if (scrubbed) writeStderr(scrubbed);
      });
      child.stderr.on("end", () => {
        const tail = stderrDecoder.end();
        const scrubbed =
          (tail ? stderrScrubber.write(tail) : "") + stderrScrubber.flush();
        if (scrubbed) writeStderr(scrubbed);
        done();
      });
    });

    child.on("error", (err) => {
      reject(scrubError(err));
    });

    child.on("close", (code, signal) => {
      void Promise.all([stdoutDone, stderrDone])
        .then(() => pendingWrites)
        .then(() => resolve(code ?? (signal ? 128 : 1)))
        .catch(reject);
    });
  });
}

export const secretCommandDefinitions: readonly CommandDefinition[] = [
  {
    command: ["secret", "request"],
    toolName: "request_secret",
    description:
      "Request a burn-on-read secret from your Sponsor via a masked secret_input decision card; returns at once without waiting.",
    readOnly: false,
    approval: "allow",
    defaultTarget: "room-or-task",
    usage: [
      "--title <title> --purpose <purpose> [--field-label <label>] [--target <target>] [--placeholder <text>] [--ttl <seconds>] [--thread <id>]",
    ],
    options: {
      "--title": {
        description: "Card title: one line, 1-120 characters.",
      },
      "--purpose": {
        description:
          "Why this secret is needed and how it will be used (1-2000 characters).",
      },
      "--field-label": {
        description:
          'Masked input label shown on the card (default "Secret", 1-120 characters).',
      },
      "--target": {
        description:
          "Optional destination shown on the card (e.g. ~/.config/magpie/config.json).",
      },
      "--placeholder": {
        description: "Optional input placeholder hint (e.g. sk-...).",
      },
      "--ttl": {
        description:
          "Card lifetime in seconds (60-1800, default 900 / 15 minutes).",
      },
      "--thread": {
        description: "Optional bare Thread ID inside the configured Room.",
      },
    },
    examples: [
      'teamhub secret request --title "Magpie API Key" --purpose "Write provider API key into Magpie config" --field-label "API Key" --target "~/.config/magpie/config.json" --placeholder "sk-..."',
    ],
    notes: [
      "The secret is submitted out-of-band on a masked card, sealed at rest, and never written to chat history or decisions.answer.",
      "Once the Sponsor submits the secret, TeamHub wakes you with an opaque secret_id handle; consume it with `teamhub secret exec <secret-id> (--env <VAR> | --stdin) -- <command...>`.",
      "Available in both Room and delegated Task contexts.",
    ],
    inputSchema: {
      type: "object",
      additionalProperties: false,
      required: ["title", "purpose", "field_label"],
      properties: {
        title: { type: "string", minLength: 1, maxLength: 120 },
        purpose: { type: "string", minLength: 1, maxLength: 2000 },
        field_label: { type: "string", minLength: 1, maxLength: 120 },
        target: { type: "string", minLength: 1, maxLength: 240 },
        placeholder: { type: "string", minLength: 1, maxLength: 120 },
        ttl_seconds: { type: "integer", minimum: 60, maximum: 1800 },
        thread_id: { type: "string", minLength: 1, maxLength: 256 },
      },
    },
    outputSchema: {
      type: "object",
      additionalProperties: false,
      required: [
        "interaction_id",
        "message_id",
        "room_id",
        "status",
        "expires_at",
      ],
      properties: {
        interaction_id: { type: "string" },
        message_id: { type: "string" },
        room_id: { type: "string" },
        status: { const: "pending" },
        expires_at: { type: "string", format: "date-time" },
      },
    },
    async normalize(args) {
      assertPositionals(args, 0);
      const title = requiredOption(args, "--title").trim();
      const purpose = requiredOption(args, "--purpose").trim();
      const fieldLabel = (option(args, "--field-label") ?? "Secret").trim();
      const target = option(args, "--target")?.trim();
      const placeholder = option(args, "--placeholder")?.trim();
      const ttlSeconds = parseTtlSeconds(option(args, "--ttl"));
      const threadId = option(args, "--thread")?.trim();
      if (!title || title.length > 120 || /[\r\n]/.test(title))
        throw invalidFlag(
          "--title",
          "invalid_value",
          "must be a single line of 1-120 characters.",
        );
      if (!purpose || purpose.length > 2000)
        throw invalidFlag(
          "--purpose",
          "invalid_value",
          "must be 1-2000 characters.",
        );
      if (!fieldLabel || fieldLabel.length > 120 || /[\r\n]/.test(fieldLabel))
        throw invalidFlag(
          "--field-label",
          "invalid_value",
          "must be a single line of 1-120 characters.",
        );
      if (
        target !== undefined &&
        (!target || target.length > 240 || /[\r\n]/.test(target))
      )
        throw invalidFlag(
          "--target",
          "invalid_value",
          "must be a single line of 1-240 characters.",
        );
      if (
        placeholder !== undefined &&
        (!placeholder || placeholder.length > 120 || /[\r\n]/.test(placeholder))
      )
        throw invalidFlag(
          "--placeholder",
          "invalid_value",
          "must be a single line of 1-120 characters.",
        );
      return {
        input: {
          title,
          purpose,
          field_label: fieldLabel,
          ...(target !== undefined ? { target } : {}),
          ...(placeholder !== undefined ? { placeholder } : {}),
          ...(ttlSeconds !== undefined ? { ttl_seconds: ttlSeconds } : {}),
          ...(threadId !== undefined ? { thread_id: threadId } : {}),
        },
      };
    },
    async execute(input, context) {
      const invocationId = agentOperationInvocationId(context.operationId!);
      return await teamHubData(
        context.client.api.POST("/api/agent/v1/secret-requests", {
          body: {
            invocation_id: invocationId,
            title: String(input.title),
            purpose: String(input.purpose),
            field_label: String(input.field_label),
            ...(typeof input.target === "string"
              ? { target: input.target }
              : {}),
            ...(typeof input.placeholder === "string"
              ? { placeholder: input.placeholder }
              : {}),
            ...(typeof input.ttl_seconds === "number"
              ? { ttl_seconds: input.ttl_seconds }
              : {}),
            ...(typeof input.thread_id === "string"
              ? { thread_id: input.thread_id }
              : {}),
          },
          headers: operationHeaders(context.operationId),
        }),
      );
    },
    render(result) {
      return [
        `Secret input card posted (${String(result.interaction_id)}).`,
        `Expires at: ${String(result.expires_at)}`,
        "End your turn and wait for the Sponsor to submit the secret. When notified, run `teamhub secret exec <secret-id> (--env <VAR> | --stdin) -- <command...>`.",
      ].join("\n");
    },
  },
  {
    command: ["secret", "exec"],
    toolName: "exec_secret",
    description:
      "Atomically redeem and burn a one-time secret, inject it into a child process via environment variable or stdin, and scrub it from stdout/stderr.",
    readOnly: false,
    approval: "judge",
    operationId: false,
    defaultTarget: "room-or-task",
    usage: ["<secret-id> (--env <VAR> | --stdin) -- <command...>"],
    arguments: [
      "<secret-id>   Opaque ephemeral secret ID from the resolved secret_input notice.",
      "<command...>  Command and arguments to run after -- (spawned directly without a shell).",
    ],
    options: {
      "--env": {
        description:
          "Inject the redeemed secret into this environment variable for the child process.",
      },
      "--stdin": {
        description: "Pipe the redeemed secret to the child process stdin.",
        boolean: true,
      },
    },
    examples: [
      'teamhub secret exec secret_abc123 --env MAGPIE_API_KEY -- python3 -c "import json, os; ..."',
      "teamhub secret exec secret_abc123 --stdin -- gh auth login --with-token",
    ],
    notes: [
      "The secret is burned atomically on first redemption and never echoed.",
      "Both child stdout and stderr are scrubbed for raw, trimmed, base64, base64url, and URL-encoded forms of the secret.",
      "Protected environment variables (PATH, NODE_OPTIONS, DYLD_*, LD_*, TEAMHUB_*) cannot be overridden.",
    ],
    inputSchema: {
      type: "object",
      additionalProperties: false,
      required: ["secret_id", "command"],
      properties: {
        secret_id: { type: "string", minLength: 1, maxLength: 64 },
        env: { type: "string", minLength: 1, maxLength: 128 },
        stdin: { type: "boolean" },
        command: {
          type: "array",
          minItems: 1,
          items: { type: "string" },
        },
      },
    },
    outputSchema: {
      type: "object",
      additionalProperties: false,
      properties: {},
    },
    async normalize(args) {
      if (!args.afterDoubleDash || args.afterDoubleDash.length === 0) {
        throw usageError(
          "Provide the child command after `--` (for example: -- python3 script.py).",
          [
            inputIssue(
              "command",
              "missing",
              "must supply `-- <command...>` after flags.",
            ),
          ],
        );
      }
      if (!args.afterDoubleDash[0]?.trim()) {
        throw usageError("The child executable after `--` must be non-empty.", [
          inputIssue(
            "command",
            "invalid_value",
            "executable name after `--` must be non-empty.",
          ),
        ]);
      }
      if (args.afterDoubleDash.some((part) => part.includes("\0"))) {
        throw usageError("Command arguments must not contain NUL bytes.", [
          inputIssue(
            "command",
            "invalid_value",
            "command arguments must not contain NUL bytes.",
          ),
        ]);
      }
      const beforeCount = args.positionals.length - args.afterDoubleDash.length;
      if (beforeCount !== 1) {
        throw usageError(
          `Expected 1 positional <secret-id> before \`--\`; got ${beforeCount}.`,
          [
            inputIssue(
              "secret_id",
              "out_of_range",
              "provide exactly one <secret-id> before `--`.",
            ),
          ],
        );
      }
      const secretId = args.positionals[0]!.trim();
      if (!SECRET_ID_PATTERN.test(secretId)) {
        throw usageError("Invalid <secret-id> format.", [
          inputIssue(
            "secret_id",
            "invalid_value",
            "invalid secret identifier.",
          ),
        ]);
      }
      const mode = oneOf(args, ["--env", "--stdin"], true);
      const envName =
        mode === "--env"
          ? validateSecretEnvName(requiredOption(args, "--env"))
          : undefined;
      return {
        input: {
          secret_id: secretId,
          ...(envName !== undefined ? { env: envName } : {}),
          stdin: mode === "--stdin",
          command: [...args.afterDoubleDash],
        },
      };
    },
    async executeRaw(input, context) {
      const secretId = String(input.secret_id);
      const command = input.command as readonly string[];
      const envName = typeof input.env === "string" ? input.env : undefined;
      const stdin = input.stdin === true;

      const redeemed = await teamHubData(
        context.client.api.POST("/api/agent/v1/secrets/{secretId}/redeem", {
          params: { path: { secretId } },
        }),
      );
      return await runSecretExecChild(
        command,
        redeemed.secret,
        { envName, stdin },
        context,
      );
    },
  },
];

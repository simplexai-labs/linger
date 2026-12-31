import { agentOperationInvocationId } from "./business-routes.js";
import type { CommandDefinition } from "./command-definition.js";
import { option, requiredOption } from "./command-input.js";
import { operationHeaders, teamHubData } from "./http-client.js";
import { inputIssue, invalidFlag, usageError } from "./input-issues.js";

function parseBoundedIntFlag(
  flag: string,
  raw: string | undefined,
  min: number,
  max: number,
): number | undefined {
  if (raw === undefined) return undefined;
  if (!/^\d+$/.test(raw)) {
    throw invalidFlag(
      flag,
      "invalid_value",
      `must be an integer between ${min} and ${max} seconds.`,
    );
  }
  const value = Number.parseInt(raw, 10);
  if (value < min || value > max) {
    throw invalidFlag(
      flag,
      "out_of_range",
      `must be between ${min} and ${max} seconds.`,
    );
  }
  return value;
}

export const privilegedCommandDefinitions: readonly CommandDefinition[] = [
  {
    command: ["privileged", "request"],
    toolName: "request_privileged_exec",
    description:
      "Post a zero-disk, command-bound privileged_exec decision card asking your Sponsor to confirm (and optionally enter their OS administrator password for) one single command on the paired local computer.",
    readOnly: false,
    approval: "allow",
    defaultTarget: "room-or-task",
    usage: [
      "--title <title> --purpose <purpose> [--cwd <dir>] [--ttl <seconds>] [--timeout <seconds>] [--no-password] [--thread <id>] -- <argv...>",
    ],
    arguments: [
      "<argv...>  Exact single command and arguments after -- (executed directly with shell:false; interpreters such as sh/bash/python are rejected in V1).",
    ],
    options: {
      "--title": {
        description:
          "Single-line action title shown on the card (1-120 chars).",
      },
      "--purpose": {
        description:
          "Plain explanation of why elevation is needed and what changes (1-1000 chars).",
      },
      "--cwd": {
        description:
          "Absolute working directory on the paired computer (defaults to current working directory).",
      },
      "--ttl": {
        description:
          "Authorization card lifetime in seconds (60-300, default 180).",
      },
      "--timeout": {
        description:
          "Command execution timeout in seconds (5-300, default 60).",
      },
      "--no-password": {
        description:
          "Request high-sensitivity confirmation without an OS administrator password.",
        boolean: true,
      },
      "--thread": {
        description: "Optional bare Thread ID inside the configured Room.",
      },
    },
    examples: [
      'teamhub privileged request --title "Configure Wi-Fi DNS" --purpose "Set Wi-Fi DNS servers to Cloudflare and Google DNS" -- networksetup -setdnsservers Wi-Fi 1.1.1.1 8.8.8.8',
    ],
    notes: [
      "The OS administrator password never enters chat history, Postgres, or model context; it flows directly into the paired local computer daemon in memory and is zeroed immediately.",
      "V1 accepts strictly one non-interpreter argv[] command (shell:false). End your turn after posting the card; TeamHub wakes you with the exit code and redacted output once resolved.",
      "Available in both Room and delegated Task contexts on paired macOS and Linux computers.",
    ],
    inputSchema: {
      type: "object",
      additionalProperties: false,
      required: ["title", "purpose", "argv", "cwd"],
      properties: {
        title: { type: "string", minLength: 1, maxLength: 120 },
        purpose: { type: "string", minLength: 1, maxLength: 1000 },
        argv: {
          type: "array",
          minItems: 1,
          maxItems: 64,
          items: { type: "string", minLength: 1, maxLength: 2048 },
        },
        cwd: { type: "string", minLength: 1, maxLength: 1024 },
        requires_password: { type: "boolean" },
        ttl_seconds: { type: "integer", minimum: 60, maximum: 300 },
        exec_timeout_seconds: { type: "integer", minimum: 5, maximum: 300 },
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
        "command_digest",
        "expires_at",
      ],
      properties: {
        interaction_id: { type: "string" },
        message_id: { type: "string" },
        room_id: { type: "string" },
        status: { const: "pending" },
        command_digest: { type: "string" },
        expires_at: { type: "string", format: "date-time" },
      },
    },
    async normalize(args, reader) {
      if (!args.afterDoubleDash || args.afterDoubleDash.length === 0) {
        throw usageError(
          "Provide the exact command after `--` (for example: -- networksetup -setdnsservers Wi-Fi 1.1.1.1).",
          [
            inputIssue(
              "argv",
              "missing",
              "must supply `-- <argv...>` after flags.",
            ),
          ],
        );
      }
      const beforeCount = args.positionals.length - args.afterDoubleDash.length;
      if (beforeCount !== 0) {
        throw usageError(
          `Expected no positional arguments before \`--\`; got ${beforeCount}.`,
          [
            inputIssue(
              "arguments",
              "out_of_range",
              "put the command and its arguments after `--`.",
            ),
          ],
        );
      }
      const argv = [...args.afterDoubleDash];
      if (argv.length > 64) {
        throw usageError("Command argv must have at most 64 arguments.", [
          inputIssue("argv", "out_of_range", "at most 64 arguments allowed."),
        ]);
      }
      if (!argv[0]?.trim() || /[\s\0]/.test(argv[0])) {
        throw usageError(
          "The executable after `--` must be a single non-empty token.",
          [
            inputIssue(
              "argv",
              "invalid_value",
              "executable must be a single non-empty token.",
            ),
          ],
        );
      }
      for (const arg of argv) {
        if (!arg || arg.length > 2048 || arg.includes("\0")) {
          throw usageError(
            "Each argument after `--` must be non-empty, <= 2048 bytes, and contain no NUL bytes.",
            [
              inputIssue(
                "argv",
                "invalid_value",
                "invalid command argument after `--`.",
              ),
            ],
          );
        }
      }

      const title = requiredOption(args, "--title").trim();
      const purpose = requiredOption(args, "--purpose").trim();
      const cwd = (option(args, "--cwd") ?? reader.cwd).trim();
      const ttlSeconds = parseBoundedIntFlag(
        "--ttl",
        option(args, "--ttl"),
        60,
        300,
      );
      const execTimeoutSeconds = parseBoundedIntFlag(
        "--timeout",
        option(args, "--timeout"),
        5,
        300,
      );
      const requiresPassword = option(args, "--no-password") === undefined;
      const threadId = option(args, "--thread")?.trim();

      if (!title || title.length > 120 || /[\r\n]/.test(title)) {
        throw invalidFlag(
          "--title",
          "invalid_value",
          "must be a single line of 1-120 characters.",
        );
      }
      if (!purpose || purpose.length > 1000) {
        throw invalidFlag(
          "--purpose",
          "invalid_value",
          "must be 1-1000 characters.",
        );
      }
      if (
        !cwd ||
        cwd.length > 1024 ||
        !cwd.startsWith("/") ||
        /[\r\n\0]/.test(cwd)
      ) {
        throw invalidFlag(
          "--cwd",
          "invalid_value",
          "must be an absolute POSIX directory path (1-1024 characters).",
        );
      }

      return {
        input: {
          title,
          purpose,
          argv,
          cwd,
          requires_password: requiresPassword,
          ...(ttlSeconds !== undefined ? { ttl_seconds: ttlSeconds } : {}),
          ...(execTimeoutSeconds !== undefined
            ? { exec_timeout_seconds: execTimeoutSeconds }
            : {}),
          ...(threadId !== undefined ? { thread_id: threadId } : {}),
        },
      };
    },
    async execute(input, context) {
      const invocationId = agentOperationInvocationId(context.operationId!);
      return await teamHubData(
        context.client.api.POST("/api/agent/v1/privileged-exec-requests", {
          body: {
            invocation_id: invocationId,
            title: String(input.title),
            purpose: String(input.purpose),
            argv: input.argv as string[],
            cwd: String(input.cwd),
            ...(typeof input.requires_password === "boolean"
              ? { requires_password: input.requires_password }
              : {}),
            ...(typeof input.ttl_seconds === "number"
              ? { ttl_seconds: input.ttl_seconds }
              : {}),
            ...(typeof input.exec_timeout_seconds === "number"
              ? { exec_timeout_seconds: input.exec_timeout_seconds }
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
      const digest =
        typeof result.command_digest === "string" ? result.command_digest : "";
      const interactionId =
        typeof result.interaction_id === "string" ? result.interaction_id : "";
      const expiresAt =
        typeof result.expires_at === "string" ? result.expires_at : "";
      return [
        `Privileged execution card posted (${interactionId}).`,
        ...(digest ? [`Digest: sha256:${digest.slice(0, 8)}`] : []),
        `Expires at: ${expiresAt}`,
        "End your turn and wait for the Sponsor to authorize or decline. Do not ask for an administrator password in chat.",
      ].join("\n");
    },
  },
];

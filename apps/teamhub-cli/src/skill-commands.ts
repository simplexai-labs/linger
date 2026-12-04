import type { CommandDefinition } from "./command-definition.js";
import { assertPositionals, option } from "./command-input.js";
import { displayText } from "./display-text.js";
import { CliError } from "./errors.js";
import { operationHeaders, teamHubData } from "./http-client.js";
import { echo, flagOutOfRange, invalidFlag } from "./input-issues.js";

const bindingRefPattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/u;

const singleLineText = (value: unknown): string =>
  displayText(value ?? "")
    .replace(/\s+/gu, " ")
    .trim();

function asRecord(value: unknown): Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
}

function parseExpectedBindingVersion(
  value: string | undefined,
): number | undefined {
  if (value === undefined) return undefined;
  if (
    !/^[1-9]\d*$/u.test(value) ||
    !Number.isSafeInteger(Number(value)) ||
    Number(value) < 1
  )
    throw flagOutOfRange(
      "--expected-binding-version",
      1,
      Number.MAX_SAFE_INTEGER,
      value,
    );
  return Number(value);
}

const ownSkillBindingSchema = {
  type: "object",
  properties: {
    binding_id: { type: "string" },
    skill_id: { type: "string" },
    name: { type: "string" },
    manifest_version: { type: "string" },
    source: { enum: ["default", "explicit"] },
    is_default: { type: "boolean" },
    enabled: { type: "boolean" },
    access_scope: { enum: ["platform", "tenant", "owner"] },
    updated_at: { type: "string", format: "date-time" },
  },
  required: [
    "skill_id",
    "name",
    "manifest_version",
    "source",
    "is_default",
    "enabled",
    "access_scope",
  ],
};

function renderSkillList(result: Record<string, unknown>): string {
  const items = Array.isArray(result.items) ? result.items.map(asRecord) : [];
  const effectiveCount =
    typeof result.effective_count === "number"
      ? result.effective_count
      : items.length;
  const limit = typeof result.limit === "number" ? result.limit : 100;
  const header = `Agent ${singleLineText(result.agent_actor_id)} Skills (${effectiveCount}/${limit} effective, binding version ${singleLineText(result.binding_version)})`;
  if (!items.length) return `${header}\n\nNo Skills bound.`;
  const columns: readonly [
    string,
    (item: Record<string, unknown>) => string,
  ][] = [
    ["NAME", (item) => singleLineText(item.name)],
    [
      "BINDING ID",
      (item) =>
        typeof item.binding_id === "string" && item.binding_id
          ? singleLineText(item.binding_id)
          : "—",
    ],
    ["SKILL ID", (item) => singleLineText(item.skill_id)],
    ["VERSION", (item) => singleLineText(item.manifest_version)],
    [
      "STATUS",
      (item) =>
        item.is_default === true
          ? "default"
          : item.enabled === false
            ? "disabled"
            : "installed",
    ],
    ["SOURCE", (item) => singleLineText(item.access_scope)],
  ];
  const table = [
    columns.map(([label]) => label).join("  "),
    ...items.map((item) => columns.map(([, read]) => read(item)).join("  ")),
  ].join("\n");
  const lines = [header, "", table];
  if (effectiveCount >= limit) {
    lines.push(
      "",
      `Skill capacity reached (${effectiveCount}/${limit}). Remove unused explicit bindings with: teamhub skill unbind <binding-id|name>`,
    );
  }
  return lines.join("\n");
}

const skillList: CommandDefinition = {
  command: ["skill", "list"],
  toolName: "list_skill_bindings",
  operationId: false,
  description:
    "List this Agent's current Skill bindings (managed platform defaults and installed explicit bindings).",
  readOnly: true,
  usage: ["teamhub skill list"],
  options: {},
  notes: [
    "Shows both managed platform default Skills (is_default: true, cannot be unbound) and installed explicit bindings (is_default: false, removable with teamhub skill unbind).",
    "Publish a new or updated local Skill folder with teamhub profile skill publish <folder>.",
  ],
  inputSchema: { type: "object", properties: {}, additionalProperties: false },
  outputSchema: {
    type: "object",
    properties: {
      agent_actor_id: { type: "string" },
      binding_version: { type: "integer", minimum: 1 },
      effective_count: { type: "integer", minimum: 0 },
      limit: { type: "integer", minimum: 1 },
      items: { type: "array", items: ownSkillBindingSchema },
    },
    required: [
      "agent_actor_id",
      "binding_version",
      "effective_count",
      "limit",
      "items",
    ],
  },
  normalize: async (args) => {
    assertPositionals(args, 0);
    return { input: {} };
  },
  execute: async (_input, context) => ({
    ...(await teamHubData(
      context.client.api.GET("/api/agent/v1/skills/bindings"),
    )),
  }),
  render: (result) => renderSkillList(result),
};

const skillUnbind: CommandDefinition = {
  command: ["skill", "unbind"],
  toolName: "unbind_skill_binding",
  operationId: true,
  description:
    "Unbind one explicit Skill binding belonging to this Agent by binding_id, skill_id, or Skill name.",
  readOnly: false,
  usage: [
    "teamhub skill unbind <binding-id|name> [--expected-binding-version <version>]",
  ],
  arguments: ["<binding-id|name>"],
  options: {
    "--expected-binding-version": {
      description:
        "Optional binding_version from teamhub skill list to guard against concurrent edits.",
    },
  },
  notes: [
    "Removes only explicit Skill bindings belonging to this Agent. Managed platform default Skills cannot be unbound.",
    "The change takes effect on the next Run; the underlying immutable Skill package is preserved for your Sponsor.",
  ],
  inputSchema: {
    type: "object",
    properties: {
      binding_ref: {
        type: "string",
        minLength: 1,
        maxLength: 128,
      },
      expected_binding_version: { type: "integer", minimum: 1 },
    },
    required: ["binding_ref"],
    additionalProperties: false,
  },
  outputSchema: {
    type: "object",
    properties: {
      unbound: { type: "boolean" },
      binding_id: { type: "string" },
      skill_id: { type: "string" },
      name: { type: "string" },
      manifest_version: { type: "string" },
      binding_version: { type: "integer", minimum: 1 },
      replayed: { type: "boolean" },
    },
    required: [
      "unbound",
      "binding_id",
      "skill_id",
      "name",
      "manifest_version",
      "binding_version",
      "replayed",
    ],
  },
  normalize: async (args) => {
    assertPositionals(args, 1);
    const bindingRef = args.positionals[0]!;
    if (!bindingRefPattern.test(bindingRef))
      throw invalidFlag(
        "<binding-id|name>",
        "invalid_format",
        `expected a binding_id, skill_id, or Skill name from teamhub skill list; got ${echo(bindingRef)}.`,
      );
    const expectedBindingVersion = parseExpectedBindingVersion(
      option(args, "--expected-binding-version"),
    );
    return {
      input: {
        binding_ref: bindingRef,
        ...(expectedBindingVersion === undefined
          ? {}
          : { expected_binding_version: expectedBindingVersion }),
      },
    };
  },
  execute: async (input, context) => {
    const bindingRef = input.binding_ref as string;
    const expected = input.expected_binding_version as number | undefined;
    const result = await teamHubData(
      context.client.api.DELETE("/api/agent/v1/skills/bindings/{bindingRef}", {
        params: {
          path: { bindingRef },
          ...(expected === undefined
            ? {}
            : { query: { expected_binding_version: expected } }),
        },
        headers: operationHeaders(context.operationId),
      }),
    );
    if (result.unbound !== true || typeof result.binding_id !== "string")
      throw new CliError(
        "invalid_response",
        "TeamHub did not return a valid Skill unbind receipt.",
      );
    return { ...result };
  },
  render: (result) => {
    const verb =
      result.replayed === true ? "Already unbound Skill" : "Unbound Skill";
    return [
      `${verb} ${singleLineText(result.name)} (${singleLineText(result.binding_id)}, skill ${singleLineText(result.skill_id)}@${singleLineText(result.manifest_version)}, binding version ${singleLineText(result.binding_version)}).`,
      "The updated Skill set takes effect on the next Run.",
    ].join("\n");
  },
};

export const skillCommandDefinitions: readonly CommandDefinition[] = [
  skillList,
  skillUnbind,
];

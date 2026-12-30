import { z } from "zod";
import { teamHubIdSchema } from "../message-segments.js";

const agentNameSchema = z
  .string()
  .min(1)
  .max(120)
  .refine((value) => value.trim() !== "", "Name must not be blank.");
const agentDescriptionSchema = z.string().max(1_000);
const agentPromptSchema = z
  .string()
  .min(1)
  .max(50_000)
  .refine((value) => value.trim() !== "", "Prompt must not be blank.");

export const getAgentInputSchema = z
  .object({
    actor_id: teamHubIdSchema.describe(
      "Exact Agent Actor ID from teamhub agent list.",
    ),
  })
  .strict()
  .describe("One General Agent of the current Human sponsor to read.");

export const agentProfileSchema = z
  .object({
    actor_id: teamHubIdSchema.describe("Exact Agent Actor ID."),
    name: agentNameSchema.describe("Current Agent display name."),
    description: agentDescriptionSchema.describe(
      "Current Human-facing description of the Agent.",
    ),
    prompt: agentPromptSchema.describe(
      "Complete working instructions of the Agent.",
    ),
  })
  .strict()
  .describe("The current profile of one General Agent.");

export const createAgentInputSchema = z
  .object({
    name: agentNameSchema.describe("Stable role-oriented display name."),
    prompt: agentPromptSchema.describe(
      "Complete standalone working instructions for the new Agent.",
    ),
    description: agentDescriptionSchema
      .optional()
      .describe("Optional Human-facing description of the Agent."),
  })
  .strict()
  .describe(
    "A new General Agent for the current Human sponsor; TeamHub derives its sponsor, Runtime and Room.",
  );

export const updateAgentInputSchema = z
  .object({
    actor_id: teamHubIdSchema
      .optional()
      .describe("Agent Actor ID to change; omit it to change yourself."),
    name: agentNameSchema.optional().describe("New display name."),
    description: agentDescriptionSchema
      .optional()
      .describe("New Human-facing description."),
    prompt: agentPromptSchema
      .optional()
      .describe("New complete working instructions."),
  })
  .strict()
  .refine(
    (value) =>
      value.name !== undefined ||
      value.description !== undefined ||
      value.prompt !== undefined,
    "Provide a name, description or prompt.",
  )
  .describe(
    "Changes to one General Agent of the current Human sponsor; omitted fields are kept.",
  );

export const agentChangeOutputSchema = z
  .object({
    status: z
      .enum(["applied", "confirmation_pending"])
      .describe(
        "applied: TeamHub made the change now. confirmation_pending: it waits for the sponsor's card.",
      ),
    actor_id: teamHubIdSchema
      .optional()
      .describe("The created or changed Agent, when applied."),
    room_id: teamHubIdSchema
      .optional()
      .describe(
        "When applied, the Room a created Agent joined; when pending, the Room holding the card.",
      ),
    message_id: teamHubIdSchema
      .optional()
      .describe("The confirmation card message, when pending."),
    interaction_id: teamHubIdSchema
      .optional()
      .describe("The confirmation interaction, when pending."),
  })
  .strict()
  .describe("Result of creating or changing a General Agent.");

export const getAgentSchema = {
  input: getAgentInputSchema,
  output: agentProfileSchema,
};
export const createAgentSchema = {
  input: createAgentInputSchema,
  output: agentChangeOutputSchema,
};
export const updateAgentSchema = {
  input: updateAgentInputSchema,
  output: agentChangeOutputSchema,
};

export const addRoomMemberSchema = {
  input: z
    .object({
      actor_id: teamHubIdSchema.describe(
        "Exact Agent Actor ID from teamhub agent list.",
      ),
    })
    .strict()
    .describe(
      "One existing Agent to add to the current Room; TeamHub admits it with the Human sponsor's authority.",
    ),
  output: z
    .object({
      room_id: teamHubIdSchema.describe("The Room the Agent is a member of."),
      actor_id: teamHubIdSchema.describe("The added Agent."),
      added: z.boolean().describe("False when the Agent already was a member."),
    })
    .strict()
    .describe("The Agent is a member of the Room."),
};

const runtimeType = z
  .enum(["codex", "claude", "pi", "antigravity", "acp"])
  .describe("Runtime on the Agent's current computer.");
const runtimeModel = z
  .string()
  .trim()
  .min(1)
  .max(120)
  .describe("Exact model ID advertised by the Runtime.");
const runtime = z
  .strictObject({
    runtime_type: runtimeType,
    runtime_model: runtimeModel,
    reasoning_effort: z
      .string()
      .max(20)
      .regex(/^[A-Za-z0-9][A-Za-z0-9_-]*$/u)
      .optional()
      .describe("Supported effort token. Omit for the model default."),
  })
  .describe("Runtime, model and reasoning effort.");
const agentId = teamHubIdSchema.describe("Exact Agent Actor ID.");
const batchId = teamHubIdSchema.describe(
  "Stable batch ID supplied by the caller.",
);
const revision = z
  .number()
  .int()
  .positive()
  .describe("Configuration revision from preview.");
const selection = z
  .strictObject({
    agent_id: agentId,
    expected_configuration_revision: revision,
  })
  .describe("One explicitly selected Agent.");
const batchResult = z
  .strictObject({
    batch_id: batchId.optional().describe("Present after execution."),
    target: runtime,
    items: z
      .array(
        z
          .strictObject({
            agent_id: agentId,
            expected_configuration_revision: revision
              .optional()
              .describe("Configuration revision checked for this Agent."),
            name: z.string().optional().describe("Agent display name."),
            status: z
              .enum([
                "ready",
                "unchanged",
                "unauthorized",
                "incompatible",
                "busy",
                "conflict",
                "not_found_or_inaccessible",
                "applied",
                "failed",
              ])
              .describe("Eligibility or execution outcome."),
            reason: z.string().describe("Machine-readable reason code."),
            retryable: z
              .boolean()
              .describe("Whether a failed-only retry includes this item."),
            before: runtime.optional().describe("Original configuration."),
            target: runtime.optional().describe("Requested configuration."),
            after: runtime.optional().describe("Resulting configuration."),
          })
          .describe("One Agent's outcome."),
      )
      .describe("Selected Agents."),
    unselected_followers: z
      .array(
        z
          .strictObject({
            agent_id: agentId,
            name: z.string().describe("Follower name."),
          })
          .describe("Unselected follower."),
      )
      .optional()
      .describe("Followers of Another Me that will not change."),
  })
  .describe("Per-Agent model switch results.");
export const previewModelSwitchSchema = {
  input: z
    .strictObject({
      agent_ids: z
        .array(agentId)
        .min(1)
        .max(501)
        .optional()
        .describe("Explicit Agent Actor IDs."),
      items: z
        .array(selection)
        .min(1)
        .max(501)
        .optional()
        .describe("Recheck reviewed revisions instead of supplying agent_ids."),
      runtime_type: runtimeType
        .optional()
        .describe("Filter by current Runtime."),
      runtime_model: runtimeModel
        .optional()
        .describe("Filter by current model."),
      target: runtime,
    })
    .refine(
      (v) =>
        !(v.agent_ids && v.items) &&
        !!(v.agent_ids || v.items || v.runtime_type || v.runtime_model),
      "Select Agent IDs or reviewed items, or filter by current Runtime or model.",
    )
    .describe("Preview only. Filters narrow an explicit selection."),
  output: batchResult,
};
export const applyModelSwitchSchema = {
  input: z
    .strictObject({
      batch_id: batchId,
      retry_batch_id: batchId
        .optional()
        .describe("Retry only retryable failures of this earlier batch."),
      target: runtime
        .optional()
        .describe("Requested Runtime and model. Omit on retry."),
      items: z
        .array(selection)
        .min(1)
        .max(501)
        .optional()
        .describe("Exact Agents and revisions. Omit on retry."),
    })
    .refine(
      (v) =>
        v.retry_batch_id
          ? !v.items && !v.target && v.retry_batch_id !== v.batch_id
          : !!v.items && !!v.target,
      "Provide target and previewed revisions, or retry_batch_id with a fresh batch_id.",
    )
    .describe("Request Sponsor approval for a model switch."),
  output: agentChangeOutputSchema,
};
export const getModelSwitchSchema = {
  input: z
    .strictObject({ batch_id: batchId })
    .describe("Read a completed batch."),
  output: batchResult,
};

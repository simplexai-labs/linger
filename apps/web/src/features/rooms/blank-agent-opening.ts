import type {
  TeamHubBlankAgentOpening,
  TeamHubCurrentIdentity,
  TeamHubDirectRoomOpenRequest,
} from "@/features/teamhub/teamhub-types";
import {
  SOURCE_LANGUAGE,
  type Language,
  type Translate,
} from "@/i18n/language";
import type { Message } from "@/i18n/messages";

import { createAgentMessages as m } from "./create-agent.messages";

const BLANK_AGENT_OFFERED_OPTIONS = 3;

const BLANK_AGENT_OPTION_MESSAGES: readonly Message<string>[] = [
  m.openingOptionReviewCode,
  m.openingOptionResearch,
  m.openingOptionDraftEmails,
  m.openingOptionTriageInbox,
  m.openingOptionPlanWeek,
  m.openingOptionAnalyzeData,
  m.openingOptionMeetingNotes,
  m.openingOptionTrackProject,
  m.openingOptionWriteScripts,
  m.openingOptionFollowNews,
  m.openingOptionBuildPrototype,
  m.openingOptionProofread,
];

/** Reports whether this TeamHub accepts a client-supplied Direct Room opening. */
export function supportsDirectRoomOpening(
  identity: TeamHubCurrentIdentity | undefined,
): boolean {
  return Boolean(
    identity?.server_capabilities?.includes("direct_room_opening"),
  );
}

/** First word of a display name, without an email domain; empty when blank. */
export function greetingName(displayName: string | undefined): string {
  const trimmed = (displayName ?? "").trim();
  const [beforeAt = ""] = trimmed.split("@", 1);
  const first = beforeAt.trim().split(/\s+/u)[0] ?? "";
  return first;
}

/** Builds a localized opening for a newly created uninitialized General Agent. */
export function buildBlankAgentOpening(
  t: Translate,
  humanDisplayName: string | undefined,
  random: () => number = Math.random,
): TeamHubBlankAgentOpening {
  const name = greetingName(humanDisplayName);
  const greeting = name
    ? t(m.openingGreetingNamed, { name })
    : t(m.openingGreeting);
  const pool = [...BLANK_AGENT_OPTION_MESSAGES];
  const options: string[] = [];
  const count = Math.min(BLANK_AGENT_OFFERED_OPTIONS, pool.length);
  for (let index = 0; index < count; index += 1) {
    const pick = Math.floor(random() * pool.length);
    const chosen = pool.splice(pick, 1)[0]!;
    options.push(t(chosen));
  }
  return {
    greeting,
    card_title: t(m.openingCardTitle),
    question_prompt: t(m.openingQuestionPrompt),
    options,
  };
}

/**
 * Builds the `POST /v0/tenants/{tenantId}/direct-rooms` body, attaching a
 * localized blank-Agent opening when the interface language is non-English and
 * the server advertises `direct_room_opening`.
 */
export function directRoomOpenBody({
  identity,
  language,
  peerActorId,
  t,
  tenantId,
}: {
  identity: TeamHubCurrentIdentity | undefined;
  language: Language;
  peerActorId: string;
  t: Translate;
  tenantId: string;
}): TeamHubDirectRoomOpenRequest {
  if (language === SOURCE_LANGUAGE || !supportsDirectRoomOpening(identity)) {
    return { peer_actor_id: peerActorId };
  }
  const humanDisplayName = identity?.actors.find(
    (actor) => actor.tenant_id === tenantId,
  )?.display_name;
  return {
    peer_actor_id: peerActorId,
    opening: buildBlankAgentOpening(t, humanDisplayName),
  };
}

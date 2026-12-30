import { teamHubData } from "@/features/teamhub/teamhub-api";
import {
  type TeamHubClient,
  TeamHubError,
} from "@/features/teamhub/teamhub-client";
import type { TeamHubMessage } from "@/features/teamhub/teamhub-types";
import { translate } from "@/i18n/language";

import { cardsMessages } from "./cards.messages";
import type { RoomCardDecision } from "./room-message-card-contract";

export function createRoomCardDecisionController({
  client,
  onResolved,
  roomId,
  tenantId,
}: {
  client: Pick<TeamHubClient, "api">;
  onResolved: (message: TeamHubMessage) => Promise<void> | void;
  roomId: string;
  tenantId: string;
}) {
  return {
    async decide(action: RoomCardDecision) {
      let message: TeamHubMessage;
      try {
        message = await teamHubData(
          client.api.POST("/v0/decisions/{decisionId}", {
            params: { path: { decisionId: action.requestId } },
            body: {
              decision: action.decision,
              expected_version: action.expectedVersion,
              ...(action.feedback ? { comment: action.feedback } : {}),
              ...(action.connectionId
                ? { connection_id: action.connectionId }
                : {}),
              ...(action.remember ? { remember: true } : {}),
              ...(action.approvalScope
                ? { approval_scope: action.approvalScope }
                : {}),
              ...(action.answers ? { answers: action.answers } : {}),
              ...(action.links?.length ? { links: action.links } : {}),
              ...(action.attachmentUploadIds?.length
                ? { attachment_upload_ids: action.attachmentUploadIds }
                : {}),
            },
          }),
        );
      } catch (error) {
        if (!(error instanceof TeamHubError) || error.status !== 409)
          throw error;
        message = await readDecisionMessage(client, tenantId, roomId, action);
        if (message.card!.version === action.expectedVersion) {
          throw error;
        }
        await onResolved(message);
        if (!isTargetDecisionState(message, action)) {
          throw error;
        }
        return message;
      }

      assertDecisionIdentity(message, tenantId, roomId, action);
      if (message.card!.version <= action.expectedVersion) {
        invalidDecisionResult();
      }
      if (!isTargetDecisionState(message, action)) {
        if (isSettledBrowserTakeoverCard(message)) {
          await onResolved(message);
        }
        invalidDecisionResult();
      }
      await onResolved(message);
      return message;
    },
  };
}

type DecisionIdentity = Pick<
  RoomCardDecision,
  "messageId" | "requestId" | "expectedVersion"
>;

/** A decision may have changed outside this client, including during a key save. */
export async function readDecisionMessage(
  client: Pick<TeamHubClient, "api">,
  tenantId: string,
  roomId: string,
  action: DecisionIdentity,
) {
  const message = await teamHubData(
    client.api.GET("/v0/rooms/{roomId}/messages/{messageId}", {
      params: { path: { roomId, messageId: action.messageId } },
    }),
  );
  assertDecisionIdentity(message, tenantId, roomId, action);
  if (message.card!.version < action.expectedVersion) invalidDecisionResult();
  return message;
}

function isSettledBrowserTakeoverCard(message: TeamHubMessage): boolean {
  const card = message.card;
  return (
    card?.kind === "browser_takeover" &&
    (card.status === "answered" || card.status === "expired")
  );
}

/** Whether the card shows this answer: an approval names its decision (a
 * connection authorization also its Connection), a denial its status, and a
 * `browser_takeover` settlement its matching `done` / `skipped` decision. */
function isTargetDecisionState(
  message: TeamHubMessage,
  action: RoomCardDecision,
) {
  const card = message.card;
  if (!card) return false;
  if (action.decision === "approve")
    return (
      card.answer?.decision === "approve" &&
      (card.answer.connection_id ?? undefined) === action.connectionId
    );
  if (action.decision === "deny") return card.status === "denied";
  if (
    card.kind === "browser_takeover" &&
    (action.decision === "done" || action.decision === "skipped")
  ) {
    return (
      card.status === "answered" && card.answer?.decision === action.decision
    );
  }
  return card.status === "answered";
}

function assertDecisionIdentity(
  message: TeamHubMessage,
  tenantId: string,
  roomId: string,
  action: DecisionIdentity,
) {
  if (
    message.id !== action.messageId ||
    message.tenant_id !== tenantId ||
    message.room_id !== roomId ||
    message.author.tenant_id !== tenantId ||
    message.card?.intent !== "decision_requested" ||
    message.card.decision_id !== action.requestId
  ) {
    invalidDecisionResult();
  }
}

function invalidDecisionResult(): never {
  throw new Error(translate(cardsMessages.decisionMismatch));
}

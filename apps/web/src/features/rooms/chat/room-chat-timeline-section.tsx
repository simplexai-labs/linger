import { useQuery } from "@tanstack/react-query";
import { type ComponentProps, useCallback } from "react";

import { localComputersQueryOptions } from "@/features/local-computer/local-computer-queries";
import { isRunWorking } from "@/features/teamhub/run-status";
import type {
  TeamHubMessage,
  TeamHubRunStatus,
} from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";

import { chatMessages } from "./chat.messages";
import { composerMessages } from "./composer.messages";

import { JumpToLatestButton } from "./jump-to-latest-button";
import { notifyRoomComposePresence } from "../use-room-presence";
import {
  resolveLocalModelMetricsTarget,
  type LocalModelMetricsMessageContext,
} from "./local-model-message-metrics";
import { MessageTimeline } from "./message-timeline";
import type { RoomChatData } from "./use-room-chat-data";
import type { RoomChatConversationState } from "./use-room-chat-conversation-state";
import type { RoomChatTimelineActions } from "./use-room-chat-timeline-actions";

interface RoomChatTimelineSectionProps {
  actions: RoomChatTimelineActions;
  data: RoomChatData;
  state: RoomChatConversationState;
}

/**
 * Whether interacting with a pending question card in this Room may send a
 * best-effort compose-intent presence hint.
 */
export function canNotifyRoomCardComposeIntent(input: {
  readonly participation?: string;
  readonly channel?: string | null;
  readonly direct: boolean;
  readonly directPeerDeleted: boolean;
  readonly directPeerOffline?: boolean;
  readonly directPeerBlockedPlugin?: boolean;
  readonly runStatuses: readonly TeamHubRunStatus[];
}): boolean {
  return (
    input.participation !== "left" &&
    !input.channel &&
    !(
      input.direct &&
      (input.directPeerDeleted ||
        input.directPeerOffline ||
        input.directPeerBlockedPlugin)
    ) &&
    !input.runStatuses.some(isRunWorking)
  );
}

/** The scrolling Room timeline, including a linked Message outside it. */
export function RoomChatTimelineSection({
  actions,
  data,
  state,
}: RoomChatTimelineSectionProps) {
  const t = useT();
  const {
    actorItems,
    client,
    linkedInTimeline,
    linkedMessage,
    linkedMessageId,
    members,
    messages,
    navigation,
    room,
    setForwardMessage,
    tenantId,
  } = data;
  const {
    agentDirectory,
    agentStreaming,
    conversation,
    currentActorId,
    delivery,
    dock,
    documentMetadata,
    documentTitles,
    interactions,
    loadingDocumentIds,
    linkedPresentedMessage,
    mentionOptions,
    onboarding,
    presentedMessages,
    settledLiveReplyMessageIds,
    timeline,
    voiceLiveDraft,
    voiceLiveReplies,
  } = state;
  const isChannelRoom = Boolean(room.channel);
  const agents = agentDirectory.data?.items;
  const needsComputerCatalogForDefaultPi = Boolean(
    currentActorId &&
    agents?.some(
      (agent) =>
        agent.created_by.id === currentActorId &&
        agent.runtime.placement?.type === "local" &&
        agent.runtime.placement.runtime_type === "pi" &&
        agent.runtime.model === "pi-default",
    ),
  );
  const computersQuery = useQuery({
    ...localComputersQueryOptions(client, tenantId),
    enabled: needsComputerCatalogForDefaultPi,
  });
  const directPeerId =
    room.kind === "direct" ? room.direct_peer?.id : undefined;
  const roomCreatedAt = room.created_at;
  const resolveMetricsTarget = useCallback(
    (message: TeamHubMessage, context?: LocalModelMetricsMessageContext) =>
      resolveLocalModelMetricsTarget({
        agents,
        computers: computersQuery.data?.items,
        currentActorId,
        directPeerId: context?.directPeerId ?? directPeerId,
        hasEarlierMessages: context?.hasEarlierMessages,
        isEarliestInRoom: context?.isEarliestInRoom,
        message,
        nextMessage: context?.nextMessage,
        roomCreatedAt: context?.roomCreatedAt ?? roomCreatedAt,
      }),
    [
      agents,
      computersQuery.data?.items,
      currentActorId,
      directPeerId,
      roomCreatedAt,
    ],
  );
  const peer = actions.directAgentRegistration;
  const placement = peer?.runtime.placement;
  const authorizationComputer =
    room.kind === "direct" &&
    !isChannelRoom &&
    room.participation !== "left" &&
    !actions.directPeerState.deleted &&
    currentActorId &&
    peer?.created_by.id === currentActorId &&
    room.direct_peer?.id === peer.actor.id &&
    placement?.type === "local"
      ? state.localComputers.data?.items.find(
          (computer) =>
            computer.computer_id === placement.computer_id &&
            computer.status === "online",
        )
      : undefined;
  const terminalNotice =
    room.participation === "left"
      ? t(chatMessages.leftRoom)
      : actions.directPeerState.deleted
        ? t(composerMessages.agentDeleted)
        : undefined;
  const canNotifyCardComposeIntent = canNotifyRoomCardComposeIntent({
    channel: room.channel,
    direct: room.kind === "direct",
    directPeerBlockedPlugin: Boolean(actions.directPeerState.blockedPlugin),
    directPeerDeleted: actions.directPeerState.deleted,
    directPeerOffline:
      actions.directPeerState.runtimeIssue?.connection_status === "offline",
    participation: room.participation,
    runStatuses: agentStreaming.runStatuses,
  });
  const onCardComposeIntent = useCallback(() => {
    if (!canNotifyCardComposeIntent || document.visibilityState === "hidden") {
      return;
    }
    notifyRoomComposePresence(client, room.id);
  }, [canNotifyCardComposeIntent, client, room.id]);
  return (
    <RoomTimelineViewport
      agentRuntimeUpdatedAtByActorId={dock.agentRuntimeUpdatedAtByActorId}
      agentWorking={conversation.streamingRunStatuses.some(isRunWorking)}
      awayFromLatest={timeline.awayFromLatest}
      onJumpToLatest={timeline.scrollToLatest}
      actorDisplayNames={actions.actorDisplayNames}
      bottomClearance={state.timelineBottomClearance}
      canLoadOlder={messages.hasNextPage}
      currentActorId={currentActorId}
      directPeerId={directPeerId}
      roomCreatedAt={roomCreatedAt}
      authorizationComputer={authorizationComputer}
      documentTitles={documentTitles}
      documentMetadata={documentMetadata}
      loadingDocumentIds={loadingDocumentIds}
      initialScrollReady={timeline.initialScrollReady}
      loadingOlder={messages.isFetchingNextPage}
      linkedSource={
        linkedMessageId && !linkedInTimeline
          ? linkedMessage.isError
            ? {
                kind: "error",
                retry: () => void linkedMessage.refetch(),
              }
            : linkedMessage.data
              ? {
                  kind: "ready",
                  message: linkedPresentedMessage!,
                }
              : { kind: "loading" }
          : undefined
      }
      messages={presentedMessages}
      messagesArriving={onboarding.messagesHeld}
      settledLiveReplyMessageIds={settledLiveReplyMessageIds}
      voiceLiveDraft={voiceLiveDraft ?? undefined}
      voiceLiveReplies={voiceLiveReplies}
      redeliverRoomRun={dock.redeliverRoomRun}
      runStatuses={conversation.streamingRunStatuses}
      runtimePresentationEventsByRunStatusId={
        agentStreaming.runtimePresentationEventsByRunStatusId
      }
      scopeKey={dock.scopeKey}
      terminalNotice={terminalNotice}
      waitingDecisionSince={dock.waitingDecisionSince}
      mentionableActorIds={
        isChannelRoom
          ? undefined
          : new Set(mentionOptions.map((actor) => actor.id))
      }
      memberActorIds={new Set(members.items.map((member) => member.actor.id))}
      onCancel={delivery.cancelMessage}
      onCardComposeIntent={
        canNotifyCardComposeIntent ? onCardComposeIntent : undefined
      }
      onCardDecision={actions.timelineActions.onCardDecision}
      onCloseLinkedSource={navigation.closeLinkedMessage}
      onToggleReaction={isChannelRoom ? undefined : conversation.toggleReaction}
      actorKinds={actions.actorKinds}
      onForwardMessage={setForwardMessage}
      onMentionAuthor={isChannelRoom ? undefined : interactions.mentionAuthor}
      onOpenMessageFile={navigation.openMessageFile}
      onOpenArtifact={navigation.previewArtifact}
      onOpenProfile={actions.openActorProfile}
      onOpenAgentActivity={(actorId, runStatusId, runId) => {
        const actor = actorItems.find((candidate) => candidate.id === actorId);
        if (actor) {
          if (runStatusId)
            navigation.openLiveActivity(actor, runStatusId, runId);
          else navigation.openAgentActivity(actor);
        }
      }}
      onOpenDirectChat={actions.openDirectChat}
      onOpenUrl={actions.timelineActions.onOpenUrl}
      onOpenThread={isChannelRoom ? undefined : navigation.openThread}
      onReply={isChannelRoom ? undefined : interactions.replyToMessage}
      onRetry={delivery.retryMessage}
      pendingMessages={conversation.pendingMessages}
      presentations={actions.resolvedPresentations}
      resolveLocalModelMetricsTarget={resolveMetricsTarget}
      selectedContextMessageIds={
        new Set(
          interactions.selectedContextMessages.map((message) => message.id),
        )
      }
      tenantId={tenantId}
      workspaceAgentIds={actions.workspaceAgentIds}
      focusedMessageId={linkedInTimeline ? linkedMessageId : undefined}
      focusedMessageHighlight={
        linkedInTimeline ? navigation.linkedMessageHighlight : undefined
      }
      viewportOnScroll={(event) => {
        timeline.recordTimelineScroll(event.currentTarget);
        actions.loadOlderNearTop(event.currentTarget);
      }}
      viewportRef={timeline.timelineRef}
    />
  );
}

type RoomTimelineViewportProps = ComponentProps<typeof MessageTimeline> & {
  agentWorking: boolean;
  awayFromLatest: boolean;
  initialScrollReady: boolean;
  onJumpToLatest: () => void;
  viewportOnScroll: NonNullable<ComponentProps<"div">["onScroll"]>;
  viewportRef: ComponentProps<"div">["ref"];
};

function RoomTimelineViewport({
  agentWorking,
  awayFromLatest,
  initialScrollReady,
  onJumpToLatest,
  viewportOnScroll,
  viewportRef,
  ...timelineProps
}: RoomTimelineViewportProps) {
  const t = useT();
  return (
    <div className="relative flex min-h-0 flex-1 flex-col">
      <div
        aria-label={t(chatMessages.roomTimeline)}
        data-voice-scroll="main"
        className={`room-timeline workspace-scrollbar flex flex-1 flex-col overflow-y-scroll [overflow-anchor:none] ${
          initialScrollReady ? "" : "invisible"
        }`}
        data-initial-scroll-ready={initialScrollReady}
        onScroll={viewportOnScroll}
        ref={viewportRef}
      >
        <MessageTimeline {...timelineProps} />
      </div>
      {awayFromLatest ? (
        <JumpToLatestButton
          agentWorking={agentWorking}
          onClick={onJumpToLatest}
        />
      ) : null}
    </div>
  );
}

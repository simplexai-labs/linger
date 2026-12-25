import { sleep } from "@linger/service-kit";
import {
  channelChunks,
  channelText,
  formatPendingCard,
  formatUnsupportedCardNotice,
  isCardPlaceholderMessage,
  type DecisionCardLike,
  type PendingCardState,
} from "@linger/service-kit/channel-bridge";
import type { JsonLogger } from "@linger/service-kit/node";

import type {
  ChannelAdapter,
  ChannelRuntimeStatus,
  OutboundChannelMedia,
  SendOutcome,
} from "./adapter.js";
import {
  isMarkdownFile,
  readableDocumentFilename,
} from "./pending-card-codec.js";
import type {
  ChannelsTeamHubClient,
  InternalIMChannelOutboundEvent,
  InternalIMChannelStatusReport,
} from "./teamhub-client.js";

const SEND_RETRY_BACKOFF_MS = [250, 1000] as const;
const MAX_OUTBOUND_DOCUMENT_BYTES = 50 * 1024 * 1024;

export interface OutboundRunnerState {
  readonly bindingId: string;
  readonly adapter: ChannelAdapter;
  roomId: string | undefined;
  anotherMeActorId: string | undefined;
  humanActorId: string;
  outboundSeq: number;
  pendingCard: PendingCardState | undefined;
}

export interface OutboundDeliveryContext {
  readonly teamHub: ChannelsTeamHubClient;
  readonly logger: JsonLogger;
  readonly setTypingBestEffort: (
    runner: OutboundRunnerState,
    active: boolean,
  ) => void;
}

interface OutboundSendFailure {
  readonly errorCode: string;
  readonly runtimeStatus?: ChannelRuntimeStatus;
  readonly cooldownSec?: number;
}

interface DocumentDeliveryResult {
  readonly delivered: boolean;
  readonly adapterStatePatch?: Record<string, unknown>;
  readonly fatalFailure?: OutboundSendFailure;
}

function isPermanentSendFailure(
  outcome: Extract<SendOutcome, { readonly ok: false }>,
): boolean {
  return (
    outcome.permanent === true &&
    !outcome.retryable &&
    outcome.runtimeStatus !== "cooldown" &&
    outcome.runtimeStatus !== "conflict"
  );
}

async function reportSendFailure(
  ctx: OutboundDeliveryContext,
  bindingId: string,
  failure: OutboundSendFailure,
  adapterStatePatch?: Record<string, unknown>,
): Promise<void> {
  await ctx.teamHub.reportStatus(bindingId, {
    ...(failure.runtimeStatus ? { runtime_status: failure.runtimeStatus } : {}),
    runtime_error_code: failure.errorCode,
    ...(failure.cooldownSec
      ? {
          cooldown_until: new Date(
            Date.now() + failure.cooldownSec * 1000,
          ).toISOString(),
        }
      : {}),
    ...(adapterStatePatch ? { adapter_state_patch: adapterStatePatch } : {}),
  });
}

async function commitPermanentFailureWatermark(
  runner: OutboundRunnerState,
  ctx: OutboundDeliveryContext,
  eventRoomId: string,
  roomSeq: number,
  failure: OutboundSendFailure,
  adapterStatePatch?: Record<string, unknown>,
): Promise<boolean> {
  if (runner.roomId !== eventRoomId) return false;
  const committed = await ctx.teamHub.reportStatus(runner.bindingId, {
    outbound_room_id: eventRoomId,
    outbound_room_seq: roomSeq,
    runtime_error_code: failure.errorCode,
    ...(adapterStatePatch ? { adapter_state_patch: adapterStatePatch } : {}),
  });
  if (!committed) {
    ctx.logger.log("warn", "channels.outbound_watermark_commit_failed", {
      binding_id: runner.bindingId,
      room_seq: roomSeq,
    });
    return false;
  }
  if (runner.roomId !== eventRoomId) return false;
  runner.outboundSeq = roomSeq;
  return true;
}

async function deliverCardChanged(
  runner: OutboundRunnerState,
  event: InternalIMChannelOutboundEvent,
  ctx: OutboundDeliveryContext,
  eventRoomId: string,
): Promise<boolean> {
  const status =
    typeof event.card?.status === "string" ? event.card.status : undefined;
  const eventDecisionId =
    typeof event.card?.decision_id === "string"
      ? event.card.decision_id.trim()
      : "";
  const matchedByMessage =
    Boolean(event.message_id) &&
    Boolean(runner.pendingCard?.messageId) &&
    runner.pendingCard?.messageId === event.message_id;
  const clearDecisionId =
    eventDecisionId ||
    (matchedByMessage ? (runner.pendingCard?.decisionId ?? "") : "");
  const shouldClear =
    Boolean(clearDecisionId) && (!status || status !== "pending");
  const ok = await ctx.teamHub.reportStatus(runner.bindingId, {
    outbound_room_id: eventRoomId,
    outbound_room_seq: event.room_seq,
    ...(shouldClear
      ? {
          clear_pending_card: true,
          clear_pending_card_decision_id: clearDecisionId,
        }
      : {}),
  });
  if (!ok || runner.roomId !== eventRoomId) return false;
  runner.outboundSeq = event.room_seq;
  if (shouldClear && runner.pendingCard?.decisionId === clearDecisionId) {
    runner.pendingCard = undefined;
  }
  return true;
}

export async function sendTextWithRetry(
  runner: OutboundRunnerState,
  text: string,
  roomSeq: number,
  teamHubMessageId?: string,
  chunkIndex?: number,
): Promise<SendOutcome> {
  const payload = {
    text,
    roomSeq,
    ...(teamHubMessageId ? { teamHubMessageId } : {}),
    ...(chunkIndex !== undefined ? { chunkIndex } : {}),
  };
  let last = await runner.adapter.sendText(payload);
  for (const delayMs of SEND_RETRY_BACKOFF_MS) {
    if (last.ok || !last.retryable) break;
    await sleep(delayMs);
    last = await runner.adapter.sendText(payload);
  }
  return last;
}

async function sendMediaWithRetry(
  runner: OutboundRunnerState,
  media: OutboundChannelMedia,
): Promise<SendOutcome> {
  if (!runner.adapter.sendMedia) {
    return {
      ok: false,
      retryable: false,
      errorCode: "MEDIA_UNSUPPORTED",
    };
  }
  let last = await runner.adapter.sendMedia(media);
  for (const delayMs of SEND_RETRY_BACKOFF_MS) {
    if (last.ok || !last.retryable) break;
    await sleep(delayMs);
    last = await runner.adapter.sendMedia(media);
  }
  return last;
}

async function deliverDocument(
  runner: OutboundRunnerState,
  ctx: OutboundDeliveryContext,
  documentId: string,
  fallbackName: string,
  fallbackMediaType: string | undefined,
  roomSeq: number,
  teamHubMessageId: string | undefined,
  chunkIndex: number,
): Promise<DocumentDeliveryResult> {
  if (!ctx.teamHub.downloadDocument || !runner.adapter.sendMedia) {
    return { delivered: false };
  }
  const downloaded = await ctx.teamHub.downloadDocument(
    runner.bindingId,
    documentId,
    MAX_OUTBOUND_DOCUMENT_BYTES,
  );
  if (!downloaded) {
    ctx.logger.log("warn", "channels.outbound_document_download_failed", {
      binding_id: runner.bindingId,
      document_id: documentId,
    });
    return { delivered: false };
  }

  const rawName = downloaded.filename || fallbackName;
  const rawMediaType = downloaded.mediaType || fallbackMediaType;
  const markdown = isMarkdownFile(rawName, rawMediaType);
  const filename = readableDocumentFilename(
    downloaded.filename,
    fallbackName,
    markdown,
  );
  const mediaType = rawMediaType || (markdown ? "text/markdown" : undefined);

  const outcome = await sendMediaWithRetry(runner, {
    filename,
    ...(mediaType ? { mediaType } : {}),
    bytes: downloaded.bytes,
    roomSeq,
    ...(teamHubMessageId ? { teamHubMessageId } : {}),
    chunkIndex,
  });
  if (!outcome.ok) {
    ctx.logger.log("warn", "channels.outbound_document_send_failed", {
      binding_id: runner.bindingId,
      document_id: documentId,
      error_code: outcome.errorCode,
    });
    const shouldDefer =
      outcome.retryable ||
      outcome.runtimeStatus === "cooldown" ||
      outcome.runtimeStatus === "conflict";
    return {
      delivered: false,
      ...(shouldDefer ? { fatalFailure: outcome } : {}),
    };
  }
  return {
    delivered: true,
    ...(outcome.adapterStatePatch
      ? { adapterStatePatch: outcome.adapterStatePatch }
      : {}),
  };
}

async function reconcileConcurrentPendingCardChange(
  runner: OutboundRunnerState,
  ctx: OutboundDeliveryContext,
  eventRoomId: string,
  persistedCard: PendingCardState,
): Promise<void> {
  if (runner.roomId !== eventRoomId || runner.pendingCard === persistedCard) {
    return;
  }
  if (runner.pendingCard === undefined) {
    await ctx.teamHub.reportStatus(runner.bindingId, {
      clear_pending_card: true,
      clear_pending_card_decision_id: persistedCard.decisionId,
    });
    return;
  }
  await ctx.teamHub.reportStatus(runner.bindingId, {
    pending_card: runner.pendingCard as unknown as Record<string, unknown>,
  });
}

/**
 * Projects and delivers a single outbound Channel Room event, committing the
 * outbound watermark and pending card only after delivery succeeds (or when
 * confirmed as a non-retryable permanent rejection).
 */
export async function deliverChannelEvent(
  runner: OutboundRunnerState,
  event: InternalIMChannelOutboundEvent,
  ctx: OutboundDeliveryContext,
  eventRoomId: string = runner.roomId ?? "",
): Promise<boolean> {
  if (runner.roomId !== eventRoomId) return false;
  if (event.room_seq <= runner.outboundSeq) return true;

  if (event.event_type === "card_changed") {
    return deliverCardChanged(runner, event, ctx, eventRoomId);
  }

  const isAnotherMe =
    event.author_actor_id === runner.anotherMeActorId &&
    event.message_kind === "conversation";
  if (!isAnotherMe) {
    const ok = await ctx.teamHub.reportStatus(runner.bindingId, {
      outbound_room_id: eventRoomId,
      outbound_room_seq: event.room_seq,
    });
    if (!ok || runner.roomId !== eventRoomId) return false;
    runner.outboundSeq = event.room_seq;
    return true;
  }

  const caps = runner.adapter.capabilities;
  const chunks: string[] = [];
  let nextPendingCard: PendingCardState | undefined;
  const card = event.card as DecisionCardLike | undefined;

  if (
    event.raw_message?.trim() &&
    !(card && isCardPlaceholderMessage(event.raw_message, card))
  ) {
    chunks.push(
      ...(runner.adapter.formatText
        ? channelChunks(
            runner.adapter.formatText(event.raw_message),
            caps.maxTextChars,
          )
        : channelText(event.raw_message, caps.maxTextChars)),
    );
  }

  if (card) {
    const formatted = formatPendingCard(card, runner.humanActorId);
    if (formatted) {
      chunks.push(...channelText(formatted.text, caps.maxTextChars));
      nextPendingCard = event.message_id
        ? { ...formatted.state, messageId: event.message_id }
        : formatted.state;
    } else {
      const notice = formatUnsupportedCardNotice(card, undefined);
      if (notice) {
        chunks.push(...channelText(notice, caps.maxTextChars));
      }
    }
  }

  const documents = event.documents ?? [];
  if (
    chunks.length === 0 &&
    documents.length === 0 &&
    event.has_html_fragment
  ) {
    chunks.push("Interactive content is available in Linger.");
  }

  if (chunks.length === 0 && documents.length === 0) {
    const ok = await ctx.teamHub.reportStatus(runner.bindingId, {
      outbound_room_id: eventRoomId,
      outbound_room_seq: event.room_seq,
    });
    if (!ok || runner.roomId !== eventRoomId) return false;
    runner.outboundSeq = event.room_seq;
    return true;
  }

  // Check adapter pre-flight readiness before attempting outbound delivery.
  if (runner.adapter.canSend) {
    const preflight = runner.adapter.canSend();
    if (!preflight.ok) {
      await reportSendFailure(ctx, runner.bindingId, preflight);
      return false;
    }
  }

  ctx.setTypingBestEffort(runner, false);

  let adapterStatePatch: Record<string, unknown> | undefined;
  const mergeAdapterStatePatch = (
    patch: Record<string, unknown> | undefined,
  ): void => {
    if (patch) adapterStatePatch = { ...adapterStatePatch, ...patch };
  };

  for (let chunkIndex = 0; chunkIndex < chunks.length; chunkIndex += 1) {
    if (runner.roomId !== eventRoomId) return false;
    const chunk = chunks[chunkIndex]!;
    const outcome = await sendTextWithRetry(
      runner,
      chunk,
      event.room_seq,
      event.message_id,
      chunkIndex,
    );
    if (!outcome.ok) {
      if (isPermanentSendFailure(outcome)) {
        return commitPermanentFailureWatermark(
          runner,
          ctx,
          eventRoomId,
          event.room_seq,
          outcome,
          adapterStatePatch,
        );
      }
      await reportSendFailure(
        ctx,
        runner.bindingId,
        outcome,
        adapterStatePatch,
      );
      return false;
    }
    mergeAdapterStatePatch(outcome.adapterStatePatch);
  }

  // Arm the pending card as soon as its prompt chunks are delivered so fast
  // replies arriving while trailing documents upload are never missed. When
  // trailing documents follow, persist pending_card immediately so a fast
  // reply or fatal document send failure cannot clobber or drop DB state.
  let cardPersisted = false;
  if (nextPendingCard && runner.roomId === eventRoomId) {
    runner.pendingCard = nextPendingCard;
    if (documents.length > 0) {
      const cardReport: InternalIMChannelStatusReport = {
        touch_outbound: true,
        pending_card: nextPendingCard as unknown as Record<string, unknown>,
        ...(adapterStatePatch
          ? { adapter_state_patch: adapterStatePatch }
          : {}),
      };
      cardPersisted = await ctx.teamHub.reportStatus(
        runner.bindingId,
        cardReport,
      );
      if (
        !cardPersisted &&
        runner.roomId === eventRoomId &&
        runner.pendingCard === nextPendingCard
      ) {
        cardPersisted = await ctx.teamHub.reportStatus(
          runner.bindingId,
          cardReport,
        );
      }
      if (cardPersisted) {
        adapterStatePatch = undefined;
        await reconcileConcurrentPendingCardChange(
          runner,
          ctx,
          eventRoomId,
          nextPendingCard,
        );
      }
    }
  }

  for (let docIndex = 0; docIndex < documents.length; docIndex += 1) {
    if (runner.roomId !== eventRoomId) return false;
    const doc = documents[docIndex]!;
    const delivery = await deliverDocument(
      runner,
      ctx,
      doc.document_id,
      doc.filename,
      doc.media_type,
      event.room_seq,
      event.message_id,
      docIndex,
    );
    mergeAdapterStatePatch(delivery.adapterStatePatch);
    if (delivery.fatalFailure) {
      await reportSendFailure(
        ctx,
        runner.bindingId,
        delivery.fatalFailure,
        adapterStatePatch,
      );
      return false;
    }
    if (!delivery.delivered) {
      const fallback = await sendTextWithRetry(
        runner,
        `Open Linger to view document: ${doc.filename}`,
        event.room_seq,
        event.message_id,
        chunks.length + docIndex,
      );
      if (fallback.ok) {
        mergeAdapterStatePatch(fallback.adapterStatePatch);
      } else if (!isPermanentSendFailure(fallback)) {
        await reportSendFailure(
          ctx,
          runner.bindingId,
          fallback,
          adapterStatePatch,
        );
        return false;
      }
    }
  }

  if (runner.roomId !== eventRoomId) return false;

  // Commit outbound_room_seq (and atomically replace pending_card when a new
  // card was delivered) only after all chunks and documents have succeeded.
  const shouldPersistPendingCard =
    Boolean(nextPendingCard) &&
    !cardPersisted &&
    runner.pendingCard === nextPendingCard;
  const postReport: InternalIMChannelStatusReport = {
    outbound_room_id: eventRoomId,
    outbound_room_seq: event.room_seq,
    touch_outbound: true,
    ...(shouldPersistPendingCard
      ? {
          pending_card: nextPendingCard as unknown as Record<string, unknown>,
        }
      : {}),
    ...(adapterStatePatch ? { adapter_state_patch: adapterStatePatch } : {}),
  };
  let saved = await ctx.teamHub.reportStatus(runner.bindingId, postReport);
  if (!saved && runner.roomId === eventRoomId) {
    // Retry once so watermark and newly sent interactive cards stay durable.
    saved = await ctx.teamHub.reportStatus(runner.bindingId, postReport);
  }
  if (!saved) {
    ctx.logger.log("warn", "channels.outbound_watermark_commit_failed", {
      binding_id: runner.bindingId,
      room_seq: event.room_seq,
    });
    return false;
  }
  if (runner.roomId !== eventRoomId) return false;
  runner.outboundSeq = event.room_seq;
  if (shouldPersistPendingCard && nextPendingCard) {
    await reconcileConcurrentPendingCardChange(
      runner,
      ctx,
      eventRoomId,
      nextPendingCard,
    );
  }
  return runner.roomId === eventRoomId;
}

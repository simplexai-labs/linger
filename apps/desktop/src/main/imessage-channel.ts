import { mkdtemp, readFile, rm, stat, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { setTimeout as delay } from "node:timers/promises";

import {
  advancePendingCard,
  formatChannelPairedGreeting,
  formatPendingCard,
  formatUnsupportedCardNotice,
  isReachableExternalUrl,
  matchQuotedRoomMessage,
  parseNumberedAnswer,
  type CardFormattingHints,
  type DecisionCardLike,
  type PendingCardState,
} from "@linger/service-kit/channel-bridge";

import type { Translate } from "../i18n/language.js";
import { normalizeIMessageHandle } from "./config.js";
import type { IMessagePairingHooks } from "./imessage.js";
import type { ChannelStore, PendingCard } from "./imessage-state.js";
import {
  TeamHubStreamError,
  type IMessageTeamHub,
  type TeamHubCardChanged,
  type TeamHubDecisionRequest,
  type TeamHubMessage,
  type TeamHubMessageCreated,
  type TeamHubResult,
  type TeamHubRoomEvent,
} from "./imessage-teamhub.js";
import { imessageMessages as m } from "./imessage.messages.js";
import {
  isMarkdownDocument,
  renderMarkdownDocument,
  type HtmlToPdfRenderer,
} from "./imessage-document-render.js";
import { imessageChunks, imessageText } from "./imessage-text.js";
import type {
  IMessageTransport,
  IMsgAttachment,
  IMsgChatInfo,
  IMsgMessage,
  IMsgSendOptions,
  IMsgSendTarget,
} from "./imsg-rpc.js";
import type { Logger } from "./log.js";

export { parseNumberedAnswer };

export type BridgeState =
  | "starting"
  | "running"
  | "signed_out"
  | "no_another_me"
  | "other_account"
  | "error";

export interface InboundAttachment {
  readonly path: string;
  readonly filename: string;
  readonly mediaType?: string;
}

export type Admission =
  | {
      readonly accept: true;
      readonly text: string;
      readonly attachments: readonly InboundAttachment[];
      readonly chatId?: number;
      readonly replyToGuid?: string;
      readonly replyToText?: string;
    }
  | { readonly accept: false; readonly reason: string };

export interface OutboundDocument {
  readonly documentId: string;
  readonly label: string;
}

const MAX_INBOUND_ATTACHMENTS = 5;
const MAX_INBOUND_ATTACHMENT_BYTES = 25 * 1024 * 1024;
const MAX_OUTBOUND_DOCUMENT_BYTES = 50 * 1024 * 1024;
const STAGED_CLEANUP_DELAY_MS = 60_000;
const MAX_MESSAGE_REFS = 100;
const MAX_RECENT_OUTBOUND = 20;

const MEDIA_TYPE_EXTENSIONS: Record<string, string> = {
  "text/markdown": ".md",
  "text/plain": ".txt",
  "text/html": ".html",
  "text/csv": ".csv",
  "application/json": ".json",
  "application/pdf": ".pdf",
  "image/png": ".png",
  "image/jpeg": ".jpg",
  "image/webp": ".webp",
  "image/gif": ".gif",
};

function sanitizeFilename(raw: string, mediaType?: string): string {
  const base = Array.from(path.basename(raw.replace(/\\/g, "/")), (char) => {
    const code = char.charCodeAt(0);
    if (code <= 0x1f || code === 0x7f || '/:*?"<>|'.includes(char)) return "_";
    return char;
  })
    .join("")
    .trim();
  let name = base && base !== "." && base !== ".." ? base : "document";
  if (!path.extname(name) && mediaType) {
    const ext = MEDIA_TYPE_EXTENSIONS[mediaType.toLowerCase()];
    if (ext) name += ext;
  }
  return name.slice(0, 180);
}

function inboundAttachments(
  attachments: readonly IMsgAttachment[] | undefined,
): InboundAttachment[] {
  if (!attachments || attachments.length === 0) return [];
  const out: InboundAttachment[] = [];
  for (const item of attachments) {
    if (item.missing || item.is_sticker) continue;
    const filePath = item.original_path?.trim();
    if (!filePath) continue;
    const rawName =
      item.transfer_name?.trim() ||
      item.filename?.trim() ||
      path.basename(filePath);
    const mediaType = item.mime_type?.trim() || undefined;
    out.push({
      path: filePath,
      filename: sanitizeFilename(rawName, mediaType),
      ...(mediaType ? { mediaType } : {}),
    });
    if (out.length >= MAX_INBOUND_ATTACHMENTS) break;
  }
  return out;
}

// Strips Messages account/URI prefixes ("E:", "P:", "mailto:", "tel:") before
// normalizing as an iMessage handle.
export function normalizeAccountHandle(
  raw: string | undefined,
): string | undefined {
  if (!raw) return undefined;
  const cleaned = raw
    .trim()
    .replace(/^(?:[EP]:|mailto:|tel:)/i, "")
    .trim();
  return cleaned ? normalizeIMessageHandle(cleaned) : undefined;
}

// Which Messages rows become the person's own Messages in their iMessage
// Channel Room: new one-to-one texts or attachments from one of their allowed
// external handles, excluding rows from or sent to this Mac's own signed-in
// iMessage account (same-account self-chat is not supported).
export function admitInbound(
  message: IMsgMessage,
  handles: readonly string[],
  selfHandles: ReadonlySet<string> | readonly string[] = [],
): Admission {
  if (message.type) return { accept: false, reason: "mutation" };
  if (message.is_group !== false) return { accept: false, reason: "group" };
  if (message.is_from_me !== false) return { accept: false, reason: "from_me" };
  const raw = message.sender?.trim() ? message.sender : message.chat_identifier;
  const sender = normalizeAccountHandle(raw);
  const chatPeer = normalizeAccountHandle(message.chat_identifier);
  const localDestination = normalizeAccountHandle(
    message.destination_caller_id,
  );
  const self = new Set<string>();
  for (const entry of selfHandles) {
    const normalized = normalizeAccountHandle(entry);
    if (normalized) self.add(normalized);
  }
  const isSelf = (handle: string | undefined): boolean =>
    Boolean(handle && (handle === localDestination || self.has(handle)));
  if (isSelf(sender) || isSelf(chatPeer))
    return { accept: false, reason: "self_account" };
  if (!sender || !handles.includes(sender))
    return { accept: false, reason: "unknown_sender" };
  const text = (message.text ?? "").trim();
  const attachments = inboundAttachments(message.attachments);
  if (!text && attachments.length === 0)
    return { accept: false, reason: "empty" };
  const replyToGuid =
    message.thread_originator_guid?.trim() ||
    message.reply_to_guid?.trim() ||
    undefined;
  const replyToText = replyToGuid
    ? message.reply_to_text?.trim() || undefined
    : undefined;
  return {
    accept: true,
    text,
    attachments,
    ...(typeof message.chat_id === "number" ? { chatId: message.chat_id } : {}),
    ...(replyToGuid ? { replyToGuid } : {}),
    ...(replyToText ? { replyToText } : {}),
  };
}

// The prefilled pairing text is a few words; anything longer could list every
// code at once.
const PAIRING_TEXT_MAX_WORDS = 8;

// The handle a one-to-one text carrying the pairing code came from. The code
// must stand as its own word, so a longer number that contains it does not
// pair.
export function pairingSender(
  message: IMsgMessage,
  code: string,
): string | undefined {
  if (message.type || message.is_group !== false) return undefined;
  if (message.is_from_me !== false) return undefined;
  const words = (message.text ?? "").split(/[^\p{L}\p{N}]+/u).filter(Boolean);
  if (words.length > PAIRING_TEXT_MAX_WORDS || !words.includes(code))
    return undefined;
  const raw = message.sender?.trim() ? message.sender : message.chat_identifier;
  return normalizeAccountHandle(raw);
}

// Ordered, deduplicated documents and attachments attached to an Agent Message.
export function outboundDocuments(message: TeamHubMessage): OutboundDocument[] {
  const seen = new Set<string>();
  const out: OutboundDocument[] = [];
  for (const attachment of message.attachments ?? []) {
    if (!attachment.available || seen.has(attachment.document_id)) continue;
    seen.add(attachment.document_id);
    out.push({
      documentId: attachment.document_id,
      label: attachment.filename,
    });
  }
  for (const segment of message.segments ?? []) {
    if (segment.type === "file" && !seen.has(segment.document_id)) {
      seen.add(segment.document_id);
      out.push({
        documentId: segment.document_id,
        label: segment.filename || segment.content,
      });
      continue;
    }
    if (segment.type !== "document" || seen.has(segment.document_id)) continue;
    seen.add(segment.document_id);
    out.push({
      documentId: segment.document_id,
      label: segment.content,
    });
  }
  return out;
}

// Message body without trailing file or document-card labels that are delivered
// as separate file attachments right after the text.
export function outboundMessageBody(
  message: TeamHubMessage,
  deliveringDocuments: readonly OutboundDocument[],
): string {
  if (deliveringDocuments.length === 0 || !message.segments?.length)
    return message.raw_message;
  const deliveredIds = new Set(deliveringDocuments.map((d) => d.documentId));
  let omittedCard = false;
  const parts: string[] = [];
  for (const segment of message.segments) {
    if (segment.type === "file" && deliveredIds.has(segment.document_id)) {
      omittedCard = true;
      continue;
    }
    if (
      segment.type === "document" &&
      deliveredIds.has(segment.document_id) &&
      (segment.presentation === "card" || segment.presentation === "canvas")
    ) {
      omittedCard = true;
      continue;
    }
    parts.push(segment.content);
  }
  return omittedCard ? parts.join("") : message.raw_message;
}

function cardHints(t: Translate): CardFormattingHints {
  return {
    replyRadioOrOther: t(m.replyRadioOrOther),
    replyCheckboxOrOther: t(m.replyCheckboxOrOther),
    approveOption: t(m.approveOption),
    denyOption: t(m.denyOption),
    replyApproveOrDeny: t(m.replyApproveOrDeny),
    openLingerToReview: (title, url) =>
      url
        ? `${title}\n${t(m.openToAnswer, { link: url })}`
        : t(m.openToAnswerInApp, { title }),
  };
}

function cloneAnswers(
  answers: Readonly<Record<string, string | readonly string[]>>,
): Record<string, string | string[]> {
  const out: Record<string, string | string[]> = {};
  for (const [key, value] of Object.entries(answers)) {
    out[key] = typeof value === "string" ? value : [...value];
  }
  return out;
}

function toStoredPendingCard(
  state: PendingCardState,
  chatTarget: IMsgSendTarget,
  messageId: string,
): PendingCard {
  if (state.kind === "question") {
    return {
      kind: "question",
      chatTarget,
      messageId,
      decisionId: state.decisionId,
      version: state.version,
      title: state.title,
      questions: state.questions.map((q) => ({
        id: q.id,
        prompt: q.prompt,
        input: q.input,
        options: q.options.map((o) => ({ id: o.id, label: o.label })),
      })),
      currentIndex: state.currentIndex,
      answers: cloneAnswers(state.answers),
    };
  }
  return {
    kind: "approval",
    chatTarget,
    messageId,
    decisionId: state.decisionId,
    version: state.version,
    title: state.title,
    decisionKind: state.decisionKind,
  };
}

function toPendingCardState(card: PendingCard): PendingCardState {
  if ("kind" in card && card.kind === "question") {
    return {
      kind: "question",
      decisionId: card.decisionId,
      version: card.version,
      title: card.title,
      questions: card.questions,
      currentIndex: card.currentIndex,
      answers: card.answers,
    };
  }
  if ("kind" in card && card.kind === "approval") {
    return {
      kind: "approval",
      decisionId: card.decisionId,
      version: card.version,
      title: card.title,
      decisionKind: card.decisionKind,
    };
  }
  return {
    kind: "question",
    decisionId: card.decisionId,
    version: card.version,
    title: "",
    questions: [
      {
        id: card.questionId,
        prompt: "",
        input: card.input,
        options: card.optionIds.map((id) => ({ id, label: id })),
      },
    ],
    currentIndex: 0,
    answers: {},
  };
}

const KEY_UNSAFE = /[^A-Za-z0-9._:-]/g;

// Replaying one Messages row posts its Message once.
export function inboundIdempotencyKey(message: IMsgMessage): string {
  const id = message.guid ? message.guid : `rowid-${String(message.id)}`;
  return `imessage:${id.replace(KEY_UNSAFE, "-")}`.slice(0, 128);
}

// Each inbound attachment upload gets its own deterministic idempotency key.
export function inboundAttachmentIdempotencyKey(
  message: IMsgMessage,
  index: number,
): string {
  const suffix = `:att:${String(index)}`;
  const prefix = inboundIdempotencyKey(message).slice(0, 128 - suffix.length);
  return `${prefix}${suffix}`;
}

export function maskHandle(handle: string): string {
  return handle.length <= 4 ? "***" : `***${handle.slice(-2)}`;
}

export interface IMessageChannelOptions {
  readonly transport: IMessageTransport;
  readonly teamhub: IMessageTeamHub;
  readonly store: ChannelStore;
  readonly handles: readonly string[];
  // Handles belonging to this Mac's signed-in Messages iMessage account(s);
  // messages from or outbound targets matching these are excluded.
  readonly selfHandles?: readonly string[] | (() => readonly string[]);
  // The pairing code to watch for, and where to report its sender.
  readonly pairing?: IMessagePairingHooks;
  // The Chat in the web app, for cards answered there.
  readonly chatUrl: (roomId: string) => string | undefined;
  // The Document page in the web app, used as fallback when a file cannot be
  // sent through Messages.
  readonly documentUrl?: (documentId: string) => string | undefined;
  readonly log: Logger;
  // The shell's language, for the texts the bridge writes itself.
  readonly t: Translate;
  readonly onState: (state: BridgeState) => void;
  // The server the window uses now, and the Human the Computer is enrolled
  // for, if any.
  readonly serverUrl: () => string | undefined;
  readonly ownerActorId?: () => string | undefined;
  readonly wait?: (ms: number, signal: AbortSignal) => Promise<void>;
  readonly readAttachment?: (
    filePath: string,
    maxBytes: number,
  ) => Promise<Uint8Array | undefined>;
  readonly stageAttachment?: (
    filename: string,
    bytes: Uint8Array,
  ) => Promise<{
    readonly filePath: string;
    readonly cleanup: () => Promise<void>;
  }>;
  readonly renderHtmlToPdf?: HtmlToPdfRenderer;
}

const SIGNED_OUT_PROBE_MS = 30_000;
const NO_ANOTHER_ME_PROBE_MS = 60_000;
const SEND_ATTEMPTS = 5;
// How long a send waits for a restarting imsg before it gives up.
const SEND_NOT_RUNNING_MAX_MS = 120_000;
const SEND_NOT_RUNNING_WAIT_MS = 2_000;

function backoff(failures: number): number {
  return Math.min(1_000 * 2 ** Math.max(failures - 1, 0), 30_000);
}

function retryable(status: number): boolean {
  return status === 0 || status === 429 || status >= 500;
}

type Step = "done" | "retry" | "blocked";
type SessionOutcome =
  | "signed_out"
  | "other_account"
  | "no_another_me"
  | "retry";

function abortableDelay(ms: number, signal: AbortSignal): Promise<void> {
  return delay(ms, undefined, { signal }).catch(() => undefined);
}

async function defaultReadAttachment(
  filePath: string,
  maxBytes: number,
): Promise<Uint8Array | undefined> {
  try {
    const info = await stat(filePath);
    if (!info.isFile() || info.size <= 0 || info.size > maxBytes)
      return undefined;
    return new Uint8Array(await readFile(filePath));
  } catch {
    return undefined;
  }
}

async function defaultStageAttachment(
  filename: string,
  bytes: Uint8Array,
): Promise<{
  readonly filePath: string;
  readonly cleanup: () => Promise<void>;
}> {
  const dir = await mkdtemp(path.join(os.tmpdir(), "linger-imsg-"));
  const filePath = path.join(dir, filename);
  await writeFile(filePath, bytes, { mode: 0o600 });
  return {
    filePath,
    cleanup: () => rm(dir, { recursive: true, force: true }),
  };
}

// Connects the person's iMessage handles with their isolated iMessage Channel
// Room: inbound rows and attachments become their Messages, Another Me's
// Messages, attachments, and Documents go back over iMessage, and a
// single-question card takes a numbered reply.
export class IMessageChannel {
  readonly #options: IMessageChannelOptions;
  readonly #wait: (ms: number, signal: AbortSignal) => Promise<void>;
  readonly #readAttachment: (
    filePath: string,
    maxBytes: number,
  ) => Promise<Uint8Array | undefined>;
  readonly #stageAttachment: (
    filename: string,
    bytes: Uint8Array,
  ) => Promise<{
    readonly filePath: string;
    readonly cleanup: () => Promise<void>;
  }>;
  readonly #stopping = new AbortController();
  #connection: AbortController | undefined;
  #state: BridgeState | undefined;
  #roomId: string | undefined;
  #agentActorId: string | undefined;
  #humanActorId: string | undefined;
  #sessionExpired = false;
  #queue: IMsgMessage[] = [];
  // chat_id -> metadata, for this process.
  readonly #chats = new Map<number, IMsgChatInfo | undefined>();
  // Normalized handles belonging to this Mac's own iMessage account(s), learned
  // from chat.db metadata and inbound rows so cross-alias self-chats are skipped.
  readonly #learnedSelfHandles = new Set<string>();
  readonly #selfChats = new Set<number>();
  readonly #recentOutbound: {
    readonly text: string;
    readonly messageId: string;
  }[] = [];
  #localHandlesLoaded = false;
  readonly #pendingCleanups = new Set<() => Promise<void>>();
  readonly #cleanupTimers = new Set<NodeJS.Timeout>();
  #highestSeen: number;
  #draining: Promise<void> | undefined;
  // Inbound rows wait here while the channel is not running.
  #gate!: Promise<void>;
  #openGate!: () => void;
  #gateOpen = false;
  #loop: Promise<void> | undefined;

  constructor(options: IMessageChannelOptions) {
    this.#options = options;
    this.#wait = options.wait ?? abortableDelay;
    this.#readAttachment = options.readAttachment ?? defaultReadAttachment;
    this.#stageAttachment = options.stageAttachment ?? defaultStageAttachment;
    this.#highestSeen = options.store.get().rowid ?? 0;
    this.#closeGate();
  }

  #closeGate(): void {
    this.#gateOpen = false;
    this.#gate = new Promise((resolve) => {
      this.#openGate = resolve;
    });
  }

  start(): void {
    this.#setState("starting");
    this.#options.transport.start({
      cursor: () => this.#options.store.get().rowid,
      message: (message) => this.#enqueue(message),
    });
    this.#loop = this.#run();
  }

  async stop(): Promise<void> {
    this.#stopping.abort();
    this.#connection?.abort();
    this.#openGate();
    await this.#options.transport.stop();
    await this.#loop;
    await this.#draining;
    for (const timer of this.#cleanupTimers) clearTimeout(timer);
    this.#cleanupTimers.clear();
    await Promise.allSettled(
      Array.from(this.#pendingCleanups, (cleanup) => cleanup()),
    );
    this.#pendingCleanups.clear();
  }

  get #stopped(): boolean {
    return this.#stopping.signal.aborted;
  }

  #sleep(ms: number): Promise<void> {
    return this.#wait(ms, this.#stopping.signal);
  }

  #setState(state: BridgeState): void {
    if (state === this.#state) return;
    this.#state = state;
    if (state === "running") {
      this.#gateOpen = true;
      this.#openGate();
    } else if (this.#gateOpen) this.#closeGate();
    this.#options.log.info("imessage.bridge_state", { state });
    this.#options.onState(state);
  }

  #signedOut(): void {
    this.#sessionExpired = true;
    this.#setState("signed_out");
    this.#connection?.abort();
  }

  async #run(): Promise<void> {
    let failures = 0;
    while (!this.#stopped) {
      this.#sessionExpired = false;
      let outcome: SessionOutcome;
      try {
        outcome = await this.#session(() => {
          failures = 0;
        });
      } catch (error) {
        this.#unexpected(error);
        outcome = "retry";
      }
      if (this.#stopped) return;
      if (outcome === "signed_out" || outcome === "other_account") {
        this.#setState(outcome);
        await this.#sleep(SIGNED_OUT_PROBE_MS);
      } else if (outcome === "no_another_me") {
        this.#setState("no_another_me");
        await this.#sleep(NO_ANOTHER_ME_PROBE_MS);
      } else {
        failures += 1;
        await this.#sleep(backoff(failures));
      }
    }
  }

  // A bug or a full disk must not end the bridge silently.
  #unexpected(error: unknown): void {
    this.#options.log.error("imessage.bridge_failed", {
      error:
        (error as NodeJS.ErrnoException)?.code ??
        (error instanceof Error ? error.name : "unknown"),
    });
    this.#setState("error");
    this.#connection?.abort();
  }

  #failed(result: { status: number }): "signed_out" | "retry" {
    if (result.status === 401) return "signed_out";
    this.#setState("error");
    this.#options.log.warn("imessage.teamhub_failed", {
      status: result.status,
    });
    return "retry";
  }

  // One connection to the iMessage Channel Room; resolves with why it ended.
  async #session(connected: () => void): Promise<SessionOutcome> {
    const { teamhub, store, log } = this.#options;
    const me = await teamhub.me();
    if (!me.ok) return this.#failed(me);
    this.#bindAccount(me.value.actorId);
    const anotherMe = await teamhub.anotherMe();
    if (!anotherMe.ok) return this.#failed(anotherMe);
    const { agentActorId, roomId: directRoomId } = anotherMe.value;
    if (!agentActorId) return "no_another_me";
    let roomId: string | undefined;
    if (teamhub.openChannelRoom) {
      const channelRoom = await teamhub.openChannelRoom("imessage");
      if (channelRoom.ok) roomId = channelRoom.value.roomId;
      else if (
        channelRoom.status === 404 &&
        channelRoom.code === "ANOTHER_ME_NOT_FOUND"
      )
        return "no_another_me";
      else if (channelRoom.status === 404 && directRoomId) {
        // Older TeamHub without channel Rooms falls back to the primary Chat.
        roomId = directRoomId;
      } else return this.#failed(channelRoom);
    } else roomId = directRoomId;
    if (!roomId) return "no_another_me";
    this.#humanActorId = me.value.actorId;
    this.#roomId = roomId;
    this.#agentActorId = agentActorId;

    let state = store.get();
    if (state.roomId !== roomId || state.roomSeq === undefined) {
      // A new Chat starts at its current end: history is never sent.
      const latest = await teamhub.latestRoomSeq(roomId);
      if (!latest.ok) return this.#failed(latest);
      store.update({
        roomId,
        roomSeq: latest.value,
        inFlightSeq: null,
        pendingCard: null,
      });
      state = store.get();
    }
    if (state.inFlightSeq !== undefined && state.inFlightSeq !== null) {
      // Its texts may have gone out; sending again could double them.
      log.warn("imessage.send_skipped_after_restart", {
        room_seq: state.inFlightSeq,
      });
      store.update({
        roomSeq: Math.max(state.roomSeq ?? 0, state.inFlightSeq),
        inFlightSeq: null,
      });
    }

    this.#setState("running");
    const connection = new AbortController();
    this.#connection = connection;
    const signal = AbortSignal.any([connection.signal, this.#stopping.signal]);
    try {
      for await (const event of teamhub.events(
        roomId,
        store.get().roomSeq ?? 0,
        signal,
      )) {
        connected();
        if (event.event === "session.expired") return "signed_out";
        if (event.event !== "room.event") continue;
        let envelope: TeamHubRoomEvent;
        try {
          envelope = JSON.parse(event.data) as TeamHubRoomEvent;
        } catch {
          log.warn("imessage.room_event_invalid", {});
          continue;
        }
        await this.#roomEvent(envelope);
        if (this.#stopped || this.#sessionExpired) break;
      }
    } catch (error) {
      if (error instanceof TeamHubStreamError) {
        if (error.status === 401) return "signed_out";
        log.warn("imessage.stream_failed", { status: error.status });
      } else throw error;
    } finally {
      this.#connection = undefined;
    }
    return this.#sessionExpired ? "signed_out" : "retry";
  }

  async #roomEvent(event: TeamHubRoomEvent): Promise<void> {
    const { store } = this.#options;
    if (event.room_id !== this.#roomId) return;
    // The stream is at least once.
    if (event.room_seq <= (store.get().roomSeq ?? 0)) return;
    if (event.event_type === "message.created")
      await this.#outbound(
        (event.payload as TeamHubMessageCreated).message,
        event.room_seq,
      );
    else if (event.event_type === "card.changed") {
      const payload = event.payload as TeamHubCardChanged;
      const pending = store.get().pendingCard;
      if (
        pending &&
        pending.messageId === payload.message_id &&
        payload.version > pending.version
      )
        store.update({ pendingCard: null });
    }
    store.update({ roomSeq: event.room_seq, inFlightSeq: null });
  }

  // Follow the signed-in account and server seamlessly. When the account
  // changes, clear the previous Room cursors so the new Room starts at its
  // current end without replaying history.
  #bindAccount(actorId: string): void {
    const { store, log } = this.#options;
    const serverUrl = this.#options.serverUrl();
    const bound = store.get();
    if (bound.actorId === undefined) {
      store.update({ actorId, ...(serverUrl ? { serverUrl } : {}) });
      return;
    }
    const actorChanged = bound.actorId !== actorId;
    const serverChanged = bound.serverUrl !== serverUrl;
    if (!actorChanged && !serverChanged) return;
    log.info("imessage.account_rebound", {
      actor_changed: actorChanged,
      server_changed: serverChanged,
    });
    if (actorChanged) {
      store.update({
        actorId,
        ...(serverUrl ? { serverUrl } : {}),
        roomId: undefined,
        roomSeq: undefined,
        inFlightSeq: null,
        pendingCard: null,
        messageRefs: undefined,
      });
    } else {
      store.update({ ...(serverUrl ? { serverUrl } : {}) });
    }
  }

  #recordSelfHandle(raw: string | undefined): void {
    const normalized = normalizeAccountHandle(raw);
    if (normalized) this.#learnedSelfHandles.add(normalized);
  }

  #knownSelfHandles(): Set<string> {
    const self = new Set<string>(this.#learnedSelfHandles);
    const configured =
      typeof this.#options.selfHandles === "function"
        ? this.#options.selfHandles()
        : (this.#options.selfHandles ?? []);
    for (const raw of configured) {
      const normalized = normalizeAccountHandle(raw);
      if (normalized) self.add(normalized);
    }
    return self;
  }

  async #ensureLocalHandlesLoaded(): Promise<void> {
    if (this.#localHandlesLoaded || !this.#options.transport.localHandles)
      return;
    const handles = await this.#options.transport.localHandles();
    if (!handles) return;
    this.#localHandlesLoaded = true;
    for (const handle of handles) this.#recordSelfHandle(handle);
  }

  #markSelfChat(chatId: number): void {
    this.#selfChats.add(chatId);
    if (this.#options.store.get().replyChatId === chatId) {
      this.#options.store.update({ replyChatId: undefined });
    }
  }

  async #target(): Promise<IMsgSendTarget | undefined> {
    await this.#ensureLocalHandlesLoaded();
    const chatId = this.#options.store.get().replyChatId;
    if (chatId !== undefined) {
      if (!this.#selfChats.has(chatId)) {
        const info = await this.#chatInfo(chatId);
        if (info !== "failed") {
          this.#recordSelfHandle(info?.accountLogin);
          this.#recordSelfHandle(info?.lastAddressedHandle);
          const peer = normalizeAccountHandle(info?.identifier);
          if (peer && this.#knownSelfHandles().has(peer)) {
            this.#markSelfChat(chatId);
          } else {
            return { chatId };
          }
        } else {
          return { chatId };
        }
      }
    }
    const self = this.#knownSelfHandles();
    const handle = this.#options.handles.find((item) => !self.has(item));
    return handle ? { to: handle } : undefined;
  }

  async #outbound(message: TeamHubMessage, roomSeq: number): Promise<void> {
    const { store, log } = this.#options;
    if (
      message.author.kind !== "agent" ||
      message.author.id !== this.#agentActorId ||
      message.message_kind !== "conversation"
    )
      return;
    const target = await this.#target();
    if (!target) {
      log.warn("imessage.send_no_target", { room_seq: roomSeq });
      return;
    }
    const documents = message.card ? [] : outboundDocuments(message);
    let chunks: string[];
    let pending: PendingCard | undefined;
    if (message.card) {
      const hints = cardHints(this.#options.t);
      const formatted = formatPendingCard(
        message.card as DecisionCardLike,
        this.#humanActorId,
        hints,
      );
      if (formatted) {
        chunks = imessageChunks(formatted.text);
        pending = toStoredPendingCard(formatted.state, target, message.id);
      } else {
        const notice = formatUnsupportedCardNotice(
          message.card as DecisionCardLike,
          this.#chatLink(),
          hints,
        );
        chunks = notice ? imessageChunks(notice) : [];
      }
    } else chunks = imessageText(outboundMessageBody(message, documents));
    if (chunks.length === 0 && documents.length === 0) return;
    // Only the latest Message can be answered by number.
    store.update({ inFlightSeq: roomSeq, pendingCard: null });
    let sent = true;
    for (const chunk of chunks) {
      if (!(await this.#sendOne(target, chunk, undefined, message.id))) {
        sent = false;
        break;
      }
    }
    let filesSent = 0;
    if (sent && documents.length > 0) {
      for (const doc of documents) {
        const ok = await this.#sendDocument(target, doc, message.id);
        if (ok) filesSent += 1;
      }
    }
    log.info("imessage.outbound", {
      room_seq: roomSeq,
      chunks: chunks.length,
      documents: documents.length || undefined,
      files_sent: filesSent || undefined,
      sent,
      card: pending
        ? "kind" in pending
          ? pending.kind
          : "question"
        : message.card
          ? "link"
          : undefined,
    });
    if (sent && pending) store.update({ pendingCard: pending });
  }

  async #sendDocument(
    target: IMsgSendTarget,
    doc: OutboundDocument,
    teamHubMessageId?: string,
  ): Promise<boolean> {
    const { teamhub, log, t } = this.#options;
    const fallback = async (reason: string): Promise<boolean> => {
      log.warn("imessage.outbound_document_fallback", {
        document_id: doc.documentId,
        reason,
      });
      const link = this.#documentLink(doc.documentId);
      const fallbackText = isReachableExternalUrl(link)
        ? t(m.openDocument, { name: doc.label, link })
        : t(m.openDocumentInApp, { name: doc.label });
      return this.#sendOne(target, fallbackText, undefined, teamHubMessageId);
    };
    if (!teamhub.downloadDocument) return fallback("unsupported");
    const downloaded = await teamhub.downloadDocument(
      doc.documentId,
      MAX_OUTBOUND_DOCUMENT_BYTES,
    );
    if (!downloaded.ok) {
      if (downloaded.status === 401) {
        this.#signedOut();
        return false;
      }
      return fallback(downloaded.code ?? `http_${String(downloaded.status)}`);
    }
    let filename = downloaded.value.filename || doc.label;
    let mediaType = downloaded.value.mediaType;
    let payloadBytes = downloaded.value.bytes;
    if (isMarkdownDocument(filename, mediaType)) {
      const rendered = await renderMarkdownDocument(
        {
          markdown: new TextDecoder("utf-8").decode(payloadBytes),
          downloadedFilename: downloaded.value.filename ?? "",
          label: doc.label,
        },
        this.#options.renderHtmlToPdf,
        MAX_OUTBOUND_DOCUMENT_BYTES,
      );
      filename = rendered.filename;
      mediaType = rendered.mediaType;
      payloadBytes = rendered.bytes;
    }
    const safeName = sanitizeFilename(filename, mediaType);
    let staged:
      | { readonly filePath: string; readonly cleanup: () => Promise<void> }
      | undefined;
    try {
      staged = await this.#stageAttachment(safeName, payloadBytes);
    } catch {
      return fallback("stage_failed");
    }
    // Sending with the filename caption gives imsg reliable text-based
    // receipt verification.
    const ok = await this.#sendOne(
      target,
      safeName,
      { file: staged.filePath },
      teamHubMessageId,
    );
    this.#scheduleCleanup(staged.cleanup);
    if (!ok) return fallback("send_failed");
    return true;
  }

  #scheduleCleanup(cleanup: () => Promise<void>): void {
    this.#pendingCleanups.add(cleanup);
    const timer = setTimeout(() => {
      this.#cleanupTimers.delete(timer);
      this.#pendingCleanups.delete(cleanup);
      void cleanup().catch(() => undefined);
    }, STAGED_CLEANUP_DELAY_MS);
    timer.unref();
    this.#cleanupTimers.add(timer);
  }

  #rememberMessageRef(
    guid: string | undefined,
    messageId: string | undefined,
  ): void {
    const cleanGuid = guid?.trim();
    const cleanMessageId = messageId?.trim();
    if (!cleanGuid || !cleanMessageId) return;
    const current = this.#options.store.get().messageRefs ?? [];
    const next = current.filter((item) => item.guid !== cleanGuid);
    next.push({ guid: cleanGuid, messageId: cleanMessageId });
    this.#options.store.update({
      messageRefs: next.slice(-MAX_MESSAGE_REFS),
    });
  }

  #lookupMessageRef(guid: string | undefined): string | undefined {
    const cleanGuid = guid?.trim();
    if (!cleanGuid) return undefined;
    const current = this.#options.store.get().messageRefs;
    if (!current || current.length === 0) return undefined;
    for (let index = current.length - 1; index >= 0; index -= 1) {
      if (current[index]!.guid === cleanGuid) return current[index]!.messageId;
    }
    return undefined;
  }

  #recordRecentOutbound(text: string, messageId: string): void {
    const cleanText = text.trim();
    const cleanMessageId = messageId.trim();
    if (!cleanText || !cleanMessageId) return;
    this.#recentOutbound.push({ text: cleanText, messageId: cleanMessageId });
    if (this.#recentOutbound.length > MAX_RECENT_OUTBOUND) {
      this.#recentOutbound.splice(
        0,
        this.#recentOutbound.length - MAX_RECENT_OUTBOUND,
      );
    }
  }

  #matchOutboundEcho(message: IMsgMessage): void {
    const guid = message.guid?.trim();
    const text = message.text?.trim();
    if (!guid || !text || this.#recentOutbound.length === 0) return;
    const index = this.#recentOutbound.findIndex((item) => item.text === text);
    if (index < 0) return;
    const [matched] = this.#recentOutbound.splice(index, 1);
    if (matched) this.#rememberMessageRef(guid, matched.messageId);
  }

  async #resolveReplyContextMessageId(
    replyToGuid: string | undefined,
    replyToText: string | undefined,
  ): Promise<string | undefined> {
    const cached = this.#lookupMessageRef(replyToGuid);
    if (cached) return cached;
    if (!replyToText || !this.#roomId || !this.#options.teamhub.listMessages)
      return undefined;
    const listed = await this.#options.teamhub.listMessages(this.#roomId, 50);
    if (!listed.ok) return undefined;
    return matchQuotedRoomMessage(
      listed.value.map((item) => ({
        id: item.id,
        rawMessage: item.raw_message,
        ...(item.attachments?.length
          ? {
              attachmentFilenames: item.attachments.map(
                (attachment) => attachment.filename,
              ),
            }
          : {}),
      })),
      replyToText,
    );
  }

  async #sendPairedGreeting(
    chatId: number | undefined,
    handle: string,
  ): Promise<void> {
    const target: IMsgSendTarget =
      chatId !== undefined ? { chatId } : { to: handle };
    const greeting = formatChannelPairedGreeting(
      this.#options.t(m.pairedGreeting),
    );
    try {
      const result = await this.#options.transport.send(target, greeting);
      this.#options.log.info(
        result.ok
          ? "imessage.paired_greeting_sent"
          : "imessage.paired_greeting_failed",
        {},
      );
    } catch {
      this.#options.log.warn("imessage.paired_greeting_failed", {});
    }
  }

  // At most once: only a send imsg proves was never dispatched is retried.
  async #sendOne(
    target: IMsgSendTarget,
    text: string,
    options?: IMsgSendOptions,
    teamHubMessageId?: string,
  ): Promise<boolean> {
    const { transport, log } = this.#options;
    let waited = 0;
    for (let attempt = 1; attempt <= SEND_ATTEMPTS; ) {
      if (this.#stopped) return false;
      const result = await transport.send(target, text, options);
      if (result.ok) {
        if (teamHubMessageId) {
          if (result.guid) {
            this.#rememberMessageRef(result.guid, teamHubMessageId);
          } else {
            this.#recordRecentOutbound(text, teamHubMessageId);
          }
        }
        return true;
      }
      if (result.notRunning) {
        // Nothing was dispatched, so waiting for imsg costs no attempt.
        if (waited >= SEND_NOT_RUNNING_MAX_MS) break;
        waited += SEND_NOT_RUNNING_WAIT_MS;
        await this.#sleep(SEND_NOT_RUNNING_WAIT_MS);
        continue;
      }
      if (!result.retrySafe) {
        log.warn("imessage.send_uncertain", {
          target: "chatId" in target ? "chat" : maskHandle(target.to),
        });
        return false;
      }
      await this.#sleep(backoff(attempt));
      attempt += 1;
    }
    log.warn("imessage.send_gave_up", { waited_ms: waited });
    return false;
  }

  #enqueue(message: IMsgMessage): void {
    // Edits and unsends reuse an earlier row and never move the cursor.
    if (message.type) return;
    // A resubscription replays rows already queued.
    if (message.id <= this.#highestSeen) return;
    this.#highestSeen = message.id;
    this.#queue.push(message);
    this.#draining ??= this.#drain();
  }

  // One row at a time, in order; a row is done before the cursor moves past.
  async #drain(): Promise<void> {
    let failures = 0;
    try {
      while (this.#queue.length > 0 && !this.#stopped) {
        if (this.#state !== "running") {
          await this.#gate;
          continue;
        }
        let step: Step;
        try {
          step = await this.#inbound(this.#queue[0]!);
        } catch (error) {
          // The session restarts and reopens the gate.
          this.#unexpected(error);
          step = "retry";
        }
        if (step === "done") {
          this.#queue.shift();
          failures = 0;
        } else if (step === "retry") {
          failures += 1;
          await this.#sleep(backoff(failures));
        }
      }
    } finally {
      this.#draining = undefined;
    }
  }

  async #inbound(message: IMsgMessage): Promise<Step> {
    const { store, teamhub, log, handles } = this.#options;
    this.#recordSelfHandle(message.destination_caller_id);
    if (message.is_from_me === false) await this.#ensureLocalHandlesLoaded();
    const admission = admitInbound(message, handles, this.#knownSelfHandles());
    const code = this.#options.pairing?.code();
    const pairedHandle =
      !admission.accept && admission.reason === "unknown_sender" && code
        ? pairingSender(message, code)
        : undefined;
    if (
      !pairedHandle &&
      code &&
      !admission.accept &&
      admission.reason === "unknown_sender"
    )
      // Why a text from an unknown handle did not pair, without its content.
      log.info("imessage.pairing_not_matched", {
        rowid: message.id,
        text: message.text?.trim() ? "without_code" : "empty",
      });
    if (pairedHandle) {
      const chat = await this.#chatInfo(
        typeof message.chat_id === "number" ? message.chat_id : undefined,
      );
      if (chat === "failed") return "retry";
      // Messages names this Mac's own aliases in the chat; the same check as
      // an ordinary inbound text keeps them from pairing.
      this.#recordSelfHandle(chat?.accountLogin);
      this.#recordSelfHandle(chat?.lastAddressedHandle);
      const self = this.#knownSelfHandles();
      const chatPeer = normalizeAccountHandle(
        chat?.identifier ?? message.chat_identifier,
      );
      const fromThisAccount =
        self.has(pairedHandle) ||
        (chatPeer !== undefined && self.has(chatPeer));
      if (chat?.service?.toLowerCase() === "imessage" && !fromThisAccount) {
        // The pairing text only proves the handle; it is not a Message.
        log.info("imessage.pairing_received", {});
        await this.#sendPairedGreeting(
          typeof message.chat_id === "number" ? message.chat_id : undefined,
          pairedHandle,
        );
        store.update({ rowid: message.id });
        this.#options.pairing!.paired(pairedHandle);
        return "done";
      }
    }
    if (!admission.accept) {
      if (admission.reason === "from_me") {
        this.#matchOutboundEcho(message);
      } else if (
        admission.reason === "self_account" &&
        typeof message.chat_id === "number"
      ) {
        this.#markSelfChat(message.chat_id);
      }
      log.info("imessage.inbound_skipped", {
        rowid: message.id,
        reason: admission.reason,
      });
      store.update({ rowid: message.id });
      return "done";
    }
    const chat = await this.#chatInfo(admission.chatId);
    if (chat === "failed") return "retry";
    this.#recordSelfHandle(chat?.accountLogin);
    this.#recordSelfHandle(chat?.lastAddressedHandle);
    const sender = normalizeAccountHandle(
      message.sender?.trim() ? message.sender : message.chat_identifier,
    );
    const chatPeer = normalizeAccountHandle(
      chat?.identifier ?? message.chat_identifier,
    );
    const self = this.#knownSelfHandles();
    if ((sender && self.has(sender)) || (chatPeer && self.has(chatPeer))) {
      if (admission.chatId !== undefined) this.#markSelfChat(admission.chatId);
      log.info("imessage.inbound_skipped", {
        rowid: message.id,
        reason: "self_account",
      });
      store.update({ rowid: message.id });
      return "done";
    }
    if (chat?.service?.toLowerCase() !== "imessage") {
      // SMS and other services are not end-to-end iMessage; only iMessage
      // chats reach Another Me.
      log.info("imessage.inbound_skipped", {
        rowid: message.id,
        reason: "not_imessage",
      });
      store.update({ rowid: message.id });
      return "done";
    }
    const done = (): Step => {
      store.update({
        rowid: message.id,
        ...(admission.chatId !== undefined
          ? { replyChatId: admission.chatId }
          : {}),
      });
      return "done";
    };
    const pending = store.get().pendingCard;
    if (
      pending &&
      admission.text &&
      admission.attachments.length === 0 &&
      !admission.replyToGuid &&
      (!("chatId" in pending.chatTarget) ||
        pending.chatTarget.chatId === admission.chatId)
    ) {
      const outcome = advancePendingCard(
        toPendingCardState(pending),
        admission.text,
        cardHints(this.#options.t),
      );
      if (outcome.action === "next_question") {
        store.update({
          pendingCard: toStoredPendingCard(
            outcome.nextState,
            pending.chatTarget,
            pending.messageId,
          ),
        });
        for (const chunk of imessageChunks(outcome.nextPrompt)) {
          await this.#sendOne(pending.chatTarget, chunk);
        }
        return done();
      }
      if (outcome.action === "submit_question") {
        const step = await this.#submitDecision(pending, {
          expected_version: outcome.version,
          decision: "submit",
          answers: cloneAnswers(outcome.answers),
        });
        return step === "done" ? done() : step;
      }
      if (outcome.action === "decide_approval") {
        const step = await this.#submitDecision(pending, {
          expected_version: outcome.version,
          decision: outcome.decision,
        });
        return step === "done" ? done() : step;
      }
    }
    const attachmentUploadIds: string[] = [];
    if (admission.attachments.length > 0 && teamhub.uploadAttachment) {
      for (let index = 0; index < admission.attachments.length; index += 1) {
        const item = admission.attachments[index]!;
        const bytes = await this.#readAttachment(
          item.path,
          MAX_INBOUND_ATTACHMENT_BYTES,
        );
        if (!bytes) {
          log.warn("imessage.inbound_attachment_unreadable", {
            rowid: message.id,
          });
          continue;
        }
        const uploaded = await teamhub.uploadAttachment(this.#roomId!, {
          idempotencyKey: inboundAttachmentIdempotencyKey(message, index),
          filename: item.filename,
          ...(item.mediaType ? { mediaType: item.mediaType } : {}),
          bytes,
        });
        if (uploaded.ok) {
          attachmentUploadIds.push(uploaded.value.uploadId);
          continue;
        }
        const step = this.#rejected(uploaded);
        if (step !== "done") return step;
        log.warn("imessage.inbound_attachment_rejected", {
          rowid: message.id,
          status: uploaded.status,
          code: uploaded.code,
        });
      }
    }
    if (!admission.text && attachmentUploadIds.length === 0) {
      log.info("imessage.inbound_skipped", {
        rowid: message.id,
        reason: "attachments_unavailable",
      });
      return done();
    }
    const contextMessageId =
      admission.replyToGuid || admission.replyToText
        ? await this.#resolveReplyContextMessageId(
            admission.replyToGuid,
            admission.replyToText,
          )
        : undefined;
    const postWithContext = (withContext: boolean) => {
      const options =
        attachmentUploadIds.length > 0 || (withContext && contextMessageId)
          ? {
              ...(attachmentUploadIds.length > 0
                ? { attachmentUploadIds }
                : {}),
              ...(withContext && contextMessageId
                ? { contextMessageIds: [contextMessageId] }
                : {}),
            }
          : undefined;
      return options
        ? teamhub.postMessage(
            this.#roomId!,
            inboundIdempotencyKey(message),
            admission.text,
            options,
          )
        : teamhub.postMessage(
            this.#roomId!,
            inboundIdempotencyKey(message),
            admission.text,
          );
    };
    let result = await postWithContext(true);
    if (!result.ok && result.status === 400 && contextMessageId) {
      // Drop stale or oversized context references instead of skipping the message.
      result = await postWithContext(false);
    }
    if (result.ok) {
      this.#rememberMessageRef(message.guid, result.value?.messageId);
      log.info("imessage.inbound_posted", {
        rowid: message.id,
        attachments: attachmentUploadIds.length || undefined,
      });
      return done();
    }
    const step = this.#rejected(result);
    if (step !== "done") return step;
    log.warn("imessage.inbound_rejected", {
      rowid: message.id,
      status: result.status,
      code: result.code,
    });
    // A Message TeamHub refuses must not hold up the ones behind it.
    store.update({ rowid: message.id });
    return "done";
  }

  async #chatInfo(
    chatId: number | undefined,
  ): Promise<IMsgChatInfo | undefined | "failed"> {
    if (chatId === undefined) return undefined;
    if (this.#chats.has(chatId)) return this.#chats.get(chatId);
    try {
      const info = this.#options.transport.chatInfo
        ? await this.#options.transport.chatInfo(chatId)
        : { service: await this.#options.transport.chatService(chatId) };
      this.#chats.set(chatId, info);
      return info;
    } catch {
      this.#options.log.warn("imessage.chat_lookup_failed", {});
      return "failed";
    }
  }

  #rejected(result: Extract<TeamHubResult<unknown>, { ok: false }>): Step {
    if (result.status === 401) {
      this.#signedOut();
      return "blocked";
    }
    return retryable(result.status) ? "retry" : "done";
  }

  async #submitDecision(
    pending: PendingCard,
    body: TeamHubDecisionRequest,
  ): Promise<Step> {
    const { store, teamhub, log } = this.#options;
    const result = await teamhub.decide(pending.decisionId, body);
    if (result.ok) {
      log.info("imessage.card_answered", { decision_id: pending.decisionId });
      store.update({ pendingCard: null });
      return "done";
    }
    const step = this.#rejected(result);
    if (step !== "done") return step;
    store.update({ pendingCard: null });
    log.warn("imessage.card_answer_rejected", {
      decision_id: pending.decisionId,
      status: result.status,
      code: result.code,
    });
    const { t } = this.#options;
    const link = this.#chatLink();
    const failText =
      result.status === 409
        ? t(m.answerChanged)
        : isReachableExternalUrl(link)
          ? t(m.answerFailed, { link })
          : t(m.answerFailedInApp);
    await this.#sendOne(pending.chatTarget, failText);
    return "done";
  }

  #chatLink(): string {
    return (this.#roomId && this.#options.chatUrl(this.#roomId)) || "Linger";
  }

  #documentLink(documentId: string): string {
    return this.#options.documentUrl?.(documentId) || this.#chatLink();
  }
}

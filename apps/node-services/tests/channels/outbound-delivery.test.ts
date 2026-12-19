import { createJsonLogger } from "@linger/service-kit/node";
import { describe, expect, it, vi } from "vitest";

import type {
  ChannelAdapter,
  OutboundChannelMedia,
  OutboundChannelMessage,
  SendOutcome,
} from "../../src/channels/adapter.js";
import {
  deliverChannelEvent,
  type OutboundRunnerState,
} from "../../src/channels/outbound-delivery.js";
import type {
  ChannelsTeamHubClient,
  InternalIMChannelOutboundEvent,
  InternalIMChannelStatusReport,
} from "../../src/channels/teamhub-client.js";

interface LoggedEvent {
  readonly level: string;
  readonly event: string;
  readonly [key: string]: unknown;
}

function testLogger(logs: LoggedEvent[]) {
  return createJsonLogger({
    service: "test",
    write: (line) => logs.push(JSON.parse(line) as LoggedEvent),
  });
}

function makeTeamHub(
  reports: InternalIMChannelStatusReport[],
  reportOutcomes: boolean[] = [],
  downloadedBytes?: Uint8Array,
): ChannelsTeamHubClient {
  return {
    async listEnabledBindings() {
      return [];
    },
    async reportStatus(_bindingId, report) {
      reports.push(report);
      return reportOutcomes.shift() ?? true;
    },
    async ingestInbound() {
      return {
        ok: true,
        value: { accepted: true, kind: "message", room_id: "room_1" },
      };
    },
    async listOutbound() {
      return undefined;
    },
    async downloadDocument() {
      return downloadedBytes
        ? {
            bytes: downloadedBytes,
            filename: "report.md",
            mediaType: "text/markdown",
          }
        : undefined;
    },
  };
}

function makeAdapter(
  textOutcomes: SendOutcome[] = [],
  mediaOutcomes: SendOutcome[] = [],
  maxTextChars = 3800,
) {
  const sent: OutboundChannelMessage[] = [];
  const sentMedia: OutboundChannelMedia[] = [];
  const adapter: ChannelAdapter = {
    provider: "wechat",
    capabilities: { maxTextChars, supportsTyping: false },
    async start() {},
    async sendText(message) {
      sent.push(message);
      return textOutcomes.shift() ?? { ok: true };
    },
    async sendMedia(media) {
      sentMedia.push(media);
      return mediaOutcomes.shift() ?? { ok: true };
    },
  };
  return { adapter, sent, sentMedia };
}

function makeRunner(adapter: ChannelAdapter): OutboundRunnerState {
  return {
    bindingId: "binding_1",
    adapter,
    roomId: "room_1",
    anotherMeActorId: "another_me",
    humanActorId: "human",
    outboundSeq: 10,
    pendingCard: undefined,
  };
}

function event(
  overrides: Partial<InternalIMChannelOutboundEvent> = {},
): InternalIMChannelOutboundEvent {
  return {
    room_seq: 11,
    event_type: "message_created",
    message_id: "message_11",
    author_actor_id: "another_me",
    message_kind: "conversation",
    raw_message: "hello",
    ...overrides,
  };
}

describe("deliverChannelEvent", () => {
  it("keeps the watermark behind a transient send failure and commits after a later success", async () => {
    const reports: InternalIMChannelStatusReport[] = [];
    const logs: LoggedEvent[] = [];
    const { adapter, sent } = makeAdapter([
      {
        ok: false,
        retryable: true,
        errorCode: "WECHAT_NETWORK_ERROR",
      },
      {
        ok: false,
        retryable: true,
        errorCode: "WECHAT_NETWORK_ERROR",
      },
      { ok: true },
    ]);
    const runner: OutboundRunnerState = {
      bindingId: "binding_1",
      adapter,
      roomId: "room_1",
      anotherMeActorId: "another_me",
      humanActorId: "human",
      outboundSeq: 10,
      pendingCard: undefined,
    };
    const ctx = {
      teamHub: makeTeamHub(reports),
      logger: testLogger(logs),
      setTypingBestEffort: vi.fn(),
    };

    await expect(
      deliverChannelEvent(runner, event(), ctx, "room_1"),
    ).resolves.toMatchObject({
      handled: false,
      failure: {
        retryable: true,
        errorCode: "WECHAT_NETWORK_ERROR",
      },
    });
    expect(runner.outboundSeq).toBe(10);
    expect(reports.some((report) => report.outbound_room_seq === 11)).toBe(
      false,
    );
    expect(sent).toHaveLength(2);

    await expect(
      deliverChannelEvent(runner, event(), ctx, "room_1"),
    ).resolves.toEqual({ handled: true });
    expect(runner.outboundSeq).toBe(11);
    expect(sent).toHaveLength(3);
    expect(reports.at(-1)).toMatchObject({
      outbound_room_id: "room_1",
      outbound_room_seq: 11,
      touch_outbound: true,
    });
  });

  it("does not skip the second chunk when the first chunk was delivered", async () => {
    const reports: InternalIMChannelStatusReport[] = [];
    const logs: LoggedEvent[] = [];
    const { adapter } = makeAdapter(
      [
        { ok: true },
        {
          ok: false,
          retryable: false,
          errorCode: "WECHAT_SEND_REJECTED",
        },
      ],
      [],
      5,
    );
    const runner: OutboundRunnerState = {
      bindingId: "binding_1",
      adapter,
      roomId: "room_1",
      anotherMeActorId: "another_me",
      humanActorId: "human",
      outboundSeq: 10,
      pendingCard: undefined,
    };
    const ctx = {
      teamHub: makeTeamHub(reports),
      logger: testLogger(logs),
      setTypingBestEffort: vi.fn(),
    };

    await expect(
      deliverChannelEvent(
        runner,
        event({ raw_message: "abcdefghij" }),
        ctx,
        "room_1",
      ),
    ).resolves.toMatchObject({
      handled: false,
      failure: {
        retryable: false,
        errorCode: "WECHAT_SEND_REJECTED",
      },
    });
    expect(runner.outboundSeq).toBe(10);
    expect(reports.some((report) => report.outbound_room_seq === 11)).toBe(
      false,
    );
  });

  it("logs why a non-AnotherMe event was intentionally skipped", async () => {
    const reports: InternalIMChannelStatusReport[] = [];
    const logs: LoggedEvent[] = [];
    const { adapter, sent } = makeAdapter();
    const runner: OutboundRunnerState = {
      bindingId: "binding_1",
      adapter,
      roomId: "room_1",
      anotherMeActorId: "another_me",
      humanActorId: "human",
      outboundSeq: 10,
      pendingCard: undefined,
    };
    const ctx = {
      teamHub: makeTeamHub(reports),
      logger: testLogger(logs),
      setTypingBestEffort: vi.fn(),
    };

    await expect(
      deliverChannelEvent(
        runner,
        event({
          author_actor_id: "another_agent",
          message_kind: "tool_result",
          raw_message: "internal",
        }),
        ctx,
        "room_1",
      ),
    ).resolves.toEqual({ handled: true });
    expect(sent).toHaveLength(0);
    expect(reports).toContainEqual({
      outbound_room_id: "room_1",
      outbound_room_seq: 11,
    });
    expect(logs).toContainEqual(
      expect.objectContaining({
        level: "info",
        event: "channels.outbound_skipped",
        binding_id: "binding_1",
        room_seq: 11,
        author_actor_id: "another_agent",
        message_kind: "tool_result",
        reason: "unsupported_message_kind",
      }),
    );
  });

  it("keeps the watermark behind a failed document fallback and carries provider diagnostics", async () => {
    const reports: InternalIMChannelStatusReport[] = [];
    const logs: LoggedEvent[] = [];
    const { adapter } = makeAdapter(
      [
        { ok: true },
        {
          ok: false,
          retryable: false,
          errorCode: "WECHAT_SEND_REJECTED",
          diagnostics: { ret: 7, errcode: 9, errmsg: "fallback rejected" },
        },
      ],
      [
        {
          ok: false,
          retryable: false,
          errorCode: "WECHAT_SEND_REJECTED",
          diagnostics: { ret: 3, errcode: 4, errmsg: "media rejected" },
        },
      ],
    );
    const runner: OutboundRunnerState = {
      bindingId: "binding_1",
      adapter,
      roomId: "room_1",
      anotherMeActorId: "another_me",
      humanActorId: "human",
      outboundSeq: 10,
      pendingCard: undefined,
    };
    const ctx = {
      teamHub: makeTeamHub(reports, [], new Uint8Array([1, 2, 3])),
      logger: testLogger(logs),
      setTypingBestEffort: vi.fn(),
    };

    await expect(
      deliverChannelEvent(
        runner,
        event({
          documents: [{ document_id: "document_1", filename: "report.md" }],
        }),
        ctx,
        "room_1",
      ),
    ).resolves.toMatchObject({
      handled: false,
      failure: {
        retryable: false,
        errorCode: "WECHAT_SEND_REJECTED",
        diagnostics: {
          ret: 7,
          errcode: 9,
          errmsg: "fallback rejected",
        },
      },
    });
    expect(runner.outboundSeq).toBe(10);
    expect(reports.some((report) => report.outbound_room_seq === 11)).toBe(
      false,
    );
    expect(logs).toContainEqual(
      expect.objectContaining({
        event: "channels.outbound_document_send_failed",
        ret: 3,
        errcode: 4,
        errmsg: "media rejected",
      }),
    );
  });

  it("retries the post-delivery watermark report once after a transient failure", async () => {
    const reports: InternalIMChannelStatusReport[] = [];
    const logs: LoggedEvent[] = [];
    const { adapter, sent } = makeAdapter();
    const runner = makeRunner(adapter);
    const ctx = {
      teamHub: makeTeamHub(reports, [false, true]),
      logger: testLogger(logs),
      setTypingBestEffort: vi.fn(),
    };

    await expect(
      deliverChannelEvent(runner, event(), ctx, "room_1"),
    ).resolves.toEqual({ handled: true });
    expect(sent).toHaveLength(1);
    expect(reports).toHaveLength(2);
    expect(reports[0]).toMatchObject({
      outbound_room_id: "room_1",
      outbound_room_seq: 11,
    });
    expect(runner.outboundSeq).toBe(11);
    expect(logs).not.toContainEqual(
      expect.objectContaining({
        event: "channels.outbound_watermark_commit_failed",
      }),
    );
  });

  it("keeps the watermark behind a persistent post-delivery report failure", async () => {
    const reports: InternalIMChannelStatusReport[] = [];
    const logs: LoggedEvent[] = [];
    const { adapter } = makeAdapter();
    const runner = makeRunner(adapter);
    const ctx = {
      teamHub: makeTeamHub(reports, [false, false]),
      logger: testLogger(logs),
      setTypingBestEffort: vi.fn(),
    };

    await expect(
      deliverChannelEvent(runner, event(), ctx, "room_1"),
    ).resolves.toEqual({ handled: false });
    expect(reports).toHaveLength(2);
    expect(runner.outboundSeq).toBe(10);
    expect(logs).toContainEqual(
      expect.objectContaining({
        level: "warn",
        event: "channels.outbound_watermark_commit_failed",
        binding_id: "binding_1",
        room_seq: 11,
      }),
    );
  });

  it("does not log a commit failure when a concurrent room switch wins", async () => {
    const reports: InternalIMChannelStatusReport[] = [];
    const logs: LoggedEvent[] = [];
    const { adapter } = makeAdapter();
    const runner = makeRunner(adapter);
    const teamHub = {
      ...makeTeamHub(reports),
      async reportStatus(
        _bindingId: string,
        report: InternalIMChannelStatusReport,
      ) {
        reports.push(report);
        runner.roomId = "room_new";
        return true;
      },
    };
    const ctx = {
      teamHub,
      logger: testLogger(logs),
      setTypingBestEffort: vi.fn(),
    };

    await expect(
      deliverChannelEvent(runner, event(), ctx, "room_1"),
    ).resolves.toEqual({ handled: false });
    expect(logs).not.toContainEqual(
      expect.objectContaining({
        event: "channels.outbound_watermark_commit_failed",
      }),
    );
  });

  it("keeps a live pending card in the final report when trailing documents precede a room-watermark switch", async () => {
    const reports: InternalIMChannelStatusReport[] = [];
    const logs: LoggedEvent[] = [];
    const { adapter } = makeAdapter();
    const runner = makeRunner(adapter);
    const ctx = {
      teamHub: makeTeamHub(reports, [], new Uint8Array([1, 2, 3])),
      logger: testLogger(logs),
      setTypingBestEffort: vi.fn(),
    };

    await expect(
      deliverChannelEvent(
        runner,
        event({
          raw_message: "Review this document.",
          card: {
            card_type: "personal_notice",
            intent: "decision_requested",
            decision_id: "dec_doc",
            version: 1,
            kind: "runtime_permission",
            title: "Run export",
            status: "pending",
            decision_owner: {
              id: "human",
              kind: "human",
              display_name: "Me",
            },
          },
          documents: [{ document_id: "doc_1", filename: "brief.pdf" }],
        }),
        ctx,
        "room_1",
      ),
    ).resolves.toEqual({ handled: true });

    const finalReport = reports.find(
      (report) => report.outbound_room_seq === 11,
    );
    expect(finalReport).toMatchObject({
      outbound_room_id: "room_1",
      outbound_room_seq: 11,
      pending_card: { decisionId: "dec_doc" },
    });
  });
});

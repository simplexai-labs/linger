import type { JsonLogger } from "@linger/service-kit/node";
import { describe, expect, it, vi } from "vitest";

import type { ChannelAdapter } from "../../src/channels/adapter.js";
import {
  deliverChannelEvent,
  type OutboundDeliveryContext,
  type OutboundRunnerState,
} from "../../src/channels/outbound-delivery.js";
import type {
  ChannelsTeamHubClient,
  InternalIMChannelOutboundEvent,
} from "../../src/channels/teamhub-client.js";

function deliveryFixture() {
  const log = vi.fn<JsonLogger["log"]>();
  const logger: JsonLogger = { log, child: () => logger };
  const reportStatus = vi
    .fn<ChannelsTeamHubClient["reportStatus"]>()
    .mockResolvedValue(true);
  const sendText = vi
    .fn<ChannelAdapter["sendText"]>()
    .mockResolvedValue({ ok: true });
  const adapter: ChannelAdapter = {
    provider: "wechat",
    capabilities: { maxTextChars: 3800, supportsTyping: false },
    async start() {},
    sendText,
  };
  const teamHub: ChannelsTeamHubClient = {
    async listEnabledBindings() {
      return [];
    },
    reportStatus,
    async ingestInbound() {
      throw new Error("Unexpected inbound call during outbound delivery");
    },
    async listOutbound() {
      return undefined;
    },
  };
  const runner: OutboundRunnerState = {
    bindingId: "binding_1",
    adapter,
    roomId: "room_1",
    anotherMeActorId: "actor_another_me",
    humanActorId: "actor_human",
    outboundSeq: 10,
    pendingCard: undefined,
  };
  const ctx: OutboundDeliveryContext = {
    teamHub,
    logger,
    setTypingBestEffort: vi.fn(),
  };
  const event: InternalIMChannelOutboundEvent = {
    room_seq: 11,
    event_type: "message_created",
    message_id: "message_11",
    author_actor_id: "actor_human",
    message_kind: "conversation",
    raw_message: "Private message body",
  };
  return { runner, ctx, event, reportStatus, sendText, log };
}

describe("outbound event skip diagnostics", () => {
  it.each([
    ["actor_human", "conversation", "author_not_another_me"],
    ["actor_other_agent", "conversation", "author_not_another_me"],
    ["actor_another_me", "system", "non_conversation_message"],
  ])(
    "reports the skip reason for %s / %s after committing the watermark",
    async (authorActorId, messageKind, reason) => {
      const { runner, ctx, event, reportStatus, sendText, log } =
        deliveryFixture();
      event.author_actor_id = authorActorId;
      event.message_kind = messageKind;
      reportStatus.mockImplementation(async () => {
        expect(runner.outboundSeq).toBe(10);
        expect(log).not.toHaveBeenCalled();
        return true;
      });

      expect(await deliverChannelEvent(runner, event, ctx)).toBe(true);
      expect(reportStatus).toHaveBeenCalledExactlyOnceWith("binding_1", {
        outbound_room_id: "room_1",
        outbound_room_seq: 11,
      });
      expect(runner.outboundSeq).toBe(11);
      expect(sendText).not.toHaveBeenCalled();
      expect(log).toHaveBeenCalledExactlyOnceWith(
        "info",
        "channels.outbound_skipped",
        {
          binding_id: "binding_1",
          room_id: "room_1",
          room_seq: 11,
          event_type: "message_created",
          message_id: "message_11",
          author_actor_id: authorActorId,
          message_kind: messageKind,
          reason,
        },
      );
      expect(JSON.stringify(log.mock.calls)).not.toContain(event.raw_message);

      expect(await deliverChannelEvent(runner, event, ctx)).toBe(true);
      expect(reportStatus).toHaveBeenCalledTimes(1);
      expect(log).toHaveBeenCalledTimes(1);
    },
  );

  it("records absent optional metadata as null without including message contents", async () => {
    const { runner, ctx, log } = deliveryFixture();
    expect(
      await deliverChannelEvent(
        runner,
        { room_seq: 11, event_type: "message_created" },
        ctx,
      ),
    ).toBe(true);
    expect(log).toHaveBeenCalledWith(
      "info",
      "channels.outbound_skipped",
      expect.objectContaining({
        message_id: null,
        author_actor_id: null,
        message_kind: null,
        reason: "author_not_another_me",
      }),
    );
  });

  it.each(["rejected status report", "room switch"])(
    "does not report a completed skip after a %s",
    async (failure) => {
      const { runner, ctx, event, reportStatus, sendText, log } =
        deliveryFixture();
      reportStatus.mockImplementation(async () => {
        if (failure === "room switch") runner.roomId = "room_2";
        return failure !== "rejected status report";
      });

      expect(await deliverChannelEvent(runner, event, ctx)).toBe(false);
      expect(runner.outboundSeq).toBe(10);
      expect(sendText).not.toHaveBeenCalled();
      expect(log).not.toHaveBeenCalled();
    },
  );

  it("still delivers an eligible Another Me conversation without a skip log", async () => {
    const { runner, ctx, event, sendText, log } = deliveryFixture();
    event.author_actor_id = runner.anotherMeActorId;

    expect(await deliverChannelEvent(runner, event, ctx)).toBe(true);
    expect(sendText).toHaveBeenCalledExactlyOnceWith({
      text: "Private message body",
      roomSeq: 11,
      teamHubMessageId: "message_11",
    });
    expect(runner.outboundSeq).toBe(11);
    expect(log).not.toHaveBeenCalled();
  });
});

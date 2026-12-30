import { createWeChatPlugin } from "../../src/channels/providers/wechat-plugin.js";
import { readBoundedBytes } from "@linger/service-kit/channel-bridge";
import { createJsonLogger } from "@linger/service-kit/node";
import { describe, expect, it, vi } from "vitest";

import type {
  AdapterRunContext,
  ChannelAdapter,
  ChannelProvider,
  OutboundChannelMedia,
  OutboundChannelMessage,
  SendOutcome,
  SendPreflight,
} from "../../src/channels/adapter.js";
import {
  LocalChannelPairings,
  localChannelAdapter,
  type ChannelExchange,
} from "../../src/channels/local-channel.js";
import { startChannelsService } from "../../src/channels/service.js";
import { ChannelSupervisor } from "../../src/channels/supervisor.js";
import {
  HttpChannelsTeamHubClient,
  type ChannelsTeamHubClient,
  type DecisionOpenState,
  type DecisionSubmitOutcome,
  type DownloadedChannelDocument,
  type InternalIMChannelBinding,
  type InternalIMChannelDecisionRequest,
  type InternalIMChannelInboundRequest,
  type InternalIMChannelOutboundPage,
  type InternalIMChannelStatusReport,
} from "../../src/channels/teamhub-client.js";
import { startHttpHost } from "../../src/http-host.js";

it("serves legacy provider-only pairing and the new catalog on the same Channels deployment", async () => {
  const http = await startHttpHost({ host: "127.0.0.1", port: 0 });
  const handle = await startChannelsService({
    http,
    logger: silentLogger(),
    config: {
      teamHubBaseUrl: "http://127.0.0.1:1",
      teamHubCredential: undefined,
      managementCredential: "test-channel-token",
    },
    fetchImpl: async () =>
      Response.json({
        qrcode: "test",
        qrcode_img_content: "https://example.org/qr",
      }),
  });
  try {
    const headers = {
      authorization: "Bearer test-channel-token",
      "content-type": "application/json",
    };
    const base = http.url + "/v1/channels";
    const start = await fetch(base + "/pairings", {
      headers,
      method: "POST",
      body: JSON.stringify({ provider: "wechat" }),
    });
    expect(start.status).toBe(201);
    expect(await start.json()).toMatchObject({
      status: "waiting_scan",
      qr_code_url: "https://example.org/qr",
    });
    const catalog = await fetch(base + "/plugins", { headers });
    expect(catalog.status).toBe(200);
    expect(await catalog.json()).toContainEqual(
      expect.objectContaining({ id: "wechat", pairing_hint: "scan" }),
    );
  } finally {
    await handle.stop();
    await http.close();
  }
});

function silentLogger() {
  return createJsonLogger({ service: "test", write: () => {} });
}

class FakeAdapter implements ChannelAdapter {
  readonly provider: ChannelProvider = "wechat";
  readonly capabilities: ChannelAdapter["capabilities"] = {
    maxTextChars: 3800,
    supportsTyping: true,
  };
  readonly sent: OutboundChannelMessage[] = [];
  readonly sentMedia: OutboundChannelMedia[] = [];
  readonly typing: boolean[] = [];
  preflight: SendPreflight = { ok: true };
  sendTextOutcome: SendOutcome = { ok: true };
  sendMediaOutcome: SendOutcome = { ok: true };
  formatText?: (markdown: string) => string;
  ctx: AdapterRunContext | undefined;
  crashOnStart = false;
  stopGate?: Promise<void>;

  canSend(): SendPreflight {
    return this.preflight;
  }

  async start(ctx: AdapterRunContext): Promise<void> {
    this.ctx = ctx;
    if (this.crashOnStart) {
      throw new Error("boom");
    }
    await new Promise<void>((resolve) => {
      if (ctx.signal.aborted) resolve();
      else
        ctx.signal.addEventListener("abort", () => resolve(), { once: true });
    });
    if (this.stopGate) {
      await this.stopGate;
    }
  }

  async sendText(message: OutboundChannelMessage): Promise<SendOutcome> {
    this.sent.push(message);
    return this.sendTextOutcome;
  }

  async sendMedia(media: OutboundChannelMedia): Promise<SendOutcome> {
    this.sentMedia.push(media);
    return this.sendMediaOutcome;
  }

  async setTyping(active: boolean): Promise<void> {
    this.typing.push(active);
  }
}

function makeBinding(
  overrides: Partial<InternalIMChannelBinding> = {},
): InternalIMChannelBinding {
  return {
    id: "imc_1",
    tenant_id: "ten_1",
    account_id: "acc_1",
    human_actor_id: "act_human",
    provider: "wechat",
    enabled: true,
    credentials: { bot_token: "tok" },
    config: { remote_user_id: "u@im.wechat" },
    adapter_state: {},
    another_me_actor_id: "act_am",
    another_me_room_id: "room_1",
    outbound_room_id: "room_1",
    outbound_room_seq: 10,
    runtime_status: "connected",
    ...overrides,
  };
}

describe("ChannelSupervisor", () => {
  it("preserves an active pending card across follow-up text and steps multi-question cards through channel-bridge", async () => {
    const adapter = new FakeAdapter();
    const reports: InternalIMChannelStatusReport[] = [];
    const inbounds: InternalIMChannelInboundRequest[] = [];
    const decisions: Array<{
      decisionId: string;
      req: InternalIMChannelDecisionRequest;
    }> = [];
    let decisionOpenState: DecisionOpenState = "open";
    let decideOutcome: DecisionSubmitOutcome = "ok";

    let outboundPage: InternalIMChannelOutboundPage = {
      room_id: "room_1",
      another_me_actor_id: "act_am",
      human_actor_id: "act_human",
      latest_room_seq: 10,
      has_more: false,
      items: [],
    };

    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        return [makeBinding()];
      },
      async reportStatus(_id, report) {
        reports.push(report);
        return true;
      },
      async ingestInbound(_id, req) {
        inbounds.push(req);
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: "room_1" },
        };
      },
      async checkDecisionOpen() {
        return decisionOpenState;
      },
      async decideCard(_id, decisionId, req) {
        decisions.push({ decisionId, req });
        return decideOutcome;
      },
      async listOutbound(_id, afterSeq) {
        return {
          ...outboundPage,
          items: outboundPage.items.filter((ev) => ev.room_seq > afterSeq),
        };
      },
    };

    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    await supervisor.reconcile();

    // Deliver a 2-question card followed immediately by an Agent follow-up message.
    outboundPage = {
      room_id: "room_1",
      another_me_actor_id: "act_am",
      human_actor_id: "act_human",
      latest_room_seq: 12,
      has_more: false,
      items: [
        {
          room_seq: 11,
          event_type: "message_created",
          message_id: "m_11",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          raw_message: "Quick questions",
          card: {
            kind: "question",
            status: "pending",
            title: "Trip",
            decision_id: "dec_multi",
            version: 1,
            decision_owner: { id: "act_human" },
            question: {
              questions: [
                {
                  id: "q1",
                  prompt: "City?",
                  input: "radio",
                  options: [
                    { id: "opt_tyo", label: "Tokyo" },
                    { id: "opt_osa", label: "Osaka" },
                  ],
                },
                {
                  id: "q2",
                  prompt: "Days?",
                  input: "radio",
                  options: [
                    { id: "opt_3", label: "3 days" },
                    { id: "opt_5", label: "5 days" },
                  ],
                },
              ],
            },
          },
        },
        {
          room_seq: 12,
          event_type: "message_created",
          message_id: "m_12",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          raw_message: "Let me know whenever you are ready!",
        },
      ],
    };

    supervisor.wakeRoom("room_1");
    await new Promise((r) => setTimeout(r, 30));

    // seq 12 follow-up text MUST NOT pass clear_pending_card: true!
    const seq12Commit = reports.find((r) => r.outbound_room_seq === 12);
    expect(seq12Commit?.clear_pending_card).toBeUndefined();

    // User answers Q1 -> supervisor checks decision open and sends Q2 prompt.
    await adapter.ctx!.onInbound({
      externalId: "wx_1",
      senderExternalId: "u@im.wechat",
      text: "1",
      receivedAtMs: Date.now(),
    });
    expect(inbounds).toHaveLength(0);
    expect(adapter.sent.at(-1)?.text).toContain("Trip (2/2)\nDays?");

    // User answers Q2 with free text -> submits full decision to TeamHub.
    await adapter.ctx!.onInbound({
      externalId: "wx_2",
      senderExternalId: "u@im.wechat",
      text: "7 days",
      receivedAtMs: Date.now(),
    });
    expect(decisions).toEqual([
      {
        decisionId: "dec_multi",
        req: {
          expected_version: 1,
          decision: "submit",
          answers: { q1: "opt_tyo", q2: "7 days" },
        },
      },
    ]);

    // Stale question card: free-text reply falls through as normal chat when closed/conflict!
    outboundPage = {
      ...outboundPage,
      latest_room_seq: 13,
      items: [
        {
          room_seq: 13,
          event_type: "message_created",
          message_id: "m_13",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          raw_message: "Old question",
          card: {
            kind: "question",
            status: "pending",
            title: "Old",
            decision_id: "dec_stale",
            version: 1,
            decision_owner: { id: "act_human" },
            question: {
              questions: [
                {
                  id: "q1",
                  prompt: "Confirm?",
                  input: "radio",
                  options: [{ id: "yes", label: "Yes" }],
                },
              ],
            },
          },
        },
      ],
    };
    supervisor.wakeRoom("room_1");
    await new Promise((r) => setTimeout(r, 30));

    decideOutcome = "conflict";
    await adapter.ctx!.onInbound({
      externalId: "wx_3",
      senderExternalId: "u@im.wechat",
      text: "Actually please check my calendar instead",
      receivedAtMs: Date.now(),
    });
    expect(inbounds).toHaveLength(1);
    expect(inbounds[0]!.text).toBe("Actually please check my calendar instead");

    // Stale multi-question card: when checkDecisionOpen reports closed, step 1 falls through as chat.
    outboundPage = {
      ...outboundPage,
      latest_room_seq: 14,
      items: [
        {
          room_seq: 14,
          event_type: "message_created",
          message_id: "m_14",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          raw_message: "Stale multi",
          card: {
            kind: "question",
            status: "pending",
            title: "Stale",
            decision_id: "dec_closed_multi",
            version: 1,
            decision_owner: { id: "act_human" },
            question: {
              questions: [
                {
                  id: "q1",
                  prompt: "A?",
                  input: "radio",
                  options: [{ id: "a", label: "A" }],
                },
                {
                  id: "q2",
                  prompt: "B?",
                  input: "radio",
                  options: [{ id: "b", label: "B" }],
                },
              ],
            },
          },
        },
      ],
    };
    supervisor.wakeRoom("room_1");
    await new Promise((r) => setTimeout(r, 30));

    decisionOpenState = "closed";
    await adapter.ctx!.onInbound({
      externalId: "wx_4",
      senderExternalId: "u@im.wechat",
      text: "Hello after card closed",
      receivedAtMs: Date.now(),
    });
    expect(inbounds).toHaveLength(2);
    expect(inbounds[1]!.text).toBe("Hello after card closed");

    await supervisor.stop();
  });

  it("does not burn outbound_room_seq when pre-flight canSend fails and delivers once ready", async () => {
    const adapter = new FakeAdapter();
    adapter.preflight = {
      ok: false,
      errorCode: "WECHAT_SESSION_COOLDOWN",
      runtimeStatus: "cooldown",
      cooldownSec: 60,
    };
    const reports: InternalIMChannelStatusReport[] = [];
    const outboundPage: InternalIMChannelOutboundPage = {
      room_id: "room_1",
      another_me_actor_id: "act_am",
      human_actor_id: "act_human",
      latest_room_seq: 11,
      has_more: false,
      items: [
        {
          room_seq: 11,
          event_type: "message_created",
          message_id: "m_11",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          raw_message: "Important reply",
        },
      ],
    };

    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        return [makeBinding()];
      },
      async reportStatus(_id, report) {
        reports.push(report);
        return true;
      },
      async ingestInbound() {
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: "room_1" },
        };
      },
      async listOutbound(_id, afterSeq) {
        return {
          ...outboundPage,
          items: outboundPage.items.filter((ev) => ev.room_seq > afterSeq),
        };
      },
    };

    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    await supervisor.reconcile();
    await new Promise((r) => setTimeout(r, 30));

    // Message was NOT burned while in cooldown.
    expect(adapter.sent).toHaveLength(0);
    expect(reports.some((r) => r.outbound_room_seq === 11)).toBe(false);
    expect(reports.some((r) => r.runtime_status === "cooldown")).toBe(true);

    // Cooldown ends -> wake delivers seq 11 cleanly!
    adapter.preflight = { ok: true };
    supervisor.wakeRoom("room_1");
    await new Promise((r) => setTimeout(r, 30));

    expect(adapter.sent.map((m) => m.text)).toEqual(["Important reply"]);
    expect(reports.some((r) => r.outbound_room_seq === 11)).toBe(true);
    await supervisor.stop();
  });

  it("matches quotedText against recent Room messages, throws on failed ingest, queues concurrent reconciles, and restarts crashed runners", async () => {
    const inbounds: InternalIMChannelInboundRequest[] = [];
    const adapters: FakeAdapter[] = [];
    let ingestMode: "ok" | "transient_503" | "permanent_400" = "ok";
    let listCalls = 0;

    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        listCalls += 1;
        await new Promise((r) => setTimeout(r, 10));
        return [makeBinding()];
      },
      async reportStatus() {
        return true;
      },
      async ingestInbound(_id, req) {
        if (ingestMode === "transient_503") {
          return { ok: false, status: 503, retryable: true };
        }
        if (ingestMode === "permanent_400") {
          return { ok: false, status: 400, retryable: false };
        }
        inbounds.push(req);
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: "room_1" },
        };
      },
      async listRecentMessages() {
        return [
          { id: "msg_old", rawMessage: "Alpha" },
          { id: "msg_target", rawMessage: "**Weekly priorities** ready" },
        ];
      },
      async listOutbound() {
        return {
          room_id: "room_1",
          another_me_actor_id: "act_am",
          human_actor_id: "act_human",
          latest_room_seq: 10,
          has_more: false,
          items: [],
        };
      },
    };

    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => {
        const a = new FakeAdapter();
        if (adapters.length === 0) a.crashOnStart = true;
        adapters.push(a);
        return a;
      },
    });

    // Concurrent reconciles execute a queued follow-up pass instead of dropping.
    const r1 = supervisor.reconcile();
    const r2 = supervisor.reconcile();
    await Promise.all([r1, r2]);
    expect(listCalls).toBeGreaterThanOrEqual(2);
    // First adapter crashed on start and was evicted, so follow-up reconcile restarted it.
    expect(adapters.length).toBeGreaterThanOrEqual(2);
    expect(supervisor.activeCount()).toBe(1);

    const active = adapters.at(-1)!;
    await active.ctx!.onInbound({
      externalId: "wx_quote",
      senderExternalId: "u@im.wechat",
      text: "Expand this",
      quotedText: "Weekly priorities ready",
      receivedAtMs: Date.now(),
    });
    expect(inbounds[0]?.context_message_ids).toEqual(["msg_target"]);

    // Transient 5xx ingestInbound throws so the adapter does not advance get_updates_buf.
    ingestMode = "transient_503";
    await expect(
      active.ctx!.onInbound({
        externalId: "wx_fail",
        senderExternalId: "u@im.wechat",
        text: "must retry",
        receivedAtMs: Date.now(),
      }),
    ).rejects.toThrow(/inbound ingest failed/i);

    // Permanent 4xx rejection skips cleanly so one bad message never poison-pills get_updates_buf.
    ingestMode = "permanent_400";
    await expect(
      active.ctx!.onInbound({
        externalId: "wx_400",
        senderExternalId: "u@im.wechat",
        text: "too long or invalid",
        receivedAtMs: Date.now(),
      }),
    ).resolves.toBe(false);

    await supervisor.stop();
  });

  it("delivers outbound documents, propagates cooldown/conflict from sendMedia, and enforces HTTP guards", async () => {
    const adapter = new FakeAdapter();
    const reports: InternalIMChannelStatusReport[] = [];
    const docs = new Map<string, DownloadedChannelDocument>([
      [
        "doc_1",
        {
          filename: "latest.md",
          mediaType: "text/markdown",
          bytes: new TextEncoder().encode("# Notes"),
        },
      ],
    ]);
    let page: InternalIMChannelOutboundPage = {
      room_id: "room_1",
      another_me_actor_id: "act_am",
      human_actor_id: "act_human",
      latest_room_seq: 11,
      has_more: false,
      items: [
        {
          room_seq: 11,
          event_type: "message_created",
          message_id: "msg_doc_1",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          raw_message: "Here is the report.",
          documents: [
            {
              document_id: "doc_1",
              filename: "Q4 Report",
              media_type: "text/markdown",
            },
          ],
        },
      ],
    };
    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        return [makeBinding({ outbound_room_seq: 10 })];
      },
      async reportStatus(_id, report) {
        reports.push(report);
        return true;
      },
      async ingestInbound() {
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: "room_1" },
        };
      },
      async downloadDocument(_id, docId, maxBytes) {
        expect(maxBytes).toBe(50 * 1024 * 1024);
        return docs.get(docId);
      },
      async listOutbound(_id, afterSeq) {
        return {
          ...page,
          items: page.items.filter((ev) => ev.room_seq > afterSeq),
        };
      },
    };
    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    await supervisor.reconcile();
    await new Promise((r) => setTimeout(r, 30));

    // Real outbound document delivery normalizes "latest.md" to readable label "Q4 Report.md".
    expect(adapter.sentMedia).toHaveLength(1);
    expect(adapter.sentMedia[0]?.filename).toBe("Q4 Report.md");
    expect(adapter.sentMedia[0]?.mediaType).toBe("text/markdown");

    // Fatal cooldown from sendMedia stops delivery and reports cooldown without fallback text.
    adapter.sendMediaOutcome = {
      ok: false,
      retryable: false,
      errorCode: "WECHAT_SESSION_COOLDOWN",
      runtimeStatus: "cooldown",
      cooldownSec: 3600,
    };
    const sentBeforeCooldown = adapter.sent.length;
    page = {
      ...page,
      latest_room_seq: 12,
      items: [
        {
          room_seq: 12,
          event_type: "message_created",
          message_id: "msg_doc_2",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          documents: [
            {
              document_id: "doc_1",
              filename: "Q4 Report",
              media_type: "text/markdown",
            },
          ],
        },
      ],
    };
    supervisor.wakeRoom("room_1");
    await new Promise((r) => setTimeout(r, 30));
    expect(adapter.sent.length).toBe(sentBeforeCooldown);
    expect(
      reports.some(
        (r) =>
          r.runtime_status === "cooldown" &&
          r.runtime_error_code === "WECHAT_SESSION_COOLDOWN",
      ),
    ).toBe(true);
    await supervisor.stop();

    const http = await startHttpHost({
      host: "127.0.0.1",
      port: 0,
    });
    const handle = await startChannelsService({
      http,
      logger: silentLogger(),
      config: {
        teamHubBaseUrl: "http://127.0.0.1:1",
        teamHubCredential: undefined,
        managementCredential: "secret-token",
      },
    });
    const base = http.url;

    try {
      // Unauthenticated -> 401
      const unauth = await fetch(`${base}/v1/channels:reconcile`, {
        method: "POST",
      });
      expect(unauth.status).toBe(401);

      // Oversized JSON body -> 413
      const oversized = await fetch(`${base}/v1/channels:wake`, {
        method: "POST",
        headers: {
          authorization: "Bearer secret-token",
          "content-type": "application/json",
        },
        body: JSON.stringify({ room_id: "r".repeat(70 * 1024) }),
      });
      expect(oversized.status).toBe(413);

      // Malformed percent encoding -> 400 (not 500)
      const badPct = await fetch(`${base}/v1/channels/pairings/%E0%A4%A`, {
        method: "GET",
        headers: { authorization: "Bearer secret-token" },
      });
      expect(badPct.status).toBe(400);
    } finally {
      await handle.stop();
      await http.close();
    }

    // HttpChannelsTeamHubClient uses PUT /status and returns boolean.
    const seen: Array<{ url: string; method: string }> = [];
    const client = new HttpChannelsTeamHubClient({
      baseUrl: "http://teamhub.local",
      credential: "cred",
      fetchImpl: vi.fn(async (input, init) => {
        seen.push({ url: String(input), method: init?.method ?? "GET" });
        return new Response(null, { status: 204 });
      }),
    });
    expect(
      await client.reportStatus("imc_1", { runtime_status: "connected" }),
    ).toBe(true);
    expect(seen[0]).toEqual({
      url: "http://teamhub.local/internal/v1/channels/bindings/imc_1/status",
      method: "PUT",
    });

    // readBoundedBytes cancels streams exceeding maxBytes even without Content-Length.
    let cancelled = false;
    const stream = new ReadableStream<Uint8Array>({
      pull(controller) {
        controller.enqueue(new Uint8Array(1024));
      },
      cancel() {
        cancelled = true;
      },
    });
    const tooBig = await readBoundedBytes(new Response(stream), 2048);
    expect(tooBig).toBeUndefined();
    expect(cancelled).toBe(true);
  });

  it("ignores unrelated card_changed events, preserves live pendingCard across reconcile, and clears only on matching CAS card_changed", async () => {
    const adapter = new FakeAdapter();
    const reports: InternalIMChannelStatusReport[] = [];
    const decisions: Array<{
      decisionId: string;
      req: InternalIMChannelDecisionRequest;
    }> = [];
    const inbounds: InternalIMChannelInboundRequest[] = [];

    let outboundPage: InternalIMChannelOutboundPage = {
      room_id: "room_1",
      another_me_actor_id: "act_am",
      human_actor_id: "act_human",
      latest_room_seq: 11,
      has_more: false,
      items: [
        {
          room_seq: 11,
          event_type: "message_created",
          message_id: "msg_active_card",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          card: {
            kind: "runtime_permission",
            status: "pending",
            decision_id: "dec_active",
            version: 1,
            title: "Run command",
            decision_owner: { id: "act_human" },
          },
        },
      ],
    };

    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        // Always returns stale DB snapshot with no pending_card!
        return [makeBinding({ outbound_room_seq: 10 })];
      },
      async reportStatus(_id, report) {
        reports.push(report);
        return true;
      },
      async ingestInbound(_id, req) {
        inbounds.push(req);
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: "room_1" },
        };
      },
      async checkDecisionOpen() {
        return "open";
      },
      async decideCard(_id, decisionId, req) {
        decisions.push({ decisionId, req });
        return "ok";
      },
      async listOutbound(_id, afterSeq) {
        return {
          ...outboundPage,
          items: outboundPage.items.filter((ev) => ev.room_seq > afterSeq),
        };
      },
    };

    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    await supervisor.reconcile();
    await new Promise((r) => setTimeout(r, 30));
    expect(adapter.sent).toHaveLength(1);

    // 1. Concurrent reconcile with stale DB snapshot MUST NOT wipe live pendingCard.
    await supervisor.reconcile();

    // 2. card_changed with no card payload for an unrelated message AND card_changed for
    //    an older decision MUST NOT wipe dec_active.
    outboundPage = {
      room_id: "room_1",
      another_me_actor_id: "act_am",
      human_actor_id: "act_human",
      latest_room_seq: 13,
      has_more: false,
      items: [
        {
          room_seq: 12,
          event_type: "card_changed",
          message_id: "msg_unrelated_task_card",
        },
        {
          room_seq: 13,
          event_type: "card_changed",
          message_id: "msg_old_card",
          card: { decision_id: "dec_old", status: "approved" },
        },
      ],
    };
    supervisor.wakeRoom("room_1");
    await new Promise((r) => setTimeout(r, 30));

    // Report for seq 12 must NOT clear; report for seq 13 must scope CAS to dec_old.
    const seq12 = reports.find((r) => r.outbound_room_seq === 12);
    expect(seq12?.clear_pending_card).toBeUndefined();
    const seq13 = reports.find((r) => r.outbound_room_seq === 13);
    expect(seq13?.clear_pending_card).toBe(true);
    expect(seq13?.clear_pending_card_decision_id).toBe("dec_old");

    // 3. Matching card_changed by message_id (even without card payload) clears dec_active with CAS.
    outboundPage = {
      room_id: "room_1",
      another_me_actor_id: "act_am",
      human_actor_id: "act_human",
      latest_room_seq: 14,
      has_more: false,
      items: [
        {
          room_seq: 14,
          event_type: "card_changed",
          message_id: "msg_active_card",
        },
      ],
    };
    supervisor.wakeRoom("room_1");
    await new Promise((r) => setTimeout(r, 30));

    const seq14 = reports.find((r) => r.outbound_room_seq === 14);
    expect(seq14?.clear_pending_card).toBe(true);
    expect(seq14?.clear_pending_card_decision_id).toBe("dec_active");

    // Subsequent "1" goes to plain chat instead of deciding the already-cleared card.
    await adapter.ctx!.onInbound({
      externalId: "wx_after_clear",
      senderExternalId: "u@im.wechat",
      text: "1",
      receivedAtMs: Date.now(),
    });
    expect(decisions).toHaveLength(0);
    expect(inbounds).toHaveLength(1);
    await supervisor.stop();
  });

  it("caches stop() across stopping()+stop() double calls and isolates bad stored base_url bindings", async () => {
    const adapter = new FakeAdapter();
    let releaseStop!: () => void;
    adapter.stopGate = new Promise<void>((resolve) => {
      releaseStop = resolve;
    });

    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        return [
          makeBinding({
            id: "imc_bad",
            credentials: {
              bot_token: "tok",
              base_url: "https://evil.example/api",
            },
          }),
          makeBinding({ id: "imc_good" }),
        ];
      },
      async reportStatus() {
        return true;
      },
      async ingestInbound() {
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: "room_1" },
        };
      },
      async listOutbound() {
        return {
          room_id: "room_1",
          another_me_actor_id: "act_am",
          human_actor_id: "act_human",
          latest_room_seq: 10,
          has_more: false,
          items: [],
        };
      },
    };

    // Default factory rejects untrusted base_url without aborting reconcile for imc_good.
    const defaultSup = new ChannelSupervisor({
      createAdapter: createWeChatPlugin(
        silentLogger(),
        async () => new Response(null, { status: 503 }),
      ).createAdapter,
      teamHub,
      logger: silentLogger(),
    });
    expect(await defaultSup.reconcile()).toBe(1);
    await defaultSup.stop();

    // Double stop() (stopping() + await stop()) must await runner shutdown instead of returning early.
    const sup = new ChannelSupervisor({
      teamHub: {
        ...teamHub,
        async listEnabledBindings() {
          return [makeBinding({ id: "imc_good" })];
        },
      },
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    await sup.reconcile();
    let secondStopResolved = false;
    void sup.stop();
    const secondStop = sup.stop().then(() => {
      secondStopResolved = true;
    });
    await new Promise((r) => setTimeout(r, 20));
    expect(secondStopResolved).toBe(false);
    releaseStop();
    await secondStop;
    expect(secondStopResolved).toBe(true);
  });

  it("blocks Q2 advancement when Q2 send fails, deduplicates batch replays, retries text+attachment 503, and lets out-of-range numbers pass stale cards", async () => {
    const adapter = new FakeAdapter();
    const reports: InternalIMChannelStatusReport[] = [];
    const decisions: InternalIMChannelDecisionRequest[] = [];
    const inbounds: InternalIMChannelInboundRequest[] = [];
    let decideOutcome: "ok" | "conflict" = "ok";
    let failUpload = false;

    const multiQuestionPending = {
      kind: "question",
      decisionId: "dec_multi",
      version: 1,
      title: "Trip",
      currentIndex: 0,
      answers: {},
      questions: [
        {
          id: "q1",
          prompt: "City?",
          input: "radio",
          options: [
            { id: "tokyo", label: "Tokyo" },
            { id: "paris", label: "Paris" },
          ],
        },
        {
          id: "q2",
          prompt: "Budget?",
          input: "radio",
          options: [
            { id: "low", label: "Low" },
            { id: "high", label: "High" },
          ],
        },
      ],
    };

    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        return [makeBinding({ pending_card: multiQuestionPending })];
      },
      async reportStatus(_id, report) {
        reports.push(report);
        return true;
      },
      async ingestInbound(_id, req) {
        inbounds.push(req);
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: "room_1" },
        };
      },
      async checkDecisionOpen() {
        return "open";
      },
      async decideCard(_id, _decId, req) {
        decisions.push(req);
        return decideOutcome;
      },
      async uploadAttachment() {
        if (failUpload) {
          return { ok: false, status: 503, retryable: true };
        }
        return { ok: true, value: "upl_1" };
      },
      async listOutbound() {
        return {
          room_id: "room_1",
          another_me_actor_id: "act_am",
          human_actor_id: "act_human",
          latest_room_seq: 10,
          has_more: false,
          items: [],
        };
      },
    };

    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    await supervisor.reconcile();

    // 1. Q2 send fails -> throws and MUST NOT persist currentIndex: 1.
    adapter.sendTextOutcome = {
      ok: false,
      retryable: false,
      errorCode: "WECHAT_NETWORK_ERROR",
    };
    await expect(
      adapter.ctx!.onInbound({
        externalId: "wx_q1",
        senderExternalId: "u@im.wechat",
        text: "1",
        receivedAtMs: Date.now(),
      }),
    ).rejects.toThrow(/next question/i);
    expect(reports.some((r) => r.pending_card !== undefined)).toBe(false);

    // 2. Q2 send succeeds -> advances to Q2 with lastExternalId="wx_q1".
    adapter.sendTextOutcome = { ok: true };
    await adapter.ctx!.onInbound({
      externalId: "wx_q1",
      senderExternalId: "u@im.wechat",
      text: "1",
      receivedAtMs: Date.now(),
    });
    expect(
      reports.some(
        (r) =>
          (r.pending_card as { currentIndex?: number; lastExternalId?: string })
            ?.currentIndex === 1 &&
          (r.pending_card as { lastExternalId?: string })?.lastExternalId ===
            "wx_q1",
      ),
    ).toBe(true);

    // 3. Replaying the same wx_q1 in a retried batch MUST NOT submit "1" as Q2!
    await adapter.ctx!.onInbound({
      externalId: "wx_q1",
      senderExternalId: "u@im.wechat",
      text: "1",
      receivedAtMs: Date.now(),
    });
    expect(decisions).toHaveLength(0);

    // 4. Stale card receiving out-of-range numeric message "2026" delivers it as normal chat.
    decideOutcome = "conflict";
    await adapter.ctx!.onInbound({
      externalId: "wx_year",
      senderExternalId: "u@im.wechat",
      text: "2026",
      receivedAtMs: Date.now(),
    });
    expect(inbounds).toHaveLength(1);
    expect(inbounds[0]?.text).toBe("2026");

    // 5. Text + attachment encountering retryable 503 upload error throws instead of dropping the PDF.
    failUpload = true;
    await expect(
      adapter.ctx!.onInbound({
        externalId: "wx_pdf",
        senderExternalId: "u@im.wechat",
        text: "Please summarize this file",
        attachments: [
          {
            filename: "deck.pdf",
            mediaType: "application/pdf",
            bytes: new Uint8Array([1, 2, 3]),
          },
        ],
        receivedAtMs: Date.now(),
      }),
    ).rejects.toThrow(/upload/i);
    expect(inbounds).toHaveLength(1);

    await supervisor.stop();
  });

  it("persists pending_card before trailing document uploads so fast replies are not clobbered and fatal document failures keep the card armed", async () => {
    const adapter = new FakeAdapter();
    const reports: InternalIMChannelStatusReport[] = [];
    let releaseDocDownload: (() => void) | undefined;
    const downloadStarted = new Promise<void>((resolve) => {
      releaseDocDownload = resolve;
    });
    let resolveDocBytes!: (doc: DownloadedChannelDocument) => void;
    const docBytesReady = new Promise<DownloadedChannelDocument>((resolve) => {
      resolveDocBytes = resolve;
    });
    const decisions: Array<{ decisionId: string; decision: string }> = [];
    const approvalCard = {
      card_type: "personal_notice",
      intent: "decision_requested",
      decision_id: "dec_doc_card",
      version: 1,
      kind: "runtime_permission",
      title: "Run export",
      status: "pending",
      decision_owner: { id: "act_human", kind: "human", display_name: "Me" },
    };
    let page: InternalIMChannelOutboundPage = {
      room_id: "room_1",
      another_me_actor_id: "act_am",
      human_actor_id: "act_human",
      latest_room_seq: 11,
      has_more: false,
      items: [
        {
          room_seq: 11,
          event_type: "message_created",
          message_id: "msg_card_doc",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          raw_message: "Review this document.",
          card: approvalCard,
          documents: [
            {
              document_id: "doc_trail",
              filename: "brief.pdf",
              media_type: "application/pdf",
            },
          ],
        },
      ],
    };
    let docCalls = 0;
    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        return [makeBinding({ outbound_room_seq: 10 })];
      },
      async reportStatus(_id, report) {
        reports.push(report);
        return true;
      },
      async ingestInbound() {
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: "room_1" },
        };
      },
      async checkDecisionOpen() {
        return "open" as const;
      },
      async decideCard(_id, decisionId, body) {
        decisions.push({ decisionId, decision: body.decision });
        return "ok";
      },
      async downloadDocument() {
        docCalls += 1;
        if (docCalls === 1) {
          releaseDocDownload?.();
          return docBytesReady;
        }
        return {
          filename: "second.pdf",
          mediaType: "application/pdf",
          bytes: new Uint8Array([1, 2, 3]),
        };
      },
      async listOutbound(_id, afterSeq) {
        return {
          ...page,
          items: page.items.filter((ev) => ev.room_seq > afterSeq),
        };
      },
    };
    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    await supervisor.reconcile();
    await downloadStarted;

    // 1. pending_card was ALREADY persisted to PostgreSQL before document upload finished.
    const persistedBeforeDoc = reports.filter((r) => Boolean(r.pending_card));
    expect(persistedBeforeDoc).toHaveLength(1);

    // 2. User answers "1" while the trailing document is still downloading.
    await adapter.ctx!.onInbound({
      externalId: "wx_fast_approve",
      senderExternalId: "u@im.wechat",
      text: "1",
      receivedAtMs: Date.now(),
    });
    expect(decisions).toEqual([
      { decisionId: "dec_doc_card", decision: "approve" },
    ]);
    expect(
      reports.some(
        (r) =>
          r.clear_pending_card === true &&
          r.clear_pending_card_decision_id === "dec_doc_card",
      ),
    ).toBe(true);

    // 3. Trailing document finishes; wait deterministically for postReport
    // (the second touch_outbound report) and verify it MUST NOT re-write stale pending_card!
    resolveDocBytes({
      filename: "brief.pdf",
      mediaType: "application/pdf",
      bytes: new Uint8Array([9, 9, 9]),
    });
    await vi.waitFor(() => {
      expect(reports.filter((r) => r.touch_outbound === true)).toHaveLength(2);
    });
    const postDocReports = reports.filter((r) => r.touch_outbound === true);
    expect(postDocReports[1]?.pending_card).toBeUndefined();

    // 4. Fatal cooldown during trailing document leaves pending_card already persisted in DB.
    adapter.sendMediaOutcome = {
      ok: false,
      retryable: false,
      errorCode: "WECHAT_SESSION_COOLDOWN",
      runtimeStatus: "cooldown",
      cooldownSec: 3600,
    };
    const reportsBeforeFatal = reports.length;
    page = {
      ...page,
      latest_room_seq: 12,
      items: [
        {
          room_seq: 12,
          event_type: "message_created",
          message_id: "msg_card_doc_2",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          raw_message: "Second approval.",
          card: { ...approvalCard, decision_id: "dec_doc_card_2" },
          documents: [
            {
              document_id: "doc_trail_2",
              filename: "second.pdf",
              media_type: "application/pdf",
            },
          ],
        },
      ],
    };
    supervisor.wakeRoom("room_1");
    await vi.waitFor(() => {
      expect(
        reports
          .slice(reportsBeforeFatal)
          .some((r) => r.runtime_status === "cooldown"),
      ).toBe(true);
    });
    const fatalSlice = reports.slice(reportsBeforeFatal);
    expect(
      fatalSlice.some(
        (r) =>
          (r.pending_card as { decisionId?: string } | undefined)
            ?.decisionId === "dec_doc_card_2",
      ),
    ).toBe(true);
    expect(fatalSlice.some((r) => r.runtime_status === "cooldown")).toBe(true);

    await supervisor.stop();
  });

  it("retries pending_card and adapter_state_patch in postReport when pre-document cardReport fails", async () => {
    const adapter = new FakeAdapter();
    adapter.sendTextOutcome = {
      ok: true,
      adapterStatePatch: { quote_cache: [{ id: "q1", messageId: "m1" }] },
    };
    const reports: Array<{
      report: InternalIMChannelStatusReport;
      ok: boolean;
    }> = [];
    let failedCardReports = 0;
    const page: InternalIMChannelOutboundPage = {
      room_id: "room_1",
      another_me_actor_id: "act_am",
      human_actor_id: "act_human",
      latest_room_seq: 11,
      has_more: false,
      items: [
        {
          room_seq: 11,
          event_type: "message_created",
          message_id: "msg_retry_card",
          author_actor_id: "act_am",
          author_kind: "agent",
          message_kind: "conversation",
          raw_message: "Approve export?",
          card: {
            card_type: "personal_notice",
            intent: "decision_requested",
            decision_id: "dec_retry",
            version: 1,
            kind: "runtime_permission",
            title: "Export",
            status: "pending",
            decision_owner: {
              id: "act_human",
              kind: "human",
              display_name: "Me",
            },
          },
          documents: [
            {
              document_id: "doc_retry",
              filename: "brief.pdf",
              media_type: "application/pdf",
            },
          ],
        },
      ],
    };
    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        return [makeBinding({ outbound_room_seq: 10 })];
      },
      async reportStatus(_id, report) {
        // Fail both pre-document cardReport attempts; succeed on watermark and postReport.
        if (report.pending_card && failedCardReports < 2) {
          failedCardReports += 1;
          reports.push({ report, ok: false });
          return false;
        }
        reports.push({ report, ok: true });
        return true;
      },
      async ingestInbound() {
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: "room_1" },
        };
      },
      async downloadDocument() {
        return {
          filename: "brief.pdf",
          mediaType: "application/pdf",
          bytes: new Uint8Array([1, 2, 3]),
        };
      },
      async listOutbound(_id, afterSeq) {
        return {
          ...page,
          items: page.items.filter((ev) => ev.room_seq > afterSeq),
        };
      },
    };
    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    await supervisor.reconcile();
    await vi.waitFor(() => {
      expect(
        reports.some(
          (entry) =>
            entry.ok &&
            (entry.report.pending_card as { decisionId?: string } | undefined)
              ?.decisionId === "dec_retry",
        ),
      ).toBe(true);
    });
    const finalSaved = reports.find(
      (entry) =>
        entry.ok &&
        (entry.report.pending_card as { decisionId?: string } | undefined)
          ?.decisionId === "dec_retry",
    );
    expect(finalSaved?.report.adapter_state_patch).toMatchObject({
      quote_cache: [{ id: "q1", messageId: "m1" }],
    });
    await supervisor.stop();
  });

  it("returns undefined instead of rejecting when downloadDocument stream fails mid-read", async () => {
    const failingStream = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(new Uint8Array([1, 2, 3]));
      },
      pull() {
        throw new Error("socket closed mid-stream");
      },
    });
    const client = new HttpChannelsTeamHubClient({
      baseUrl: "http://teamhub.test",
      credential: "secret",
      fetchImpl: vi.fn(
        async () =>
          new Response(failingStream, {
            status: 200,
            headers: { "content-type": "application/pdf" },
          }),
      ),
    });

    await expect(
      client.downloadDocument("imc_1", "doc_1"),
    ).resolves.toBeUndefined();
  });

  it("reports adapterStatePatch persistence accurately, remembers handled conflict cards, and deduplicates 3-question replays across restart", async () => {
    const adapter = new FakeAdapter();
    const reports: InternalIMChannelStatusReport[] = [];
    const ingested: InternalIMChannelInboundRequest[] = [];
    let ingestMode: "reject400" | "no_another_me" | "ok" = "reject400";
    let decideOutcome: DecisionSubmitOutcome = "conflict";
    const threeQuestionCard = {
      kind: "question",
      decisionId: "dec_3q",
      version: 1,
      title: "Preferences",
      currentIndex: 0,
      questions: [
        {
          id: "q1",
          prompt: "First?",
          input: "radio",
          options: [{ id: "a", label: "A" }],
        },
        {
          id: "q2",
          prompt: "Second?",
          input: "radio",
          options: [{ id: "b", label: "B" }],
        },
        {
          id: "q3",
          prompt: "Third?",
          input: "radio",
          options: [{ id: "c", label: "C" }],
        },
      ],
      answers: {},
    };
    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        return [makeBinding({ pending_card: threeQuestionCard })];
      },
      async reportStatus(_id, report) {
        reports.push(report);
        return true;
      },
      async checkDecisionOpen() {
        return "open";
      },
      async decideCard() {
        return decideOutcome;
      },
      async ingestInbound(_id, req) {
        if (ingestMode === "reject400") {
          return { ok: false, status: 400, retryable: false };
        }
        ingested.push(req);
        if (ingestMode === "no_another_me") {
          return {
            ok: true,
            value: { accepted: false, kind: "no_another_me" },
          };
        }
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: "room_1" },
        };
      },
      async listOutbound() {
        return {
          room_id: "room_1",
          another_me_actor_id: "act_am",
          human_actor_id: "act_human",
          latest_room_seq: 0,
          has_more: false,
          items: [],
        };
      },
    };

    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    await supervisor.reconcile();

    // Answer Q1 and Q2 so both external IDs are persisted in handledExternalIds.
    const q1Persisted = await adapter.ctx!.onInbound({
      externalId: "ext_q1",
      senderExternalId: "u1@im.wechat",
      text: "1",
      receivedAtMs: Date.now(),
      adapterStatePatch: { remote_user_id: "u1@im.wechat" },
    });
    expect(q1Persisted).toBe(true);
    const q2Persisted = await adapter.ctx!.onInbound({
      externalId: "ext_q2",
      senderExternalId: "u1@im.wechat",
      text: "1",
      receivedAtMs: Date.now(),
    });
    expect(q2Persisted).toBe(true);
    const savedQ3Card = reports
      .map((r) => r.pending_card)
      .filter((c): c is Record<string, unknown> => Boolean(c))
      .at(-1);
    expect(savedQ3Card?.handledExternalIds).toEqual(["ext_q1", "ext_q2"]);

    // Simulate process restart loading persisted pending_card with handledExternalIds:
    // replaying ext_q1 must be skipped instead of answering Q3.
    await supervisor.stop();
    const restartedAdapter = new FakeAdapter();
    const restartedSupervisor = new ChannelSupervisor({
      teamHub: {
        ...teamHub,
        async listEnabledBindings() {
          return [makeBinding({ pending_card: savedQ3Card })];
        },
      },
      logger: silentLogger(),
      createAdapter: () => restartedAdapter,
    });
    await restartedSupervisor.reconcile();

    await restartedAdapter.ctx!.onInbound({
      externalId: "ext_q1",
      senderExternalId: "u1@im.wechat",
      text: "1",
      receivedAtMs: Date.now(),
    });
    // Now answer Q3 -> hits conflict -> must remember ext_q3 so replay is NOT ingested as chat.
    decideOutcome = "conflict";
    await restartedAdapter.ctx!.onInbound({
      externalId: "ext_q3",
      senderExternalId: "u1@im.wechat",
      text: "1",
      receivedAtMs: Date.now(),
    });
    ingestMode = "ok";
    await restartedAdapter.ctx!.onInbound({
      externalId: "ext_q3",
      senderExternalId: "u1@im.wechat",
      text: "1",
      receivedAtMs: Date.now(),
    });
    expect(ingested).toHaveLength(0);

    // Permanent 4xx returns false; no_another_me forwards adapter_state_patch via reportStatus.
    ingestMode = "reject400";
    expect(
      await restartedAdapter.ctx!.onInbound({
        externalId: "ext_bad",
        senderExternalId: "u1@im.wechat",
        text: "bad",
        receivedAtMs: Date.now(),
        adapterStatePatch: { remote_user_id: "u1@im.wechat" },
      }),
    ).toBe(false);
    ingestMode = "no_another_me";
    expect(
      await restartedAdapter.ctx!.onInbound({
        externalId: "ext_no_am",
        senderExternalId: "u1@im.wechat",
        text: "hi",
        receivedAtMs: Date.now(),
        adapterStatePatch: { remote_user_id: "u1@im.wechat" },
      }),
    ).toBe(true);
    expect(
      reports.some(
        (r) =>
          r.runtime_error_code === "NO_ANOTHER_ME" &&
          r.adapter_state_patch?.remote_user_id === "u1@im.wechat",
      ),
    ).toBe(true);

    await restartedSupervisor.stop();
  });

  it("resets outboundSeq to 0 and clears stale pendingCard when the Channel Room switches", async () => {
    const adapter = new FakeAdapter();
    let currentRoomId = "room_old";
    const reports: InternalIMChannelStatusReport[] = [];
    const seenAfterSeqs: number[] = [];

    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        return [
          makeBinding({
            another_me_room_id: currentRoomId,
            outbound_room_id: "room_old",
            outbound_room_seq: 500,
            pending_card: {
              kind: "approval",
              cardKind: "runtime_permission",
              decisionId: "dec_old_room",
              version: 1,
            },
          }),
        ];
      },
      async reportStatus(_id, report) {
        reports.push(report);
        return true;
      },
      async ingestInbound() {
        return {
          ok: true,
          value: {
            accepted: true,
            kind: "message",
            room_id: currentRoomId,
            message_id: "msg_in_new",
          },
        };
      },
      async listOutbound(_id, afterSeq) {
        seenAfterSeqs.push(afterSeq);
        if (currentRoomId === "room_old") {
          return {
            room_id: "room_old",
            another_me_actor_id: "act_am",
            human_actor_id: "act_human",
            latest_room_seq: 500,
            has_more: false,
            items: [],
          };
        }
        const items =
          afterSeq === 0
            ? [
                {
                  room_seq: 1,
                  event_type: "message_created" as const,
                  message_id: "msg_new_1",
                  author_actor_id: "act_am_2",
                  author_kind: "agent",
                  message_kind: "conversation",
                  raw_message: "Reply from recreated Another Me",
                },
              ]
            : [];
        return {
          room_id: "room_new",
          another_me_actor_id: "act_am_2",
          human_actor_id: "act_human",
          latest_room_seq: 1,
          has_more: false,
          items,
        };
      },
    };

    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    await supervisor.reconcile();
    await vi.waitFor(() => expect(seenAfterSeqs).toContain(500));

    // Switch Another Me Channel Room to room_new (seq starts at 1, << old 500) and wake room_new.
    currentRoomId = "room_new";
    supervisor.wakeRoom("room_new");
    await vi.waitFor(() =>
      expect(adapter.sent.map((m) => m.text)).toContain(
        "Reply from recreated Another Me",
      ),
    );
    expect(seenAfterSeqs).toContain(0);
    expect(
      reports.some(
        (r) => r.outbound_room_id === "room_new" && r.outbound_room_seq === 1,
      ),
    ).toBe(true);

    // Also verify cold start when DB still has outbound_room_id=room_old (seq 500)
    // while another_me_room_id is already room_new.
    await supervisor.stop();
    const coldAdapter = new FakeAdapter();
    const coldSupervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => coldAdapter,
    });
    await coldSupervisor.reconcile();
    await vi.waitFor(() =>
      expect(coldAdapter.sent.map((m) => m.text)).toContain(
        "Reply from recreated Another Me",
      ),
    );
    await coldSupervisor.stop();
  });

  it("recovers via wakeRoom when no runners are active and prevents in-flight old-room drains from poisoning a switched room sequence", async () => {
    let currentRoomId = "room_old";
    let releaseOldSend!: () => void;
    const oldSendGate = new Promise<void>((resolve) => {
      releaseOldSend = resolve;
    });
    const adapter = new FakeAdapter();
    const origSend = adapter.sendText.bind(adapter);
    let blockFirstSend = true;
    adapter.sendText = async (msg) => {
      if (blockFirstSend && msg.roomSeq === 501) {
        blockFirstSend = false;
        await oldSendGate;
      }
      return origSend(msg);
    };

    const reports: InternalIMChannelStatusReport[] = [];
    let bindingsAvailable = false;
    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        if (!bindingsAvailable) return [];
        return [
          makeBinding({
            another_me_room_id: currentRoomId,
            outbound_room_id: "room_old",
            outbound_room_seq: 500,
          }),
        ];
      },
      async reportStatus(_id, report) {
        reports.push(report);
        return true;
      },
      async ingestInbound() {
        return {
          ok: true,
          value: { accepted: true, kind: "message", room_id: currentRoomId },
        };
      },
      async listOutbound(_id, afterSeq) {
        if (currentRoomId === "room_old") {
          return {
            room_id: "room_old",
            another_me_actor_id: "act_am",
            human_actor_id: "act_human",
            latest_room_seq: 502,
            has_more: false,
            items:
              afterSeq < 501
                ? [
                    {
                      room_seq: 501,
                      event_type: "message_created",
                      message_id: "m_old_501",
                      author_actor_id: "act_am",
                      author_kind: "agent",
                      message_kind: "conversation",
                      raw_message: "Old room 501",
                    },
                    {
                      room_seq: 502,
                      event_type: "message_created",
                      message_id: "m_old_502",
                      author_actor_id: "act_am",
                      author_kind: "agent",
                      message_kind: "conversation",
                      raw_message: "Old room 502",
                    },
                  ]
                : [],
          };
        }
        return {
          room_id: "room_new",
          another_me_actor_id: "act_am",
          human_actor_id: "act_human",
          latest_room_seq: 1,
          has_more: false,
          items:
            afterSeq === 0
              ? [
                  {
                    room_seq: 1,
                    event_type: "message_created",
                    message_id: "m_new_1",
                    author_actor_id: "act_am",
                    author_kind: "agent",
                    message_kind: "conversation",
                    raw_message: "New room seq 1",
                  },
                ]
              : [],
        };
      },
    };

    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: silentLogger(),
      createAdapter: () => adapter,
    });
    expect(await supervisor.reconcile()).toBe(0);

    // wakeRoom when #runners is empty triggers reconcile and starts the binding.
    bindingsAvailable = true;
    supervisor.wakeRoom("room_old");
    await vi.waitFor(() =>
      expect(
        reports.some(
          (r) =>
            r.outbound_room_id === "room_old" && r.outbound_room_seq === 501,
        ),
      ).toBe(true),
    );

    // Switch room while seq 501 is suspended in sendText.
    currentRoomId = "room_new";
    await supervisor.reconcile();
    releaseOldSend();

    await vi.waitFor(() =>
      expect(adapter.sent.map((m) => m.text)).toContain("New room seq 1"),
    );
    // room_new must NEVER have received room_old's 501/502 sequence watermark!
    expect(
      reports.some(
        (r) =>
          r.outbound_room_id === "room_new" && (r.outbound_room_seq ?? 0) > 1,
      ),
    ).toBe(false);
    await supervisor.stop();
  });
});

describe("local private channels", () => {
  const provider = "plugin.example.inbox";
  const logger = silentLogger();
  const target = {
    computer_id: "pc",
    owner_actor_id: "human",
    tenant_id: "team",
    fingerprint: "a".repeat(64),
  };
  const review = {
    type: "view" as const,
    components: [
      {
        type: "confirm" as const,
        label: "Continue?",
        options: [
          { label: "Continue", value: "go-1" },
          { label: "Back", value: "back-1" },
        ],
      },
    ],
  } satisfies NonNullable<Awaited<ReturnType<ChannelExchange>>["challenge"]>;
  it("pairs using the durable reservation from TeamHub", async () => {
    const session = "local-imc_" + "a".repeat(32);
    const requests: string[] = [];
    const manager = new LocalChannelPairings(async (_, request) => {
      requests.push(request.session);
      return { state: "paired", peer: "owner" };
    }, logger);
    expect(await manager.start(provider, { ...target, session })).toMatchObject(
      {
        pairingId: session,
        status: "confirmed",
        credentials: { session },
      },
    );
    expect(requests).toEqual([session]);
    expect(
      await manager.start(provider, { ...target, session: "invalid" }),
    ).toBeUndefined();
  });

  it("does not supersede a reservation by arrival order", async () => {
    const manager = new LocalChannelPairings(
      async () => ({
        state: "waiting",
        challenge: review,
      }),
      logger,
    );
    const later = "local-imc_" + "b".repeat(32);
    const earlier = "local-imc_" + "a".repeat(32);
    for (const session of [later, earlier]) {
      expect(
        await manager.start(provider, { ...target, session }),
      ).toMatchObject({ pairingId: session });
    }
    expect(
      await manager.start(provider, { ...target, session: later }),
    ).toBeUndefined();
    expect(await manager.poll(later)).toMatchObject({
      status: "waiting_action",
    });
  });

  it("cancels an older pairing across Computers but preserves another owner", async () => {
    const manager = new LocalChannelPairings(
      async () => ({
        state: "waiting",
        challenge: review,
      }),
      logger,
    );
    const first = await manager.start(provider, target);
    const other = await manager.start(provider, {
      ...target,
      owner_actor_id: "other",
    });
    const latest = await manager.start(provider, {
      ...target,
      computer_id: "pc2",
    });
    expect(await manager.poll(first!.pairingId)).toBeUndefined();
    expect(await manager.poll(other!.pairingId)).toMatchObject({
      status: "waiting_action",
    });
    expect(await manager.poll(latest!.pairingId)).toMatchObject({
      status: "waiting_action",
    });
  });

  it.each(["ok", "conflict", "not_found", "forbidden"] as const)(
    "pins an approval before %s and survives loss of its cursor acknowledgement",
    async (outcome) => {
      let id = "first";
      const state: Record<string, unknown> = { cursor: "start" };
      const decideCard = vi.fn(async () => outcome);
      const ingestInbound = vi.fn(async () => ({
        ok: false as const,
        status: 400,
        retryable: false,
      }));
      const teamHub: ChannelsTeamHubClient = {
        async listEnabledBindings() {
          return [
            makeBinding({
              provider,
              adapter_state: { ...state },
              pending_card: {
                kind: "approval",
                decisionId: id,
                version: 1,
                title: "Test action",
              },
            }),
          ];
        },
        async reportStatus(_id, report) {
          if (report.clear_pending_card) return false;
          Object.assign(state, report.adapter_state_patch);
          return true;
        },
        async listOutbound() {
          return undefined;
        },
        decideCard,
        ingestInbound,
      };
      const start = async () => {
        const adapter = new FakeAdapter();
        const supervisor = new ChannelSupervisor({
          teamHub,
          logger: silentLogger(),
          createAdapter: () => adapter,
        });
        await supervisor.reconcile();
        return { ctx: adapter.ctx!, supervisor };
      };
      const msg = {
        text: "1",
        senderExternalId: "peer",
        externalId: "reply",
        receivedAtMs: 0,
        adapterStatePatch: { cursor: "next" },
      };
      const first = await start();
      await expect(first.ctx.onInbound(msg)).rejects.toThrow("decision cursor");
      expect(state).toMatchObject({
        cursor: "start",
        card_claim: { external_id: "reply", decision_id: "first", version: 1 },
      });
      await first.supervisor.stop();
      id = "second";
      const restarted = await start();
      expect(await restarted.ctx.onInbound(msg)).toBe(true);
      expect(state.cursor).toBe("next");
      expect(decideCard).toHaveBeenCalledTimes(1);
      expect(ingestInbound).not.toHaveBeenCalled();
      expect(
        await restarted.ctx.onInbound({
          ...msg,
          externalId: "bad",
          text: "ordinary",
          adapterStatePatch: { cursor: "skip" },
        }),
      ).toBe(true);
      expect(state.cursor).toBe("skip");
      await restarted.supervisor.stop();
    },
  );

  it("retries retirement on reconnect, never starting a disabled adapter", async () => {
    const lines: string[] = [];
    const cleanup = vi
      .fn()
      .mockRejectedValueOnce(
        Object.assign(new Error("private plugin text"), {
          code: "RUNNER_OFFLINE",
        }),
      )
      .mockResolvedValue(true);
    const reportStatus = vi.fn(async () => true);
    const createAdapter = vi.fn();
    const teamHub: ChannelsTeamHubClient = {
      async listEnabledBindings() {
        return [
          makeBinding({
            provider,
            id: "retired",
            enabled: false,
            cleanup_pending: true,
          }),
          makeBinding({ provider, enabled: false }),
        ];
      },
      reportStatus,
      async listOutbound() {
        return undefined;
      },
      async ingestInbound() {
        throw new Error("unexpected");
      },
    };
    const supervisor = new ChannelSupervisor({
      teamHub,
      logger: createJsonLogger({
        service: "test",
        write: (line) => lines.push(line),
      }),
      cleanup,
      createAdapter,
    });
    await supervisor.reconcile();
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(reportStatus).not.toHaveBeenCalled();
    expect(lines.join("\n")).toContain("RUNNER_OFFLINE");
    expect(lines.join("\n")).not.toContain("private plugin text");
    await supervisor.reconcile();
    await vi.waitFor(() =>
      expect(reportStatus).toHaveBeenCalledWith("retired", {
        cleanup_complete: true,
      }),
    );
    expect(createAdapter).not.toHaveBeenCalled();
    expect(cleanup).toHaveBeenCalledTimes(2);
    await supervisor.stop();
  });
  it.each(["signs out", "is offline"])(
    "keeps the runner until its Computer %s",
    async (outcome) => {
      const steps: string[] = [];
      let enabled = true;
      let pending = true;
      let finish = () => {};
      const adapter = new FakeAdapter();
      const supervisor = new ChannelSupervisor({
        teamHub: {
          async listEnabledBindings() {
            return enabled || pending
              ? [makeBinding({ provider, enabled, cleanup_pending: !enabled })]
              : [];
          },
          async reportStatus() {
            pending = false;
            return true;
          },
          async listOutbound() {
            return undefined;
          },
          async ingestInbound() {
            throw new Error("unexpected");
          },
        },
        logger: silentLogger(),
        createAdapter: () => adapter,
        cleanup: () => {
          steps.push(adapter.ctx?.signal.aborted ? "late" : "sign out");
          return new Promise((resolve, reject) => {
            finish = () =>
              outcome === "signs out"
                ? resolve(true)
                : reject(new Error("offline"));
          });
        },
      });
      await supervisor.reconcile();
      adapter.ctx?.signal.addEventListener("abort", () => steps.push("stop"));
      enabled = false;
      await supervisor.reconcile();
      await supervisor.reconcile();
      expect(steps).toEqual(["sign out"]);
      finish();
      await vi.waitFor(() =>
        expect(steps.slice(0, 2)).toEqual(["sign out", "stop"]),
      );
      finish();
      await supervisor.stop();
    },
  );

  it("binds owner decisions to the advertised choices and serializes submissions", async () => {
    const exchange = vi
      .fn<ChannelExchange>()
      .mockResolvedValueOnce({
        state: "waiting",
        challenge: {
          type: "view",
          components: [
            { type: "qr", value: "device" },
            { type: "notice", label: "Scan" },
          ],
        },
      })
      .mockResolvedValueOnce({ state: "waiting", challenge: review })
      .mockResolvedValueOnce({
        state: "waiting",
        challenge: {
          type: "view",
          components: [
            { type: "select", options: [{ label: "Team", value: "team-2" }] },
          ],
        },
      })
      .mockResolvedValueOnce({ state: "paired", peer: "owner" });
    const manager = new LocalChannelPairings(exchange, logger);
    const first = await manager.start(provider, {
      ...target,
      language: "zh-CN",
    });
    expect(first).toMatchObject({ status: "waiting" });
    const id = first!.pairingId;
    await expect(manager.submitVerifyCode(id, "go-1")).rejects.toThrow();
    expect(await manager.poll(id)).toMatchObject({
      status: "waiting_action",
      challenge: review,
    });
    await expect(manager.submitVerifyCode(id, "unknown")).rejects.toThrow();
    const submitted = manager.submitVerifyCode(id, "go-1");
    await expect(manager.submitVerifyCode(id, "go-1")).rejects.toThrow();
    expect(await submitted).toMatchObject({ status: "waiting_action" });
    await expect(manager.submitVerifyCode(id, "go-1")).rejects.toThrow();
    expect(await manager.submitVerifyCode(id, "team-2")).toMatchObject({
      status: "confirmed",
      config: { remote_user_id: "owner" },
    });
    expect(exchange.mock.calls.map(([, r]) => r.verify_code)).toEqual([
      undefined,
      undefined,
      "go-1",
      "team-2",
    ]);
    expect(exchange.mock.calls.every(([, r]) => r.language === "zh-CN")).toBe(
      true,
    );
  });
  it("accepts bounded input without copying it to the next prompt", async () => {
    const exchange = vi
      .fn<ChannelExchange>()
      .mockResolvedValueOnce({
        state: "waiting",
        challenge: {
          type: "view",
          components: [{ type: "input", secret: true, label: "Token" }],
        },
      })
      .mockResolvedValueOnce({ state: "waiting", challenge: review });
    const manager = new LocalChannelPairings(exchange, logger);
    const id = (await manager.start(provider, target))!.pairingId;
    await expect(
      manager.submitVerifyCode(id, "x".repeat(513)),
    ).rejects.toThrow();
    const next = await manager.submitVerifyCode(id, "x".repeat(100));
    expect(next?.challenge).toEqual(review);
    expect(JSON.stringify(next)).not.toContain("x".repeat(100));
  });
  it("rejects ambiguous prompts, unsafe links and repeated choice values", async () => {
    const unsafe = [
      [{ type: "link", value: "javascript:void(0)" }],
      [{ type: "link", value: "https://127.1/" }],
      [{ type: "link", value: "https://device.local/" }],
      [{ type: "link", value: "https://username@example.com" }],
      [{ type: "input" }, { type: "input" }],
      [
        {
          type: "confirm",
          options: [
            { label: "Yes", value: "a" },
            { label: "No", value: "a" },
          ],
        },
      ],
      [{ type: "select" }],
      [{ type: "qr", value: "" }],
    ];
    for (const components of unsafe) {
      const manager = new LocalChannelPairings(
        async () =>
          ({
            state: "waiting",
            challenge: { type: "view", components },
          }) as Awaited<ReturnType<ChannelExchange>>,
        logger,
      );
      expect(await manager.start(provider, target)).toMatchObject({
        status: "failed",
      });
    }
  });
  it("retires only the superseded reservation before its next poll", async () => {
    const exchange = vi
      .fn<ChannelExchange>()
      .mockResolvedValue({ state: "waiting", challenge: review });
    const manager = new LocalChannelPairings(exchange, logger);
    const first = await manager.start(provider, {
      ...target,
      session: "local-imc_" + "a".repeat(32),
    });
    const second = await manager.start(provider, {
      ...target,
      session: "local-imc_" + "b".repeat(32),
    });
    exchange.mockResolvedValueOnce({ state: "stopped" });
    expect(
      await manager.cleanup(
        makeBinding({
          provider,
          config: target,
          credentials: { session: first!.pairingId },
        }),
      ),
    ).toBe(true);
    expect(await manager.poll(first!.pairingId)).toBeUndefined();
    expect(await manager.poll(second!.pairingId)).toMatchObject({
      status: "waiting_action",
    });
    expect(exchange).toHaveBeenCalledTimes(3);
  });
  it("never forwards a decision after replacement or timeout", async () => {
    const exchange = vi
      .fn<ChannelExchange>()
      .mockResolvedValue({ state: "waiting", challenge: review });
    const manager = new LocalChannelPairings(exchange, logger);
    const old = await manager.start(provider, target);
    const current = await manager.start(provider, target);
    expect(
      await manager.submitVerifyCode(old!.pairingId, "go-1"),
    ).toBeUndefined();
    const clock = vi.spyOn(Date, "now").mockReturnValue(Date.now() + 600001);
    try {
      expect(
        await manager.submitVerifyCode(current!.pairingId, "go-1"),
      ).toMatchObject({ status: "expired" });
      expect(exchange).toHaveBeenCalledTimes(2);
    } finally {
      clock.mockRestore();
    }
  });

  it("bounds media metadata before dispatch and preserves the extension", async () => {
    const sent: Parameters<ChannelExchange>[1][] = [];
    const files: (Uint8Array | undefined)[] = [];
    const adapter = localChannelAdapter(
      makeBinding({
        provider,
        credentials: { session: "local-1" },
        config: {
          ...target,
          remote_user_id: "owner",
          capabilities: ["text", "file"],
        },
      }),
      async (_, request, media) => {
        if (request.method === "receive")
          return {
            state: "message",
            peer: "owner",
            external_id: "one",
            text: "file",
          };
        if (request.method === "send_media") {
          sent.push(request);
          files.push(media);
        }
        return { state: "sent" };
      },
      logger,
    )!;
    const ctrl = new AbortController();
    await adapter.start({
      signal: ctrl.signal,
      onStatus: async () => true,
      onInbound: async () => {
        await adapter.sendMedia!({
          filename: "😀".repeat(260) + ".txt",
          mediaType: "a".repeat(129),
          roomSeq: 1,
          bytes: Buffer.from("test"),
        });
        ctrl.abort();
        return true;
      },
    });
    expect(sent).toHaveLength(1);
    expect(sent[0]).toMatchObject({
      method: "send_media",
      filename: "😀".repeat(222) + "…" + "😀".repeat(28) + ".txt",
      media_type: "application/octet-stream",
    });
    expect(files).toEqual([Buffer.from("test")]);
  });

  it("keeps the channel connected when a file is too large for its Computer", async () => {
    const adapter = localChannelAdapter(
      makeBinding({
        provider,
        credentials: { session: "local-1" },
        config: {
          ...target,
          remote_user_id: "owner",
          capabilities: ["text", "file"],
        },
      }),
      async (_, request) => {
        if (request.method === "send_media")
          throw Object.assign(new Error("upgrade"), {
            code: "CHANNEL_MEDIA_TOO_LARGE",
          });
        return {
          state: "message",
          peer: "owner",
          external_id: "one",
          text: "file",
        };
      },
      logger,
    )!;
    const ctrl = new AbortController();
    await adapter.start({
      signal: ctrl.signal,
      onStatus: async () => true,
      onInbound: async () => {
        await expect(
          adapter.sendMedia!({
            filename: "slides.pptx",
            roomSeq: 1,
            bytes: Buffer.from("test"),
          }),
        ).resolves.toEqual({
          ok: false,
          retryable: false,
          errorCode: "CHANNEL_MEDIA_TOO_LARGE",
        });
        ctrl.abort();
        return true;
      },
    });
    expect.assertions(1);
  });

  it("separates logical sends and recovers without a cursor change", async () => {
    const ids: string[] = [];
    const adapter = localChannelAdapter(
      makeBinding({
        provider,
        credentials: { session: "local-1" },
        config: { ...target, remote_user_id: "alice" },
      }),
      async (_, req) => {
        if (req.method === "receive")
          return {
            state: "message",
            peer: "alice",
            text: "test",
            external_id: "one",
          };
        if (req.method === "send") ids.push(req.delivery_id!);
        return { state: ids.length === 1 ? "rejected" : "sent" };
      },
      logger,
    )!;
    const ctrl = new AbortController();
    const statuses: string[] = [];
    await adapter.start({
      signal: ctrl.signal,
      onStatus: async (s) => {
        statuses.push(s.runtimeStatus);
        return true;
      },
      onInbound: async () => {
        for (const part of ["text:0", "text:1", "text:1"])
          await adapter.sendText({
            text: "hello",
            roomSeq: 1,
            deliveryPart: part,
          });
        ctrl.abort();
        return true;
      },
    });
    expect(ids).toEqual(["1:text:0", "1:text:1", "1:text:1"]);
    expect(statuses).toEqual(["connected", "connected"]);
  });
  it("handles a browser challenge followed by a one-use verification code", async () => {
    const exchange = vi
      .fn<ChannelExchange>()
      .mockResolvedValueOnce({
        state: "waiting",
        challenge: { type: "url", value: "https://example.org/approve" },
      })
      .mockResolvedValueOnce({ state: "waiting", challenge: { type: "code" } })
      .mockResolvedValueOnce({
        state: "paired",
        peer: "a",
        account: "b",
        capabilities: ["text", "image", "typing"],
        max_text_chars: 1024,
      });
    const manager = new LocalChannelPairings(exchange, logger);
    const first = await manager.start(provider, target);
    expect(first).toMatchObject({
      status: "waiting_browser",
      challenge: { type: "url", value: "https://example.org/approve" },
    });
    const id = first!.pairingId;
    await expect(manager.submitVerifyCode(id, "123")).rejects.toThrow();
    expect(await manager.poll(id)).toMatchObject({
      status: "need_verify_code",
      challenge: { type: "code" },
    });
    const [result, poll] = await Promise.all([
      manager.submitVerifyCode(id, "123"),
      manager.poll(id),
    ]);
    expect(poll?.status).toBe("need_verify_code");
    expect(exchange.mock.calls[2]?.[1]).toMatchObject({
      verify_code: "123",
      session: id,
      method: "pair",
    });
    expect(result?.config).toMatchObject({
      bot_id: "b",
      remote_user_id: "a",
      capabilities: ["text", "image", "typing"],
      max_text_chars: 1024,
    });
    expect(await manager.submitVerifyCode(id, "123")).toBeUndefined();
    const adapter = localChannelAdapter(
      makeBinding({
        provider,
        config: result!.config!,
        credentials: result!.credentials!,
      }),
      exchange,
      logger,
    );
    expect(adapter?.capabilities).toEqual({
      media: ["image"],
      maxTextChars: 1024,
      supportsTyping: true,
    });
    expect(adapter?.sendMedia).toBeDefined();
    expect(adapter?.setTyping).toBeDefined();
  });
  it.each([
    "http://insecure.example",
    "javascript:alert(1)",
    "https://user@example.org/",
  ])("rejects unsafe challenges %s", async (value) => {
    const manager = new LocalChannelPairings(
      async () => ({
        state: "waiting",
        challenge: { type: "url", value },
      }),
      logger,
    );
    expect(await manager.start(provider, target)).toMatchObject({
      status: "failed",
    });
  });
  it("uses the reviewed Computer, coalesces concurrent polls and consumes a pairing only once", async () => {
    const exchange = vi
      .fn<ChannelExchange>()
      .mockResolvedValueOnce({ state: "waiting", qr: "one-time" })
      .mockResolvedValueOnce({
        state: "paired",
        peer: "alice",
        label: "Example inbox",
        cursor: "55",
      });
    const manager = new LocalChannelPairings(exchange, logger);
    expect(await manager.start(provider, {})).toBeUndefined();
    const first = await manager.start(provider, target);
    expect(first).toMatchObject({
      status: "waiting_scan",
      qrCodeUrl: "one-time",
    });
    const id = first!.pairingId;
    const [a, b] = await Promise.all([manager.poll(id), manager.poll(id)]);
    expect(exchange).toHaveBeenCalledTimes(2);
    expect(exchange).toHaveBeenCalledWith(
      {
        computerId: "pc",
        ownerActorId: "human",
        tenantId: "team",
        pluginId: "example",
        fingerprint: target.fingerprint,
      },
      { method: "pair", channel_id: "inbox", session: id },
    );
    expect(a).toEqual(b);
    expect(a).toMatchObject({
      status: "confirmed",
      credentials: { session: id },
      config: {
        computer_id: "pc",
        remote_user_id: "alice",
        display_label: "Example inbox",
        initial_cursor: "55",
      },
    });
    expect(await manager.poll(id)).toBeUndefined();
  });
  it("keeps a waiting pairing through a dropped connection", async () => {
    const exchange = vi
      .fn<ChannelExchange>()
      .mockResolvedValueOnce({ state: "waiting", qr: "scan-me" })
      .mockRejectedValueOnce(new Error("Local Computer is offline"))
      .mockResolvedValueOnce({ state: "paired", peer: "alice" });
    const manager = new LocalChannelPairings(exchange, logger);
    const first = await manager.start(provider, target);
    const id = first!.pairingId;
    expect(await manager.poll(id)).toEqual(first);
    expect(await manager.poll(id)).toMatchObject({ status: "confirmed" });
  });
  it("ends a pairing on a final refusal and logs only its code", async () => {
    const lines: string[] = [];
    const recorder = createJsonLogger({
      service: "test",
      write: (line) => lines.push(line),
    });
    const refusal = Object.assign(new Error("private plugin text"), {
      code: "PLUGIN_NOT_FOUND",
      retryable: false,
    });
    const exchange = vi
      .fn<ChannelExchange>()
      .mockResolvedValueOnce({ state: "waiting", qr: "scan-me" })
      .mockRejectedValueOnce(refusal);
    const manager = new LocalChannelPairings(exchange, recorder);
    const id = (await manager.start(provider, target))!.pairingId;
    expect(await manager.poll(id)).toMatchObject({ status: "failed" });
    expect(await manager.poll(id)).toBeUndefined();
    expect(lines).toHaveLength(1);
    expect(lines[0]).toContain("PLUGIN_NOT_FOUND");
    expect(lines[0]).not.toContain("private plugin text");
    expect(lines[0]).not.toContain(id);
  });
  it.each([
    ["connected", 1],
    ["error", 0],
  ] as const)(
    "logs a lost channel once, from %s",
    async (runtime_status, count) => {
      const lines: string[] = [];
      const adapter = localChannelAdapter(
        makeBinding({
          provider,
          credentials: { session: "local-1" },
          config: { ...target, remote_user_id: "alice" },
          runtime_status,
        }),
        async () => {
          throw new Error("Local Computer is offline");
        },
        createJsonLogger({
          service: "test",
          write: (line) => lines.push(line),
        }),
      )!;
      await adapter.start({
        signal: new AbortController().signal,
        onStatus: async () => true,
        onInbound: async () => true,
      });
      expect(lines).toHaveLength(count);
    },
  );
  it("passes on attachments, turns speech into text and moves past a refused file", async () => {
    const data_base64 = Buffer.from("data").toString("base64");
    const inbox = [
      { text: "look", filename: "a.jpg", media_type: "image/jpeg" },
      { filename: "b.ogg", media_type: "audio/ogg; codecs=opus" },
      { filename: "c.ogg", media_type: "audio/ogg; codecs=opus" },
      { filename: "refused.bin" },
      { text: "done" },
    ];
    const ingested: InternalIMChannelInboundRequest[] = [];
    const requests: string[] = [];
    const fetchImpl: typeof fetch = async (input, init) => {
      const path = new URL(input as string).pathname.replace(
        "/internal/v1/channels/bindings",
        "",
      );
      requests.push(path);
      if (path === "/imc_1/attachments") {
        const file = (init!.body as FormData).get("content") as File;
        expect(await file.text()).toBe("data");
        return file.name === "refused.bin"
          ? Response.json({}, { status: 400 })
          : Response.json({ id: `upl.${file.name}` }, { status: 201 });
      }
      if (path === "/imc_1/attachments/upl.b.ogg/transcription")
        return Response.json({ text: "Call me at noon" });
      if (path.endsWith("/transcription"))
        return Response.json({}, { status: 503 });
      if (path === "/imc_1/inbound") {
        ingested.push(JSON.parse(init!.body as string));
        return Response.json({ accepted: true, kind: "message" });
      }
      if (path === "/imc_1/outbound")
        return Response.json({ items: [], latest_room_seq: 10 });
      return Response.json({
        bindings: [
          makeBinding({
            provider,
            credentials: { session: "local-1" },
            config: { ...target, remote_user_id: "alice" },
          }),
        ],
      });
    };
    const exchange: ChannelExchange = async (where, request) => {
      if (request.method !== "receive") return { state: "stopped" };
      const index = Number(request.cursor);
      const message = inbox[index];
      if (!message) {
        await new Promise((resolve) =>
          where.signal!.addEventListener("abort", resolve),
        );
        return { state: "idle" };
      }
      return {
        state: "message",
        peer: "alice",
        external_id: `m${index}`,
        cursor: String(index + 1),
        ...message,
        ...(message.filename ? { data_base64 } : {}),
      };
    };
    const supervisor = new ChannelSupervisor({
      teamHub: new HttpChannelsTeamHubClient({
        baseUrl: "http://teamhub",
        credential: "token",
        fetchImpl,
      }),
      logger,
      createAdapter: (binding) =>
        localChannelAdapter(binding, exchange, logger),
    });
    await supervisor.reconcile();
    await vi.waitFor(() => expect(ingested).toHaveLength(4));
    await supervisor.stop();
    expect(
      ingested.map(({ external_id, text, attachment_upload_ids }) => [
        external_id,
        text,
        attachment_upload_ids,
      ]),
    ).toEqual([
      ["m0", "look", ["upl.a.jpg"]],
      ["m1", "Call me at noon", ["upl.b.ogg"]],
      ["m2", undefined, ["upl.c.ogg"]],
      ["m4", "done", undefined],
    ]);
    expect(requests).not.toContain(
      "/imc_1/attachments/upl.a.jpg/transcription",
    );
  });

  it("never routes a stranger, advances only committed cursors and treats an ambiguous send as terminal", async () => {
    const exchange = vi
      .fn<ChannelExchange>()
      .mockResolvedValueOnce({
        state: "message",
        peer: "other",
        text: "yes",
        external_id: "x",
        cursor: "3",
      })
      .mockResolvedValueOnce({
        state: "message",
        peer: "alice",
        text: "hello",
        external_id: "y",
        cursor: "4",
      })
      .mockRejectedValueOnce(new Error("lost acknowledgement"));
    const adapter = localChannelAdapter(
      makeBinding({
        provider,
        credentials: { session: "local-1" },
        config: { ...target, remote_user_id: "alice", initial_cursor: "1" },
        adapter_state: { cursor: "2" },
      }),
      exchange,
      logger,
    )!;
    const received: string[] = [];
    const statuses: string[] = [];
    await adapter.start({
      signal: new AbortController().signal,
      onStatus: async (status) => {
        statuses.push(status.runtimeStatus);
        return true;
      },
      onInbound: async (msg) => {
        received.push(msg.externalId);
        expect(
          await adapter.sendText({ text: "ok", roomSeq: 1 }),
        ).toMatchObject({
          ok: false,
          retryable: false,
          errorCode: "CHANNEL_SEND_UNKNOWN",
        });
        return false;
      },
    });
    expect(received).toEqual(["y"]);
    expect(exchange.mock.calls.map(([, r]) => [r.method, r.cursor])).toEqual([
      ["receive", "2"],
      ["receive", "3"],
      ["send", undefined],
    ]);
    expect(statuses.at(-1)).toBe("error");
    expect(adapter.canSend?.().ok).toBe(false);
  });
});

it("isolates a slow shutdown and waits before replacing the same owner slot", async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  let bindings = [makeBinding()];
  const started: string[] = [];
  const supervisor = new ChannelSupervisor({
    logger: silentLogger(),
    teamHub: {
      async listEnabledBindings() {
        return bindings;
      },
      async listOutbound() {
        return undefined;
      },
      async reportStatus() {
        return true;
      },
      async ingestInbound() {
        throw new Error("unexpected");
      },
    },
    createAdapter(binding) {
      const a = new FakeAdapter();
      started.push(binding.id);
      if (binding.id === "imc_1") a.stopGate = gate;
      return a;
    },
  });
  try {
    await supervisor.reconcile();
    bindings = [
      makeBinding({ id: "replacement" }),
      makeBinding({ id: "other", human_actor_id: "another" }),
    ];
    const pending = supervisor.reconcile();
    await vi.waitFor(() => expect(started).toEqual(["imc_1", "other"]));
    release();
    await pending;
    await vi.waitFor(() =>
      expect(started).toEqual(["imc_1", "other", "replacement"]),
    );
  } finally {
    release();
    await supervisor.stop();
  }
});

it.each(["IDEMPOTENCY_KEY_REUSED", "CHANNEL_ROOM_DELETING", "CONFLICT"])(
  "only commits the cursor for permanent inbound conflicts (%s)",
  async (code) => {
    const adapter = new FakeAdapter();
    const client = new HttpChannelsTeamHubClient({
      baseUrl: "http://localhost",
      credential: "test",
      fetchImpl: async () =>
        Response.json({ error: { code } }, { status: 409 }),
    });
    const reportStatus = vi.fn(async () => true);
    const supervisor = new ChannelSupervisor({
      logger: silentLogger(),
      createAdapter: () => adapter,
      teamHub: {
        async listEnabledBindings() {
          return [makeBinding()];
        },
        async listOutbound() {
          return undefined;
        },
        reportStatus,
        ingestInbound: client.ingestInbound.bind(client),
      },
    });
    try {
      await supervisor.reconcile();
      const committed = await adapter.ctx!.onInbound({
        externalId: "id",
        senderExternalId: "peer",
        text: "test",
        receivedAtMs: 1,
        adapterStatePatch: { cursor: "next" },
      });
      expect(committed).toBe(code === "IDEMPOTENCY_KEY_REUSED");
      expect(reportStatus).toHaveBeenCalledTimes(
        code === "IDEMPOTENCY_KEY_REUSED" ? 1 : 0,
      );
    } finally {
      await supervisor.stop();
    }
  },
);

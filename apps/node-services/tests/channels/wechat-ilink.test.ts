import { createCipheriv, createDecipheriv, createHash } from "node:crypto";

import { createJsonLogger } from "@linger/service-kit/node";
import { describe, expect, it, vi } from "vitest";

import {
  extractWeChatInboundText,
  extractWeChatQuoteReference,
  filterWeChatMarkdown,
  parseWeixinApiJson,
  resolveWeChatPartialQuote,
  WeChatClawBotAdapter,
  WeChatPairingManager,
} from "../../src/channels/providers/wechat-ilink.js";

function silentLogger() {
  return createJsonLogger({ service: "test", write: () => {} });
}

describe("parseWeixinApiJson", () => {
  it("quotes uint64 message_id fields losslessly without altering string literals", () => {
    const raw =
      '{"ret":0,"msgs":[{"message_id":9007199254740993123,"item_list":[{"type":1,"text_item":{"text":"message_id: 123"}}]}]}';
    const parsed = parseWeixinApiJson<{
      msgs: {
        message_id: string;
        item_list: { text_item: { text: string } }[];
      }[];
    }>(raw);
    expect(parsed.msgs[0]!.message_id).toBe("9007199254740993123");
    expect(parsed.msgs[0]!.item_list[0]!.text_item.text).toBe(
      "message_id: 123",
    );
  });
});

describe("extractWeChatInboundText", () => {
  it("extracts text items and WeChat server-side voice transcriptions", () => {
    expect(
      extractWeChatInboundText({
        message_type: 1,
        item_list: [{ type: 1, text_item: { text: "hello" } }],
      }),
    ).toBe("hello");

    expect(
      extractWeChatInboundText({
        message_type: 1,
        item_list: [
          { type: 3, voice_item: { text: "transcribed voice note" } },
        ],
      }),
    ).toBe("transcribed voice note");

    // Ignores bot echo and group messages.
    expect(
      extractWeChatInboundText({
        message_type: 2,
        item_list: [{ type: 1, text_item: { text: "echo" } }],
      }),
    ).toBeUndefined();
    expect(
      extractWeChatInboundText({
        message_type: 1,
        group_id: "grp_1",
        item_list: [{ type: 1, text_item: { text: "group msg" } }],
      }),
    ).toBeUndefined();
  });

  it("extracts inline ref_msg metadata and ID-only cached contextMessageIds without altering reply text", () => {
    const inlineMsg = {
      message_type: 1,
      item_list: [
        {
          type: 1,
          text_item: { text: "Where did this list come from?" },
          ref_msg: {
            title: "Weekly priorities",
            message_item: {
              type: 1,
              text_item: { text: "Weekly priorities\n1. Ship release" },
            },
          },
        },
      ],
    };
    expect(extractWeChatInboundText(inlineMsg)).toBe(
      "Where did this list come from?",
    );
    expect(extractWeChatQuoteReference(inlineMsg)).toEqual({
      quotedText: "Weekly priorities\n1. Ship release",
    });

    expect(
      extractWeChatQuoteReference({
        message_type: 1,
        item_list: [
          {
            type: 1,
            text_item: { text: "Summarize this PDF" },
            ref_msg: {
              message_item: {
                type: 4,
                file_item: { file_name: "q4-plan.pdf" },
              },
            },
          },
        ],
      }),
    ).toEqual({ quotedText: "q4-plan.pdf" });

    expect(
      extractWeChatQuoteReference(
        {
          message_type: 1,
          item_list: [
            {
              type: 1,
              text_item: { text: "Expand item 2" },
              ref_msg: { svr_id: "9007199254740995001" },
            },
          ],
        },
        (id) =>
          id === "9007199254740995001"
            ? {
                text: "1. Draft memo\n2. Review slides",
                messageId: "message_room_1",
              }
            : undefined,
      ),
    ).toEqual({
      contextMessageIds: ["message_room_1"],
      quotedText: "1. Draft memo\n2. Review slides",
    });

    // Uncached ID-only reference reports a cache miss while leaving reply text clean.
    expect(
      extractWeChatQuoteReference({
        message_type: 1,
        item_list: [
          {
            type: 1,
            text_item: { text: "Check again" },
            ref_msg: { svr_id: "999999" },
          },
        ],
      }),
    ).toEqual({ cacheMissReferenceId: "999999" });
  });

  it("resolves WeChat partial_text selections with MD5 disambiguation", () => {
    const full = "alpha beta gamma beta delta";
    const expected = "beta gamma beta";
    const md5 = createHash("md5").update(expected, "utf8").digest("hex");

    expect(
      resolveWeChatPartialQuote(full, {
        start: "beta",
        startindex: 0,
        end: "beta",
        endindex: 1,
        quotemd5: md5,
      }),
    ).toBe(expected);

    // Relative endindex=0 (first "beta" after start) resolves to the same slice.
    expect(
      resolveWeChatPartialQuote(full, {
        start: "beta",
        startindex: 0,
        end: "beta",
        endindex: 0,
        quotemd5: md5,
      }),
    ).toBe(expected);

    // Mismatched MD5 falls back to undefined so callers keep the full quote.
    expect(
      resolveWeChatPartialQuote(full, {
        start: "beta",
        startindex: 0,
        end: "beta",
        endindex: 1,
        quotemd5: "00000000000000000000000000000000",
      }),
    ).toBeUndefined();
  });
});

describe("WeChatPairingManager", () => {
  it("runs POST get_bot_qrcode, handles IDC redirect, verify code, and confirmation", async () => {
    const calls: { url: string; method: string; body?: string }[] = [];
    const responses = [
      new Response(
        JSON.stringify({
          qrcode: "qr_token_1",
          qrcode_img_content: "https://liteapp.weixin.qq.com/qr/1",
        }),
        { status: 200 },
      ),
      new Response(
        JSON.stringify({
          status: "scaned_but_redirect",
          redirect_host: "idc2.ilinkai.weixin.qq.com",
        }),
        { status: 200 },
      ),
      new Response(JSON.stringify({ status: "need_verifycode" }), {
        status: 200,
      }),
      new Response(
        JSON.stringify({
          status: "confirmed",
          bot_token: "bot_tok_xyz",
          ilink_bot_id: "bot_1@im.bot",
          ilink_user_id: "user_1@im.wechat",
          baseurl: "https://idc2.ilinkai.weixin.qq.com",
        }),
        { status: 200 },
      ),
    ];

    const fetchMock: typeof fetch = vi.fn(async (input, init) => {
      calls.push({
        url: String(input),
        method: init?.method ?? "GET",
        ...(typeof init?.body === "string" ? { body: init.body } : {}),
      });
      return responses.shift()!;
    });

    const mgr = new WeChatPairingManager({
      fetchImpl: fetchMock,
      logger: silentLogger(),
    });
    const started = await mgr.startPairing(["old_tok"]);
    expect(started.status).toBe("waiting_scan");
    expect(started.qrCodeUrl).toBe("https://liteapp.weixin.qq.com/qr/1");
    expect(calls[0]!.method).toBe("POST");
    expect(calls[0]!.url).toContain("ilink/bot/get_bot_qrcode?bot_type=3");
    expect(JSON.parse(calls[0]!.body!)).toEqual({
      local_token_list: ["old_tok"],
    });

    const redirected = await mgr.pollPairing(started.pairingId);
    expect(redirected?.status).toBe("scanned");

    const needCode = await mgr.pollPairing(started.pairingId);
    expect(needCode?.status).toBe("need_verify_code");
    expect(calls[2]!.url).toContain("https://idc2.ilinkai.weixin.qq.com/");

    const confirmed = await mgr.submitVerifyCode(started.pairingId, "4829");
    expect(calls[3]!.url).toContain("verify_code=4829");
    expect(confirmed?.status).toBe("confirmed");
    expect(confirmed?.credentials).toEqual({
      bot_token: "bot_tok_xyz",
      base_url: "https://idc2.ilinkai.weixin.qq.com",
    });
    expect(confirmed?.config).toEqual({
      bot_id: "bot_1@im.bot",
      remote_user_id: "user_1@im.wechat",
      display_label: "WeChat",
    });
  });
});

describe("WeChatClawBotAdapter", () => {
  it("delivers inbound voice transcript, sends reply with context_token, and honors -14 cooldown", async () => {
    const controller = new AbortController();
    const inbound: { externalId: string; text: string }[] = [];
    const statuses: string[] = [];
    let sentBody: Record<string, unknown> | undefined;

    const fetchMock: typeof fetch = vi.fn(async (input, init) => {
      const url = String(input);
      if (url.includes("notifystart") || url.includes("notifystop")) {
        return new Response(JSON.stringify({ ret: 0 }), { status: 200 });
      }
      if (url.includes("getupdates")) {
        if (inbound.length === 0) {
          return new Response(
            '{"ret":0,"get_updates_buf":"buf_2","msgs":[{"message_id":9007199254740993999,"from_user_id":"user_1@im.wechat","message_type":1,"context_token":"ctx_abc","item_list":[{"type":3,"voice_item":{"text":"check my calendar"}}]}]}',
            { status: 200 },
          );
        }
        controller.abort();
        return new Response(JSON.stringify({ ret: 0, msgs: [] }), {
          status: 200,
        });
      }
      if (url.includes("sendmessage")) {
        sentBody = JSON.parse(String(init?.body)) as Record<string, unknown>;
        return new Response(JSON.stringify({ ret: 0, message_id: "100" }), {
          status: 200,
        });
      }
      return new Response("{}", { status: 200 });
    });

    const adapter = new WeChatClawBotAdapter({
      bindingId: "imc_1",
      botToken: "tok_1",
      remoteUserId: "user_1@im.wechat",
      logger: silentLogger(),
      fetchImpl: fetchMock,
    });

    await adapter.start({
      signal: controller.signal,
      onInbound: async (msg) => {
        inbound.push({ externalId: msg.externalId, text: msg.text });
      },
      onStatus: async (st) => {
        statuses.push(st.runtimeStatus);
      },
    });

    expect(inbound).toEqual([
      { externalId: "9007199254740993999", text: "check my calendar" },
    ]);
    expect(statuses).toContain("connected");

    const outcome = await adapter.sendText({
      text: "You have 2 meetings.",
      roomSeq: 12,
    });
    expect(outcome).toEqual({
      ok: true,
      adapterStatePatch: {
        quote_cache: [
          { id: "9007199254740993999", text: "check my calendar" },
          { id: "100", text: "You have 2 meetings." },
        ],
      },
    });
    expect((sentBody?.msg as Record<string, unknown>)?.context_token).toBe(
      "ctx_abc",
    );
  });

  it("encrypts and uploads outbound files via AES-128-ECB CDN and decrypts inbound media", async () => {
    const controller = new AbortController();
    const inboundAttachments: {
      filename: string;
      mediaType?: string;
      bytes: number[];
    }[] = [];

    const inboundKey = Buffer.from("00112233445566778899aabbccddeeff", "hex");
    const inboundPlain = Buffer.from([
      0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
    ]);
    const enc = createCipheriv("aes-128-ecb", inboundKey, null);
    const inboundCipher = Buffer.concat([
      enc.update(inboundPlain),
      enc.final(),
    ]);

    let uploadReqAesKeyHex = "";
    let uploadedCiphertext: Buffer | undefined;
    let sendMessagePayload: Record<string, unknown> | undefined;
    let pollCount = 0;

    const fetchMock: typeof fetch = vi.fn(async (input, init) => {
      const url = String(input);
      if (url.includes("notifystart") || url.includes("notifystop")) {
        return new Response(JSON.stringify({ ret: 0 }), { status: 200 });
      }
      if (url.includes("getupdates")) {
        pollCount += 1;
        if (pollCount === 1) {
          return new Response(
            JSON.stringify({
              ret: 0,
              get_updates_buf: "buf_img",
              msgs: [
                {
                  message_id: "9001",
                  from_user_id: "user_1@im.wechat",
                  message_type: 1,
                  context_token: "ctx_media",
                  item_list: [
                    {
                      type: 2,
                      image_item: {
                        media: {
                          encrypt_query_param: "enc_q_1",
                          aes_key: inboundKey.toString("base64"),
                        },
                      },
                    },
                  ],
                },
              ],
            }),
            { status: 200 },
          );
        }
        controller.abort();
        return new Response(JSON.stringify({ ret: 0, msgs: [] }), {
          status: 200,
        });
      }
      if (url.includes("/download?")) {
        return new Response(inboundCipher, { status: 200 });
      }
      if (url.includes("getuploadurl")) {
        const body = JSON.parse(String(init?.body)) as { aeskey: string };
        uploadReqAesKeyHex = body.aeskey;
        return new Response(
          JSON.stringify({
            ret: 0,
            upload_full_url: "https://cdn.example/upload/slot1",
          }),
          { status: 200 },
        );
      }
      if (url === "https://cdn.example/upload/slot1") {
        uploadedCiphertext = Buffer.from(init?.body as Uint8Array);
        return new Response(null, {
          status: 200,
          headers: { "x-encrypted-param": "cdn_download_param_1" },
        });
      }
      if (url.includes("sendmessage")) {
        sendMessagePayload = JSON.parse(String(init?.body)) as Record<
          string,
          unknown
        >;
        return new Response(JSON.stringify({ ret: 0, message_id: "200" }), {
          status: 200,
        });
      }
      return new Response("{}", { status: 200 });
    });

    const adapter = new WeChatClawBotAdapter({
      bindingId: "imc_1",
      botToken: "tok_1",
      remoteUserId: "user_1@im.wechat",
      logger: silentLogger(),
      fetchImpl: fetchMock,
    });

    await adapter.start({
      signal: controller.signal,
      onInbound: async (msg) => {
        for (const att of msg.attachments ?? []) {
          inboundAttachments.push({
            filename: att.filename,
            ...(att.mediaType ? { mediaType: att.mediaType } : {}),
            bytes: Array.from(att.bytes),
          });
        }
      },
      onStatus: async () => {},
    });

    expect(inboundAttachments).toEqual([
      {
        filename: "image-1.png",
        mediaType: "image/png",
        bytes: Array.from(inboundPlain),
      },
    ]);

    const fileBytes = new TextEncoder().encode("Trip Plan plain text");
    const outcome = await adapter.sendMedia({
      filename: "Trip Plan.txt",
      mediaType: "text/plain",
      bytes: fileBytes,
      roomSeq: 15,
    });
    expect(outcome).toEqual({
      ok: true,
      adapterStatePatch: {
        quote_cache: [
          { id: "9001", text: "image-1.png" },
          { id: "200", text: "Trip Plan.txt" },
        ],
      },
    });
    expect(uploadReqAesKeyHex).toHaveLength(32);
    expect(uploadedCiphertext).toBeDefined();

    // Decrypt the uploaded ciphertext with the hex AES key to verify round-trip.
    const dec = createDecipheriv(
      "aes-128-ecb",
      Buffer.from(uploadReqAesKeyHex, "hex"),
      null,
    );
    const decrypted = Buffer.concat([
      dec.update(uploadedCiphertext!),
      dec.final(),
    ]);
    expect(decrypted.toString("utf8")).toBe("Trip Plan plain text");

    const item = (
      (sendMessagePayload?.msg as Record<string, unknown>)?.item_list as Record<
        string,
        unknown
      >[]
    )?.[0];
    expect(item?.type).toBe(4);
    const fileItem = item?.file_item as Record<string, unknown>;
    expect(fileItem?.file_name).toBe("Trip Plan.txt");
    const media = fileItem?.media as Record<string, unknown>;
    expect(media?.encrypt_query_param).toBe("cdn_download_param_1");
    expect(media?.aes_key).toBe(
      Buffer.from(uploadReqAesKeyHex, "utf8").toString("base64"),
    );
  });

  it("persists outbound message IDs in adapter_state, resolves svr_id and partial_text after restart, and downloads quoted media", async () => {
    const outboundFetch: typeof fetch = vi.fn(async () => {
      return new Response('{"ret":0,"message_id":9007199254740995001}', {
        status: 200,
      });
    });
    const firstAdapter = new WeChatClawBotAdapter({
      bindingId: "imc_1",
      botToken: "tok_1",
      remoteUserId: "user_1@im.wechat",
      logger: silentLogger(),
      fetchImpl: outboundFetch,
    });

    const sent = await firstAdapter.sendText({
      text: "Top priorities:\n1. Ship quote support\n2. Prepare deck",
      roomSeq: 40,
      teamHubMessageId: "message_out_40",
    });
    expect(sent.ok).toBe(true);
    if (!sent.ok) throw new Error("expected ok");
    expect(sent.adapterStatePatch).toEqual({
      quote_cache: [
        {
          id: "9007199254740995001",
          text: "Top priorities:\n1. Ship quote support\n2. Prepare deck",
          messageId: "message_out_40",
        },
      ],
    });

    // Simulate a restart hydrated with persisted adapter_state.quote_cache.
    const partialSlice = "1. Ship quote support";
    const partialMd5 = createHash("md5")
      .update(partialSlice, "utf8")
      .digest("hex");
    const refKey = Buffer.from("ffeeddccbbaa99887766554433221100", "hex");
    const refPlain = Buffer.from([
      0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
    ]);
    const enc = createCipheriv("aes-128-ecb", refKey, null);
    const refCipher = Buffer.concat([enc.update(refPlain), enc.final()]);

    const controller = new AbortController();
    const received: {
      text: string;
      contextMessageIds?: readonly string[];
      quotedText?: string;
      attachmentCount: number;
    }[] = [];
    let poll = 0;

    const restartedFetch: typeof fetch = vi.fn(async (input) => {
      const url = String(input);
      if (url.includes("notifystart") || url.includes("notifystop")) {
        return new Response(JSON.stringify({ ret: 0 }), { status: 200 });
      }
      if (url.includes("getupdates")) {
        poll += 1;
        if (poll === 1) {
          return new Response(
            `{"ret":0,"get_updates_buf":"buf_q1","msgs":[` +
              `{"message_id":9007199254740995002,"from_user_id":"user_1@im.wechat","message_type":1,"item_list":[{"type":1,"text_item":{"text":"Which sources fed this?"},"ref_msg":{"svr_id":9007199254740995001}}]},` +
              `{"message_id":9007199254740995003,"from_user_id":"user_1@im.wechat","message_type":1,"item_list":[{"type":1,"text_item":{"text":"Start with this one"},"ref_msg":{"svr_id":9007199254740995001,"partial_text":{"start":"1.","startindex":0,"end":"support","endindex":0,"quotemd5":"${partialMd5}"}}}]},` +
              `{"message_id":9007199254740995004,"from_user_id":"user_1@im.wechat","message_type":1,"item_list":[{"type":1,"text_item":{"text":"Describe this screenshot"},"ref_msg":{"title":"Chart","message_item":{"type":2,"image_item":{"media":{"full_url":"https://cdn.example/ref-img","aes_key":"${refKey.toString("base64")}"}}}}}]}` +
              `]}`,
            { status: 200 },
          );
        }
        controller.abort();
        return new Response(JSON.stringify({ ret: 0, msgs: [] }), {
          status: 200,
        });
      }
      if (url === "https://cdn.example/ref-img") {
        return new Response(new Uint8Array(refCipher), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    const restartedAdapter = new WeChatClawBotAdapter({
      bindingId: "imc_1",
      botToken: "tok_1",
      remoteUserId: "user_1@im.wechat",
      initialState: sent.adapterStatePatch,
      logger: silentLogger(),
      fetchImpl: restartedFetch,
    });

    await restartedAdapter.start({
      signal: controller.signal,
      onInbound: async (msg) => {
        received.push({
          text: msg.text,
          ...(msg.contextMessageIds
            ? { contextMessageIds: msg.contextMessageIds }
            : {}),
          ...(msg.quotedText ? { quotedText: msg.quotedText } : {}),
          attachmentCount: msg.attachments?.length ?? 0,
        });
      },
      onStatus: async () => {},
    });

    expect(received).toEqual([
      {
        text: "Which sources fed this?",
        contextMessageIds: ["message_out_40"],
        quotedText: "Top priorities:\n1. Ship quote support\n2. Prepare deck",
        attachmentCount: 0,
      },
      {
        text: "Start with this one",
        contextMessageIds: ["message_out_40"],
        quotedText: "1. Ship quote support",
        attachmentCount: 0,
      },
      {
        text: "Describe this screenshot",
        quotedText: "Chart",
        attachmentCount: 1,
      },
    ]);

    const inboundPatch = restartedAdapter.recordInboundMessageId(
      "9007199254740995002",
      "message_in_41",
    );
    expect(
      (
        inboundPatch?.quote_cache as {
          id: string;
          messageId?: string;
        }[]
      )?.find((entry) => entry.id === "9007199254740995002")?.messageId,
    ).toBe("message_in_41");
  });

  it("waits for notifystart before sending outbound messages when starting", async () => {
    const order: string[] = [];
    let releaseNotifyStart!: () => void;
    const notifyGate = new Promise<void>((resolve) => {
      releaseNotifyStart = resolve;
    });
    const controller = new AbortController();

    const fetchImpl: typeof fetch = vi.fn(async (input) => {
      const url = String(input);
      if (url.includes("notifystart")) {
        order.push("notifystart:begin");
        await notifyGate;
        order.push("notifystart:end");
        return new Response(JSON.stringify({ ret: 0 }), { status: 200 });
      }
      if (url.includes("sendmessage")) {
        order.push("sendmessage");
        return new Response(JSON.stringify({ ret: 0, message_id: "1001" }), {
          status: 200,
        });
      }
      if (url.includes("getupdates")) {
        controller.abort();
        return new Response(JSON.stringify({ ret: 0, msgs: [] }), {
          status: 200,
        });
      }
      return new Response(JSON.stringify({ ret: 0 }), { status: 200 });
    });

    const adapter = new WeChatClawBotAdapter({
      bindingId: "imc_1",
      botToken: "tok_1",
      remoteUserId: "user_1@im.wechat",
      logger: silentLogger(),
      fetchImpl,
    });

    const started = adapter.start({
      signal: controller.signal,
      onInbound: async () => {},
      onStatus: async () => {},
    });
    const sentPromise = adapter.sendText({
      roomSeq: 0,
      text: "Connected to Linger. Send a message anytime to chat with Linger.",
    });

    await Promise.resolve();
    expect(order).toEqual(["notifystart:begin"]);
    releaseNotifyStart();

    const sent = await sentPromise;
    await started;
    expect(sent.ok).toBe(true);
    expect(order).toEqual([
      "notifystart:begin",
      "notifystart:end",
      "sendmessage",
    ]);
  });
});

describe("filterWeChatMarkdown", () => {
  it("preserves Markdown links, bold, code, tables, and non-CJK italic while filtering unsupported syntax", () => {
    const input = [
      "## Summary",
      "##### Deep Heading",
      "See [Doctor Profile](https://example.com/doctor/74/494) and **key point**.",
      "Inline `a_b` with *italic* and *\u4e2d\u6587\u659c\u4f53* plus ***\u7c97\u659c\u4f53***.",
      "![chart](https://example.com/chart.png)",
      "```ts",
      "const x = '*\u4e2d\u6587*';",
      "```",
    ].join("\n");

    expect(filterWeChatMarkdown(input)).toBe(
      [
        "## Summary",
        "Deep Heading",
        "See [Doctor Profile](https://example.com/doctor/74/494) and **key point**.",
        "Inline `a_b` with *italic* and \u4e2d\u6587\u659c\u4f53 plus \u7c97\u659c\u4f53.",
        "",
        "```ts",
        "const x = '*\u4e2d\u6587*';",
        "```",
      ].join("\n"),
    );
  });

  it("does not strip bullet markers or multiplication asterisks around CJK text", () => {
    expect(filterWeChatMarkdown("* \u4e2d\u6587 *note*")).toBe(
      "* \u4e2d\u6587 *note*",
    );
    expect(filterWeChatMarkdown("3 * 5 = 15 \u4e2d\u6587 * 2 = 30")).toBe(
      "3 * 5 = 15 \u4e2d\u6587 * 2 = 30",
    );
    expect(filterWeChatMarkdown("_\u4e2d\u6587\u659c\u4f53_")).toBe(
      "\u4e2d\u6587\u659c\u4f53",
    );
  });
});

import { describe, expect, it } from "vitest";

import { setLanguage, translate } from "@/i18n/language";
import zhCN from "@/i18n/locales/zh-CN.json";

import {
  buildBlankAgentOpening,
  directRoomOpenBody,
  greetingName,
  supportsDirectRoomOpening,
} from "./blank-agent-opening";

const zhCNOptions = [
  zhCN.createAgent.openingOptionReviewCode,
  zhCN.createAgent.openingOptionResearch,
  zhCN.createAgent.openingOptionDraftEmails,
  zhCN.createAgent.openingOptionTriageInbox,
  zhCN.createAgent.openingOptionPlanWeek,
  zhCN.createAgent.openingOptionAnalyzeData,
  zhCN.createAgent.openingOptionMeetingNotes,
  zhCN.createAgent.openingOptionTrackProject,
  zhCN.createAgent.openingOptionWriteScripts,
  zhCN.createAgent.openingOptionFollowNews,
  zhCN.createAgent.openingOptionBuildPrototype,
  zhCN.createAgent.openingOptionProofread,
];

describe("blank agent opening", () => {
  it("extracts the first word of a display name without email domains", () => {
    expect(greetingName("Jenny Bin")).toBe("Jenny");
    expect(greetingName(" admin@example.com ")).toBe("admin");
    expect(greetingName("   ")).toBe("");
    expect(greetingName(undefined)).toBe("");
  });

  it("checks the direct_room_opening server capability", () => {
    expect(supportsDirectRoomOpening(undefined)).toBe(false);
    expect(
      supportsDirectRoomOpening({
        account: { created_at: "", email: "a@b.c", id: "acc-1" },
        actors: [],
      }),
    ).toBe(false);
    expect(
      supportsDirectRoomOpening({
        account: { created_at: "", email: "a@b.c", id: "acc-1" },
        actors: [],
        server_capabilities: ["local_computer_enrollment_daemon_id"],
      }),
    ).toBe(false);
    expect(
      supportsDirectRoomOpening({
        account: { created_at: "", email: "a@b.c", id: "acc-1" },
        actors: [],
        server_capabilities: [
          "local_computer_enrollment_daemon_id",
          "direct_room_opening",
        ],
      }),
    ).toBe(true);
  });

  it("builds a localized Chinese opening with three distinct options", async () => {
    await setLanguage("zh-CN");
    const opening = buildBlankAgentOpening(translate, "Jenny Bin", () => 0);
    expect(opening.greeting).toBe(
      zhCN.createAgent.openingGreetingNamed.replace("{name}", "Jenny"),
    );
    expect(opening.card_title).toBe(zhCN.createAgent.openingCardTitle);
    expect(opening.question_prompt).toBe(
      zhCN.createAgent.openingQuestionPrompt,
    );
    expect(opening.options).toHaveLength(3);
    expect(new Set(opening.options).size).toBe(3);
    for (const option of opening.options) {
      expect(zhCNOptions).toContain(option);
    }

    const unnamed = buildBlankAgentOpening(translate, "  ", () => 0);
    expect(unnamed.greeting).toBe(zhCN.createAgent.openingGreeting);
  });

  it("attaches opening in directRoomOpenBody only for non-English capable servers", async () => {
    const capableIdentity = {
      account: { created_at: "", email: "jenny@example.com", id: "acc-1" },
      actors: [
        {
          account_id: "acc-1",
          created_at: "",
          display_name: "Jenny Bin",
          handle: "@jenny",
          id: "actor-jenny",
          kind: "human" as const,
          tenant_id: "tenant-northstar",
        },
      ],
      server_capabilities: ["direct_room_opening" as const],
    };

    expect(
      directRoomOpenBody({
        identity: capableIdentity,
        language: "en",
        peerActorId: "actor-agent",
        t: translate,
        tenantId: "tenant-northstar",
      }),
    ).toEqual({ peer_actor_id: "actor-agent" });

    await setLanguage("zh-CN");
    expect(
      directRoomOpenBody({
        identity: { ...capableIdentity, server_capabilities: undefined },
        language: "zh-CN",
        peerActorId: "actor-agent",
        t: translate,
        tenantId: "tenant-northstar",
      }),
    ).toEqual({ peer_actor_id: "actor-agent" });

    const localized = directRoomOpenBody({
      identity: capableIdentity,
      language: "zh-CN",
      peerActorId: "actor-agent",
      t: translate,
      tenantId: "tenant-northstar",
    });
    expect(localized.peer_actor_id).toBe("actor-agent");
    expect(localized.opening?.greeting).toBe(
      zhCN.createAgent.openingGreetingNamed.replace("{name}", "Jenny"),
    );
    expect(localized.opening?.card_title).toBe(
      zhCN.createAgent.openingCardTitle,
    );
    expect(localized.opening?.options).toHaveLength(3);
  });
});

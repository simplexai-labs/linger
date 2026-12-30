import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { resetLanguageForTest } from "@/i18n/language";

import { SettledCardReceipt } from "./card-receipt";
import { BrowserTakeoverDecision } from "./decision-browser-takeover-view";
import { RoomMessageCard } from "./room-message-card";
import type { DecisionMessageCard } from "./room-message-card-contract";

afterEach(() => resetLanguageForTest());

const owner = { display_name: "Alice", id: "human_1", kind: "human" as const };
const agent = {
  display_name: "Helper",
  id: "agent_1",
  kind: "agent" as const,
};

function makeTakeoverCard(
  overrides: Partial<DecisionMessageCard> = {},
): DecisionMessageCard {
  return {
    browser_takeover: {
      agent_actor_id: "agent_1",
      app_name: "Google Chrome",
      bundle_id: "com.google.Chrome",
      can_takeover: true,
      has_cover: true,
      kind: "login_required",
      origin: "https://accounts.example.com",
      run_id: "run_1",
      session_id: "vp_1",
      source: "agent_browser",
      takeover_id: "to_1",
    },
    card_type: "personal_notice",
    decision_id: "decision_takeover_1",
    decision_owner: owner,
    expires_at: new Date(Date.now() + 5 * 60 * 1000).toISOString(),
    intent: "decision_requested",
    kind: "browser_takeover",
    requester: agent,
    status: "pending",
    title: "Sign in required (accounts.example.com)",
    version: 1,
    ...overrides,
  };
}

describe("BrowserTakeoverDecision", () => {
  it("renders owner actions with Skip before Done and submits both decisions", async () => {
    const onDecision = vi.fn().mockResolvedValue(undefined);
    render(
      <RoomMessageCard
        card={makeTakeoverCard()}
        currentActorId="human_1"
        messageId="msg_1"
        onDecision={onDecision}
        roomId="room-1"
        tenantId="tenant-1"
      />,
    );

    expect(
      await screen.findByRole("region", { name: "Browser action required" }),
    ).toBeVisible();
    expect(screen.queryByRole("group")).toBeNull();
    expect(screen.getByText("accounts.example.com")).toBeVisible();
    expect(
      screen.getByText(
        "Complete the check on your computer or paired phone, then confirm below.",
      ),
    ).toBeVisible();

    const buttons = screen.getAllByRole("button");
    expect(buttons.map((b) => b.textContent)).toEqual(["Skip", "Done"]);

    fireEvent.click(buttons[0]!);
    await waitFor(() =>
      expect(onDecision).toHaveBeenCalledWith({
        decision: "skipped",
        expectedVersion: 1,
        messageId: "msg_1",
        requestId: "decision_takeover_1",
      }),
    );

    fireEvent.click(buttons[1]!);
    await waitFor(() =>
      expect(onDecision).toHaveBeenCalledWith({
        decision: "done",
        expectedVersion: 1,
        messageId: "msg_1",
        requestId: "decision_takeover_1",
      }),
    );
  });

  it("hides owner hint and actions for non-owner viewers", () => {
    render(
      <BrowserTakeoverDecision
        card={makeTakeoverCard()}
        currentActorId="human_other"
        messageId="msg_1"
        onDecision={vi.fn()}
      />,
    );

    expect(screen.queryByRole("button")).toBeNull();
    expect(
      screen.queryByText(
        "Complete the check on your computer or paired phone, then confirm below.",
      ),
    ).toBeNull();
    expect(screen.getByText("accounts.example.com")).toBeVisible();
  });

  it("renders settled done, skipped, and expired CardDone states without hint or buttons", () => {
    const { rerender } = render(
      <BrowserTakeoverDecision
        card={makeTakeoverCard({
          answer: { decision: "done" },
          outcome_code: "returned",
          status: "answered",
          version: 2,
        })}
        currentActorId="human_1"
        messageId="msg_1"
        onDecision={vi.fn()}
      />,
    );
    expect(screen.getByText("Done")).toBeVisible();
    expect(screen.queryByRole("button")).toBeNull();
    expect(
      screen.queryByText(/Complete the check on your computer/),
    ).toBeNull();

    rerender(
      <BrowserTakeoverDecision
        card={makeTakeoverCard({
          answer: { decision: "skipped" },
          outcome_code: "cancelled",
          status: "answered",
          version: 2,
        })}
        currentActorId="human_1"
        messageId="msg_1"
        onDecision={vi.fn()}
      />,
    );
    expect(screen.getByText("Skipped")).toBeVisible();

    rerender(
      <BrowserTakeoverDecision
        card={makeTakeoverCard({
          outcome_code: "stopped_by_user",
          status: "expired",
          version: 2,
        })}
        currentActorId="human_1"
        messageId="msg_1"
        onDecision={vi.fn()}
      />,
    );
    expect(screen.getByText("Stopped")).toBeVisible();
  });

  it("collapses into SettledCardReceipt and expands cleanly for both browser and desktop_window cards", async () => {
    const desktopCard = makeTakeoverCard({
      answer: { decision: "done" },
      browser_takeover: {
        agent_actor_id: "agent_1",
        app_name: "Finder",
        bundle_id: "com.apple.finder",
        can_takeover: true,
        has_cover: false,
        kind: "verification",
        origin: "",
        run_id: "run_1",
        session_id: "vp_2",
        source: "desktop_window",
        takeover_id: "to_desktop",
      },
      outcome_code: "returned",
      status: "answered",
      title: "Verification required (Finder)",
      version: 2,
    });

    const { unmount } = render(
      <SettledCardReceipt
        card={desktopCard}
        currentActorId="human_1"
        messageId="msg_2"
        onDecision={vi.fn()}
        roomId="room-1"
        tenantId="tenant-1"
      />,
    );

    const receipt = screen.getByRole("button", {
      name: /Completed Finder/,
    });
    expect(receipt).toHaveClass("card-receipt");
    expect(receipt).toHaveTextContent("Finder");

    fireEvent.click(receipt);
    const region = await screen.findByRole("region", {
      name: "Browser action required",
    });
    expect(region).toBeVisible();
    expect(screen.getByText("Finder")).toBeVisible();
    expect(screen.getByText("Done")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Collapse" }));
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: /Completed Finder/ }),
      ).toBeVisible(),
    );
    unmount();

    const browserCard = makeTakeoverCard({
      answer: { decision: "skipped" },
      outcome_code: "cancelled",
      status: "answered",
      version: 2,
    });
    render(
      <SettledCardReceipt
        card={browserCard}
        currentActorId="human_1"
        messageId="msg_3"
        onDecision={vi.fn()}
        roomId="room-1"
        tenantId="tenant-1"
      />,
    );
    const browserReceipt = screen.getByRole("button", {
      name: /Skipped accounts\.example\.com/,
    });
    expect(browserReceipt).toHaveClass("card-receipt");
    fireEvent.click(browserReceipt);
    expect(
      await screen.findByRole("region", { name: "Browser action required" }),
    ).toBeVisible();
    expect(screen.getByText("Skipped")).toBeVisible();
  });
});

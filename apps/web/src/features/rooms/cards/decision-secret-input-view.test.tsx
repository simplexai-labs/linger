import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";

import { SettledCardReceipt } from "./card-receipt";
import { RoomMessageCard } from "./room-message-card";
import type { DecisionMessageCard } from "./room-message-card-contract";

const pendingCard: DecisionMessageCard = {
  card_type: "personal_notice",
  intent: "decision_requested",
  version: 1,
  decision_id: "decision-secret-1",
  kind: "secret_input",
  status: "pending",
  title: "Magpie API Key",
  secret_input: {
    title: "Magpie API Key",
    purpose: "Write the provider API key into Magpie's config file.",
    field_label: "API Key",
    target: "~/.config/magpie/config.json",
    placeholder: "sk-...",
  },
  decision_owner: { id: "alice", display_name: "Alice", kind: "human" },
  requester: { id: "agent-1", display_name: "Linger", kind: "agent" },
};

function setup(next: DecisionMessageCard = pendingCard, actorId = "alice") {
  const runtime = createTestTeamHubRuntime();
  const decision = vi.fn().mockResolvedValue(undefined);
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <RoomMessageCard
          card={next}
          currentActorId={actorId}
          messageId="message-1"
          onDecision={decision}
          roomId="room-1"
          tenantId="tenant_one"
        />
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );
  return { decision, queryClient, runtime };
}

describe("Secret input decision card", () => {
  it("renders a masked password input and posts out-of-band to /v0/decisions/:id/secret", async () => {
    const { decision, runtime } = setup();
    let submittedBody: unknown;
    runtime.server.on("POST", "/v0/decisions/{decisionId}/secret", (req) => {
      submittedBody = req.body;
      return {
        id: "message-1",
        tenant_id: "tenant_one",
        room_id: "room-1",
        author: {
          id: "agent-1",
          tenant_id: "tenant_one",
          kind: "agent",
          display_name: "Linger",
        },
        message_kind: "conversation",
        raw_message: "@Alice Magpie API Key",
        segments: [],
        attachments: [],
        created_at: "2026-12-30T10:00:00Z",
        card: {
          ...pendingCard,
          version: 2,
          status: "answered",
          answer: { decision: "submitted" },
        },
      };
    });

    const box = await screen.findByRole("region", {
      name: "Secret input requested",
    });
    expect(box).toHaveTextContent("Magpie API Key");
    expect(box).toHaveTextContent("~/.config/magpie/config.json");

    const input = within(box).getByLabelText("API Key");
    expect(input).toHaveAttribute("type", "password");
    expect(input).toHaveAttribute("autocomplete", "off");
    expect(input).toHaveAttribute("placeholder", "sk-...");

    const submitButton = within(box).getByRole("button", { name: "Submit" });
    expect(submitButton).toHaveAttribute("data-voice-risk", "confirm");
    fireEvent.change(input, { target: { value: "sk-live-secret-999" } });
    fireEvent.click(submitButton);

    await waitFor(() =>
      expect(submittedBody).toEqual({
        expected_version: 1,
        secret: "sk-live-secret-999",
      }),
    );
    expect(decision).not.toHaveBeenCalled();
    await waitFor(() => expect(input).toHaveValue(""));
  });

  it("declines through onDecision without touching the secret endpoint", async () => {
    const { decision } = setup();
    const declineButton = await screen.findByRole("button", {
      name: "Decline request",
    });
    expect(declineButton).toHaveAttribute("data-voice-risk", "confirm");
    fireEvent.click(declineButton);
    await waitFor(() =>
      expect(decision).toHaveBeenCalledWith({
        decision: "deny",
        expectedVersion: 1,
        messageId: "message-1",
        requestId: "decision-secret-1",
      }),
    );
  });

  it("surfaces submission errors cleanly without clearing user context", async () => {
    const { runtime } = setup();
    runtime.server.on(
      "POST",
      "/v0/decisions/{decisionId}/secret",
      () =>
        new Response(
          JSON.stringify({
            error: {
              code: "SECRET_STORAGE_UNAVAILABLE",
              message: "This deployment cannot store ephemeral secrets",
            },
          }),
          { status: 503, headers: { "Content-Type": "application/json" } },
        ),
    );
    const input = await screen.findByLabelText("API Key");
    fireEvent.change(input, { target: { value: "sk-fail-test" } });
    fireEvent.click(screen.getByRole("button", { name: "Submit" }));
    expect(
      await screen.findByText("This deployment cannot store ephemeral secrets"),
    ).toBeVisible();
  });

  it("hides interactive controls for non-owner room members", async () => {
    setup(pendingCard, "bob");
    const box = await screen.findByRole("region", {
      name: "Secret input requested",
    });
    expect(box).toHaveTextContent("Magpie API Key");
    expect(within(box).queryByLabelText("API Key")).toBeNull();
    expect(within(box).queryByRole("button")).toBeNull();
  });

  it("renders a redacted collapsed receipt for submitted cards and declined cards", () => {
    const runtime = createTestTeamHubRuntime();
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const answeredCard: DecisionMessageCard = {
      ...pendingCard,
      version: 2,
      status: "answered",
      answer: { decision: "submitted" },
    };
    const { rerender } = render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <SettledCardReceipt
            card={answeredCard}
            currentActorId="alice"
            messageId="message-1"
            onDecision={vi.fn()}
            roomId="room-1"
            tenantId="tenant_one"
          />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    expect(screen.getByText("Submitted Magpie API Key")).toBeVisible();
    expect(screen.getByText("Submitted securely")).toBeVisible();

    rerender(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <SettledCardReceipt
            card={{
              ...pendingCard,
              version: 2,
              status: "denied",
              answer: { decision: "deny" },
            }}
            currentActorId="alice"
            messageId="message-1"
            onDecision={vi.fn()}
            roomId="room-1"
            tenantId="tenant_one"
          />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    expect(screen.getByText("Declined Magpie API Key")).toBeVisible();
  });
});

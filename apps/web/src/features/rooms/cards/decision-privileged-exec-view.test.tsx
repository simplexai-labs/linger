import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";

import { SettledCardReceipt } from "./card-receipt";
import { RoomMessageCard } from "./room-message-card";
import type { DecisionMessageCard } from "./room-message-card-contract";

const digest = "a9f3c218".padEnd(64, "0");

function makeCard(
  overrides: Partial<DecisionMessageCard> = {},
  viewOverrides: Partial<
    NonNullable<DecisionMessageCard["privileged_exec"]>
  > = {},
): DecisionMessageCard {
  const expiresAt = new Date(Date.now() + 180_000).toISOString();
  return {
    card_type: "personal_notice",
    intent: "decision_requested",
    version: 1,
    decision_id: "decision_priv_1",
    kind: "privileged_exec",
    status: "pending",
    title: "Configure Wi-Fi DNS",
    expires_at: expiresAt,
    decision_owner: { id: "alice", display_name: "Alice", kind: "human" },
    requester: { id: "ops", display_name: "Ops", kind: "agent" },
    privileged_exec: {
      computer_id: "computer_mac_1",
      title: "Configure Wi-Fi DNS",
      purpose: "Switch DNS resolvers to Cloudflare and Google DNS.",
      command_display: "sudo networksetup -setdnsservers Wi-Fi 1.1.1.1 8.8.8.8",
      argv: ["networksetup", "-setdnsservers", "Wi-Fi", "1.1.1.1", "8.8.8.8"],
      cwd: "/Users/alice",
      host_name: "Alice's MacBook Pro",
      platform: "darwin",
      command_digest: digest,
      risk_level: "high",
      requires_password: true,
      expires_at: expiresAt,
      max_attempts: 3,
      attempts_used: 0,
      exec_timeout_seconds: 60,
      ...viewOverrides,
    },
    ...overrides,
  };
}

function setup(card: DecisionMessageCard = makeCard(), actorId = "alice") {
  const runtime = createTestTeamHubRuntime();
  const postSpy = vi.spyOn(runtime.client.api, "POST");
  const getSpy = vi.spyOn(runtime.client.api, "GET");
  const decision = vi.fn().mockResolvedValue(undefined);
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const renderCard = (nextCard: DecisionMessageCard) => (
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <RoomMessageCard
          card={nextCard}
          currentActorId={actorId}
          messageId="msg_priv_1"
          onDecision={decision}
          roomId="room_1"
          tenantId="tenant_1"
        />
      </TeamHubRuntimeProvider>
    </QueryClientProvider>
  );
  const view = render(renderCard(card));
  return {
    decision,
    getSpy,
    postSpy,
    queryClient,
    rerenderCard: (nextCard: DecisionMessageCard) =>
      view.rerender(renderCard(nextCard)),
    runtime,
  };
}

describe("PrivilegedExecDecision", () => {
  it("uses two-step reveal, submits bound confirm_digest + password, and clears password immediately", async () => {
    const card = makeCard();
    const { postSpy } = setup(card);
    postSpy.mockResolvedValueOnce({
      data: {
        id: "msg_priv_1",
        tenant_id: "tenant_1",
        room_id: "room_1",
        author: {
          id: "ops",
          tenant_id: "tenant_1",
          kind: "agent",
          display_name: "Ops",
        },
        message_kind: "conversation",
        raw_message: "Configure Wi-Fi DNS",
        segments: [{ type: "text", content: "Configure Wi-Fi DNS" }],
        attachments: [],
        created_at: new Date().toISOString(),
        card: { ...card, status: "succeeded", version: 3 },
      },
      response: new Response(),
    });

    expect(
      await screen.findByText(
        "sudo networksetup -setdnsservers Wi-Fi 1.1.1.1 8.8.8.8",
      ),
    ).toBeVisible();
    expect(screen.getByText("sha256:a9f3c218")).toBeVisible();
    expect(
      screen.queryByPlaceholderText("Enter administrator password"),
    ).toBeNull();

    const revealBtn = screen.getByRole("button", {
      name: "Enter password & authorize",
    });
    expect(revealBtn).toHaveAttribute("data-voice-risk", "never");
    fireEvent.click(revealBtn);

    const input = screen.getByPlaceholderText("Enter administrator password");
    expect(input).toHaveAttribute("type", "password");
    fireEvent.change(input, { target: { value: "admin-pass-99" } });

    const submitBtn = screen.getByRole("button", { name: "Authorize & run" });
    expect(submitBtn).toHaveAttribute("data-voice-risk", "never");
    fireEvent.click(submitBtn);

    // Password is cleared synchronously before network resolution.
    expect(input).toHaveValue("");
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "/v0/decisions/{decisionId}/privileged-exec",
        expect.objectContaining({
          params: { path: { decisionId: "decision_priv_1" } },
          body: {
            expected_version: 1,
            confirm_digest: digest,
            password: "admin-pass-99",
          },
        }),
      );
    });
  });

  it("keeps lockbox open across intermediate SSE executing updates and retries cleanly after 403 INVALID_PASSWORD", async () => {
    const card = makeCard();
    const { postSpy, rerenderCard } = setup(card);

    let rejectPost!: (err: unknown) => void;
    postSpy.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectPost = reject;
        }),
    );

    fireEvent.click(
      await screen.findByRole("button", { name: "Enter password & authorize" }),
    );
    const input = screen.getByPlaceholderText("Enter administrator password");
    fireEvent.change(input, { target: { value: "wrong-pw" } });
    fireEvent.click(screen.getByRole("button", { name: "Authorize & run" }));

    // Server broadcasts SSE executing update before sudo responds.
    rerenderCard(makeCard({ status: "executing", version: 2 }));
    expect(screen.getByText("Running")).toBeVisible();

    // Server rejects with 403 INVALID_PASSWORD and rolls status back to pending via SSE.
    rejectPost(
      new TeamHubError({
        code: "INVALID_PASSWORD",
        message: "Incorrect administrator password",
        status: 403,
        details: [
          { field: "attempts_used", reason: "1" },
          { field: "attempts_remaining", reason: "2" },
          { field: "max_attempts", reason: "3" },
          { field: "version", reason: "3" },
        ],
      }),
    );
    rerenderCard(
      makeCard({ status: "pending", version: 3 }, { attempts_used: 1 }),
    );

    // Lockbox must stay expanded (not reset to review) with inline error and retry input.
    expect(
      await screen.findByText("Incorrect password. 2 left."),
    ).toBeVisible();
    expect(screen.getByText("2 left")).toBeVisible();
    const retryInput = screen.getByPlaceholderText(
      "Enter administrator password",
    );
    expect(retryInput).toHaveValue("");

    postSpy.mockResolvedValueOnce({
      data: undefined,
      response: new Response(),
    });
    fireEvent.change(retryInput, { target: { value: "second-try" } });
    fireEvent.click(screen.getByRole("button", { name: "Authorize & run" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenLastCalledWith(
        "/v0/decisions/{decisionId}/privileged-exec",
        expect.objectContaining({
          body: expect.objectContaining({ expected_version: 3 }),
        }),
      );
    });
  });

  it("refreshes the authoritative message on terminal 409 AUTH_FAILED_LIMIT", async () => {
    const card = makeCard({ version: 5 }, { attempts_used: 2 });
    const { getSpy, postSpy } = setup(card);
    postSpy.mockRejectedValueOnce(
      new TeamHubError({
        code: "AUTH_FAILED_LIMIT",
        message: "Locked",
        status: 409,
        details: [
          { field: "attempts_used", reason: "3" },
          { field: "attempts_remaining", reason: "0" },
          { field: "max_attempts", reason: "3" },
          { field: "version", reason: "7" },
        ],
      }),
    );
    getSpy.mockResolvedValueOnce({
      data: {
        id: "msg_priv_1",
        tenant_id: "tenant_1",
        room_id: "room_1",
        author: {
          id: "ops",
          tenant_id: "tenant_1",
          kind: "agent",
          display_name: "Ops",
        },
        message_kind: "conversation",
        raw_message: "Configure Wi-Fi DNS",
        segments: [{ type: "text", content: "Configure Wi-Fi DNS" }],
        attachments: [],
        created_at: new Date().toISOString(),
        card: makeCard(
          { status: "failed", outcome_code: "auth_failed_limit", version: 7 },
          { attempts_used: 3 },
        ),
      },
      response: new Response(),
    });

    fireEvent.click(
      await screen.findByRole("button", { name: "Enter password & authorize" }),
    );
    fireEvent.change(
      screen.getByPlaceholderText("Enter administrator password"),
      { target: { value: "third-wrong" } },
    );
    fireEvent.click(screen.getByRole("button", { name: "Authorize & run" }));

    expect(
      await screen.findByText("Locked after 3 failed password attempts"),
    ).toBeVisible();
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith(
        "/v0/rooms/{roomId}/messages/{messageId}",
        expect.objectContaining({
          params: { path: { roomId: "room_1", messageId: "msg_priv_1" } },
        }),
      );
    });
  });

  it("clears draft password on window blur and Escape", async () => {
    setup(makeCard());
    fireEvent.click(
      await screen.findByRole("button", { name: "Enter password & authorize" }),
    );
    const input = screen.getByPlaceholderText("Enter administrator password");
    fireEvent.change(input, { target: { value: "sensitive-draft" } });
    expect(input).toHaveValue("sensitive-draft");

    fireEvent(window, new Event("blur"));
    expect(input).toHaveValue("");

    fireEvent.change(input, { target: { value: "another-draft" } });
    fireEvent.keyDown(input, { key: "Escape" });
    expect(
      screen.queryByPlaceholderText("Enter administrator password"),
    ).toBeNull();
  });

  it("renders zero input box for requires_password=false and enforces two-click guard on high risk", async () => {
    const card = makeCard(
      {},
      {
        requires_password: false,
        risk_level: "high",
        command_display: "launchctl kickstart -k gui/501/com.linger.helper",
      },
    );
    const { postSpy } = setup(card);
    postSpy.mockResolvedValueOnce({
      data: undefined,
      response: new Response(),
    });

    expect(
      await screen.findByText(
        "launchctl kickstart -k gui/501/com.linger.helper",
      ),
    ).toBeVisible();
    expect(
      screen.queryByPlaceholderText("Enter administrator password"),
    ).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Confirm & run" }));
    expect(postSpy).not.toHaveBeenCalled();
    expect(screen.getByText("Click again to confirm")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Confirm & run" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "/v0/decisions/{decisionId}/privileged-exec",
        expect.objectContaining({
          body: {
            expected_version: 1,
            confirm_digest: digest,
          },
        }),
      );
    });
  });

  it("refreshes the authoritative card when 403 INVALID_PASSWORD resolves while still executing and localizes COMPUTER_MISMATCH", async () => {
    const card = makeCard();
    const { getSpy, postSpy, rerenderCard } = setup(card);

    let rejectPost!: (err: unknown) => void;
    postSpy.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectPost = reject;
        }),
    );
    getSpy.mockResolvedValueOnce({
      data: {
        id: "msg_priv_1",
        tenant_id: "tenant_1",
        room_id: "room_1",
        author: {
          id: "ops",
          tenant_id: "tenant_1",
          kind: "agent",
          display_name: "Ops",
        },
        message_kind: "conversation",
        raw_message: "Configure Wi-Fi DNS",
        segments: [{ type: "text", content: "Configure Wi-Fi DNS" }],
        attachments: [],
        created_at: new Date().toISOString(),
        card: makeCard({ status: "pending", version: 3 }, { attempts_used: 1 }),
      },
      response: new Response(),
    });

    fireEvent.click(
      await screen.findByRole("button", { name: "Enter password & authorize" }),
    );
    fireEvent.change(
      screen.getByPlaceholderText("Enter administrator password"),
      { target: { value: "wrong-pw-lag" } },
    );
    fireEvent.click(screen.getByRole("button", { name: "Authorize & run" }));

    // SSE delivered v2 executing, and HTTP 403 resolves BEFORE SSE delivers v3 pending.
    rerenderCard(makeCard({ status: "executing", version: 2 }));
    rejectPost(
      new TeamHubError({
        code: "INVALID_PASSWORD",
        message: "Incorrect administrator password",
        status: 403,
        details: [
          { field: "attempts_used", reason: "1" },
          { field: "attempts_remaining", reason: "2" },
          { field: "max_attempts", reason: "3" },
          { field: "version", reason: "3" },
        ],
      }),
    );

    // Must actively fetch authoritative v3 rather than staying stuck behind "Running".
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith(
        "/v0/rooms/{roomId}/messages/{messageId}",
        expect.objectContaining({
          params: { path: { roomId: "room_1", messageId: "msg_priv_1" } },
        }),
      );
    });

    // Once v3 pending renders, lockbox stays expanded with inline error and empty password.
    rerenderCard(
      makeCard({ status: "pending", version: 3 }, { attempts_used: 1 }),
    );
    expect(
      await screen.findByText("Incorrect password. 2 left."),
    ).toBeVisible();
    expect(
      screen.getByPlaceholderText("Enter administrator password"),
    ).toHaveValue("");

    // Test localized COMPUTER_MISMATCH handling.
    postSpy.mockRejectedValueOnce(
      new TeamHubError({
        code: "COMPUTER_MISMATCH",
        message: "Raw backend computer mismatch",
        status: 409,
      }),
    );
    fireEvent.change(
      screen.getByPlaceholderText("Enter administrator password"),
      { target: { value: "another-pw" } },
    );
    fireEvent.click(screen.getByRole("button", { name: "Authorize & run" }));
    expect(
      await screen.findByText(
        "Connected computer does not match this request. Refresh and try again.",
      ),
    ).toBeVisible();
  });

  it("discards draft password and visibility toggle across server version transitions", async () => {
    const { rerenderCard } = setup(makeCard({ version: 1 }));
    fireEvent.click(
      await screen.findByRole("button", { name: "Enter password & authorize" }),
    );
    const input = screen.getByPlaceholderText("Enter administrator password");
    fireEvent.change(input, { target: { value: "tab-one-secret" } });
    fireEvent.click(screen.getByRole("button", { name: "Show password" }));
    expect(input).toHaveAttribute("type", "text");
    expect(input).toHaveValue("tab-one-secret");

    // Another tab starts execution (v2) and rolls back to pending (v3).
    rerenderCard(makeCard({ status: "executing", version: 2 }));
    rerenderCard(
      makeCard({ status: "pending", version: 3 }, { attempts_used: 1 }),
    );

    const refreshedInput = screen.getByPlaceholderText(
      "Enter administrator password",
    );
    expect(refreshedInput).toHaveAttribute("type", "password");
    expect(refreshedInput).toHaveValue("");
  });

  it("shows read-only owner notice, unknown footer, and settled receipts for succeeded and exec_timeout", async () => {
    setup(makeCard(), "bob");
    expect(
      await screen.findByText("Only Alice can authorize this command."),
    ).toBeVisible();
    expect(screen.queryByRole("button")).toBeNull();

    setup(
      makeCard({ status: "unknown", outcome_code: "exec_unknown", version: 3 }),
      "alice",
    );
    expect(
      await screen.findByText(/Execution outcome uncertain/i),
    ).toBeVisible();

    const settled = makeCard(
      {
        status: "succeeded",
        outcome_code: "succeeded",
        version: 3,
      },
      {
        result: { exit_code: 0, duration_ms: 420, output_preview: "DNS set." },
      },
    );
    const timedOut = makeCard({
      status: "expired",
      outcome_code: "exec_timeout",
      version: 3,
    });
    const runtime = createTestTeamHubRuntime();
    render(
      <QueryClientProvider
        client={
          new QueryClient({ defaultOptions: { queries: { retry: false } } })
        }
      >
        <TeamHubRuntimeProvider runtime={runtime}>
          <SettledCardReceipt
            card={settled}
            currentActorId="alice"
            messageId="msg_priv_settled"
            onDecision={vi.fn()}
            roomId="room_1"
            tenantId="tenant_1"
          />
          <SettledCardReceipt
            card={timedOut}
            currentActorId="alice"
            messageId="msg_priv_timeout"
            onDecision={vi.fn()}
            roomId="room_1"
            tenantId="tenant_1"
          />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    expect(
      screen.getByRole("button", { name: /Completed Configure Wi-Fi DNS/i }),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: /Timed out Configure Wi-Fi DNS/i }),
    ).toBeVisible();
  });
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  fireEvent,
  render,
  screen,
  within,
  waitFor,
} from "@testing-library/react";
import { Suspense } from "react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { describe, expect, it, vi } from "vitest";

import {
  createTestTeamHubRuntime,
  type TestTeamHubRuntime,
} from "@/test/teamhub-test-runtime";
import {
  teamHubErrorResponse,
  type TestRouteHandler,
} from "@/test/teamhub-test-server";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";

import type {
  TeamHubWorkItem,
  TeamHubWorkItemPage,
} from "@/features/teamhub/teamhub-types";
import { tenantWorkItemTargetQueryKey } from "./work-item-queries";
import { WorkOverviewPage } from "./work-overview";
import { WorkItemsPage } from "./work-items-page";

describe("Tenant work overview", () => {
  it("switches automation tiers, pauses the shared Routine and saves a schedule in an eligible Room", async () => {
    const runtime = await testRuntime();
    const room = runtime.seed.rooms[0]!;
    const tiers = ["P0", "P1", "P2"];
    const cadence = { kind: "daily", hour: 9, minute: 0, timezone: "UTC" };
    const page = { has_more: false };
    const toggle = vi.fn<TestRouteHandler>(() => ({}));
    const create = vi.fn<TestRouteHandler>(() => ({}));
    runtime.server
      .on("GET", "/v0/tenants/{tenantId}/rooms", () => ({
        page,
        items: [
          room,
          { ...room, id: "left", name: "Left", participation: "left" },
          { ...room, id: "thread", name: "Thread", kind: "thread" },
          { ...room, id: "channel", name: "Channel", channel: "imessage" },
        ],
      }))
      .on("GET", "/v0/tenants/{tenantId}/automations", () => ({
        page,
        capability_matrix: tiers.map((tier) => ({
          tier,
          trigger_types: ["once"],
          sources: ["gmail"],
        })),
        items: tiers.map((tier) => ({
          id: tier,
          tier,
          room_name: room.name,
          last_outcome: "never",
          source: "gmail",
          routine: {
            id: tier === "P0" ? "scheduled" : "shared",
            name: "Rule " + tier,
            room_id: room.id,
            revision: 4,
            enabled: tier === "P0" || !toggle.mock.calls.length,
            ...(tier === "P0" ? { cadence } : { listener: { app: "gmail" } }),
          },
        })),
      }))
      .on("PATCH", "/v0/routines/{routineId}", toggle)
      .on("POST", "/v0/rooms/{roomId}/routines", create);
    renderPage(runtime, "/t/tenant-northstar/automations");
    await screen.findByText("Rule P0");
    for (const tier of ["P1", "P2"]) {
      fireEvent.click(screen.getByRole("button", { name: new RegExp(tier) }));
      expect(
        screen
          .getAllByRole("heading", { name: /Rule/ })
          .map((node) => node.textContent),
      ).toEqual(["Rule " + tier]);
    }
    fireEvent.click(screen.getByRole("button", { name: "Pause" }));
    await screen.findByRole("button", { name: "Resume" });
    expect(toggle.mock.calls[0]?.[0]).toMatchObject({
      params: { routineId: "shared" },
      body: { enabled: false, expected_revision: 4 },
    });
    fireEvent.click(screen.getByRole("button", { name: /P0/ }));
    const selector = screen.getByLabelText<HTMLSelectElement>("Choose a room");
    expect(Array.from(selector.options, (option) => option.value)).toEqual([
      "",
      room.id,
    ]);
    fireEvent.change(selector, { target: { value: room.id } });
    const dialog = await screen.findByRole("dialog", { name: "New routine" });
    fireEvent.change(within(dialog).getByLabelText("Instruction"), {
      target: { value: "Send summary" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(create.mock.calls[0]?.[0]).toMatchObject({
      params: { roomId: room.id },
      body: { instruction: "Send summary" },
    });
  });

  it("renders the hierarchy and stale reminder and updates parent, conversations and progress", async () => {
    const runtime = await testRuntime();
    const actor = runtime.seed.identity.actors[0]!;
    const parent = workItem(actor, { id: "parent", title: "Launch" });
    const child = workItem(actor, {
      id: "child",
      title: "Write notes",
      progress_revision: 1,
      parent_work_item_id: parent.id,
      stale_reminder_at: "2026-08-03T00:00:00Z",
    });
    const other = workItem(actor, {
      id: "other",
      title: "Preparation",
      state: "in_progress",
    });
    seedWorkItems(runtime, [child, parent, other]);
    const room = runtime.seed.rooms[0]!;
    runtime.server.on("GET", "/v0/tenants/{tenantId}/rooms", () => ({
      page: { has_more: false },
      items: [
        room,
        { ...room, id: "left", name: "Left", participation: "left" },
      ],
    }));
    const patches: unknown[] = [];
    runtime.server.on("PATCH", WORK_ITEM_PATH, ({ body }) => {
      patches.push(body);
      const { progress, ...fields } = body as Partial<TeamHubWorkItem> & {
        progress?: string;
      };
      const current = runtime.seed.workItems[0]!;
      const updated = {
        ...current,
        ...fields,
        version: current.version + 1,
        stale_reminder_at: progress ? undefined : current.stale_reminder_at,
      };
      runtime.seed.workItems[0] = updated;
      return updated;
    });
    renderPage(runtime, "/t/tenant-northstar/dashboard/child");
    const drawer = within(await screen.findByRole("complementary"));
    const column = within(screen.getByRole("region", { name: "Todo" }));
    const cards = column.getAllByRole("link");
    expect(cards[0]).toHaveTextContent("Launch");
    expect(cards[1]).toHaveTextContent("Write notes");
    expect(cards[1]?.closest("li")).toHaveStyle({ paddingInlineStart: "12px" });
    expect(column.getByText("No progress for 72h")).toBeVisible();
    expect(drawer.getByText("No progress for 72h")).toBeVisible();
    const sessions = drawer.getByLabelText("Link a conversation");
    expect(within(sessions).queryByText("Left")).toBeNull();
    fireEvent.change(sessions, { target: { value: room.id } });
    fireEvent.click(await drawer.findByRole("button", { name: "Unlink" }));
    await drawer.findByLabelText("Link a conversation");
    fireEvent.change(drawer.getByLabelText("Parent"), {
      target: { value: other.id },
    });
    await drawer.findByRole("link", { name: /Preparation/ });
    fireEvent.click(drawer.getByRole("button", { name: "Record progress" }));
    await waitFor(() =>
      expect(screen.queryAllByText("No progress for 72h")).toHaveLength(0),
    );
    expect(patches).toEqual([
      { expected_version: 1, session_room_ids: [room.id] },
      { expected_version: 2, session_room_ids: [] },
      { expected_version: 3, parent_work_item_id: other.id },
      { expected_version: 4, progress: "submitted" },
    ]);
  });

  it("keeps independent Run links and removes settled and expired reviews", async () => {
    const runtime = await testRuntime();
    const room = { room_id: "room-all", room_name: "Release" };
    let pending = true;
    runtime.server.on("GET", "/v0/tenants/{tenantId}/work-overview", () => ({
      snapshot_at: "2026-08-01T00:00:00Z",
      revision: pending ? "one" : "two",
      live_center: (["running", "failed"] as const).map((category) => ({
        ...room,
        category,
        status: category,
        run_id: category,
        agent_actor_id: "agent",
        title: "Release check",
      })),
      needs_you: pending
        ? [
            {
              ...room,
              kind: "runtime_permission",
              message_id: "review",
              decision_id: "first",
            },
            {
              ...room,
              kind: "question",
              message_id: "old",
              decision_id: "second",
              expires_at: "2000-01-01T00:00:00Z",
            },
          ]
        : [],
    }));
    const queries = renderPage(runtime, "/t/tenant-northstar/live-center");
    const links = await screen.findAllByRole("link", { name: /Release check/ });
    expect(links.map((link) => link.getAttribute("href"))).toEqual([
      "/t/tenant-northstar/rooms/room-all/chat?activityRun=running&agent=agent",
      "/t/tenant-northstar/rooms/room-all/chat?activityRun=failed&agent=agent",
    ]);
    fireEvent.click(screen.getByRole("link", { name: "Needs You" }));
    expect(
      await screen.findByRole("link", { name: /Review a permission request/ }),
    ).toHaveAttribute(
      "href",
      "/t/tenant-northstar/rooms/room-all/chat?message=review",
    );
    expect(screen.queryByText("Review a decision")).toBeNull();
    pending = false;
    await act(async () => {
      await queries.invalidateQueries();
    });
    expect(await screen.findByText(/all caught up/)).toBeInTheDocument();
    expect(screen.queryByText("Review a permission request")).toBeNull();
  });
});

describe("Dashboard page", () => {
  it("renders the authoritative lifecycle as a four-column board", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    seedWorkItems(runtime, [
      workItem(human, { id: "workitem-todo", title: "Plan release" }),
      workItem(human, {
        id: "workitem-progress",
        state: "in_progress",
        title: "Implement release",
      }),
      workItem(human, {
        id: "workitem-done",
        resolution: "completed",
        state: "resolved",
        title: "Verify release",
      }),
      workItem(human, {
        id: "workitem-closed",
        resolution: "not_planned",
        state: "resolved",
        title: "Retire old release",
      }),
    ]);

    renderPage(runtime);

    expect(
      await screen.findByRole("heading", { name: "Dashboard" }),
    ).toBeVisible();
    expect(
      within(screen.getByRole("region", { name: "Todo" })).getByText(
        "Plan release",
      ),
    ).toBeVisible();
    expect(
      within(screen.getByRole("region", { name: "In progress" })).getByText(
        "Implement release",
      ),
    ).toBeVisible();
    expect(
      within(screen.getByRole("region", { name: "Done" })).getByText(
        "Verify release",
      ),
    ).toBeVisible();
    expect(
      within(screen.getByRole("region", { name: "Closed" })).getByText(
        "Retire old release",
      ),
    ).toBeVisible();
    expect(
      screen.queryByRole("button", { name: "Create Work Item" }),
    ).not.toBeInTheDocument();
  });

  it("opens a detail drawer for deep-linked and clicked Work Items and closes cleanly", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const item = workItem(human, {
      description: "Investigate delegated task completion.",
      id: "workitem-linked",
      kind: "task",
      origin_room_id: "room-all",
      state: "in_progress",
      task_execution: {
        control_revision: 1,
        control_settled_revision: 1,
        desired_control: "run",
        execution_revision: 2,
        execution_updated_at: "2026-07-30T01:00:00Z",
        generation: 1,
        pending_control: false,
        reason_code: "run_succeeded",
        status: "idle",
      },
      title: "Linked task",
    });
    seedWorkItems(runtime, [item]);

    renderPage(runtime, "/t/tenant-northstar/dashboard/workitem-linked");

    const card = await screen.findByRole("link", { name: /Linked task/ });
    expect(card).toHaveAttribute("aria-current", "location");
    expect(card).toHaveFocus();

    const detail = screen.getByRole("complementary", {
      name: "Work Item details",
    });
    expect(
      within(detail).getByRole("heading", { name: "Linked task" }),
    ).toBeVisible();
    expect(
      within(detail).getByText("Investigate delegated task completion."),
    ).toBeVisible();
    expect(
      within(detail).getByText("Run finished (awaiting resolution)"),
    ).toBeVisible();
    expect(within(detail).getByRole("link", { name: "#all" })).toHaveAttribute(
      "href",
      "/t/tenant-northstar/rooms/room-all/chat",
    );

    const closeButton = within(detail).getByRole("button", {
      name: "Close detail",
    });
    expect(closeButton).toHaveAttribute("data-voice-close");
    fireEvent.click(closeButton);
    expect(
      screen.queryByRole("complementary", { name: "Work Item details" }),
    ).not.toBeInTheDocument();
    expect(screen.getByTestId("location")).toHaveTextContent(
      "/t/tenant-northstar/dashboard",
    );

    fireEvent.click(screen.getByRole("link", { name: /Linked task/ }));
    expect(
      await screen.findByRole("complementary", { name: "Work Item details" }),
    ).toBeVisible();

    fireEvent.keyDown(window, { key: "Escape" });
    expect(
      screen.queryByRole("complementary", { name: "Work Item details" }),
    ).not.toBeInTheDocument();
  });

  it("lists Work Item comments and posts new comments with segments and Idempotency-Key", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const item = workItem(human, {
      id: "workitem-commented",
      title: "Verify comments",
    });
    seedWorkItems(runtime, [item]);
    const comments = [
      {
        author: human,
        body: "Initial triage note",
        created_at: "2026-07-30T01:00:00Z",
        id: "comment-1",
        segments: [{ content: "Initial triage note", type: "text" }],
        tenant_id: "tenant-northstar",
        updated_at: "2026-07-30T01:00:00Z",
        version: 1,
        work_item_id: item.id,
      },
    ];
    let capturedBody: unknown;
    let capturedIdempotencyKey: string | null = null;
    runtime.server
      .on("GET", "/v0/work-items/{workItemId}/comments", () => ({
        items: comments,
        page: { has_more: false },
      }))
      .on(
        "POST",
        "/v0/work-items/{workItemId}/comments",
        ({ body, request }) => {
          capturedBody = body;
          capturedIdempotencyKey = request.headers.get("Idempotency-Key");
          const payload = body as {
            body: string;
            segments: Array<{ content: string; type: "text" }>;
          };
          const created = {
            author: human,
            body: payload.body,
            created_at: "2026-07-30T02:00:00Z",
            id: "comment-2",
            segments: payload.segments,
            tenant_id: "tenant-northstar",
            updated_at: "2026-07-30T02:00:00Z",
            version: 1,
            work_item_id: item.id,
          };
          comments.push(created);
          return Response.json(created, { status: 201 });
        },
      );

    renderPage(runtime);
    fireEvent.click(
      await screen.findByRole("link", { name: /Verify comments/ }),
    );

    const detail = await screen.findByRole("complementary", {
      name: "Work Item details",
    });
    expect(
      await within(detail).findByText("Initial triage note"),
    ).toBeVisible();
    const expectedCommentTime = new Intl.DateTimeFormat("en-US", {
      day: "numeric",
      hour: "numeric",
      minute: "2-digit",
      month: "short",
    }).format(new Date("2026-07-30T01:00:00Z"));
    expect(within(detail).getByText(expectedCommentTime)).toBeVisible();

    const input = within(detail).getByRole("textbox", {
      name: "Add a comment",
    });
    fireEvent.change(input, {
      target: { value: "Follow-up \u4e2d\u6587 note" },
    });
    const submitButton = within(detail).getByRole("button", {
      name: "Comment",
    });
    expect(submitButton).toHaveAttribute("data-voice-risk", "never");
    fireEvent.click(submitButton);

    expect(
      await within(detail).findByText("Follow-up \u4e2d\u6587 note"),
    ).toBeVisible();
    expect(capturedIdempotencyKey).toBeTruthy();
    expect(capturedBody).toEqual({
      body: "Follow-up \u4e2d\u6587 note",
      segments: [{ content: "Follow-up \u4e2d\u6587 note", type: "text" }],
    });
    expect(input).toHaveValue("");
  });

  it("reuses the same Idempotency-Key when retrying a 500 comment POST unchanged and mints a new key after editing the draft", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const item = workItem(human, {
      id: "workitem-idempotent-retry",
      title: "Retry comment idempotently",
    });
    seedWorkItems(runtime, [item]);
    const comments: Array<{
      author: typeof human;
      body: string;
      created_at: string;
      id: string;
      segments: Array<{ content: string; type: "text" }>;
      tenant_id: string;
      updated_at: string;
      version: number;
      work_item_id: string;
    }> = [];
    const requests: Array<{ body: string; key: string | null }> = [];
    let attempt = 0;
    runtime.server
      .on("GET", "/v0/work-items/{workItemId}/comments", () => ({
        items: comments,
        page: { has_more: false },
      }))
      .on(
        "POST",
        "/v0/work-items/{workItemId}/comments",
        ({ body, request }) => {
          attempt += 1;
          const payload = body as {
            body: string;
            segments: Array<{ content: string; type: "text" }>;
          };
          requests.push({
            body: payload.body,
            key: request.headers.get("Idempotency-Key"),
          });
          if (attempt === 1 || attempt === 3) {
            return teamHubErrorResponse(
              500,
              "INTERNAL_ERROR",
              "Server error saving comment.",
            );
          }
          const created = {
            author: human,
            body: payload.body,
            created_at: "2026-07-30T02:30:00Z",
            id: `comment-idempotent-${attempt}`,
            segments: payload.segments,
            tenant_id: "tenant-northstar",
            updated_at: "2026-07-30T02:30:00Z",
            version: 1,
            work_item_id: item.id,
          };
          comments.push(created);
          return Response.json(created, { status: 201 });
        },
      );

    renderPage(
      runtime,
      "/t/tenant-northstar/dashboard/workitem-idempotent-retry",
    );

    const detail = await screen.findByRole("complementary", {
      name: "Work Item details",
    });
    const input = within(detail).getByRole("textbox", {
      name: "Add a comment",
    });
    const submit = within(detail).getByRole("button", { name: "Comment" });

    // First POST returns 500; resubmitting the unchanged draft reuses the exact same key.
    fireEvent.change(input, { target: { value: "Stable retry draft" } });
    fireEvent.click(submit);
    expect(await within(detail).findByRole("alert")).toHaveTextContent(
      "Something went wrong on the server. Try again.",
    );
    expect(input).toHaveValue("Stable retry draft");

    fireEvent.click(submit);
    expect(await within(detail).findByText("Stable retry draft")).toBeVisible();
    expect(requests).toHaveLength(2);
    expect(requests[0]?.key).toBeTruthy();
    expect(requests[1]?.key).toBe(requests[0]?.key);

    // Editing the draft after a 500 failure mints a fresh Idempotency-Key.
    fireEvent.change(input, { target: { value: "Draft before edit" } });
    fireEvent.click(submit);
    expect(await within(detail).findByRole("alert")).toHaveTextContent(
      "Something went wrong on the server. Try again.",
    );

    fireEvent.change(input, { target: { value: "Draft after edit" } });
    fireEvent.click(submit);
    expect(await within(detail).findByText("Draft after edit")).toBeVisible();
    expect(requests).toHaveLength(4);
    expect(requests[2]?.key).toBeTruthy();
    expect(requests[3]?.key).toBeTruthy();
    expect(requests[2]?.key).not.toBe(requests[1]?.key);
    expect(requests[3]?.key).not.toBe(requests[2]?.key);
  });

  it("guards Escape during IME composition or handled events, keeps the mobile overlay drawer bounded with a pinned comment form, and surfaces comment POST errors", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const item = workItem(human, {
      description: "Long description\n".repeat(40),
      id: "workitem-drawer-ux",
      title: "Verify drawer guards",
    });
    seedWorkItems(runtime, [item]);
    const comments: Array<{
      author: typeof human;
      body: string;
      created_at: string;
      id: string;
      segments: Array<{ content: string; type: "text" }>;
      tenant_id: string;
      updated_at: string;
      version: number;
      work_item_id: string;
    }> = [];
    let postAttempts = 0;
    const idempotencyKeys: Array<string | null> = [];
    runtime.server
      .on("GET", "/v0/work-items/{workItemId}/comments", () => ({
        items: comments,
        page: { has_more: false },
      }))
      .on(
        "POST",
        "/v0/work-items/{workItemId}/comments",
        ({ body, request }) => {
          postAttempts += 1;
          idempotencyKeys.push(request.headers.get("Idempotency-Key"));
          if (postAttempts <= 2) {
            return teamHubErrorResponse(
              503,
              "TEAMHUB_UNAVAILABLE",
              "Couldn't save comment right now.",
            );
          }
          const payload = body as {
            body: string;
            segments: Array<{ content: string; type: "text" }>;
          };
          const created = {
            author: human,
            body: payload.body,
            created_at: "2026-07-30T03:00:00Z",
            id: `comment-retry-${postAttempts}`,
            segments: payload.segments,
            tenant_id: "tenant-northstar",
            updated_at: "2026-07-30T03:00:00Z",
            version: 1,
            work_item_id: item.id,
          };
          comments.push(created);
          return Response.json(created, { status: 201 });
        },
      );

    renderPage(runtime, "/t/tenant-northstar/dashboard/workitem-drawer-ux");

    const detail = await screen.findByRole("complementary", {
      name: "Work Item details",
    });
    expect(detail.parentElement).toHaveClass("relative", "overflow-hidden");
    expect(detail).toHaveClass(
      "absolute",
      "inset-0",
      "overflow-hidden",
      "lg:static",
      "lg:w-[400px]",
      "lg:shrink-0",
    );
    expect(detail).not.toHaveClass("shrink-0");

    const input = within(detail).getByRole("textbox", {
      name: "Add a comment",
    });
    const form = input.closest("form")!;
    expect(form).toHaveClass("shrink-0");
    expect(form.previousElementSibling).toHaveClass(
      "min-h-0",
      "flex-1",
      "overflow-y-auto",
    );

    // Comment POST failure surfaces an alert without dropping the typed draft,
    // reuses the same Idempotency-Key when retried unchanged, rotates the key
    // when edited or after success, and clears the alert on edit.
    fireEvent.change(input, { target: { value: "First attempt" } });
    fireEvent.click(within(detail).getByRole("button", { name: "Comment" }));
    expect(await within(detail).findByRole("alert")).toHaveTextContent(
      "Couldn't save comment right now.",
    );
    expect(input).toHaveValue("First attempt");

    // Retrying the unchanged draft reuses the exact same Idempotency-Key.
    fireEvent.click(within(detail).getByRole("button", { name: "Comment" }));
    expect(await within(detail).findByRole("alert")).toHaveTextContent(
      "Couldn't save comment right now.",
    );
    expect(idempotencyKeys).toHaveLength(2);
    expect(idempotencyKeys[0]).toBeTruthy();
    expect(idempotencyKeys[1]).toBe(idempotencyKeys[0]);

    // Editing the draft generates a new Idempotency-Key.
    fireEvent.change(input, { target: { value: "Second attempt" } });
    expect(within(detail).queryByRole("alert")).not.toBeInTheDocument();
    fireEvent.click(within(detail).getByRole("button", { name: "Comment" }));
    expect(await within(detail).findByText("Second attempt")).toBeVisible();
    expect(input).toHaveValue("");
    expect(idempotencyKeys).toHaveLength(3);
    expect(idempotencyKeys[2]).toBeTruthy();
    expect(idempotencyKeys[2]).not.toBe(idempotencyKeys[1]);

    // A new comment after success gets a fresh Idempotency-Key.
    fireEvent.change(input, { target: { value: "Third attempt" } });
    fireEvent.click(within(detail).getByRole("button", { name: "Comment" }));
    expect(await within(detail).findByText("Third attempt")).toBeVisible();
    expect(idempotencyKeys).toHaveLength(4);
    expect(idempotencyKeys[3]).toBeTruthy();
    expect(idempotencyKeys[3]).not.toBe(idempotencyKeys[2]);

    // Escape is ignored during IME composition (isComposing / keyCode 229)
    // and when an inner control already prevented default.
    const composingEvent = new KeyboardEvent("keydown", {
      bubbles: true,
      isComposing: true,
      key: "Escape",
    });
    act(() => {
      window.dispatchEvent(composingEvent);
    });
    expect(
      screen.getByRole("complementary", { name: "Work Item details" }),
    ).toBeVisible();

    const imeKeyCodeEvent = new KeyboardEvent("keydown", {
      bubbles: true,
      key: "Escape",
    });
    Object.defineProperty(imeKeyCodeEvent, "keyCode", { value: 229 });
    act(() => {
      window.dispatchEvent(imeKeyCodeEvent);
    });
    expect(
      screen.getByRole("complementary", { name: "Work Item details" }),
    ).toBeVisible();

    const handledEvent = new KeyboardEvent("keydown", {
      bubbles: true,
      cancelable: true,
      key: "Escape",
    });
    handledEvent.preventDefault();
    act(() => {
      window.dispatchEvent(handledEvent);
    });
    expect(
      screen.getByRole("complementary", { name: "Work Item details" }),
    ).toBeVisible();

    // Unhandled Escape closes the drawer.
    fireEvent.keyDown(window, { key: "Escape" });
    expect(
      screen.queryByRole("complementary", { name: "Work Item details" }),
    ).not.toBeInTheDocument();
  });

  it("does not expose Work Item mutation controls", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    seedWorkItems(runtime, [workItem(human)]);

    renderPage(runtime);
    await screen.findByText("Fix login failure");

    expect(
      screen.queryByRole("button", {
        name: /create|edit|archive|assign(?:ment)?|comment|start (?:agent )?run|cancel (?:agent )?run/i,
      }),
    ).not.toBeInTheDocument();
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
  });

  it("shows Room, creator, and assignee identity without actor filters", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const actors = runtime.seed.actors;
    const agent = actors.find((actor) => actor.id === "actor-codex")!;
    seedWorkItems(runtime, [
      workItem(human, {
        assignees: [
          {
            actor: agent,
            assigned_at: "2026-07-30T00:00:00Z",
            assigned_by: human,
          },
        ],
        origin_room_id: "room-all",
        priority: "high",
        title: "Ship release",
      }),
    ]);

    renderPage(runtime);

    const card = await screen.findByRole("link", { name: /Ship release/ });
    expect(within(card).getByText("High")).toBeVisible();
    expect(within(card).getByText("Jenny Bin")).toBeVisible();
    expect(
      within(card).getByRole("group", { name: "Assigned to Codex" }),
    ).toBeVisible();
    expect(
      within(card).getByRole("img", { name: "Codex avatar" }),
    ).toBeVisible();
    expect(within(card).queryByText(/Creator:/)).not.toBeInTheDocument();
    expect(within(card).queryByText(/Assignees:/)).not.toBeInTheDocument();
    expect(within(card).getByText("#all")).toBeVisible();
    expect(within(card).getByText("Jul 30, 2026")).toBeVisible();
    expect(within(card).getByText("Todo")).toBeVisible();
  });

  it("wraps an unbroken Work Item title inside its card", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const title = "UnbrokenWorkItemTitle".repeat(12);
    seedWorkItems(runtime, [workItem(human, { title })]);

    renderPage(runtime);

    expect(await screen.findByText(title)).toHaveClass(
      "[overflow-wrap:anywhere]",
    );
  });

  it("filters the complete board only by Room and preserves that filter in deep links", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const actors = runtime.seed.actors;
    const agent = actors.find((actor) => actor.id === "actor-codex")!;
    seedWorkItems(runtime, [
      workItem(human, {
        assignees: [
          {
            actor: agent,
            assigned_at: "2026-07-30T00:00:00Z",
            assigned_by: human,
          },
        ],
        id: "workitem-human",
        origin_room_id: "room-all",
        title: "Human-owned work",
      }),
      workItem(agent, {
        assignees: [
          {
            actor: human,
            assigned_at: "2026-07-30T00:00:00Z",
            assigned_by: human,
          },
        ],
        id: "workitem-agent",
        origin_room_id: "room-gtm-launch",
        title: "Agent-owned work",
      }),
    ]);

    renderPage(runtime);
    await screen.findByText("Human-owned work");

    expect(screen.queryByLabelText("Creator")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Assignee")).not.toBeInTheDocument();
    fireEvent.click(screen.getByLabelText("Room"));
    fireEvent.click(await screen.findByRole("option", { name: "#gtm-launch" }));

    expect(screen.getByText("Agent-owned work")).toBeVisible();
    expect(screen.queryByText("Human-owned work")).not.toBeInTheDocument();
    expect(screen.getByTestId("location")).toHaveTextContent(
      "/t/tenant-northstar/dashboard?room=room-gtm-launch",
    );

    fireEvent.click(screen.getByRole("link", { name: /Agent-owned work/ }));

    expect(screen.getByTestId("location")).toHaveTextContent(
      "/t/tenant-northstar/dashboard/workitem-agent?room=room-gtm-launch",
    );
    expect(await screen.findByLabelText("Room")).toHaveValue("room-gtm-launch");
  });

  it("ignores legacy actor filters and drops them from Work Item deep links", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const actors = runtime.seed.actors;
    const agent = actors.find((actor) => actor.id === "actor-codex")!;
    seedWorkItems(runtime, [
      workItem(human, {
        assignees: [
          {
            actor: agent,
            assigned_at: "2026-07-30T00:00:00Z",
            assigned_by: human,
          },
        ],
        id: "workitem-human",
        origin_room_id: "room-all",
        title: "Human-created work",
      }),
      workItem(agent, {
        assignees: [
          {
            actor: human,
            assigned_at: "2026-07-30T00:00:00Z",
            assigned_by: human,
          },
        ],
        id: "workitem-agent",
        origin_room_id: "room-gtm-launch",
        title: "Agent-created work",
      }),
    ]);

    renderPage(
      runtime,
      "/t/tenant-northstar/dashboard?creator=missing-creator&assignee=missing-assignee&room=room-all",
    );
    await screen.findByText("Human-created work");

    expect(screen.queryByLabelText("Creator")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Assignee")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Room")).toHaveValue("room-all");
    expect(screen.getByText("1 of 2 items")).toBeVisible();
    expect(screen.getByText("Human-created work")).toBeVisible();
    expect(screen.queryByText("Agent-created work")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("link", { name: /Human-created work/ }));

    expect(screen.getByTestId("location")).toHaveTextContent(
      "/t/tenant-northstar/dashboard/workitem-human?room=room-all",
    );
  });

  it("reuses the Dashboard deep link and focuses the highlighted Work Item", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    seedWorkItems(runtime, [
      workItem(human, { id: "workitem-focus", title: "Focused work" }),
    ]);

    renderPage(runtime, "/t/tenant-northstar/dashboard/workitem-focus");

    const focused = await screen.findByRole("link", { name: /Focused work/ });
    expect(screen.getByRole("heading", { name: "Dashboard" })).toBeVisible();
    expect(focused).toHaveAttribute("aria-current", "location");
    expect(focused).toHaveFocus();
  });

  it("keeps newer Dashboard state when a focused detail response is stale", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const current = workItem(human, {
      id: "workitem-focus",
      resolution: "completed",
      state: "resolved",
      title: "Current completed work",
      version: 2,
    });
    seedWorkItems(runtime, [current]);
    runtime.server.on("GET", WORK_ITEM_PATH, () =>
      workItem(human, {
        id: current.id,
        state: "open",
        title: "Stale open work",
        version: 1,
      }),
    );

    renderPage(runtime, "/t/tenant-northstar/dashboard/workitem-focus");

    const done = await screen.findByRole("region", { name: "Done" });
    expect(within(done).getByText("Current completed work")).toBeVisible();
    expect(screen.queryByText("Stale open work")).not.toBeInTheDocument();
  });

  it("loads a deep-linked archived Work Item that is absent from the default list", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const focusedItem = workItem(human, {
      archived_at: "2026-07-30T09:00:00Z",
      id: "workitem-archived",
      title: "Archived focused work",
    });
    seedWorkItems(runtime, []);
    runtime.server.on("GET", WORK_ITEM_PATH, () => focusedItem);

    renderPage(runtime, "/t/tenant-northstar/dashboard/workitem-archived");

    const focused = await screen.findByRole("link", {
      name: /Archived focused work/,
    });
    expect(focused).toHaveAttribute("aria-current", "location");
    expect(focused).toHaveFocus();
    expect(screen.getByText("1 item")).toBeVisible();
  });

  it("focuses a deep-linked Work Item after Dashboard data arrives", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const page = deferred<TeamHubWorkItemPage>();
    seedWorkItems(runtime, []);
    runtime.server
      .on("GET", WORK_ITEM_PATH, () =>
        workItem(human, {
          id: "workitem-delayed",
          title: "Delayed work",
        }),
      )
      .on("GET", WORK_ITEMS_PATH, () => page.promise);

    renderPage(runtime, "/t/tenant-northstar/dashboard/workitem-delayed");
    expect(
      await screen.findByRole("status", { name: "Loading Dashboard" }),
    ).toBeVisible();

    await act(async () => {
      page.resolve({
        items: [
          workItem(human, {
            id: "workitem-delayed",
            title: "Delayed work",
          }),
        ],
        page: { has_more: false },
      });
    });

    const focused = await screen.findByRole("link", { name: /Delayed work/ });
    expect(focused).toHaveAttribute("aria-current", "location");
    expect(focused).toHaveFocus();
  });

  it("keeps Closed records recoverable when the column is collapsed", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    seedWorkItems(runtime, [
      workItem(human, {
        resolution: "duplicate",
        state: "resolved",
        title: "Duplicate work",
      }),
    ]);

    renderPage(runtime);
    await screen.findByText("Duplicate work");

    fireEvent.click(screen.getByRole("button", { name: "Collapse closed" }));
    expect(screen.queryByText("Duplicate work")).not.toBeInTheDocument();
    expect(
      within(screen.getByRole("region", { name: "Closed" })).getByText("1"),
    ).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Expand closed" }));
    expect(screen.getByText("Duplicate work")).toBeVisible();
  });

  it("shows an explicit empty state for a Tenant without Work Items", async () => {
    const runtime = await testRuntime();
    seedWorkItems(runtime, []);

    renderPage(runtime);

    expect(await screen.findByText("No Work Items yet")).toBeVisible();
    expect(screen.getByText("0 items")).toBeVisible();
  });

  it("shows an accessible Dashboard loading state", async () => {
    const runtime = await testRuntime();
    seedWorkItems(runtime, []);
    runtime.server.on(
      "GET",
      WORK_ITEMS_PATH,
      () => new Promise(() => undefined),
    );

    renderPage(runtime);

    expect(
      await screen.findByRole("status", { name: "Loading Dashboard" }),
    ).toBeVisible();
  });

  it("keeps a failed Dashboard query visible and retries it", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    seedWorkItems(runtime, []);
    const list = vi
      .fn<TestRouteHandler>()
      .mockReturnValueOnce(
        teamHubErrorResponse(
          503,
          "TEAMHUB_UNAVAILABLE",
          "TeamHub could not load Work Items.",
        ),
      )
      .mockReturnValueOnce({
        items: [workItem(human, { title: "Recovered work" })],
        page: { has_more: false },
      });
    runtime.server.on("GET", WORK_ITEMS_PATH, list);

    renderPage(runtime);

    expect(
      await screen.findByRole("heading", { name: "Dashboard unavailable" }),
    ).toBeVisible();
    expect(
      screen.getByText("TeamHub could not load Work Items."),
    ).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));

    expect(await screen.findByText("Recovered work")).toBeVisible();
    expect(list).toHaveBeenCalledTimes(2);
  });

  it("disables retry while a failed focused detail is refetching", async () => {
    const runtime = await testRuntime();
    const identity = runtime.seed.identity;
    const human = identity.actors[0]!;
    const item = workItem(human, { id: "workitem-focus" });
    const retry = deferred<TeamHubWorkItem>();
    seedWorkItems(runtime, [item]);
    const get = vi
      .fn<TestRouteHandler>()
      .mockReturnValueOnce(item)
      .mockReturnValueOnce(
        teamHubErrorResponse(
          503,
          "TEAMHUB_UNAVAILABLE",
          "TeamHub could not load the focused Work Item.",
        ),
      )
      .mockReturnValueOnce(retry.promise);
    runtime.server.on("GET", WORK_ITEM_PATH, get);
    const queryClient = renderPage(
      runtime,
      "/t/tenant-northstar/dashboard/workitem-focus",
    );
    await screen.findByRole("link", { name: /Fix login failure/ });
    await act(async () => {
      await queryClient.invalidateQueries({
        queryKey: tenantWorkItemTargetQueryKey(
          "tenant-northstar",
          "workitem-focus",
        ),
      });
    });
    await screen.findByText("TeamHub could not load the focused Work Item.");

    fireEvent.click(screen.getByRole("button", { name: "Try again" }));

    const tryingAgain = await screen.findByRole("button", {
      name: "Trying again…",
    });
    expect(tryingAgain).toBeDisabled();
    await act(async () => retry.resolve(item));
    expect(
      await screen.findByRole("link", { name: /Fix login failure/ }),
    ).toBeVisible();
    expect(get).toHaveBeenCalledTimes(3);
  });

  it("distinguishes a forbidden Dashboard from a transport failure", async () => {
    const runtime = await testRuntime();
    seedWorkItems(runtime, []);
    runtime.server.on("GET", WORK_ITEMS_PATH, () =>
      teamHubErrorResponse(
        403,
        "FORBIDDEN",
        "This Tenant Dashboard is not available to you.",
      ),
    );

    renderPage(runtime);

    expect(
      await screen.findByRole("heading", { name: "Access denied" }),
    ).toBeVisible();
    expect(
      screen.getByText("This Tenant Dashboard is not available to you."),
    ).toBeVisible();
  });
});

async function testRuntime() {
  const runtime = createTestTeamHubRuntime();

  return runtime;
}

function renderPage(
  runtime: ReturnType<typeof createTestTeamHubRuntime>,
  initialEntry = "/t/tenant-northstar/dashboard",
) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <MemoryRouter initialEntries={[initialEntry]}>
          <Suspense fallback={<p>Loading...</p>}>
            <Routes>
              <Route
                element={<WorkOverviewPage />}
                path="/t/:tenantId/automations"
              />
              <Route
                element={<WorkOverviewPage />}
                path="/t/:tenantId/live-center"
              />
              <Route
                element={<WorkOverviewPage />}
                path="/t/:tenantId/needs-you"
              />
              <Route
                element={<WorkItemsPage />}
                path="/t/:tenantId/dashboard"
              />
              <Route
                element={<WorkItemsPage />}
                path="/t/:tenantId/dashboard/:workItemId"
              />
            </Routes>
            <LocationProbe />
          </Suspense>
        </MemoryRouter>
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );
  return queryClient;
}

function LocationProbe() {
  const location = useLocation();
  return (
    <output data-testid="location">
      {location.pathname}
      {location.search}
    </output>
  );
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((resolvePromise) => {
    resolve = resolvePromise;
  });
  return { promise, resolve };
}

function workItem(
  actor: TeamHubWorkItem["created_by"],
  override: Partial<TeamHubWorkItem> = {},
): TeamHubWorkItem {
  return {
    assignees: [],
    created_at: "2026-07-30T00:00:00Z",
    created_by: actor,
    description: "Email login returns 500.",
    explicit_access_grants: [],
    id: "workitem-login",
    kind: "issue",
    number: 42,
    priority: "high",
    referenced_actors: [],
    state: "open",
    tenant_id: "tenant-northstar",
    title: "Fix login failure",
    updated_at: "2026-07-30T00:00:00Z",
    updated_by: actor,
    version: 1,
    ...override,
  };
}

const WORK_ITEMS_PATH = "/v0/tenants/{tenantId}/work-items";
const WORK_ITEM_PATH = "/v0/work-items/{workItemId}";

/** Serves these Work Items from the test server. */
function seedWorkItems(runtime: TestTeamHubRuntime, items: TeamHubWorkItem[]) {
  runtime.seed.workItems = items;
}

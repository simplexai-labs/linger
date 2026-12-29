import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { createHttpTeamHubClient } from "@/features/teamhub/teamhub-client";
import {
  teamHubErrorResponse,
  TeamHubTestServer,
  type TestRouteHandler,
} from "@/test/teamhub-test-server";
import {
  COMPOSE_WARMUP_COOLDOWN_MS,
  COMPOSE_WARMUP_DWELL_MS,
  COMPOSE_WARMUP_PASTE_DWELL_MS,
  notifyRoomComposePresence,
  PRESENCE_ACTIVITY_WINDOW_MS,
  PRESENCE_FIRST_HINT_DWELL_MS,
  PRESENCE_HEARTBEAT_MS,
  useRoomComposeWarmup,
  useRoomPresence,
} from "./use-room-presence";

function presenceClient(respond: TestRouteHandler = () => undefined) {
  const server = new TeamHubTestServer();
  server.on("POST", "/v0/rooms/{roomId}/presence", respond);
  const client = createHttpTeamHubClient({
    fetchRequest: server.fetch,
    onAuthenticationRequired: () => undefined,
  });
  const presenceRequests = () =>
    server.requestsTo("POST", "/v0/rooms/{roomId}/presence");
  const hintedRooms = () =>
    presenceRequests().map(
      (request) => new URL(request.url).pathname.split("/")[3],
    );
  const presencePayloads = async () =>
    Promise.all(
      presenceRequests().map(async (request) => {
        const text = await request.clone().text();
        return {
          roomId: new URL(request.url).pathname.split("/")[3],
          body: text ? (JSON.parse(text) as unknown) : undefined,
        };
      }),
    );
  return { client, hintedRooms, presencePayloads };
}

describe("useRoomPresence", () => {
  let visibility: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    vi.useFakeTimers();
    visibility = vi.spyOn(document, "visibilityState", "get");
    visibility.mockReturnValue("visible");
  });

  afterEach(() => {
    visibility.mockRestore();
    vi.useRealTimers();
  });

  it("reports the opened Room once after the dwell and ignores unrelated rerenders", () => {
    const { client, hintedRooms } = presenceClient();
    const { rerender, unmount } = renderHook(
      ({ roomId }) => useRoomPresence(client, roomId),
      { initialProps: { roomId: "room-a", unrelated: 0 } },
    );
    expect(hintedRooms()).toEqual([]);

    vi.advanceTimersByTime(PRESENCE_FIRST_HINT_DWELL_MS);
    rerender({ roomId: "room-a", unrelated: 1 });
    expect(hintedRooms()).toEqual(["room-a"]);

    rerender({ roomId: "room-b", unrelated: 1 });
    vi.advanceTimersByTime(PRESENCE_FIRST_HINT_DWELL_MS);
    unmount();
    expect(hintedRooms()).toEqual(["room-a", "room-b"]);
  });

  it("keeps the Room usable when the hint fails", async () => {
    const { client, hintedRooms } = presenceClient(() =>
      teamHubErrorResponse(503, "OFFLINE"),
    );
    renderHook(() => useRoomPresence(client, "room-a"));
    vi.advanceTimersByTime(PRESENCE_FIRST_HINT_DWELL_MS);
    await vi.waitFor(() => expect(hintedRooms()).toHaveLength(1));
  });

  it("sends nothing when the Room is left before the dwell elapses", () => {
    const { client, hintedRooms } = presenceClient();
    const { unmount } = renderHook(() => useRoomPresence(client, "room-a"));
    vi.advanceTimersByTime(PRESENCE_FIRST_HINT_DWELL_MS - 1);
    unmount();
    vi.advanceTimersByTime(PRESENCE_HEARTBEAT_MS * 3);
    expect(hintedRooms()).toEqual([]);
  });

  it("restarts the dwell for a new Room without hinting the old one", () => {
    const { client, hintedRooms } = presenceClient();
    const { rerender } = renderHook(
      ({ roomId }) => useRoomPresence(client, roomId),
      { initialProps: { roomId: "room-a" } },
    );
    vi.advanceTimersByTime(PRESENCE_FIRST_HINT_DWELL_MS - 1);
    rerender({ roomId: "room-b" });
    vi.advanceTimersByTime(PRESENCE_FIRST_HINT_DWELL_MS - 1);
    expect(hintedRooms()).toEqual([]);

    vi.advanceTimersByTime(1);
    expect(hintedRooms()).toEqual(["room-b"]);
  });

  it("waits for the page to be visible when the dwell expires hidden", () => {
    const { client, hintedRooms } = presenceClient();
    visibility.mockReturnValue("hidden");
    renderHook(() => useRoomPresence(client, "room-a"));
    vi.advanceTimersByTime(PRESENCE_FIRST_HINT_DWELL_MS);
    expect(hintedRooms()).toEqual([]);

    visibility.mockReturnValue("visible");
    document.dispatchEvent(new Event("visibilitychange"));
    expect(hintedRooms()).toEqual(["room-a"]);
  });

  it("does not send on becoming visible while the dwell is still pending", () => {
    const { client, hintedRooms } = presenceClient();
    visibility.mockReturnValue("hidden");
    renderHook(() => useRoomPresence(client, "room-a"));
    visibility.mockReturnValue("visible");
    document.dispatchEvent(new Event("visibilitychange"));
    expect(hintedRooms()).toEqual([]);

    vi.advanceTimersByTime(PRESENCE_FIRST_HINT_DWELL_MS);
    expect(hintedRooms()).toHaveLength(1);
  });

  it("sends immediately when typing starts during the dwell, once only", () => {
    const { client, hintedRooms } = presenceClient();
    renderHook(() => useRoomPresence(client, "room-a"));
    const editor = document.createElement("textarea");
    document.body.append(editor);
    try {
      editor.focus();
      expect(hintedRooms()).toHaveLength(1);

      vi.advanceTimersByTime(PRESENCE_FIRST_HINT_DWELL_MS);
      expect(hintedRooms()).toHaveLength(1);
    } finally {
      editor.remove();
    }
  });

  it("reports again when the user starts typing after the resend window", () => {
    const { client, hintedRooms } = presenceClient();
    const { unmount } = renderHook(() => useRoomPresence(client, "room-a"));
    const editor = document.createElement("textarea");
    document.body.append(editor);
    editor.focus();
    expect(hintedRooms()).toHaveLength(1);

    editor.blur();
    vi.advanceTimersByTime(15_000);
    document.body.focus();
    editor.focus();
    expect(hintedRooms()).toHaveLength(2);

    unmount();
    editor.blur();
    vi.advanceTimersByTime(15_000);
    editor.focus();
    expect(hintedRooms()).toHaveLength(2);
    editor.remove();
  });

  it("keeps reporting while the person is active and stops when they leave", () => {
    const { client, hintedRooms } = presenceClient();
    const { unmount } = renderHook(() => useRoomPresence(client, "room-a"));
    // The first hint after the dwell, then one per heartbeat.
    vi.advanceTimersByTime(PRESENCE_HEARTBEAT_MS * 3);
    expect(hintedRooms()).toHaveLength(4);

    // A hidden tab sends no presence hints.
    visibility.mockReturnValue("hidden");
    vi.advanceTimersByTime(PRESENCE_HEARTBEAT_MS * 3);
    expect(hintedRooms()).toHaveLength(4);

    // A visible but untouched Room stops after the activity window.
    visibility.mockReturnValue("visible");
    document.dispatchEvent(new Event("visibilitychange"));
    const afterReturn = hintedRooms().length;
    vi.advanceTimersByTime(
      PRESENCE_ACTIVITY_WINDOW_MS + PRESENCE_HEARTBEAT_MS * 3,
    );
    const settled = hintedRooms().length;
    expect(settled).toBeGreaterThan(afterReturn);
    vi.advanceTimersByTime(PRESENCE_HEARTBEAT_MS * 3);
    expect(hintedRooms()).toHaveLength(settled);

    // Any input resumes the heartbeat.
    document.dispatchEvent(new Event("keydown"));
    vi.advanceTimersByTime(PRESENCE_HEARTBEAT_MS);
    expect(hintedRooms()).toHaveLength(settled + 1);

    unmount();
    vi.advanceTimersByTime(PRESENCE_HEARTBEAT_MS * 3);
    expect(hintedRooms()).toHaveLength(settled + 1);
  });
});

describe("useRoomComposeWarmup", () => {
  let visibility: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    vi.useFakeTimers();
    visibility = vi.spyOn(document, "visibilityState", "get");
    visibility.mockReturnValue("visible");
  });

  afterEach(() => {
    visibility.mockRestore();
    vi.useRealTimers();
  });

  it("sends nothing on mount or without user edits", () => {
    const { client, hintedRooms } = presenceClient();
    renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-cold", enabled: true }),
    );
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 4);
    expect(hintedRooms()).toEqual([]);
  });

  it("ignores single-character and whitespace-only edits", () => {
    const { client, hintedRooms } = presenceClient();
    const { result } = renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-cold", enabled: true }),
    );
    act(() => {
      result.current.onUserDraftChange("   \n\t ");
      result.current.onUserDraftChange(" a ");
      result.current.onUserDraftChange("\u{1F600}");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    expect(hintedRooms()).toEqual([]);
  });

  it("cancels pending dwell when draft is cleared below threshold before firing", () => {
    const { client, hintedRooms } = presenceClient();
    const { result } = renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-cold", enabled: true }),
    );
    act(() => {
      result.current.onUserDraftChange("h");
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS - 50);
    act(() => {
      result.current.onUserDraftChange("h");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    expect(hintedRooms()).toEqual([]);
  });

  it("fires once at 500ms during continuous typing without debouncing subsequent keystrokes", async () => {
    const { client, presencePayloads } = presenceClient();
    const { result } = renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-cold", enabled: true }),
    );
    act(() => {
      result.current.onUserDraftChange("h");
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(200);
    act(() => {
      result.current.onUserDraftChange("hil");
    });
    vi.advanceTimersByTime(200);
    act(() => {
      result.current.onUserDraftChange("hilo");
    });
    expect(await presencePayloads()).toEqual([]);

    vi.advanceTimersByTime(100);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-cold", body: { intent: "compose" } },
    ]);

    act(() => {
      result.current.onUserDraftChange("hilo world");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    expect(await presencePayloads()).toHaveLength(1);
  });

  it("suppresses repeated compose hints while inside COMPOSE_WARMUP_COOLDOWN_MS across edits and draft clears", async () => {
    const { client, presencePayloads } = presenceClient();
    const { result } = renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-warm", enabled: true }),
    );
    act(() => {
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-warm", body: { intent: "compose" } },
    ]);

    vi.advanceTimersByTime(10_000);
    act(() => {
      result.current.onUserDraftChange("hi there");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    expect(await presencePayloads()).toHaveLength(1);

    // Clearing and re-typing before cooldown expires still suppresses hints.
    act(() => {
      result.current.onUserDraftChange("");
      result.current.onUserDraftChange("brand new draft");
    });
    vi.advanceTimersByTime(
      COMPOSE_WARMUP_COOLDOWN_MS - 10_000 - COMPOSE_WARMUP_DWELL_MS - 1,
    );
    act(() => {
      result.current.onUserDraftChange("still inside cooldown");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    expect(await presencePayloads()).toHaveLength(1);
  });

  it("re-arms after COMPOSE_WARMUP_COOLDOWN_MS and preserves paste dwell after clearing draft during cooldown", async () => {
    const { client, presencePayloads } = presenceClient();
    const { result } = renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-warm", enabled: true }),
    );
    act(() => {
      result.current.onUserDraftChange("hello world");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_PASTE_DWELL_MS);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-warm", body: { intent: "compose" } },
    ]);

    // Clearing the draft after a send during cooldown resets lastCodePoints.
    vi.advanceTimersByTime(1_000);
    act(() => {
      result.current.onUserDraftChange("");
    });

    vi.advanceTimersByTime(COMPOSE_WARMUP_COOLDOWN_MS - 1_000);
    act(() => {
      result.current.onUserDraftChange("paste");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_PASTE_DWELL_MS - 1);
    expect(await presencePayloads()).toHaveLength(1);

    vi.advanceTimersByTime(1);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-warm", body: { intent: "compose" } },
      { roomId: "room-warm", body: { intent: "compose" } },
    ]);

    // A regular single-character continuation after cooldown uses the 500ms dwell.
    vi.advanceTimersByTime(COMPOSE_WARMUP_COOLDOWN_MS);
    act(() => {
      result.current.onUserDraftChange("paste!");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS - 1);
    expect(await presencePayloads()).toHaveLength(2);

    vi.advanceTimersByTime(1);
    expect(await presencePayloads()).toHaveLength(3);
  });

  it("counts non-whitespace Unicode code points for unspaced scripts", async () => {
    const { client, presencePayloads } = presenceClient();
    const { result } = renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-cjk", enabled: true }),
    );
    act(() => {
      result.current.onUserDraftChange("\u4f60");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    expect(await presencePayloads()).toEqual([]);

    act(() => {
      result.current.onUserDraftChange("\u4f60\u597d");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-cjk", body: { intent: "compose" } },
    ]);
  });

  it("uses the shorter 300ms dwell on a paste or dictation jump of at least 4 chars", async () => {
    const { client, presencePayloads } = presenceClient();
    const { result } = renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-paste", enabled: true }),
    );
    act(() => {
      result.current.onUserDraftChange("hello");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_PASTE_DWELL_MS - 1);
    expect(await presencePayloads()).toEqual([]);

    vi.advanceTimersByTime(1);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-paste", body: { intent: "compose" } },
    ]);
  });

  it("skips when disabled or when disabled mid-dwell", () => {
    const { client, hintedRooms } = presenceClient();
    const { result, rerender } = renderHook(
      ({ enabled }) =>
        useRoomComposeWarmup({ client, roomId: "room-cold", enabled }),
      { initialProps: { enabled: false } },
    );
    act(() => {
      result.current.onUserDraftChange("hello world");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    expect(hintedRooms()).toEqual([]);

    rerender({ enabled: true });
    act(() => {
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS - 100);
    rerender({ enabled: false });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    expect(hintedRooms()).toEqual([]);
  });

  it("skips when the document is hidden at timer expiry", () => {
    const { client, hintedRooms } = presenceClient();
    const { result } = renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-hidden", enabled: true }),
    );
    act(() => {
      result.current.onUserDraftChange("hi");
    });
    visibility.mockReturnValue("hidden");
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    expect(hintedRooms()).toEqual([]);
  });

  it("resets per-room state on roomId change and cancels prior room timers", async () => {
    const { client, presencePayloads } = presenceClient();
    const { result, rerender } = renderHook(
      ({ roomId }) => useRoomComposeWarmup({ client, roomId, enabled: true }),
      { initialProps: { roomId: "room-a" } },
    );
    act(() => {
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS - 100);
    rerender({ roomId: "room-b" });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    expect(await presencePayloads()).toEqual([]);

    act(() => {
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-b", body: { intent: "compose" } },
    ]);

    rerender({ roomId: "room-c" });
    act(() => {
      result.current.onUserDraftChange("yo");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-b", body: { intent: "compose" } },
      { roomId: "room-c", body: { intent: "compose" } },
    ]);
  });

  it("re-arms immediately when switching away and back to the same roomId", async () => {
    const { client, presencePayloads } = presenceClient();
    const { result, rerender } = renderHook(
      ({ roomId }) => useRoomComposeWarmup({ client, roomId, enabled: true }),
      { initialProps: { roomId: "room-a" } },
    );
    act(() => {
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-a", body: { intent: "compose" } },
    ]);

    rerender({ roomId: "room-b" });
    rerender({ roomId: "room-a" });
    act(() => {
      result.current.onUserDraftChange("yo");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-a", body: { intent: "compose" } },
      { roomId: "room-a", body: { intent: "compose" } },
    ]);
  });

  it("silently swallows failed compose presence requests", async () => {
    const { client, presencePayloads } = presenceClient(() =>
      teamHubErrorResponse(503, "OFFLINE"),
    );
    const { result } = renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-fail", enabled: true }),
    );
    act(() => {
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    await vi.waitFor(async () => {
      expect(await presencePayloads()).toEqual([
        { roomId: "room-fail", body: { intent: "compose" } },
      ]);
    });
  });

  it("sends immediately on onImmediateComposeIntent, cancels pending dwell, and suppresses draft updates during cooldown", async () => {
    const { client, presencePayloads } = presenceClient();
    const { result } = renderHook(() =>
      useRoomComposeWarmup({ client, roomId: "room-voice", enabled: true }),
    );
    act(() => {
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS - 100);
    expect(await presencePayloads()).toEqual([]);

    act(() => {
      result.current.onImmediateComposeIntent();
    });
    expect(await presencePayloads()).toEqual([
      { roomId: "room-voice", body: { intent: "compose" } },
    ]);

    // The cancelled typing dwell timer must not fire after the immediate hint.
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    expect(await presencePayloads()).toHaveLength(1);

    // Subsequent transcript updates arriving during cooldown do not emit duplicates.
    vi.advanceTimersByTime(1_000);
    act(() => {
      result.current.onUserDraftChange("spoken transcript from voice mode");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    expect(await presencePayloads()).toHaveLength(1);

    // Repeated immediate calls inside cooldown are also suppressed.
    act(() => {
      result.current.onImmediateComposeIntent();
    });
    expect(await presencePayloads()).toHaveLength(1);
  });

  it("re-arms onImmediateComposeIntent after COMPOSE_WARMUP_COOLDOWN_MS and on roomId change", async () => {
    const { client, presencePayloads } = presenceClient();
    const { result, rerender } = renderHook(
      ({ roomId }) => useRoomComposeWarmup({ client, roomId, enabled: true }),
      { initialProps: { roomId: "room-a" } },
    );

    act(() => {
      result.current.onImmediateComposeIntent();
    });
    expect(await presencePayloads()).toEqual([
      { roomId: "room-a", body: { intent: "compose" } },
    ]);

    vi.advanceTimersByTime(COMPOSE_WARMUP_COOLDOWN_MS - 1);
    act(() => {
      result.current.onImmediateComposeIntent();
    });
    expect(await presencePayloads()).toHaveLength(1);

    vi.advanceTimersByTime(1);
    act(() => {
      result.current.onImmediateComposeIntent();
    });
    expect(await presencePayloads()).toEqual([
      { roomId: "room-a", body: { intent: "compose" } },
      { roomId: "room-a", body: { intent: "compose" } },
    ]);

    // Switching Rooms re-arms immediately without waiting for cooldown.
    rerender({ roomId: "room-b" });
    act(() => {
      result.current.onImmediateComposeIntent();
    });
    expect(await presencePayloads()).toEqual([
      { roomId: "room-a", body: { intent: "compose" } },
      { roomId: "room-a", body: { intent: "compose" } },
      { roomId: "room-b", body: { intent: "compose" } },
    ]);

    // Typing also re-arms once cooldown elapses after an immediate trigger.
    vi.advanceTimersByTime(COMPOSE_WARMUP_COOLDOWN_MS);
    act(() => {
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    expect(await presencePayloads()).toEqual([
      { roomId: "room-a", body: { intent: "compose" } },
      { roomId: "room-a", body: { intent: "compose" } },
      { roomId: "room-b", body: { intent: "compose" } },
      { roomId: "room-b", body: { intent: "compose" } },
    ]);
  });

  it("skips onImmediateComposeIntent when disabled or hidden while clearing pending dwell", async () => {
    const { client, presencePayloads } = presenceClient();
    const { result, rerender } = renderHook(
      ({ enabled }) =>
        useRoomComposeWarmup({ client, roomId: "room-gated", enabled }),
      { initialProps: { enabled: false } },
    );

    act(() => {
      result.current.onImmediateComposeIntent();
    });
    expect(await presencePayloads()).toEqual([]);

    rerender({ enabled: true });
    act(() => {
      result.current.onUserDraftChange("hi");
    });
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS - 100);

    visibility.mockReturnValue("hidden");
    act(() => {
      result.current.onImmediateComposeIntent();
    });
    expect(await presencePayloads()).toEqual([]);

    // Restoring visibility does not revive the cleared typing dwell timer.
    visibility.mockReturnValue("visible");
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    expect(await presencePayloads()).toEqual([]);

    act(() => {
      result.current.onImmediateComposeIntent();
    });
    expect(await presencePayloads()).toEqual([
      { roomId: "room-gated", body: { intent: "compose" } },
    ]);
  });
});

describe("notifyRoomComposePresence", () => {
  it("posts intent compose and ignores failures gracefully", async () => {
    const ok = presenceClient();
    notifyRoomComposePresence(ok.client, "room-direct");
    await vi.waitFor(async () => {
      expect(await ok.presencePayloads()).toEqual([
        { roomId: "room-direct", body: { intent: "compose" } },
      ]);
    });

    const failing = presenceClient(() => teamHubErrorResponse(503, "OFFLINE"));
    expect(() =>
      notifyRoomComposePresence(failing.client, "room-offline"),
    ).not.toThrow();
    await vi.waitFor(async () => {
      expect(await failing.presencePayloads()).toEqual([
        { roomId: "room-offline", body: { intent: "compose" } },
      ]);
    });
  });
});

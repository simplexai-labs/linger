import { useQuery } from "@tanstack/react-query";
import { useRef, useState } from "react";

import { isRunWorking } from "@/features/teamhub/run-status";
import type { TeamHubRunStatus } from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";

import { roomMessageQueryOptions } from "../room-queries";
import { ChatComposerNotice } from "./chat-notice-bar";
import { chatMessages as m } from "./chat.messages";
import type { MessageComposition } from "./message-composer";
import type { RoomChatData } from "./use-room-chat-data";

function steeringHint(steering: TeamHubRunStatus["steering"]) {
  switch (steering?.mode) {
    case "immediate":
      return undefined;
    case "tool_boundary":
      return m.beforeTool;
    case "next_tool_boundary":
      return m.afterTool;
    case "background_wake":
      return m.wake;
    default:
      switch (steering?.reason) {
        case "computer_offline":
          return m.offlineSteer;
        case "unsupported_version":
          return m.oldRuntime;
        case "turn_not_ready":
          return m.turnNotReady;
        default:
          return m.unavailableSteer;
      }
  }
}

export function useBusyDelivery(
  data: RoomChatData,
  runs: readonly TeamHubRunStatus[],
  send: (value: MessageComposition) => Promise<void>,
) {
  const t = useT();
  const [target, setTarget] = useState<string>();
  const [sent, setSent] = useState<string>();
  const latestSend = useRef(0);
  const agent = data.room.session_kind
    ? data.room.agent_actor_id
    : data.room.kind === "direct"
      ? data.room.direct_peer?.id
      : undefined;
  const working = runs.filter(
    (run) => isRunWorking(run) && !run.queued && run.agent.id === agent,
  );
  const run =
    working.length === 1 && working[0]?.steering ? working[0] : undefined;
  const canSteer = Boolean(
    run?.steering && run.steering.mode !== "unavailable",
  );
  const steer = canSteer && target === run?.run_id;
  const hint = steeringHint(run?.steering);
  const { data: receipt } = useQuery({
    ...roomMessageQueryOptions(
      data.client,
      data.tenantId,
      data.roomId,
      sent ?? "",
    ),
    enabled: Boolean(sent),
    staleTime: 0,
    retry: false,
    refetchInterval: (query) =>
      query.state.data?.delivery?.status === "steering" ? 2000 : false,
  });
  const delivery = receipt?.delivery;
  async function onSend(value: MessageComposition) {
    const attempt = ++latestSend.current;
    setSent(undefined);
    if (!run || value.voiceLiveTurn) return send(value);
    await send({
      ...value,
      delivery: steer
        ? { delivery_mode: "steer", target_run_id: run.run_id }
        : { delivery_mode: "queue" },
      onCommitted: (id) => {
        value.onCommitted?.(id);
        if (steer && attempt === latestSend.current) setSent(id);
      },
    });
    setTarget(undefined);
  }
  return {
    onSend,
    controls: (
      <>
        {run ? (
          <div className="mx-0 mb-1 flex flex-wrap items-center sm:mx-4 gap-x-2 gap-y-1 text-xs">
            <div
              className="inline-flex rounded-lg bg-muted p-0.5"
              role="group"
              aria-label={t(m.busyDelivery)}
            >
              <button
                type="button"
                aria-pressed={!steer}
                className="rounded-md px-2 py-1 text-muted-foreground aria-pressed:bg-background aria-pressed:text-foreground aria-pressed:shadow-sm"
                onClick={() => setTarget(undefined)}
              >
                {t(m.queue)}
              </button>
              <button
                type="button"
                disabled={!canSteer}
                aria-pressed={steer}
                className="rounded-md px-2 py-1 text-muted-foreground aria-pressed:bg-background aria-pressed:text-foreground aria-pressed:shadow-sm disabled:opacity-60"
                onClick={() => setTarget(run.run_id)}
              >
                {t(m.steer)}
              </button>
            </div>
            {hint ? (
              <span className="text-muted-foreground">{t(hint)}</span>
            ) : null}
          </div>
        ) : null}
        {delivery?.mode === "steer" &&
        (delivery.status === "uncertain" || delivery.status === "queued") ? (
          <ChatComposerNotice onDismiss={() => setSent(undefined)}>
            {t(
              delivery.status === "uncertain" ? m.unconfirmed : m.queuedInstead,
            )}
          </ChatComposerNotice>
        ) : null}
      </>
    ),
  };
}

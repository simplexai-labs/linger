import { useCallback, useEffect, useState } from "react";

import {
  openEventStream,
  type EventSourceFactory,
  type PageActivity,
} from "@/features/teamhub/event-stream";
import { reportTeamHubAuthenticationRequired } from "@/features/teamhub/teamhub-authentication";
import { teamHubData, teamHubUrl } from "@/features/teamhub/teamhub-api";
import { resolveTeamHubBaseUrl } from "@/features/teamhub/teamhub-base-url";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import { TeamHubError } from "@/features/teamhub/teamhub-error";

import { appendHistoryPoint } from "./telemetry-math";
import type {
  SystemTelemetryErrorCode,
  SystemTelemetryStreamStatus,
  SystemTelemetryView,
  TelemetryHistoryPoint,
  TelemetryStreamPhase,
} from "./telemetry-types";

const MAX_RECONNECT_DELAY_MS = 15_000;
const BASE_RECONNECT_DELAY_MS = 1_500;

export interface UseSystemTelemetryOptions {
  readonly baseUrl?: string;
  readonly client: Pick<TeamHubClient, "api">;
  readonly computerId?: string;
  readonly computerOnline: boolean;
  readonly eventSourceFactory?: EventSourceFactory;
  readonly paused: boolean;
  readonly tenantId: string;
}

export interface SystemTelemetryState {
  readonly errorCode: SystemTelemetryErrorCode | null;
  readonly errorMessage: string | null;
  readonly history: readonly TelemetryHistoryPoint[];
  readonly hiddenPaused: boolean;
  readonly phase: TelemetryStreamPhase;
  readonly retry: () => void;
  readonly view: SystemTelemetryView | null;
}

interface InternalTelemetryState {
  readonly computerKey: string | null;
  readonly errorCode: SystemTelemetryErrorCode | null;
  readonly errorMessage: string | null;
  readonly history: readonly TelemetryHistoryPoint[];
  readonly streamPhase: TelemetryStreamPhase;
  readonly view: SystemTelemetryView | null;
}

/**
 * Signals that a structured `telemetry.status` frame already classified the
 * interruption, so `openEventStream`'s `onError` callback skips a redundant
 * REST snapshot probe while still using the shared backoff/online reconnect.
 */
class TelemetryStatusInterruptedError extends Error {}

function classifyErrorCode(code: string | undefined): {
  errorCode: SystemTelemetryErrorCode | null;
  phase: TelemetryStreamPhase;
  terminal: boolean;
} {
  switch (code) {
    case "LOCAL_COMPUTER_OFFLINE":
      return {
        errorCode: "LOCAL_COMPUTER_OFFLINE",
        phase: "offline",
        terminal: false,
      };
    case "SYSTEM_TELEMETRY_UNSUPPORTED":
      return {
        errorCode: "SYSTEM_TELEMETRY_UNSUPPORTED",
        phase: "unsupported",
        terminal: true,
      };
    case "SYSTEM_TELEMETRY_FORBIDDEN":
      return {
        errorCode: "SYSTEM_TELEMETRY_FORBIDDEN",
        phase: "forbidden",
        terminal: true,
      };
    case "SYSTEM_TELEMETRY_TIMEOUT":
      return {
        errorCode: "SYSTEM_TELEMETRY_TIMEOUT",
        phase: "error",
        terminal: false,
      };
    case "SYSTEM_TELEMETRY_UNAVAILABLE":
      return {
        errorCode: "SYSTEM_TELEMETRY_UNAVAILABLE",
        phase: "error",
        terminal: false,
      };
    default:
      return { errorCode: null, phase: "error", terminal: false };
  }
}

function isDocumentHidden(): boolean {
  return (
    typeof document !== "undefined" && document.visibilityState === "hidden"
  );
}

function createDocumentVisibilityActivity(): PageActivity {
  return {
    isActive: () => !isDocumentHidden(),
    subscribe(listener) {
      if (typeof document === "undefined") return () => undefined;
      const onVisibilityChange = () => {
        listener(!isDocumentHidden());
      };
      document.addEventListener("visibilitychange", onVisibilityChange);
      return () => {
        document.removeEventListener("visibilitychange", onVisibilityChange);
      };
    },
  };
}

/**
 * Subscribes to TeamHub's on-demand 1 Hz system telemetry SSE stream for one
 * Local Computer. The subscription effect depends strictly on resource identity
 * (`tenantId`, `computerId`, `computerOnline`, `paused`, and retry nonce) and
 * delegates visibility pausing, jittered reconnect backoff, network-online
 * waiting, and `session.expired` handling to the shared `openEventStream`.
 */
export function useSystemTelemetry({
  baseUrl,
  client,
  computerId,
  computerOnline,
  eventSourceFactory,
  paused,
  tenantId,
}: UseSystemTelemetryOptions): SystemTelemetryState {
  const computerKey = computerId ? `${tenantId}:${computerId}` : null;
  const [hidden, setHidden] = useState<boolean>(isDocumentHidden);
  const [retryNonce, setRetryNonce] = useState(0);
  const [state, setState] = useState<InternalTelemetryState>(() => ({
    computerKey,
    errorCode: null,
    errorMessage: null,
    history: [],
    streamPhase: "loading",
    view: null,
  }));

  // Reset snapshot & history immediately when switching target Computers so
  // metrics from one host are never flashed under another host's header.
  if (state.computerKey !== computerKey) {
    setState({
      computerKey,
      errorCode: null,
      errorMessage: null,
      history: [],
      streamPhase: "loading",
      view: null,
    });
  }

  useEffect(() => {
    if (typeof document === "undefined") return;
    const onVisibilityChange = () => {
      setHidden(document.visibilityState === "hidden");
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      document.removeEventListener("visibilitychange", onVisibilityChange);
    };
  }, []);

  const retry = useCallback(() => {
    setState((previous) => ({
      ...previous,
      errorCode: null,
      errorMessage: null,
      streamPhase: "loading",
    }));
    setRetryNonce((value) => value + 1);
  }, []);

  useEffect(() => {
    if (!computerId || !computerOnline || paused) return;
    return openSystemTelemetryStream({
      baseUrl,
      client,
      computerId,
      eventSourceFactory,
      onSnapshot: (view) => {
        setState((previous) => ({
          computerKey: `${tenantId}:${computerId}`,
          errorCode: null,
          errorMessage: null,
          history: appendHistoryPoint(previous.history, view),
          streamPhase: "live",
          view,
        }));
      },
      onStatus: (nextPhase, errorCode, errorMessage) => {
        setState((previous) => ({
          ...previous,
          errorCode,
          errorMessage,
          streamPhase: nextPhase,
        }));
      },
      tenantId,
    });
  }, [
    baseUrl,
    client,
    computerId,
    computerOnline,
    eventSourceFactory,
    paused,
    retryNonce,
    tenantId,
  ]);

  let phase: TelemetryStreamPhase;
  if (!computerOnline) {
    phase = "offline";
  } else if (paused || hidden) {
    phase = state.view ? "paused" : state.streamPhase;
  } else {
    phase = state.streamPhase;
  }

  return {
    errorCode: !computerOnline ? "LOCAL_COMPUTER_OFFLINE" : state.errorCode,
    errorMessage: state.errorMessage,
    history: state.history,
    hiddenPaused: hidden && !paused,
    phase,
    retry,
    view: state.view,
  };
}

interface OpenSystemTelemetryStreamOptions {
  readonly baseUrl?: string;
  readonly client: Pick<TeamHubClient, "api">;
  readonly computerId: string;
  readonly eventSourceFactory?: EventSourceFactory;
  readonly onSnapshot: (view: SystemTelemetryView) => void;
  readonly onStatus: (
    phase: TelemetryStreamPhase,
    errorCode: SystemTelemetryErrorCode | null,
    errorMessage: string | null,
  ) => void;
  readonly tenantId: string;
}

/**
 * Opens one credentialed SSE subscription via the shared `openEventStream`
 * lifecycle, probing the REST snapshot endpoint after transport errors to
 * classify terminal codes (`SYSTEM_TELEMETRY_UNSUPPORTED`,
 * `SYSTEM_TELEMETRY_FORBIDDEN`), and returns a cleanup disposer.
 */
function openSystemTelemetryStream({
  baseUrl,
  client,
  computerId,
  eventSourceFactory,
  onSnapshot,
  onStatus,
  tenantId,
}: OpenSystemTelemetryStreamOptions): () => void {
  let disposed = false;
  let terminalStopped = false;
  let stopStream: (() => void) | undefined;
  let probeController: AbortController | undefined;
  const pageActivity = createDocumentVisibilityActivity();
  const resolvedBaseUrl = resolveTeamHubBaseUrl(baseUrl);
  const streamUrl = teamHubUrl(
    resolvedBaseUrl,
    "/v0/tenants/{tenantId}/local-computers/{computerId}/system-telemetry/stream",
    { path: { computerId, tenantId } },
  );

  const stopPermanently = () => {
    terminalStopped = true;
    probeController?.abort();
    probeController = undefined;
    stopStream?.();
    stopStream = undefined;
  };

  const probeAfterError = async () => {
    if (disposed || terminalStopped || !pageActivity.isActive()) return;
    probeController?.abort();
    const controller = new AbortController();
    probeController = controller;
    try {
      const snapshotView = await teamHubData(
        client.api.GET(
          "/v0/tenants/{tenantId}/local-computers/{computerId}/system-telemetry",
          {
            params: { path: { computerId, tenantId } },
            signal: controller.signal,
          },
        ),
      );
      if (
        disposed ||
        terminalStopped ||
        probeController !== controller ||
        !pageActivity.isActive()
      ) {
        return;
      }
      onSnapshot(snapshotView);
    } catch (error: unknown) {
      if (disposed || terminalStopped || probeController !== controller) return;
      if (error instanceof Error && error.name === "AbortError") return;
      if (error instanceof TeamHubError) {
        if (error.status === 401) {
          stopPermanently();
          return;
        }
        const classified = classifyErrorCode(error.code);
        onStatus(classified.phase, classified.errorCode, error.message);
        if (classified.terminal) {
          stopPermanently();
        }
        return;
      }
      onStatus(
        "error",
        "SYSTEM_TELEMETRY_UNAVAILABLE",
        error instanceof Error ? error.message : null,
      );
    }
  };

  const dispose = openEventStream(
    {
      eventSourceFactory,
      maximumReconnectDelayMs: MAX_RECONNECT_DELAY_MS,
      pageActivity,
      reconnectDelayMs: BASE_RECONNECT_DELAY_MS,
    },
    {
      closedMessage: "System telemetry stream closed",
      events: {
        "telemetry.snapshot": (data, connection) => {
          try {
            const payload = JSON.parse(data) as SystemTelemetryView;
            connection.resetBackoff();
            onSnapshot(payload);
          } catch {
            // Ignore malformed frames rather than tearing down a healthy stream.
          }
        },
        "telemetry.status": (data, connection) => {
          try {
            const status = JSON.parse(data) as SystemTelemetryStreamStatus;
            const classified = classifyErrorCode(status.code);
            const nextPhase: TelemetryStreamPhase =
              status.status === "unsupported"
                ? "unsupported"
                : status.status === "offline"
                  ? "offline"
                  : classified.phase;
            onStatus(nextPhase, status.code, status.message);
            if (classified.terminal || nextPhase === "unsupported") {
              connection.stop();
              terminalStopped = true;
              return;
            }
            // Recoverable interruptions (including transient in-stream offline
            // while inventory still reports online) hand back to openEventStream
            // for jittered backoff and network-online recovery.
            connection.fail(
              new TelemetryStatusInterruptedError(
                status.message || "System telemetry stream interrupted",
              ),
            );
          } catch {
            // Ignore malformed status frame.
          }
        },
      },
      onError: (error) => {
        if (error instanceof TelemetryStatusInterruptedError) return;
        void probeAfterError();
      },
      onSessionExpired: (reason) => {
        terminalStopped = true;
        probeController?.abort();
        probeController = undefined;
        reportTeamHubAuthenticationRequired(reason);
      },
      prepare: () => streamUrl,
    },
  );

  if (terminalStopped) {
    dispose();
  } else {
    stopStream = dispose;
  }

  return () => {
    disposed = true;
    probeController?.abort();
    probeController = undefined;
    stopStream?.();
    stopStream = undefined;
  };
}

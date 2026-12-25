import { StopIcon } from "@hugeicons/core-free-icons";
import { useCallback, useEffect, useState } from "react";

import { Icon } from "@/components/ui/icon";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { SkydiveBrandIcon } from "./skydive-brand-icon";
import { skydiveSettingsMessages as m } from "./skydive-settings.messages";

interface SkydiveLauncherStatus {
  readonly available: boolean;
  readonly enabled: boolean;
  readonly state:
    | "unavailable"
    | "disabled"
    | "stopped"
    | "idle"
    | "visible"
    | "working";
  readonly lastError?: string;
}

interface SkydiveLauncherBridge {
  getStatus(): Promise<SkydiveLauncherStatus>;
  onStatus(cb: (status: SkydiveLauncherStatus) => void): () => void;
  openTrigger(): Promise<SkydiveLauncherStatus>;
  hide?(): Promise<SkydiveLauncherStatus>;
  stop(): Promise<SkydiveLauncherStatus>;
}

function getLauncherBridge(): {
  bridge?: SkydiveLauncherBridge;
  platform?: string;
} {
  if (typeof window === "undefined") return {};
  const desktop = (
    window as {
      lingerDesktop?: { platform?: string; skydive?: SkydiveLauncherBridge };
    }
  ).lingerDesktop;
  return { bridge: desktop?.skydive, platform: desktop?.platform };
}

/**
 * Left Space Rail Skydive launcher entry mounted beside `<DesktopUpdateEntry />`.
 * Renders nothing in plain browser sessions or on Linux.
 */
export function SkydiveLauncherEntry() {
  const t = useT();
  const { bridge, platform } = getLauncherBridge();
  const [status, setStatus] = useState<SkydiveLauncherStatus>();
  const [pending, setPending] = useState(false);

  useEffect(() => {
    if (!bridge || platform === "linux") return;
    let active = true;
    void bridge
      .getStatus()
      .then((next) => {
        if (active) setStatus(next);
      })
      .catch(() => undefined);
    const off = bridge.onStatus((next) => {
      if (active) setStatus(next);
    });
    return () => {
      active = false;
      off();
    };
  }, [bridge, platform]);

  const handleClick = useCallback(() => {
    if (!bridge || !status || pending) return;
    setPending(true);
    const run =
      status.state === "working"
        ? bridge.stop()
        : status.state === "visible" && bridge.hide
          ? bridge.hide()
          : bridge.openTrigger();
    void run
      .then((next) => setStatus(next))
      .catch(() => undefined)
      .finally(() => setPending(false));
  }, [bridge, pending, status]);

  if (!bridge || platform === "linux" || !status?.available) return null;

  const isWorking = status.state === "working";
  const isVisible = status.state === "visible";
  const label = isWorking
    ? t(m.launcherStop)
    : isVisible
      ? t(m.launcherHide)
      : t(m.launcherOpen);

  return (
    <div
      aria-label={t(m.launcherGroupLabel)}
      className="flex flex-col items-center"
      role="group"
    >
      <button
        aria-label={label}
        className={cn(
          "relative inline-flex size-7 shrink-0 items-center justify-center rounded-[8px] bg-card text-foreground shadow-outline transition-colors hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none disabled:pointer-events-none disabled:opacity-50",
          status.lastError
            ? "ring-1 ring-app-danger"
            : isWorking && "ring-1 ring-app-info",
        )}
        data-skydive-launcher=""
        data-state={status.state}
        disabled={pending}
        onClick={handleClick}
        title={status.lastError ? `${label}: ${status.lastError}` : label}
        type="button"
      >
        {isWorking ? (
          <Icon icon={StopIcon} size={13} />
        ) : (
          <SkydiveBrandIcon className="size-6 rounded-[6px]" />
        )}
        {status.lastError ? (
          <span
            aria-hidden="true"
            className="absolute -top-0.5 -right-0.5 size-2 rounded-full bg-app-danger ring-2 ring-app-sidebar"
          />
        ) : isWorking || isVisible ? (
          <span
            aria-hidden="true"
            className={cn(
              "absolute -top-0.5 -right-0.5 size-2 rounded-full ring-2 ring-app-sidebar",
              isWorking
                ? "animate-pulse bg-app-info motion-reduce:animate-none"
                : "bg-app-success",
            )}
          />
        ) : null}
        <span className="sr-only">{label}</span>
      </button>
    </div>
  );
}
